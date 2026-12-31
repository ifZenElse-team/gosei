package data

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"
	"text/tabwriter"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"

	"github.com/ifzenelse-team/gosei"
)

// Migrator is implemented by a module that ships the migrations of its own
// tables: a reusable module, imported by several applications, that brings
// its schema along. The migrations of an application's own modules live in
// one directory of the project instead and are given to the database with
// WithMigrations.
//
// Migrations returns a file system whose root holds the migration files of
// the module in the goose format:
//
//	//go:embed migrations/*.sql
//	var migrations embed.FS
//
//	func (m *Module) Migrations() fs.FS {
//		sub, _ := fs.Sub(migrations, "migrations")
//		return sub
//	}
//
// with files like migrations/00001_create_orders.sql:
//
//	-- +goose Up
//	CREATE TABLE orders (…);
//
//	-- +goose Down
//	DROP TABLE orders;
//
// Every such module has its own sequence of versions, recorded in its own
// table (gosei_migrations_<module>), so it adds migrations without
// coordinating numbers with the application that uses it. Its migrations
// are applied after the project's, in module registration order.
type Migrator interface {
	Migrations() fs.FS
}

// projectTable records the migrations given with WithMigrations.
const projectTable = "gosei_migrations"

// projectLabel names the project's migrations in errors and output. A
// generated project keeps them in migrations/.
const projectLabel = "the project's migrations (migrations/)"

// migrationSet is one sequence of migrations with its own bookkeeping
// table: the project's, or those of one Migrator module.
type migrationSet struct {
	module string // "" for the project's migrations
	table  string
	fsys   fs.FS
}

var tableSafe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func newModuleMigrations(module string, fsys fs.FS) (migrationSet, error) {
	if fsys == nil {
		return migrationSet{}, fmt.Errorf("data: module %q returned no migrations file system", module)
	}
	if !tableSafe.MatchString(module) {
		return migrationSet{}, fmt.Errorf("data: module %q has migrations, so its name must be lower-case letters, digits and underscores: it becomes part of a table name", module)
	}
	return migrationSet{module: module, table: "gosei_migrations_" + module, fsys: fsys}, nil
}

// label names the set in errors.
func (ms migrationSet) label() string {
	if ms.module == "" {
		return projectLabel
	}
	return fmt.Sprintf("migrations of module %q", ms.module)
}

// name names the set in the output of the migrate command.
func (ms migrationSet) name() string {
	if ms.module == "" {
		return "(project)"
	}
	return ms.module
}

func (ms migrationSet) wrap(err error) error {
	return fmt.Errorf("data: %s: %w", ms.label(), err)
}

// provider builds the goose provider of one set. locked makes changes wait
// for a database-wide advisory lock. It fails, before goose looks at the
// files, when two of them have the same version.
func (ms migrationSet) provider(db *sql.DB, locked bool) (*goose.Provider, error) {
	if err := ms.checkVersions(); err != nil {
		return nil, err
	}
	store, err := database.NewStore(database.DialectPostgres, ms.table)
	if err != nil {
		return nil, err
	}
	opts := []goose.ProviderOption{goose.WithStore(store), goose.WithDisableGlobalRegistry(true)}
	if locked {
		opts = append(opts, goose.WithSessionLocker(advisoryLock{}))
	}
	return goose.NewProvider("", db, ms.fsys, opts...)
}

