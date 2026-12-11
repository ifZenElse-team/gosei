package data_test

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/goseitest"
)

// owner is a module that owns tables.
type owner struct {
	name  string
	files fstest.MapFS
}

func (o owner) Name() string          { return o.name }
func (o owner) Migrations() fs.FS     { return o.files }
func sql(body string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(body)} }

var (
	accounts = owner{name: "accounts", files: fstest.MapFS{
		"00001_create.sql": sql("-- +goose Up\nCREATE TABLE accounts (id int PRIMARY KEY, balance int NOT NULL);\n-- +goose Down\nDROP TABLE accounts;\n"),
		"00002_seed.sql":   sql("-- +goose Up\nINSERT INTO accounts VALUES (1, 100), (2, 0);\n-- +goose Down\nDELETE FROM accounts;\n"),
	}}
	notes = owner{name: "notes", files: fstest.MapFS{
		// The same version number as in the other module: sequences are independent.
		"00001_create.sql": sql("-- +goose Up\nCREATE TABLE notes (id int PRIMARY KEY, body text NOT NULL);\n-- +goose Down\nDROP TABLE notes;\n"),
	}}
)

func scalar[T any](t *testing.T, q data.Querier, query string, args ...any) T {
	t.Helper()
	var v T
	if err := q.QueryRow(context.Background(), query, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func TestStartAppliesMigrationsOfEveryModule(t *testing.T) {
	cfg := datatest.Config(t)

	run := func() *data.DB {
		db := data.New(cfg)
		app := goseitest.New()
		app.Use(db, accounts, notes)
		goseitest.Run(t, app)
		return db
	}

	db := run()
	ctx := context.Background()
	if got := scalar[int](t, db.Conn(ctx), "SELECT balance FROM accounts WHERE id = 1"); got != 100 {
		t.Errorf("seed migration: balance = %d", got)
	}
	if got := scalar[int](t, db.Conn(ctx), "SELECT count(*) FROM notes"); got != 0 {
		t.Errorf("notes: %d rows", got)
	}
	if got := scalar[int](t, db.Conn(ctx), "SELECT max(version_id) FROM gosei_migrations_accounts"); got != 2 {
		t.Errorf("accounts version = %d", got)
	}
	if got := scalar[int](t, db.Conn(ctx), "SELECT max(version_id) FROM gosei_migrations_notes"); got != 1 {
		t.Errorf("notes version = %d", got)
	}
	if err := db.CheckHealth(ctx); err != nil {
		t.Errorf("health: %v", err)
	}

	// A second instance on the same database has nothing to apply and must
	// not run the seed again.
	second := run()
	if got := scalar[int](t, second.Conn(ctx), "SELECT count(*) FROM accounts"); got != 2 {
		t.Errorf("the seed was applied twice: %d rows", got)
	}
}

func TestInstancesStartingAtOnceMigrateOnce(t *testing.T) {
	cfg := datatest.Config(t)
	cfg.MaxConns = 3

	const instances = 6
	errs := make(chan error, instances)
	stop := make(chan struct{})
	var started, stopped sync.WaitGroup
	for range instances {
		started.Add(1)
		stopped.Go(func() {
			app := goseitest.New()
			app.Use(data.New(cfg), accounts, notes)
			app.OnStart("up", func(context.Context) error { started.Done(); return nil })
			ctx, cancel := context.WithCancel(context.Background())
			go func() { <-stop; cancel() }()
			if err := app.Run(ctx); err != nil {
				errs <- err
				started.Done()
			}
		})
	}
	started.Wait()
	close(stop)
	stopped.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("an instance failed: %v", err)
	}

	check := data.New(cfg)
	app := goseitest.New()
	app.Use(check, accounts, notes)
	goseitest.Run(t, app)
	if got := scalar[int](t, check.Conn(context.Background()), "SELECT count(*) FROM accounts"); got != 2 {
		t.Errorf("the seed ran %d/2 times", got)
	}
}

func TestTxCommitsRollsBackAndJoins(t *testing.T) {
	db := datatest.New(t, accounts)
	ctx := context.Background()
	balance := func(id int) int {
		return scalar[int](t, db.Conn(ctx), "SELECT balance FROM accounts WHERE id = $1", id)
	}
	move := func(ctx context.Context, amount int) error {
		if _, err := db.Conn(ctx).Exec(ctx, "UPDATE accounts SET balance = balance - $1 WHERE id = 1", amount); err != nil {
			return err
		}
		_, err := db.Conn(ctx).Exec(ctx, "UPDATE accounts SET balance = balance + $1 WHERE id = 2", amount)
		return err
	}

	if db.InTx(ctx) {
		t.Error("no transaction outside Tx")
	}

	// Commit.
	err := db.Tx(ctx, func(ctx context.Context) error {
		if !db.InTx(ctx) {
			t.Error("the context inside Tx must carry the transaction")
		}
		return move(ctx, 30)
	})
	if err != nil || balance(1) != 70 || balance(2) != 30 {
		t.Fatalf("commit: err=%v, balances %d/%d", err, balance(1), balance(2))
	}

	// Rollback on error: the first update must not survive.
	boom := errors.New("insufficient funds")
	err = db.Tx(ctx, func(ctx context.Context) error {
		if err := move(ctx, 10); err != nil {
			return err
		}
		// Uncommitted changes are visible inside and invisible outside.
		if in := scalar[int](t, db.Conn(ctx), "SELECT balance FROM accounts WHERE id = 1"); in != 60 {
			t.Errorf("inside the transaction: %d", in)
		}
		if out := balance(1); out != 70 {
			t.Errorf("outside the transaction: %d", out)
		}
		return boom
	})
	if !errors.Is(err, boom) || balance(1) != 70 || balance(2) != 30 {
		t.Fatalf("rollback: err=%v, balances %d/%d", err, balance(1), balance(2))
	}

	// Rollback on panic.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic must propagate")
			}
		}()
		_ = db.Tx(ctx, func(ctx context.Context) error {
			_ = move(ctx, 10)
			panic("bug")
		})
	}()
	if balance(1) != 70 {
		t.Fatalf("a panic must roll back: %d", balance(1))
	}

	// A nested Tx joins the outer one: an error after the inner one
	// returned rolls its work back too.
	err = db.Tx(ctx, func(ctx context.Context) error {
		if err := db.Tx(ctx, func(ctx context.Context) error { return move(ctx, 5) }); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || balance(1) != 70 {
		t.Fatalf("nested: err=%v, balance %d", err, balance(1))
	}

	// Options reach the database.
	err = db.TxWith(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context) error {
		return move(ctx, 1)
	})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("a read-only transaction must reject writes, got %v", err)
	}
}

