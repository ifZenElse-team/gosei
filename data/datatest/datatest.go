// Package datatest gives tests a real PostgreSQL database.
//
// Tests that use it need a server to create databases on, named by the
// GOSEI_TEST_DATABASE_URL environment variable:
//
//	GOSEI_TEST_DATABASE_URL=postgres://gosei:gosei@127.0.0.1:55432/gosei?sslmode=disable
//
// Without the variable such tests are skipped, so `go test ./...` passes on
// a machine without a database.
//
// Every test gets its own empty database, created for the test and dropped
// when it ends. Tests are therefore isolated and can run in parallel. A
// database that could not be dropped — the server was too slow, the test
// binary was killed — is dropped by a later test of any package once it is
// an hour old and nobody is connected to it.
package datatest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/goseitest"
)

// EnvURL is the environment variable naming the test server.
const EnvURL = "GOSEI_TEST_DATABASE_URL"

// Config returns the configuration of a fresh, empty database that lives
// until the test ends. It skips the test when no test server is configured.
func Config(t testing.TB) data.Config {
	t.Helper()

	admin := os.Getenv(EnvURL)
	if admin == "" {
		t.Skipf("%s is not set; skipping a test that needs PostgreSQL", EnvURL)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("%s is not a valid URL", EnvURL)
	}

	name := newName(time.Now())

	ctx, cancel := context.WithTimeout(context.Background(), serverWait)
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("datatest: connect to the test server: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	sweep(ctx, t, conn, time.Now())
	// The name is generated above from digits and hex digits; it needs no
	// quoting.
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("datatest: create a test database: %v", err)
	}

	t.Cleanup(func() {
		// The test is over and the database is a throwaway: failing to drop
		// it fails nothing. DROP DATABASE waits for a checkpoint, which on a
		// busy server takes tens of seconds; what is left is swept by a
		// later test (sweep).
		ctx, cancel := context.WithTimeout(context.Background(), serverWait)
		defer cancel()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Logf("datatest: %s is left on the test server, a later test drops it: connect: %v", name, err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Logf("datatest: %s is left on the test server, a later test drops it: %v", name, err)
		}
	})

	u.Path = "/" + name
	return data.Config{URL: u.String(), Migrate: true}
}

// DB returns the database module of a fresh, empty database, given the
// migrations of the project. It is not started: hand it to webtest or an
// application, and the migrations are applied when it starts, as they are
// in production.
//
//	db := datatest.DB(t, migrations.Files())
//	c := webtest.New(t, []gosei.Module{db, orders.New(db)})
//
// It skips the test when no test server is configured.
func DB(t testing.TB, migrations fs.FS) *data.DB {
	t.Helper()
	return data.New(Config(t), data.WithMigrations(migrations))
}

// New returns a started database with the migrations of the given modules
// applied — what a test of a repository of a module that implements
// data.Migrator needs. The modules are run as an application: they go
// through Init and Start, and are stopped when the test ends.
//
//	db := datatest.New(t, orders.Migrations{})
//
// For the migrations of the project use NewWithMigrations; to test through
// HTTP, use DB with webtest.
func New(t testing.TB, modules ...gosei.Module) *data.DB {
	t.Helper()
	return start(t, data.New(Config(t)), modules)
}

// NewWithMigrations returns a started database with the migrations of the
// project applied, then those of the given modules — what a test of a
// repository needs:
//
//	db := datatest.NewWithMigrations(t, migrations.Files())
//
// The modules are run as an application: they go through Init and Start,
// and are stopped when the test ends.
func NewWithMigrations(t testing.TB, migrations fs.FS, modules ...gosei.Module) *data.DB {
	t.Helper()
	return start(t, DB(t, migrations), modules)
}

func start(t testing.TB, db *data.DB, modules []gosei.Module) *data.DB {
	t.Helper()
	app := goseitest.New()
	app.Use(db).Use(modules...)
	goseitest.Run(t, app)
	return db
}

// serverWait bounds each statement datatest sends to the test server. It
// is long because the server is shared and often busy: a CREATE or DROP
// DATABASE waits for a checkpoint, which took 40 seconds on a loaded
// machine.
const serverWait = 2 * time.Minute

// leftoverAge is how old a database of datatest must be before a later
// test drops it as left over. It is longer than any test run.
const leftoverAge = time.Hour

// The name of a database of datatest: the time of its creation, in Unix
// seconds, and a random suffix. Only names of this form are swept.
var testDatabase = regexp.MustCompile(`^gosei_test_([0-9]{10,})_[0-9a-f]{16}$`)

func newName(now time.Time) string {
	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix) // never fails
	return "gosei_test_" + strconv.FormatInt(now.Unix(), 10) + "_" + hex.EncodeToString(suffix)
}

// sweep drops the databases of datatest that earlier runs left behind:
// those named by newName, created more than leftoverAge ago, and with
// nobody connected — DROP DATABASE without FORCE refuses a database in use,
// atomically. Anything else on the server is not touched. Failures are
// ignored: the database stays for another try.
func sweep(ctx context.Context, t testing.TB, conn *pgx.Conn, now time.Time) {
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'gosei\_test\_%'`)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, name := range names {
		m := testDatabase.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		created, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || now.Sub(time.Unix(created, 0)) < leftoverAge {
			continue
		}
		// The name matched the pattern above; it needs no quoting.
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err == nil {
			t.Logf("datatest: dropped %s, left over by an earlier run", name)
		}
	}
}
