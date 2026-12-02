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
// when it ends. Tests are therefore isolated and can run in parallel.
package datatest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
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

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	name := "gosei_test_" + hex.EncodeToString(suffix)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("datatest: connect to the test server: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	// The name is generated above from hex digits; it needs no quoting.
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("datatest: create a test database: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Errorf("datatest: connect to drop %s: %v", name, err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("datatest: drop %s: %v", name, err)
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
