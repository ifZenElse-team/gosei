package gormdb_test

import (
	"context"
	"database/sql"
	"io/fs"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/idemstore"
	"github.com/ifzenelse-team/gosei/idempotency"
)

// TestTheIdempotencyStoreWithGORM: what a handler writes through GORM marks
// its key, in orm.Tx or outside it, so that a repeat after a crash does not
// write it again.
func TestTheIdempotencyStoreWithGORM(t *testing.T) {
	db, orm, _ := start(t)
	ctx := context.Background()
	store := idemstore.New(db)
	if _, err := db.Pool().Exec(ctx, upMigrations(t, store)); err != nil {
		t.Fatal(err)
	}
	add := func(ctx context.Context) error {
		return orm.Conn(ctx).Model(&Account{}).Where("id = 1").Update("balance", gorm.Expr("balance + 1")).Error
	}
	applied := func(key string) bool {
		var n int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM gosei_idempotency WHERE key = $1 AND applied_at IS NOT NULL`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	for name, tc := range map[string]struct {
		write   func(ctx context.Context) error
		applied bool
	}{
		"Tx":          {func(ctx context.Context) error { return orm.Tx(ctx, add) }, true},
		"a statement": {add, true},
		"Exec": {func(ctx context.Context) error {
			return orm.Conn(ctx).Exec("UPDATE accounts SET balance = balance + ? WHERE id = 1", 1).Error
		}, true},
		"Transaction": {func(ctx context.Context) error {
			return orm.Conn(ctx).Transaction(func(tx *gorm.DB) error {
				return tx.Exec("UPDATE accounts SET balance = balance + 1 WHERE id = 1").Error
			})
		}, true},
		"a read": {func(ctx context.Context) error {
			var a Account
			return orm.Tx(ctx, func(ctx context.Context) error { return orm.Conn(ctx).First(&a, 1).Error })
		}, false},
		"a read-only transaction": {func(ctx context.Context) error {
			var a Account
			return orm.TxWith(ctx, &sql.TxOptions{ReadOnly: true}, func(ctx context.Context) error { return orm.Conn(ctx).First(&a, 1).Error })
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			req := idempotency.Request{Key: name, Fingerprint: "f", TTL: time.Hour}
			if _, _, err := store.Once(ctx, req, func(ctx context.Context) (idempotency.Response, bool) {
				if err := tc.write(ctx); err != nil {
					t.Error(err)
				}
				if applied(name) != tc.applied {
					t.Errorf("applied: %v, want %v", !tc.applied, tc.applied)
				}
				return idempotency.Response{Status: 201}, true
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	// A commit that fails leaves neither.
	for name, write := range map[string]func(ctx context.Context) error{
		"failed Tx":        func(ctx context.Context) error { return orm.Tx(ctx, add) },
		"failed statement": add,
	} {
		datatest.FailNextCommit(t, db, "accounts")
		if _, _, err := store.Once(ctx, idempotency.Request{Key: name, Fingerprint: "f", TTL: time.Hour}, func(ctx context.Context) (idempotency.Response, bool) {
			if write(ctx) == nil {
				t.Errorf("%s: the commit did not fail", name)
			}
			return idempotency.Response{Status: 500}, false
		}); err != nil || applied(name) {
			t.Fatalf("%s: %v, applied %v", name, err, applied(name))
		}
	}
	var a Account
	if err := orm.Conn(ctx).First(&a, 1).Error; err != nil || a.Balance != 104 {
		t.Fatalf("balance %d, %v; want 104", a.Balance, err)
	}
}

// upMigrations are the Up migrations of the store.
func upMigrations(t *testing.T, store *idemstore.Store) string {
	t.Helper()
	files, err := fs.Glob(store.Migrations(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, name := range files {
		sql, err := fs.ReadFile(store.Migrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(sql), "-- +goose Down")
		out.WriteString(up)
	}
	return out.String()
}
