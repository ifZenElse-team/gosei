package data

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"text/tabwriter"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"

	"github.com/ifzenelse-team/gosei"
)

// Migrator is implemented by modules that own database tables. Migrations
// returns a file system whose root holds the migration files of the module
// in the goose format:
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
// Every module has its own sequence of versions, recorded in its own table
// (gosei_migrations_<module>), so modules add migrations without
// coordinating numbers with each other.
type Migrator interface {
	Migrations() fs.FS
}

type moduleMigrations struct {
	module string
	table  string
	fsys   fs.FS
}

var tableSafe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func newModuleMigrations(module string, fsys fs.FS) (moduleMigrations, error) {
	if fsys == nil {
		return moduleMigrations{}, fmt.Errorf("data: module %q returned no migrations file system", module)
	}
	if !tableSafe.MatchString(module) {
		return moduleMigrations{}, fmt.Errorf("data: module %q has migrations, so its name must be lower-case letters, digits and underscores: it becomes part of a table name", module)
	}
	return moduleMigrations{module: module, table: "gosei_migrations_" + module, fsys: fsys}, nil
}

// provider builds the goose provider of one module. locked makes changes
// wait for a database-wide advisory lock.
func (mm moduleMigrations) provider(db *sql.DB, locked bool) (*goose.Provider, error) {
	store, err := database.NewStore(database.DialectPostgres, mm.table)
	if err != nil {
		return nil, err
	}
	opts := []goose.ProviderOption{goose.WithStore(store), goose.WithDisableGlobalRegistry(true)}
	if locked {
		opts = append(opts, goose.WithSessionLocker(advisoryLock{}))
	}
	return goose.NewProvider("", db, mm.fsys, opts...)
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

// migrateUp applies the pending migrations of every module, in module
// registration order.
func (db *DB) migrateUp(ctx context.Context) error {
	sqlDB := stdlib.OpenDBFromPool(db.pool)
	defer func() { _ = sqlDB.Close() }()

	for _, mm := range db.migrations {
		p, err := mm.provider(sqlDB, true)
		if errors.Is(err, goose.ErrNoMigrations) {
			continue
		}
		if err != nil {
			return fmt.Errorf("data: migrations of module %q: %w", mm.module, err)
		}
		results, err := p.Up(ctx)
		if err != nil {
			return fmt.Errorf("data: migrations of module %q: %w", mm.module, err)
		}
		version, _ := p.GetDBVersion(ctx)
		db.log.InfoContext(ctx, "db.migrated", "module", mm.module, "applied", len(results), "version", version)
	}
	return nil
}

// Commands implements gosei.CommandProvider.
func (db *DB) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "migrate",
		Summary: "apply or inspect database migrations (up, status, down <module>)",
		Run:     db.migrateCommand,
	}}
}

const migrateUsage = `Usage: migrate <action>

Actions:
  up               apply the pending migrations of every module
  status           list the migrations of every module and their state
  down <module>    roll back the last applied migration of a module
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

	// A command runs without the Start phase, so it connects on its own.
	if err := db.connect(ctx); err != nil {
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
		module := fs.Arg(1)
		if module == "" {
			return errors.New("migrate down: name the module, e.g. \"migrate down orders\"")
		}
		return db.migrateDown(ctx, out, module)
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
	for _, mm := range db.migrations {
		p, err := mm.provider(sqlDB, false)
		if errors.Is(err, goose.ErrNoMigrations) {
			continue
		}
		if err != nil {
			return fmt.Errorf("data: migrations of module %q: %w", mm.module, err)
		}
		statuses, err := p.Status(ctx)
		if err != nil {
			return fmt.Errorf("data: migrations of module %q: %w", mm.module, err)
		}
		for _, s := range statuses {
			state := "pending"
			if s.State == goose.StateApplied {
				state = "applied " + s.AppliedAt.UTC().Format("2006-01-02 15:04:05")
			}
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", mm.module, s.Source.Version, s.Source.Path, state)
		}
	}
	return w.Flush()
}

func (db *DB) migrateDown(ctx context.Context, out io.Writer, module string) error {
	sqlDB := stdlib.OpenDBFromPool(db.pool)
	defer func() { _ = sqlDB.Close() }()

	for _, mm := range db.migrations {
		if mm.module != module {
			continue
		}
		p, err := mm.provider(sqlDB, true)
		if err != nil {
			return fmt.Errorf("data: migrations of module %q: %w", module, err)
		}
		result, err := p.Down(ctx)
		if errors.Is(err, goose.ErrNoNextVersion) {
			fmt.Fprintf(out, "%s: nothing to roll back\n", module)
			return nil
		}
		if err != nil {
			return fmt.Errorf("data: migrations of module %q: %w", module, err)
		}
		fmt.Fprintf(out, "%s: rolled back %s\n", module, result.Source.Path)
		return nil
	}
	return fmt.Errorf("migrate down: no module %q with migrations", module)
}