// checkVersions finds files with the same version — what two branches
// that each added the next migration leave behind once both are merged —
// and says how to resolve it. Files whose name does not start with a
// version are not migrations, and goose ignores them as well.
func (ms migrationSet) checkVersions() error {
	byVersion := map[int64][]string{}
	var highest int64
	for _, pattern := range []string{"*.sql", "*.go"} {
		files, err := fs.Glob(ms.fsys, pattern)
		if err != nil {
			return err
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			version, err := goose.NumericComponent(file)
			if err != nil {
				continue
			}
			byVersion[version] = append(byVersion[version], file)
			highest = max(highest, version)
		}
	}
	versions := make([]int64, 0, len(byVersion))
	for v, files := range byVersion {
		if len(files) > 1 {
			versions = append(versions, v)
		}
	}
	if len(versions) == 0 {
		return nil
	}
	slices.Sort(versions)
	files := byVersion[versions[0]]
	slices.Sort(files)
	newer := files[len(files)-1]
	digits := len(newer) - len(strings.TrimLeft(newer, "0123456789"))
	renamed := fmt.Sprintf("%0*d", digits, highest+1) + newer[digits:]
	return fmt.Errorf("%s have the same version %d; every migration needs a number of its own. "+
		"Two branches probably each added one. Renumber the newer one to the next free number "+
		"(for example %s → %s) and leave the one that may already be applied as it is",
		strings.Join(files, " and "), versions[0], newer, renamed)
}

// migrationLockID is the PostgreSQL advisory lock taken while migrating.
// It is one lock for the database, not one per module: instances of the
// application starting at once migrate strictly one after another.
const migrationLockID int64 = 0x676f736569 // "gosei"

// advisoryLock serializes migrations between instances. It waits for the
// lock inside the database instead of polling for it, so the instance next
// in line proceeds the moment the previous one is done.
type advisoryLock struct{}

var _ lock.SessionLocker = advisoryLock{}

func (advisoryLock) SessionLock(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockID)
	return err
}

func (advisoryLock) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", migrationLockID)
	return err
}

// migrateUp applies the pending migrations: the project's first, then those
// of every Migrator module, in module registration order.
func (db *DB) migrateUp(ctx context.Context) error {
	sqlDB := stdlib.OpenDBFromPool(db.pool)
	defer func() { _ = sqlDB.Close() }()

	for _, ms := range db.migrations {
		p, err := ms.provider(sqlDB, true)
		if errors.Is(err, goose.ErrNoMigrations) {
			continue
		}
		if err != nil {
			return ms.wrap(err)
		}
		results, err := ms.upToEmpty(ctx, db.log, p)
		if err != nil {
			return ms.wrap(err)
		}
		changed, err := db.syncChecksums(ctx, p, ms)
		if err != nil {
			return ms.wrap(err)
		}
		last, _ := p.GetDBVersion(ctx)
		for _, c := range changed {
			db.log.WarnContext(ctx, "db.migration.changed", "migrations", ms.name(), "version", c.version, "file", c.path,
				"detail", ms.changedAdvice(c.version, c.version == last))
		}
		version, _ := p.GetDBVersion(ctx)
		if ms.module == "" {
			db.log.InfoContext(ctx, "db.migrated", "migrations", "project", "applied", len(results), "version", version)
		} else {
			db.log.InfoContext(ctx, "db.migrated", "module", ms.module, "applied", len(results), "version", version)
		}
	}
	return nil
}

// changedAdvice says what to do about an applied migration whose file
// changed: in development, the commands that apply the new file; anywhere
// else, a new migration. last tells that it is the last one applied.
func (ms migrationSet) changedAdvice(version int64, last bool) string {
	fix := `"gosei db reset" (empty the database; every migration is applied again)`
	if last {
		redo := "gosei migrate redo"
		if ms.module != "" {
			redo += " " + ms.module
		}
		fix = `"` + redo + `" (it rolls the migration back as it was applied and applies the file again)`
	}
	accept := fmt.Sprintf("gosei migrate accept %d", version)
	if ms.module != "" {
		accept += " " + ms.module
	}
	return "the file differs from the one applied; the database has the schema of the old file. " +
		"In development run " + fix + ". Anywhere else, never edit an applied migration: put the change into a new one. " +
		"A change the database needs nothing of — the file could not run on an empty database any more — is accepted with \"" + accept + "\""
}

// An empty migration — the skeleton "gosei gen migration" writes, before
// its statements are filled in — is never applied: recorded as applied, it
// would stay so once filled in, and its Down would then run against a
// schema its Up never made. "gosei dev" restarts the application the moment
// the file appears; the migration waits until it has statements.

