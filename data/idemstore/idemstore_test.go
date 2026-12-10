package idemstore_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/idemstore"
	"github.com/ifzenelse-team/gosei/idempotency"
	"github.com/ifzenelse-team/gosei/idempotency/idempotencytest"
)

func open(t *testing.T) (*data.DB, *idemstore.Store) {
	t.Helper()
	// The migrations of the store, applied as the application applies them.
	db := datatest.New(t, idemstore.New(nil))
	return db, idemstore.New(db)
}

func TestStore(t *testing.T) {
	idempotencytest.RunStoreTests(t, func(t *testing.T) idempotencytest.Harness {
		db, store := open(t)
		return idempotencytest.Harness{Store: store, Expire: func(t *testing.T) {
			if _, err := db.Pool().Exec(context.Background(), `UPDATE gosei_idempotency SET expires_at = now() - interval '1 second'`); err != nil {
				t.Fatal(err)
			}
		}}
	})
}

// TestTheAnswerIsRecordedWithTheEffect: what the operation writes and its
// answer commit together, or neither does.
func TestTheAnswerIsRecordedWithTheEffect(t *testing.T) {
	db, store := open(t)
	ctx := context.Background()
	if _, err := db.Pool().Exec(ctx, `CREATE TABLE orders (id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	place := func(id int, status int) func(ctx context.Context) (idempotency.Response, bool) {
		return func(ctx context.Context) (idempotency.Response, bool) {
			// The handler's own transaction joins the store's.
			err := db.Tx(ctx, func(ctx context.Context) error {
				_, err := db.Conn(ctx).Exec(ctx, `INSERT INTO orders VALUES ($1)`, id)
				return err
			})
			if err != nil {
				return idempotency.Response{Status: 500}, false
			}
			return idempotency.Response{Status: status, Header: http.Header{}, Body: []byte(`{}`)}, status == 201
		}
	}
	count := func(table string) int {
		var n int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	req := idempotency.Request{Key: "k1", Fingerprint: "f", TTL: time.Hour}

	// An answer that is not kept takes its effect with it.
	if _, _, err := store.Once(ctx, req, place(1, 409)); err != nil {
		t.Fatal(err)
	}
	if count("orders") != 0 || count("gosei_idempotency") != 0 {
		t.Fatalf("a refusal left %d orders, %d answers", count("orders"), count("gosei_idempotency"))
	}

	// A commit that fails takes both.
	datatest.FailNextCommit(t, db, "orders")
	if _, _, err := store.Once(ctx, req, place(1, 201)); err == nil {
		t.Fatal("the commit failed, and Once did not say so")
	}
	if count("orders") != 0 || count("gosei_idempotency") != 0 {
		t.Fatalf("a failed commit left %d orders, %d answers", count("orders"), count("gosei_idempotency"))
	}

	// The effect and the answer, together; the repeat writes nothing.
	if _, replayed, err := store.Once(ctx, req, place(1, 201)); err != nil || replayed {
		t.Fatal(replayed, err)
	}
	if _, replayed, err := store.Once(ctx, req, place(2, 201)); err != nil || !replayed {
		t.Fatal(replayed, err)
	}
	if count("orders") != 1 || count("gosei_idempotency") != 1 {
		t.Fatalf("%d orders, %d answers", count("orders"), count("gosei_idempotency"))
	}
}

func TestAnswersPastTheirTTLAreDeleted(t *testing.T) {
	db, store := open(t)
	ctx := context.Background()
	keep := func(context.Context) (idempotency.Response, bool) { return idempotency.Response{Status: 201}, true }
	for _, key := range []string{"a", "b", "c"} {
		if _, _, err := store.Once(ctx, idempotency.Request{Key: key, Fingerprint: "f", TTL: time.Hour}, keep); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE gosei_idempotency SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Once(ctx, idempotency.Request{Key: "d", Fingerprint: "f", TTL: time.Hour}, keep); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM gosei_idempotency`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d answers left, %v", n, err)
	}
}

func TestAStoreInATransactionItCannotWriteInSaysSo(t *testing.T) {
	db, _ := open(t)
	store := idemstore.New(db, idemstore.WithTx(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }))
	_, _, err := store.Once(context.Background(), idempotency.Request{Key: "k", Fingerprint: "f", TTL: time.Hour},
		func(context.Context) (idempotency.Response, bool) { return idempotency.Response{}, true })
	if err == nil || errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("%v", err)
	}
}