func TestMigrateCommand(t *testing.T) {
	cfg := datatest.Config(t)
	cfg.Migrate = false // nothing is applied at startup; the command does it

	execute := func(args ...string) (string, error) {
		var out strings.Builder
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
		app.Use(data.New(cfg), accounts, notes)
		err := app.Execute(context.Background(), append([]string{"migrate"}, args...))
		return out.String(), err
	}

	out, err := execute("status")
	if err != nil || strings.Count(out, "pending") != 3 {
		t.Fatalf("status before: %v\n%s", err, out)
	}

	out, err = execute("up")
	if err != nil || strings.Count(out, "applied") != 3 || strings.Contains(out, "pending") {
		t.Fatalf("up: %v\n%s", err, out)
	}
	for _, want := range []string{"MODULE", "accounts", "notes", "00002_seed.sql"} {
		if !strings.Contains(out, want) {
			t.Errorf("the status lacks %q:\n%s", want, out)
		}
	}

	out, err = execute("down", "accounts")
	if err != nil || !strings.Contains(out, "accounts: rolled back 00002_seed.sql") {
		t.Fatalf("down: %v\n%s", err, out)
	}
	out, _ = execute("status")
	if strings.Count(out, "pending") != 1 || strings.Count(out, "applied") != 2 {
		t.Fatalf("status after down:\n%s", out)
	}

	if _, err = execute("down", "nobody"); err == nil || !strings.Contains(err.Error(), `no module "nobody"`) {
		t.Errorf("got %v", err)
	}
	if _, err = execute("down"); err == nil || !strings.Contains(err.Error(), "name the module") {
		t.Errorf("got %v", err)
	}
	if _, err = execute("sideways"); err == nil || !strings.Contains(err.Error(), `unknown action "sideways"`) {
		t.Errorf("got %v", err)
	}
	if _, err = execute(); err == nil {
		t.Error("an action is required")
	}
}

