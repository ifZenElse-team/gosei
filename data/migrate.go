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
	"strings"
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

// BaseMigrator is a Migrator whose tables the migrations of the project
// may refer to by foreign key — the users of the framework's own accounts
// (gosei_auth_users), say. Its migrations are applied before the
// project's, so that the table exists when a migration of the project
// refers to it; then come the project's, then those of the other Migrator
// modules. Such a module must never refer to a table of the project.
type BaseMigrator interface {
	Migrator
	// MigrateBeforeProject only marks the module; it is never called.
	MigrateBeforeProject()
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

// migrateUp applies the pending migrations: those of the BaseMigrator
// modules first, then the project's, then those of every other Migrator
// module, in module registration order.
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
		results, err := p.Up(ctx)
		if err != nil {
			return ms.wrap(err)
		}
		changed, err := db.syncChecksums(ctx, p, ms)
		if err != nil {
			return ms.wrap(err)
		}
		for _, c := range changed {
			db.log.WarnContext(ctx, "db.migration.changed", "migrations", ms.name(), "version", c.version, "file", c.path,
				"detail", "the file differs from the one applied; the database has the schema of the old file. "+
					"Never edit an applied migration: put the change into a new one (in development: \"migrate down\" before the edit, then \"migrate up\")")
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
// made, and the remedy — a new migration, or down and up in development —
// is the person's.

// checksumTable records the checksums. Its name cannot be the bookkeeping
// table of a module (gosei_migrations_<module>).
const checksumTable = "gosei_migration_checksums"

const createChecksums = `CREATE TABLE IF NOT EXISTS ` + checksumTable + ` (
	migrations text NOT NULL,
	version bigint NOT NULL,
	sha256 text NOT NULL,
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
	data, err := fs.ReadFile(ms.fsys, path)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))
	return hex.EncodeToString(h[:])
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
			sum := ms.sum(s.Source.Path)
			switch {
			case sum == "":
			case !ok:
				if _, err := tx.Exec(ctx, `INSERT INTO `+checksumTable+` (migrations, version, sha256) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
					ms.table, s.Source.Version, sum); err != nil {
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

// Commands implements gosei.CommandProvider.
func (db *DB) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "migrate",
		Summary: "apply or inspect database migrations (up, status, down [module])",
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
`

func (db *DB) migrateCommand(ctx context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, migrateUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	action := fs.Arg(0)
	if action == "" {
		fmt.Fprint(out, migrateUsage)
		return errors.New("migrate: an action is required")
	}
	if action == "down" && fs.Arg(1) == "" && !db.hasProject {
		return errors.New("migrate down: name the module, e.g. \"migrate down orders\"; the application has no project migrations (data.WithMigrations)")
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
		return db.migrateDown(ctx, out, fs.Arg(1))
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
			if s.State == goose.StateApplied {
				state = "applied " + s.AppliedAt.UTC().Format("2006-01-02 15:04:05")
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
			"Never edit an applied migration; put the change into a new one. In development, restore the file, run \"migrate down\"\n"+
			"until it is pending, edit it, and run \"migrate up\" (or empty the database).\n", changed)
	}
	return nil
}

// migrateDown rolls back the most recently applied migration of one set:
// the project's when module is "", otherwise that of the named Migrator
// module. Sets are never crossed: the project's down does not touch a
// module's, whatever was applied last.
func (db *DB) migrateDown(ctx context.Context, out io.Writer, module string) error {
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
		result, err := p.Down(ctx)
		if errors.Is(err, goose.ErrNoNextVersion) || err == nil && result == nil {
			fmt.Fprintf(out, "%s: nothing to roll back\n", subject)
			return nil
		}
		if errors.Is(err, goose.ErrVersionNotFound) {
			version, _ := p.GetDBVersion(ctx)
			return ms.wrap(fmt.Errorf("version %d is the last one recorded as applied in %s, but no file of that version is there; "+
				"restore the file (from version control) to roll it back", version, ms.table))
		}
		if err != nil {
			return ms.wrap(err)
		}
		if _, err := db.syncChecksums(ctx, p, ms); err != nil {
			return ms.wrap(err)
		}
		fmt.Fprintf(out, "%s: rolled back %s\n", subject, result.Source.Path)
		return nil
	}
	return fmt.Errorf("migrate down: no module %q with migrations", module)
}