// upToEmpty applies the pending migrations of the set up to the first one
// that has no statements yet, and reports that one. It fails when pending
// migrations come after it: they cannot be applied before it, and the
// application would run without them.
func (ms migrationSet) upToEmpty(ctx context.Context, log *slog.Logger, p *goose.Provider) ([]*goose.MigrationResult, error) {
	statuses, err := p.Status(ctx)
	if err != nil {
		return nil, err
	}
	var below int64
	for i, s := range statuses {
		if s.State != goose.StatePending {
			continue
		}
		if !ms.empty(s.Source.Path) {
			below = s.Source.Version
			continue
		}
		var after []string
		for _, later := range statuses[i+1:] {
			if later.State == goose.StatePending {
				after = append(after, later.Source.Path)
			}
		}
		if len(after) > 0 {
			return nil, fmt.Errorf("%s has no statements, and the migrations after it wait for it (%s): "+
				"write its statements, or delete the file; an empty migration is never applied", s.Source.Path, strings.Join(after, ", "))
		}
		log.WarnContext(ctx, "db.migration.empty", "migrations", ms.name(), "version", s.Source.Version, "file", s.Source.Path,
			"detail", "the migration has no statements yet, so it is not applied; it is applied at the next start once it has some")
		if below == 0 {
			return nil, nil
		}
		return p.UpTo(ctx, below)
	}
	return p.Up(ctx)
}

// empty reports whether a SQL migration has no statement in its Up
// section: nothing but comments and blank lines between "-- +goose Up" and
// "-- +goose Down". A file that cannot be read, or a Go migration, is not
// empty.
func (ms migrationSet) empty(path string) bool {
	if !strings.HasSuffix(path, ".sql") {
		return false
	}
	src, err := fs.ReadFile(ms.fsys, path)
	if err != nil {
		return false
	}
	up := false
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		annotation, isAnnotation := strings.CutPrefix(line, "-- +goose ")
		switch {
		case isAnnotation && strings.HasPrefix(strings.TrimSpace(annotation), "Up"):
			up = true
		case isAnnotation && strings.HasPrefix(strings.TrimSpace(annotation), "Down"):
			up = false
		case up && line != "" && !strings.HasPrefix(line, "--"):
			return false
		}
	}
	return true
}

// The checksums of the applied migrations.
//
// goose records which versions are applied, not what their files held. So
// that an applied migration whose file was edited (or renumbered) afterwards
// is not reported as applied as if nothing happened, gosei records the
// SHA-256 of every applied file in a table of its own, per set: when it
// first sees the version applied — the start that applied it, or, for a
// database migrated before the checksums, the first start with them — and
// forgets it when the version is rolled back. A file that differs from its
// record is reported (db.migration.changed at the start, "file changed" in
// "migrate status"); it is not refused: the schema is what the old file
// made, and the remedy — a new migration, or "migrate redo" in development —
// is the person's. The text of the file applied is recorded with its sum,
// so that a rollback runs the Down that belongs to the schema: the Down of
// the file as it was applied, not of the file edited since.

// checksumTable records the checksums. Its name cannot be the bookkeeping
// table of a module (gosei_migrations_<module>).
const checksumTable = "gosei_migration_checksums"

const createChecksums = `CREATE TABLE IF NOT EXISTS ` + checksumTable + ` (
	migrations text NOT NULL,
	version bigint NOT NULL,
	sha256 text NOT NULL,
	content text NOT NULL,
	recorded_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (migrations, version)
)`

// changedMigration is an applied migration whose file is not the one
// applied.
type changedMigration struct {
	version int64
	path    string
}

// sum returns the SHA-256 of a migration file, or "" when it cannot be
// read. Line ends are taken as LF, so that a checkout with CRLF (Git on
// Windows) is the same file.
func (ms migrationSet) sum(path string) string {
	_, sum := ms.read(path)
	return sum
}