func TestBrokenMigrationFailsStartupAndChangesNothing(t *testing.T) {
	cfg := datatest.Config(t)
	broken := owner{name: "broken", files: fstest.MapFS{
		"00001_ok.sql":  sql("-- +goose Up\nCREATE TABLE fine (id int);\n"),
		"00002_bad.sql": sql("-- +goose Up\nCREATE TABLE half (id int);\nSELECT no_such_function();\n"),
	}}

	app := goseitest.New()
	app.Use(data.New(cfg), broken)
	err := app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), `migrations of module "broken"`) || !strings.Contains(err.Error(), "no_such_function") {
		t.Fatalf("got %v", err)
	}

	check := data.New(cfg)
	ok := goseitest.New()
	ok.Use(check)
	goseitest.Run(t, ok)
	// The failed migration ran in a transaction: its first statement is gone.
	if got := scalar[bool](t, check.Conn(context.Background()), "SELECT to_regclass('half') IS NULL"); !got {
		t.Error("a failed migration left a table behind")
	}
	if got := scalar[bool](t, check.Conn(context.Background()), "SELECT to_regclass('fine') IS NOT NULL"); !got {
		t.Error("the migration before the failed one must stay applied")
	}
}

func TestIsolationBetweenTests(t *testing.T) {
	a, b := datatest.Config(t), datatest.Config(t)
	if a.URL == b.URL {
		t.Fatal("every call must return its own database")
	}
}

// project is the migrations directory of a project, the way a generated one
// embeds it: the SQL files and the Go file that embeds them.
var project = fstest.MapFS{
	"migrations.go":               sql("package migrations\n"),
	"00001_create_orders.sql":     sql("-- +goose Up\nCREATE TABLE orders (id int PRIMARY KEY, note text);\n-- +goose Down\nDROP TABLE orders;\n"),
	"00002_seed_orders.sql":       sql("-- +goose Up\nINSERT INTO orders VALUES (1, 'first');\n-- +goose Down\nDELETE FROM orders;\n"),
	"00003_add_status.sql":        sql("-- +goose Up\nALTER TABLE orders ADD COLUMN status text NOT NULL DEFAULT 'new';\n-- +goose Down\nALTER TABLE orders DROP COLUMN status;\n"),
	"README.md":                   sql("not a migration"),
	"00001_create_orders_test.go": sql("package migrations_test\n"),
}

func TestStartAppliesTheProjectMigrationsOnce(t *testing.T) {
	cfg := datatest.Config(t)
	run := func() *data.DB {
		db := data.New(cfg, data.WithMigrations(project))
		app := goseitest.New()
		app.Use(db)
		goseitest.Run(t, app)
		return db
	}

	db := run()
	ctx := context.Background()
	if got := scalar[string](t, db.Conn(ctx), "SELECT note || '/' || status FROM orders WHERE id = 1"); got != "first/new" {
		t.Errorf("orders: %q", got)
	}
	if got := scalar[int](t, db.Conn(ctx), "SELECT max(version_id) FROM gosei_migrations"); got != 3 {
		t.Errorf("project version = %d", got)
	}

	second := run()
	if got := scalar[int](t, second.Conn(ctx), "SELECT count(*) FROM orders"); got != 1 {
		t.Errorf("the seed was applied twice: %d rows", got)
	}
	if got := scalar[int](t, second.Conn(ctx), "SELECT count(*) FROM gosei_migrations WHERE version_id > 0"); got != 3 {
		t.Errorf("%d migrations recorded, want 3", got)
	}
}

