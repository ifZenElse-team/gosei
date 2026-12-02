package data_test

import (
	"context"
	"errors"
	"io/fs"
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