// read returns the text of a migration file with LF line ends and its
// SHA-256; "", "" when it cannot be read.
func (ms migrationSet) read(path string) (text, sum string) {
	data, err := fs.ReadFile(ms.fsys, path)
	if err != nil {
		return "", ""
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	h := sha256.Sum256(data)
	return string(data), hex.EncodeToString(h[:])
}

// syncChecksums records the checksums of the applied migrations of ms that
// have none, forgets those of versions no longer applied, and returns the
// applied ones whose file differs from its record. It holds the lock of
// the migrations meanwhile.
func (db *DB) syncChecksums(ctx context.Context, p *goose.Provider, ms migrationSet) ([]changedMigration, error) {
	statuses, err := p.Status(ctx)
	if err != nil {
		return nil, err
	}
	var changed []changedMigration
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, createChecksums); err != nil {
			return err
		}
		recorded, err := readChecksums(ctx, tx, ms.table)
		if err != nil {
			return err
		}
		for _, s := range statuses {
			old, ok := recorded[s.Source.Version]
			if s.State != goose.StateApplied {
				if ok {
					if _, err := tx.Exec(ctx, `DELETE FROM `+checksumTable+` WHERE migrations = $1 AND version = $2`, ms.table, s.Source.Version); err != nil {
						return err
					}
				}
				continue
			}
			text, sum := ms.read(s.Source.Path)
			switch {
			case sum == "":
			case !ok:
				if _, err := tx.Exec(ctx, `INSERT INTO `+checksumTable+` (migrations, version, sha256, content) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
					ms.table, s.Source.Version, sum, text); err != nil {
					return err
				}
			case old != sum:
				changed = append(changed, changedMigration{s.Source.Version, s.Source.Path})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("record the checksums of the migrations: %w", err)
	}
	return changed, nil
}

// readChecksums returns the checksums recorded for a set, by version; none
// when the table does not exist yet.
func readChecksums(ctx context.Context, q Querier, table string) (map[int64]string, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, checksumTable).Scan(&exists); err != nil {
		return nil, err
	}
	out := map[int64]string{}
	if !exists {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT version, sha256 FROM `+checksumTable+` WHERE migrations = $1`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v int64
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		out[v] = sum
	}
	return out, rows.Err()
}

// appliedText returns the text of the file applied as the version of the
// set, as recorded; "" when none is recorded.
func appliedText(ctx context.Context, q Querier, table string, version int64) (string, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, checksumTable).Scan(&exists); err != nil || !exists {
		return "", err
	}
	var text string
	err := q.QueryRow(ctx, `SELECT content FROM `+checksumTable+` WHERE migrations = $1 AND version = $2`, table, version).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return text, err
}

// asApplied returns the set with the file of the version replaced by the
// text recorded when it was applied, when that differs from the file: the
// set whose Down undoes what the database has.
func (db *DB) asApplied(ctx context.Context, ms migrationSet, version int64, path string) (migrationSet, bool, error) {
	text, err := appliedText(ctx, db.pool, ms.table, version)
	if err != nil || text == "" {
		return ms, false, err
	}
	if current, _ := ms.read(path); current == text {
		return ms, false, nil
	}
	ms.fsys = replacedFile{FS: ms.fsys, path: path, text: text}
	return ms, true, nil
}

// replacedFile is a file system with one file's text replaced.
type replacedFile struct {
	fs.FS
	path, text string
}

func (r replacedFile) Open(name string) (fs.File, error) {
	if name == r.path {
		return fstest.MapFS{name: {Data: []byte(r.text), Mode: 0o644}}.Open(name)
	}
	return r.FS.Open(name)
}

// Commands implements gosei.CommandProvider.
func (db *DB) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "migrate",
		Summary: "apply or inspect database migrations (up, status, down [module], accept <version>)",
		Run:     db.migrateCommand,
	}}
}