func TestProjectMigrationsComeBeforeTheModulesInRegistrationOrder(t *testing.T) {
	step := func(who string) string {
		return "-- +goose Up\nINSERT INTO steps (who) VALUES ('" + who + "');\n-- +goose Down\nDELETE FROM steps WHERE who = '" + who + "';\n"
	}
	own := fstest.MapFS{
		"00001_create_steps.sql": sql("-- +goose Up\nCREATE TABLE steps (n serial PRIMARY KEY, who text NOT NULL);\n-- +goose Down\nDROP TABLE steps;\n"),
		"00002_step.sql":         sql(step("project")),
	}
	// The modules write into a table of the project: they fail unless the
	// project's migrations ran first.
	second := owner{name: "second", files: fstest.MapFS{"00001_step.sql": sql(step("second"))}}
	first := owner{name: "first", files: fstest.MapFS{"00001_step.sql": sql(step("first"))}}

	db := data.New(datatest.Config(t), data.WithMigrations(own))
	app := goseitest.New()
	app.Use(db, second, first)
	goseitest.Run(t, app)

	got := scalar[string](t, db.Conn(context.Background()), "SELECT string_agg(who, ',' ORDER BY n) FROM steps")
	if got != "project,second,first" {
		t.Errorf("order: %s", got)
	}
}

// base is an owner whose tables the project may refer to.
type base struct{ owner }

func (base) MigrateBeforeProject() {}

var _ data.BaseMigrator = base{}

func TestBaseMigratorsComeBeforeTheProject(t *testing.T) {
	users := base{owner{name: "users", files: fstest.MapFS{
		"00001_create.sql": sql("-- +goose Up\nCREATE TABLE gosei_users (id int PRIMARY KEY);\n-- +goose Down\nDROP TABLE gosei_users;\n"),
	}}}
	// The project refers to the table of the base module; registered
	// after the database and after an ordinary module, it is still first.
	own := fstest.MapFS{
		"00001_create_notes.sql": sql("-- +goose Up\nCREATE TABLE posts (id int PRIMARY KEY, author int NOT NULL REFERENCES gosei_users (id));\n-- +goose Down\nDROP TABLE posts;\n"),
	}
	db := data.New(datatest.Config(t), data.WithMigrations(own))
	app := goseitest.New()
	app.Use(db, notes, users)
	goseitest.Run(t, app)

	q := db.Conn(context.Background())
	if n := scalar[int](t, q, "SELECT count(*) FROM pg_tables WHERE tablename IN ('gosei_users', 'posts', 'notes')"); n != 3 {
		t.Errorf("tables: %d", n)
	}
}

func TestInstancesStartingAtOnceMigrateTheProjectOnce(t *testing.T) {
	cfg := datatest.Config(t)
	cfg.MaxConns = 3

	const instances = 6
	errs := make(chan error, instances)
	stop := make(chan struct{})
	var started, stopped sync.WaitGroup
	for range instances {
		started.Add(1)
		stopped.Go(func() {
			app := goseitest.New()
			app.Use(data.New(cfg, data.WithMigrations(project)), accounts, notes)
			app.OnStart("up", func(context.Context) error { started.Done(); return nil })
			ctx, cancel := context.WithCancel(context.Background())
			go func() { <-stop; cancel() }()
			if err := app.Run(ctx); err != nil {
				errs <- err
				started.Done()
			}
		})
	}
	started.Wait()
	close(stop)
	stopped.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("an instance failed: %v", err)
	}

	ctx := context.Background()
	verify := data.New(cfg, data.WithMigrations(project))
	app := goseitest.New()
	app.Use(verify, accounts, notes)
	goseitest.Run(t, app)
	if got := scalar[int](t, verify.Conn(ctx), "SELECT count(*) FROM orders"); got != 1 {
		t.Errorf("the project's seed ran %d/1 times", got)
	}
	if got := scalar[int](t, verify.Conn(ctx), "SELECT count(*) FROM accounts"); got != 2 {
		t.Errorf("the module's seed ran %d/2 times", got)
	}
	if got := scalar[int](t, verify.Conn(ctx), "SELECT count(*) FROM gosei_migrations WHERE version_id > 0"); got != 3 {
		t.Errorf("%d project migrations recorded, want 3", got)
	}
}

