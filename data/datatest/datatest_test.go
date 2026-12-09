package datatest_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/datatest"
)

// admin connects to the test server as datatest does.
func admin(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv(datatest.EnvURL)
	if dsn == "" {
		t.Skipf("%s is not set; skipping a test that needs PostgreSQL", datatest.EnvURL)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func exists(t *testing.T, conn *pgx.Conn, name string) bool {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM pg_database WHERE datname = $1", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func randomHex() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestFailNextCommit(t *testing.T) {
	db := datatest.New(t)
	ctx := context.Background()
	if _, err := db.Pool().Exec(ctx, "CREATE TABLE orders (name text NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	insert := func(names ...string) error {
		return db.Tx(ctx, func(ctx context.Context) error {
			for _, name := range names {
				if _, err := db.Conn(ctx).Exec(ctx, "INSERT INTO orders (name) VALUES ($1)", name); err != nil {
					return err
				}
			}
			return nil
		})
	}
	count := func() int {
		var n int
		if err := db.Pool().QueryRow(ctx, "SELECT count(*) FROM orders").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	datatest.FailNextCommit(t, db, "public.orders")
	// The code in the transaction succeeds; the commit fails.
	err := insert("chair", "table")
	if err == nil || !strings.Contains(err.Error(), "datatest.FailNextCommit") || !strings.Contains(err.Error(), "orders") {
		t.Fatalf("the commit must fail and say why: %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d rows of a failed commit are stored", n)
	}
	// Only the next one.
	if err := insert("lamp"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

// A database that cannot be dropped when its test ends does not fail the
// test, which passed: it is left for a later run.
func TestADatabaseLeftBehindFailsNoTest(t *testing.T) {
	conn := admin(t)
	var name string
	passed := t.Run("passing", func(t *testing.T) {
		u, err := url.Parse(datatest.Config(t).URL)
		if err != nil {
			t.Fatal(err)
		}
		name = strings.TrimPrefix(u.Path, "/")
		// A template database cannot be dropped: the drop at the end of
		// this test fails.
		if _, err := conn.Exec(context.Background(), "ALTER DATABASE "+name+" IS_TEMPLATE true"); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(func() {
		for _, sql := range []string{"ALTER DATABASE " + name + " IS_TEMPLATE false", "DROP DATABASE IF EXISTS " + name} {
			_, _ = conn.Exec(context.Background(), sql)
		}
	})
	if !passed {
		t.Fatal("a passing test failed because its database could not be dropped")
	}
	if !exists(t, conn, name) {
		t.Fatalf("%s was dropped; the test did not exercise the failure", name)
	}
}

// The databases earlier runs left behind are dropped by a later test: only
// those datatest created, old enough, with nobody connected.
func TestLeftoverDatabasesAreSwept(t *testing.T) {
	conn := admin(t)
	ctx := context.Background()
	named := func(age time.Duration) string {
		return "gosei_test_" + strconv.FormatInt(time.Now().Add(-age).Unix(), 10) + "_" + randomHex()
	}
	leftover := named(2 * time.Hour)
	young := named(10 * time.Minute)
	inUse := named(2 * time.Hour)
	other := "gosei_test_" + randomHex() // not of datatest's current form
	for _, name := range []string{leftover, young, inUse, other} {
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })
	}
	u, err := url.Parse(os.Getenv(datatest.EnvURL))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + inUse
	user, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = user.Close(context.Background()) }()

	datatest.Config(t) // sweeps

	if exists(t, conn, leftover) {
		t.Errorf("%s, two hours old and unused, was not dropped", leftover)
	}
	for _, name := range []string{young, inUse, other} {
		if !exists(t, conn, name) {
			t.Errorf("%s was dropped", name)
		}
	}
}