const migrateUsage = `Usage: migrate <action>

Actions:
  up               apply the pending migrations: the project's, then each module's
                   (the framework's tables the project refers to come first)
  status           list the migrations and their state
  down             roll back the last applied migration of the project
  down <module>    roll back the last applied migration of a module that ships its own
  redo [module]    roll back the last applied migration and apply it again: after its file
                   was edited in development (the rollback runs the file as it was applied)
  accept <version> [module] [--yes]
                   accept a reviewed change of an applied migration: record the file as it is
                   now, so that it is no longer reported as changed. It shows the difference and
                   changes no schema; without --yes nothing is recorded
  reset [--yes]    empty the schemas the application uses (its search_path) and apply every
                   migration again. Without --yes it only lists what it would drop

redo and reset run only on a development database: DATABASE__DEVELOPMENT=true and
APP__ENV=local. No flag overrides that.
`

func (db *DB) migrateCommand(ctx context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "reset: drop; accept: record")
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, migrateUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	// The flags may follow the action and its arguments: "migrate reset
	// --yes", "migrate accept 2 --yes".
	var words []string
	for fs.NArg() > 0 {
		words = append(words, fs.Arg(0))
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return err
		}
	}
	word := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	action, module := word(0), word(1)
	var version int64
	if action == "accept" {
		var err error
		if version, err = strconv.ParseInt(word(1), 10, 64); err != nil || version < 1 {
			return fmt.Errorf("migrate accept: say which migration, by its version: \"migrate accept 2\" for 00002_….sql, \"migrate accept 2 <module>\" for one of a module; got %q", word(1))
		}
		module = word(2)
	}
	if action == "" {
		fmt.Fprint(out, migrateUsage)
		return errors.New("migrate: an action is required")
	}
	if (action == "down" || action == "redo") && module == "" && !db.hasProject {
		return fmt.Errorf("migrate %s: name the module, e.g. \"migrate %s orders\"; the application has no project migrations (data.WithMigrations)", action, action)
	}

	if action == "reset" || action == "redo" {
		if err := db.development(action); err != nil {
			return err
		}
	}

	// A command runs without the Start phase, so it connects on its own.
	if err := db.connect(ctx, slog.LevelDebug); err != nil {
		return err
	}
	defer func() {
		db.pool.Close()
		db.pool = nil
	}()

	switch action {
	case "up":
		if err := db.migrateUp(ctx); err != nil {
			return err
		}
		return db.migrateStatus(ctx, out)
	case "status":
		return db.migrateStatus(ctx, out)
	case "down":
		return db.migrateDown(ctx, out, module, false)
	case "redo":
		return db.migrateDown(ctx, out, module, true)
	case "accept":
		return db.migrateAccept(ctx, out, module, version, *yes)
	case "reset":
		return db.migrateReset(ctx, out, *yes)
	default:
		fmt.Fprint(out, migrateUsage)
		return fmt.Errorf("migrate: unknown action %q", action)
	}
}