func TestMigrateCommandWithProjectAndModuleMigrations(t *testing.T) {
	cfg := datatest.Config(t)
	cfg.Migrate = false

	execute := func(fsys fs.FS, args ...string) (string, error) {
		var out strings.Builder
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
		var opts []data.Option
		if fsys != nil {
			opts = append(opts, data.WithMigrations(fsys))
		}
		app.Use(data.New(cfg, opts...), accounts)
		err := app.Execute(context.Background(), append([]string{"migrate"}, args...))
		return out.String(), err
	}

	out, err := execute(project, "status")
	if err != nil || strings.Count(out, "pending") != 5 || strings.Count(out, "(project)") != 3 {
		t.Fatalf("status before: %v\n%s", err, out)
	}
	// The project's group comes first.
	if strings.Index(out, "(project)") > strings.Index(out, "accounts") {
		t.Errorf("the project's migrations must be listed first:\n%s", out)
	}

	out, err = execute(project, "up")
	if err != nil || strings.Count(out, "applied") != 5 || strings.Contains(out, "pending") {
		t.Fatalf("up: %v\n%s", err, out)
	}

	// Without a module, down is the project's; with one, the module's.
	out, err = execute(project, "down")
	if err != nil || !strings.Contains(out, "project: rolled back 00003_add_status.sql") {
		t.Fatalf("down: %v\n%s", err, out)
	}
	out, err = execute(project, "down", "accounts")
	if err != nil || !strings.Contains(out, "accounts: rolled back 00002_seed.sql") {
		t.Fatalf("down accounts: %v\n%s", err, out)
	}
	out, _ = execute(project, "status")
	for _, want := range [][]string{{"(project)", "3", "00003_add_status.sql", "pending"}, {"accounts", "2", "00002_seed.sql", "pending"}} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			found = found || slices.Equal(strings.Fields(line), want)
		}
		if !found {
			t.Errorf("status after down lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "applied") != 3 {
		t.Errorf("status after down:\n%s", out)
	}

	// Down goes one migration at a time, and stops at the bottom.
	for range 2 {
		if _, err := execute(project, "down"); err != nil {
			t.Fatal(err)
		}
	}
	if out, err = execute(project, "down"); err != nil || !strings.Contains(out, "project: nothing to roll back") {
		t.Errorf("down at the bottom: %v\n%s", err, out)
	}

	// An application without project migrations still needs a module name.
	if _, err = execute(nil, "down"); err == nil || !strings.Contains(err.Error(), "name the module") {
		t.Errorf("got %v", err)
	}
}

func TestDuplicateVersionsFailStartupAndStatus(t *testing.T) {
	cfg := datatest.Config(t)
	twice := fstest.MapFS{
		"00001_create_orders.sql": project["00001_create_orders.sql"],
		"00002_add_notes.sql":     sql("-- +goose Up\nSELECT 1;\n"),
		"00002_add_tags.sql":      sql("-- +goose Up\nSELECT 1;\n"),
		"00003_more.sql":          sql("-- +goose Up\nSELECT 1;\n"),
	}
	check := func(err error) {
		t.Helper()
		for _, want := range []string{"migrations/", "00002_add_notes.sql and 00002_add_tags.sql", "Renumber the newer one", "00002_add_tags.sql → 00004_add_tags.sql"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the error lacks %q: %v", want, err)
			}
		}
	}

	app := goseitest.New()
	app.Use(data.New(cfg, data.WithMigrations(twice)))
	check(app.Run(context.Background()))

	var out strings.Builder
	cmd := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
	cmd.Use(data.New(cfg, data.WithMigrations(twice)))
	check(cmd.Execute(context.Background(), []string{"migrate", "status"}))

	// Nothing was applied.
	db := data.New(cfg)
	ok := goseitest.New()
	ok.Use(db)
	goseitest.Run(t, ok)
	if got := scalar[bool](t, db.Conn(context.Background()), "SELECT to_regclass('orders') IS NULL"); !got {
		t.Error("a migration was applied despite the duplicate")
	}
}

func TestAnEmptyProjectDirectory(t *testing.T) {
	cfg := datatest.Config(t)
	empty := fstest.MapFS{"migrations.go": sql("package migrations\n")}

	db := data.New(cfg, data.WithMigrations(empty))
	app := goseitest.New()
	app.Use(db, notes)
	goseitest.Run(t, app)
	if got := scalar[int](t, db.Conn(context.Background()), "SELECT count(*) FROM notes"); got != 0 {
		t.Errorf("notes: %d", got)
	}

	execute := func(args ...string) (string, error) {
		var out strings.Builder
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
		app.Use(data.New(cfg, data.WithMigrations(empty)), notes)
		err := app.Execute(context.Background(), append([]string{"migrate"}, args...))
		return out.String(), err
	}
	if out, err := execute("status"); err != nil || strings.Contains(out, "(project)") || !strings.Contains(out, "notes") {
		t.Errorf("status: %v\n%s", err, out)
	}
	if out, err := execute("down"); err != nil || !strings.Contains(out, "project: nothing to roll back") {
		t.Errorf("down: %v\n%s", err, out)
	}

	broken := goseitest.New()
	broken.Use(data.New(cfg, data.WithMigrations(nil)))
	if err := broken.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "WithMigrations was given no file system") {
		t.Errorf("a nil file system: %v", err)
	}
}

