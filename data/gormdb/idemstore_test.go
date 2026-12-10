package gormdb_test

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/idemstore"
	"github.com/ifzenelse-team/gosei/idempotency"
)

// TestTheIdempotencyStoreWithGORM: given GORM's transactions, the store
// records an answer in the transaction of what the handler writes through
// GORM.
func TestTheIdempotencyStoreWithGORM(t *testing.T) {
	db, orm, _ := start(t)
	ctx := context.Background()
	store := idemstore.New(db, idemstore.WithTx(orm.Tx))
	if _, err := db.Pool().Exec(ctx, string(upMigration(t, store))); err != nil {
		t.Fatal(err)
	}
	pay := func(balance int, status int) func(ctx context.Context) (idempotency.Response, bool) {
		return func(ctx context.Context) (idempotency.Response, bool) {
			err := orm.Tx(ctx, func(ctx context.Context) error {
				return orm.Conn(ctx).Model(&Account{}).Where("id = 1").Update("balance", balance).Error
			})
			if err != nil {
				t.Error(err)
			}
			return idempotency.Response{Status: status}, status == 201
		}
	}
	balance := func() int {
		var a Account
		if err := orm.Conn(ctx).First(&a, 1).Error; err != nil {
			t.Fatal(err)
		}
		return a.Balance
	}
	req := idempotency.Request{Key: "k", Fingerprint: "f", TTL: time.Hour}
	if _, _, err := store.Once(ctx, req, pay(50, 409)); err != nil || balance() != 100 {
		t.Fatalf("a refusal: %v, balance %d", err, balance())
	}
	datatest.FailNextCommit(t, db, "accounts")
	if _, _, err := store.Once(ctx, req, pay(50, 201)); err == nil || balance() != 100 {
		t.Fatalf("a failed commit: %v, balance %d", err, balance())
	}
	if _, replayed, err := store.Once(ctx, req, pay(50, 201)); err != nil || replayed || balance() != 50 {
		t.Fatalf("the first: %v %v, balance %d", replayed, err, balance())
	}
	if _, replayed, err := store.Once(ctx, req, pay(10, 201)); err != nil || !replayed || balance() != 50 {
		t.Fatalf("the repeat: %v %v, balance %d", replayed, err, balance())
	}
}

// upMigration is the Up migration of the store.
func upMigration(t *testing.T, store *idemstore.Store) []byte {
	t.Helper()
	sql, err := fs.ReadFile(store.Migrations(), "00001_create_idempotency.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(sql), "-- +goose Down")
	return []byte(up)
}