func (db *DB) migrateStatus(ctx context.Context, out io.Writer) error {
	sqlDB := stdlib.OpenDBFromPool(db.pool)
	defer func() { _ = sqlDB.Close() }()

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MODULE\tVERSION\tMIGRATION\tSTATE")
	changed := 0
	for _, ms := range db.migrations {
		p, err := ms.provider(sqlDB, false)
		if errors.Is(err, goose.ErrNoMigrations) {
			continue
		}
		if err != nil {
			return ms.wrap(err)
		}
		statuses, err := p.Status(ctx)
		if err != nil {
			return ms.wrap(err)
		}
		recorded, err := readChecksums(ctx, db.pool, ms.table)
		if err != nil {
			return ms.wrap(err)
		}
		for _, s := range statuses {
			state := "pending"
			if ms.empty(s.Source.Path) {
				state = "pending, no statements yet"
			}
			if s.State == goose.StateApplied {
				state = "applied " + s.AppliedAt.UTC().Format("2006-01-02 15:04:05") + " UTC"
				if old, ok := recorded[s.Source.Version]; ok {
					if sum := ms.sum(s.Source.Path); sum != "" && sum != old {
						state += ", file changed since"
						changed++
					}
				}
			}
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", ms.name(), s.Source.Version, s.Source.Path, state)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if changed > 0 {
		fmt.Fprintf(out, "\n%d applied migration(s) changed after they were applied: the database has the schema of the old file.\n"+
			"In development, \"gosei migrate redo\" applies the last one again (rolled back as it was applied), and\n"+
			"\"gosei db reset\" empties the database. Anywhere else, never edit an applied migration: put the change into a new one.\n"+
			"\"gosei migrate accept <version>\" shows a change and records it as reviewed.\n", changed)
	}
	return nil
}

// migrateDown rolls back the most recently applied migration of one set:
// the project's when module is "", otherwise that of the named Migrator
// module. Sets are never crossed: the project's down does not touch a
// module's, whatever was applied last. The Down that runs is that of the
// file as it was applied, when its text is recorded. With redo, the file
// is applied again right after, as it is now.
func (db *DB) migrateDown(ctx context.Context, out io.Writer, module string, redo bool) error {
	sqlDB := stdlib.OpenDBFromPool(db.pool)
	defer func() { _ = sqlDB.Close() }()

	for _, ms := range db.migrations {
		if ms.module != module {
			continue
		}
		subject := module
		if module == "" {
			subject = "project"
		}
		p, err := ms.provider(sqlDB, true)
		if errors.Is(err, goose.ErrNoMigrations) {
			fmt.Fprintf(out, "%s: nothing to roll back\n", subject)
			return nil
		}
		if err != nil {
			return ms.wrap(err)
		}
		version, err := p.GetDBVersion(ctx)
		if err != nil {
			return ms.wrap(err)
		}
		if version == 0 {
			fmt.Fprintf(out, "%s: nothing to roll back\n", subject)
			return nil
		}
		down, replaced := p, false
		if source := sourceOf(p, version); source != "" {
			applied, differs, err := db.asApplied(ctx, ms, version, source)
			if err != nil {
				return ms.wrap(err)
			}
			if differs {
				if down, err = applied.provider(sqlDB, true); err != nil {
					return ms.wrap(err)
				}
				replaced = true
			}
		}
		result, err := down.Down(ctx)
		if errors.Is(err, goose.ErrNoNextVersion) || err == nil && result == nil {
			fmt.Fprintf(out, "%s: nothing to roll back\n", subject)
			return nil
		}
		if errors.Is(err, goose.ErrVersionNotFound) {
			return ms.wrap(fmt.Errorf("version %d is the last one recorded as applied in %s, but no file of that version is there; "+
				"restore the file (from version control) to roll it back", version, ms.table))
		}
		if err != nil {
			if !replaced {
				err = fmt.Errorf("%w (the Down of the file as it is now; the text of the file applied is not recorded: "+
					"it was applied by an earlier gosei and changed since — restore the file, or empty the database with \"gosei db reset\")", err)
			}
			return ms.wrap(err)
		}
		how := ""
		if replaced {
			how = " (as it was applied)"
		}
		// The rolled back version's record goes.
		if _, err := db.syncChecksums(ctx, p, ms); err != nil {
			return ms.wrap(err)
		}
		if !redo {
			fmt.Fprintf(out, "%s: rolled back %s%s\n", subject, result.Source.Path, how)
			return nil
		}
		if ms.empty(result.Source.Path) {
			fmt.Fprintf(out, "%s: rolled back %s%s; it has no statements now, so it is not applied again\n", subject, result.Source.Path, how)
			return nil
		}
		if _, err := p.UpByOne(ctx); err != nil {
			return ms.wrap(fmt.Errorf("rolled back %s%s, then applying it again failed: %w", result.Source.Path, how, err))
		}
		if _, err := db.syncChecksums(ctx, p, ms); err != nil {
			return ms.wrap(err)
		}
		fmt.Fprintf(out, "%s: rolled back %s%s and applied it again\n", subject, result.Source.Path, how)
		return nil
	}
	if module == "" {
		return errors.New("migrate: the application has no project migrations (data.WithMigrations)")
	}
	return fmt.Errorf("migrate: no module %q with migrations", module)
}

// migrateAccept records the file of an applied migration as it is now in
// place of the text that was applied, after showing the difference: the
// change was reviewed, and the database needs nothing of it. It writes the
// checksum and the text only, no schema and not what is applied. Without yes
// it shows the difference and fails. It is no command of development only:
// the databases that hold the old text are the ones in production.
func (db *DB) migrateAccept(ctx context.Context, out io.Writer, module string, version int64, yes bool) error {
	i := slices.IndexFunc(db.migrations, func(ms migrationSet) bool { return ms.module == module })
	if i < 0 {
		if module == "" {
			return errors.New("migrate accept: the application has no project migrations (data.WithMigrations); name the module: \"migrate accept <version> <module>\"")
		}
		return fmt.Errorf("migrate accept: no module %q with migrations", module)
	}
	ms := db.migrations[i]
	sqlDB := stdlib.OpenDBFromPool(db.pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := ms.provider(sqlDB, false)
	if err != nil {
		return ms.wrap(err)
	}
	path := sourceOf(p, version)
	if path == "" {
		return ms.wrap(fmt.Errorf("migrate accept: no file has the version %d", version))
	}
	recorded, err := readChecksums(ctx, db.pool, ms.table)
	if err != nil {
		return ms.wrap(err)
	}
	old, ok := recorded[version]
	if !ok {
		return ms.wrap(fmt.Errorf("migrate accept: %s is not recorded as applied in this database, so there is no change to accept", path))
	}
	text, sum := ms.read(path)
	if sum == "" {
		return ms.wrap(fmt.Errorf("migrate accept: %s cannot be read", path))
	}
	if sum == old {
		fmt.Fprintf(out, "%s is the file that was applied: nothing to accept\n", path)
		return nil
	}
	before, err := appliedText(ctx, db.pool, ms.table, version)
	if err != nil {
		return ms.wrap(err)
	}
	cfg := db.pool.Config().ConnConfig
	fmt.Fprintf(out, "Database %s at %s:%d. %s, as it was applied (-) and as it is now (+):\n\n%s\n", cfg.Database, cfg.Host, cfg.Port, path, lineDiff(before, text))
	fmt.Fprintln(out, "Accepting it records the file as it is now. The schema stays as the old file and the migrations after\n"+
		"it made it: what the new file does otherwise must be in the database already, or in a new migration.\n"+
		"A rollback of this version then runs the Down of the new file.")
	if !yes {
		return errors.New("migrate accept: nothing was recorded; pass --yes to accept the change")
	}
	// Only in place of the text shown.
	tag, err := db.pool.Exec(ctx, `UPDATE `+checksumTable+` SET sha256 = $1, content = $2, recorded_at = now() WHERE migrations = $3 AND version = $4 AND sha256 = $5`,
		sum, text, ms.table, version, old)
	if err != nil {
		return ms.wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return ms.wrap(fmt.Errorf("migrate accept: the record of version %d changed meanwhile; nothing was recorded, run the command again", version))
	}
	fmt.Fprintf(out, "\naccepted %s\n", path)
	return nil
}

// lineDiff lists the lines of two texts: "-" those only the first has, "+"
// those only the second has, and up to two lines around them for the place.
func lineDiff(before, after string) string {
	a, b := strings.Split(strings.TrimSuffix(before, "\n"), "\n"), strings.Split(strings.TrimSuffix(after, "\n"), "\n")
	// common[i][j] is the length of the longest common run of a[i:] and b[j:].
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var lines []string
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			lines = append(lines, "  "+a[i])
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			lines = append(lines, "- "+a[i])
			i++
		default:
			lines = append(lines, "+ "+b[j])
			j++
		}
	}
	const around = 2
	var out strings.Builder
	skipped := false
	for i, line := range lines {
		near := slices.ContainsFunc(lines[max(0, i-around):min(len(lines), i+around+1)], func(l string) bool { return l[0] != ' ' })
		if !near {
			skipped = true
			continue
		}
		if skipped {
			out.WriteString("  …\n")
			skipped = false
		}
		out.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	return out.String()
}

// development refuses an action that destroys data — reset, redo — unless
// the database is a development one: DATABASE__DEVELOPMENT is set, which
// only the .env of a developer does, and APP__ENV, when set, is local. No
// flag overrides it: production data is never reset by this command.
func (db *DB) development(action string) error {
	env := db.env
	if db.cfg.Development && (env == "" || env == "local") {
		return nil
	}
	if env == "" {
		env = "local"
	}
	return fmt.Errorf("migrate %s: refused: it destroys data, so it runs only on a development database — DATABASE__DEVELOPMENT=true (it is %t), "+
		"which only the .env of a developer sets, and APP__ENV=local (it is %q). Production data is never reset by this command, and no flag changes that; "+
		"there, undo a migration with a new one", action, db.cfg.Development, env)
}

// sourceOf returns the path of the file of a version, or "".
func sourceOf(p *goose.Provider, version int64) string {
	for _, s := range p.ListSources() {
		if s.Version == version {
			return s.Path
		}
	}
	return ""
}

// migrateReset empties the schemas the application uses — those of its
// search_path that exist, public as a rule — with everything in them,
// creates them again and applies every migration. Other schemas of the
// database are left alone and listed as such: they may be another
// application's, or an extension's. It runs only on a development database
// (development); without yes it lists what it would drop and fails.
func (db *DB) migrateReset(ctx context.Context, out io.Writer, yes bool) error {
	rows, err := db.pool.Query(ctx, `
		SELECT n.nspname, n.nspname = ANY (current_schemas(false)),
			coalesce(string_agg(c.relname, ', ' ORDER BY c.relname), '')
		FROM pg_namespace n
		LEFT JOIN pg_class c ON c.relnamespace = n.oid AND c.relkind IN ('r', 'p', 'v', 'm')
		WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
		GROUP BY n.nspname ORDER BY n.nspname`)
	if err != nil {
		return err
	}
	type schema struct {
		name   string
		used   bool
		tables string
	}
	var used, others []schema
	for rows.Next() {
		var s schema
		if err := rows.Scan(&s.name, &s.used, &s.tables); err != nil {
			rows.Close()
			return err
		}
		if s.tables == "" {
			s.tables = "no tables"
		}
		if s.used {
			used = append(used, s)
		} else {
			others = append(others, s)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(used) == 0 {
		return errors.New("migrate reset: the search_path of the connection names no schema that exists; nothing to reset")
	}
	cfg := db.pool.Config().ConnConfig
	fmt.Fprintf(out, "Database %s at %s:%d. Dropped, with everything in them, every row included:\n", cfg.Database, cfg.Host, cfg.Port)
	for _, s := range used {
		fmt.Fprintf(out, "  everything in schema %s: %s\n", s.name, s.tables)
	}
	if len(others) > 0 {
		fmt.Fprintln(out, "Left alone (not in the search_path of the application; drop one yourself if the migrations create it):")
		for _, s := range others {
			fmt.Fprintf(out, "  schema %s: %s\n", s.name, s.tables)
		}
	}
	fmt.Fprintln(out, "Then every migration is applied again.")
	if !yes {
		return errors.New("migrate reset: nothing was dropped; pass --yes to drop it")
	}
	for _, s := range used {
		id := pgx.Identifier{s.name}.Sanitize()
		if _, err := db.pool.Exec(ctx, "DROP SCHEMA "+id+" CASCADE"); err != nil {
			return fmt.Errorf("migrate reset: drop schema %s: %w", s.name, err)
		}
		if _, err := db.pool.Exec(ctx, "CREATE SCHEMA "+id); err != nil {
			return fmt.Errorf("migrate reset: create schema %s: %w", s.name, err)
		}
		if s.name == "public" {
			if _, err := db.pool.Exec(ctx, "GRANT USAGE ON SCHEMA public TO PUBLIC"); err != nil {
				return fmt.Errorf("migrate reset: %w", err)
			}
		}
	}
	if err := db.migrateUp(ctx); err != nil {
		return err
	}
	fmt.Fprintln(out)
	return db.migrateStatus(ctx, out)
}