func TestAnAppliedMigrationWhoseFileIsGone(t *testing.T) {
	cfg := datatest.Config(t)
	full := data.New(cfg, data.WithMigrations(project))
	app := goseitest.New()
	app.Use(full)
	goseitest.Run(t, app)

	gone := fstest.MapFS{}
	for name, file := range project {
		if name != "00003_add_status.sql" {
			gone[name] = file
		}
	}
	// Starting is what goose does: the applied migration is left alone.
	again := goseitest.New()
	again.Use(data.New(cfg, data.WithMigrations(gone)))
	goseitest.Run(t, again)

	var out strings.Builder
	cmd := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
	cmd.Use(data.New(cfg, data.WithMigrations(gone)))
	err := cmd.Execute(context.Background(), []string{"migrate", "down"})
	for _, want := range []string{"migrations/", "version 3", "gosei_migrations", "restore the file"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
}

func TestDatatestHelpersApplyTheProjectMigrations(t *testing.T) {
	ctx := context.Background()
	started := datatest.NewWithMigrations(t, project, notes)
	if got := scalar[int](t, started.Conn(ctx), "SELECT count(*) FROM orders"); got != 1 {
		t.Errorf("orders: %d", got)
	}
	if got := scalar[int](t, started.Conn(ctx), "SELECT count(*) FROM notes"); got != 0 {
		t.Errorf("notes: %d", got)
	}

	db := datatest.DB(t, project)
	app := goseitest.New()
	app.Use(db)
	goseitest.Run(t, app)
	if got := scalar[string](t, db.Conn(ctx), "SELECT status FROM orders"); got != "new" {
		t.Errorf("status: %q", got)
	}
}

// A migration marked -- +goose NO TRANSACTION runs outside a transaction,
// statement by statement: what PostgreSQL refuses inside one, like
// CREATE INDEX CONCURRENTLY, works there. Its statements are not undone
// when a later one fails.
func TestMigrationWithoutTransaction(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	concurrently := fstest.MapFS{
		"00001_create_orders.sql": sql("-- +goose Up\nCREATE TABLE orders (id int PRIMARY KEY, status text);\n"),
		"00002_index_status.sql": sql("-- +goose NO TRANSACTION\n-- +goose Up\n" +
			"CREATE INDEX CONCURRENTLY orders_status ON orders (status);\n" +
			"-- +goose Down\nDROP INDEX CONCURRENTLY orders_status;\n"),
	}
	db := data.New(cfg, data.WithMigrations(concurrently))
	app := goseitest.New()
	app.Use(db)
	goseitest.Run(t, app)
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('orders_status') IS NOT NULL"); !got {
		t.Error("the index was not created")
	}
	if got := scalar[int](t, db.Conn(ctx), "SELECT max(version_id) FROM gosei_migrations"); got != 2 {
		t.Errorf("version = %d, want 2", got)
	}

	// Inside a transaction PostgreSQL refuses it, and the startup fails.
	inTx := fstest.MapFS{
		"00001_create_orders.sql": concurrently["00001_create_orders.sql"],
		"00002_index_status.sql":  sql("-- +goose Up\nCREATE INDEX CONCURRENTLY orders_status ON orders (status);\n"),
	}
	err := goseitest.New().Use(data.New(datatest.Config(t), data.WithMigrations(inTx))).Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "cannot run inside a transaction block") {
		t.Errorf("got %v", err)
	}

	// Without a transaction, a failure leaves the statements before it.
	halfCfg := datatest.Config(t)
	half := fstest.MapFS{
		"00001_half.sql": sql("-- +goose NO TRANSACTION\n-- +goose Up\nCREATE TABLE half (id int);\nSELECT no_such_function();\n"),
	}
	if err := goseitest.New().Use(data.New(halfCfg, data.WithMigrations(half))).Run(ctx); err == nil {
		t.Fatal("want the startup to fail")
	}
	check := data.New(halfCfg)
	checkApp := goseitest.New()
	checkApp.Use(check)
	goseitest.Run(t, checkApp)
	if got := scalar[bool](t, check.Conn(ctx), "SELECT to_regclass('half') IS NOT NULL"); !got {
		t.Error("the statement before the failure is expected to stay")
	}
	if got := scalar[bool](t, check.Conn(ctx), "SELECT EXISTS (SELECT 1 FROM gosei_migrations WHERE version_id = 1)"); got {
		t.Error("a failed migration must not be recorded as applied")
	}
}

// An applied migration whose file changed afterwards — edited, or another
// file renumbered into its version — is reported at the start and by
// "migrate status", not shown as applied as if nothing happened. A
// database migrated before the checksums is recorded as it is, without an
// alarm; a migration rolled back and applied again is recorded anew.
func TestAnAppliedMigrationWhoseFileChanged(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	start := func(fsys fs.FS, mods ...gosei.Module) *gosei.App {
		t.Helper()
		app := goseitest.New()
		db := data.New(cfg, data.WithMigrations(fsys))
		app.Use(db)
		app.Use(mods...)
		goseitest.Run(t, app)
		return app
	}
	status := func(fsys fs.FS, args ...string) string {
		t.Helper()
		var out strings.Builder
		cmd := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
		cmd.Use(data.New(cfg, data.WithMigrations(fsys)), notes)
		if err := cmd.Execute(ctx, append([]string{"migrate"}, args...)); err != nil {
			t.Fatalf("migrate %v: %v", args, err)
		}
		return out.String()
	}
	changedLogs := func(app *gosei.App) []string {
		var out []string
		for _, l := range goseitest.Logs(app, "") {
			if strings.Contains(l, "db.migration.changed") {
				out = append(out, l)
			}
		}
		return out
	}

	first := start(project, notes)
	if logs := changedLogs(first); len(logs) > 0 {
		t.Errorf("a fresh database: %q", logs)
	}
	// A database of an earlier gosei has no checksums: they are recorded
	// on first sight, without an alarm.
	db := data.New(cfg)
	plain := goseitest.New()
	plain.Use(db)
	goseitest.Run(t, plain)
	if _, err := db.Pool().Exec(ctx, "DROP TABLE gosei_migration_checksums"); err != nil {
		t.Fatal(err)
	}
	if out := status(project, "status"); strings.Contains(out, "changed") {
		t.Errorf("status without checksums:\n%s", out)
	}
	if logs := changedLogs(start(project, notes)); len(logs) > 0 {
		t.Errorf("the first start with checksums: %q", logs)
	}

	edited := fstest.MapFS{}
	for name, file := range project {
		edited[name] = file
	}
	edited["00002_seed_orders.sql"] = sql("-- +goose Up\nINSERT INTO orders VALUES (1, 'first'), (2, 'second');\n-- +goose Down\nDELETE FROM orders;\n")
	logs := changedLogs(start(edited, notes))
	if len(logs) != 1 || !strings.Contains(logs[0], "00002_seed_orders.sql") || !strings.Contains(logs[0], "never edit an applied migration") || !strings.Contains(logs[0], "gosei db reset") {
		t.Errorf("the start after the edit logged %q", logs)
	}
	out := status(edited, "status")
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "00002_seed_orders.sql") {
			line = l
		}
	}
	if !strings.HasSuffix(line, "file changed since") || strings.Count(out, "file changed since") != 1 ||
		!strings.Contains(out, "1 applied migration(s) changed after they were applied") {
		t.Errorf("status after the edit:\n%s", out)
	}

	// Rolled back and applied again: the new file is the one applied.
	status(project, "down")
	status(project, "down")
	status(edited, "up")
	if out := status(edited, "status"); strings.Contains(out, "changed") {
		t.Errorf("status after down and up:\n%s", out)
	}
	if logs := changedLogs(start(edited, notes)); len(logs) > 0 {
		t.Errorf("the start after down and up: %q", logs)
	}
}
