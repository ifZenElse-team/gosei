package idemstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

// desk is a store with a table its handlers write to.
type desk struct {
	t     *testing.T
	db    *data.DB
	store *idemstore.Store
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	db, store := open(t)
	d := &desk{t: t, db: db, store: store}
	d.exec(`CREATE TABLE orders (id int)`)
	return d
}

func (d *desk) exec(sql string) {
	d.t.Helper()
	if _, err := d.db.Pool().Exec(context.Background(), sql); err != nil {
		d.t.Fatal(err)
	}
}

func (d *desk) count(table string) int {
	d.t.Helper()
	var n int
	if err := d.db.Pool().QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n
}

func (d *desk) insert(ctx context.Context) error {
	_, err := d.db.Conn(ctx).Exec(ctx, `INSERT INTO orders VALUES (1)`)
	return err
}

// place writes an order in a transaction of its own and answers status.
func (d *desk) place(status int) func(ctx context.Context) (idempotency.Response, bool) {
	return func(ctx context.Context) (idempotency.Response, bool) {
		if err := d.db.Tx(ctx, d.insert); err != nil {
			return idempotency.Response{Status: 500}, false
		}
		return idempotency.Response{Status: status, Body: []byte(`{}`)}, status == 201
	}
}

// never is a handler that must not run.
func (d *desk) never(context.Context) (idempotency.Response, bool) {
	d.t.Error("the handler ran again")
	return idempotency.Response{Status: 201}, true
}

var request = idempotency.Request{Key: "k1", Fingerprint: "f", TTL: time.Hour}

// crash makes the run with the key end as when its instance dies: at the
// point where its handler is, without an answer and without a renewal.
func (d *desk) crash(handler func(ctx context.Context)) {
	d.t.Helper()
	died := make(chan struct{})
	block := make(chan struct{})
	d.t.Cleanup(func() { close(block) })
	go func() {
		_, _, _ = d.store.Once(context.Background(), request, func(ctx context.Context) (idempotency.Response, bool) {
			handler(ctx)
			close(died)
			<-block // for ever, as far as the test sees
			return idempotency.Response{Status: 201}, true
		})
	}()
	<-died
	d.exec(`UPDATE gosei_idempotency SET leased_until = now() - interval '1 second'`)
}

// TestTheAnswerIsRecordedWithTheEffect: an effect that committed has its
// key, so that a repeat does not write it again; one that did not leaves
// nothing.
func TestTheAnswerIsRecordedWithTheEffect(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()

	// A commit that fails takes the mark with it: the key is free.
	datatest.FailNextCommit(t, d.db, "orders")
	if res, _, err := d.store.Once(ctx, request, d.place(201)); err != nil || res.Status != 500 {
		t.Fatal(res, err)
	}
	if d.count("orders") != 0 || d.count("gosei_idempotency") != 0 {
		t.Fatalf("a failed commit left %d orders, %d keys", d.count("orders"), d.count("gosei_idempotency"))
	}

	// The effect and the answer; the repeat writes nothing.
	if _, replayed, err := d.store.Once(ctx, request, d.place(201)); err != nil || replayed {
		t.Fatal(replayed, err)
	}
	if _, replayed, err := d.store.Once(ctx, request, d.never); err != nil || !replayed {
		t.Fatal(replayed, err)
	}
	if d.count("orders") != 1 || d.count("gosei_idempotency") != 1 {
		t.Fatalf("%d orders, %d keys", d.count("orders"), d.count("gosei_idempotency"))
	}
}

// TestARefusalAfterACommitIsKept: what the handler committed before it
// refused is not written again by a repeat.
func TestARefusalAfterACommitIsKept(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	if _, _, err := d.store.Once(ctx, request, d.place(409)); err != nil {
		t.Fatal(err)
	}
	res, replayed, err := d.store.Once(ctx, request, d.never)
	if err != nil || !replayed || res.Status != 409 || d.count("orders") != 1 {
		t.Fatalf("%+v %v %v, %d orders", res, replayed, err, d.count("orders"))
	}
}

// TestReadingIsNoEffect: a handler that only read, in a transaction or
// not, gives the key back with an answer it does not keep.
func TestReadingIsNoEffect(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	read := func(ctx context.Context) error {
		var n int
		return d.db.Conn(ctx).QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n)
	}
	_, _, err := d.store.Once(ctx, request, func(ctx context.Context) (idempotency.Response, bool) {
		for _, err := range []error{read(ctx), d.db.Tx(ctx, read), d.db.TxWith(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, read)} {
			if err != nil {
				t.Error(err)
			}
		}
		return idempotency.Response{Status: 503}, false
	})
	if err != nil || d.count("gosei_idempotency") != 0 {
		t.Fatalf("%v, %d keys", err, d.count("gosei_idempotency"))
	}
}

// TestCrashes: what a repeat finds after the instance died at each point.
func TestCrashes(t *testing.T) {
	ctx := context.Background()
	t.Run("before the effect: the repeat runs", func(t *testing.T) {
		d := newDesk(t)
		d.crash(func(context.Context) {})
		if _, replayed, err := d.store.Once(ctx, request, d.place(201)); err != nil || replayed || d.count("orders") != 1 {
			t.Fatalf("%v %v, %d orders", replayed, err, d.count("orders"))
		}
	})
	for name, write := range map[string]func(*desk, context.Context) error{
		"a transaction": func(d *desk, ctx context.Context) error { return d.db.Tx(ctx, d.insert) },
		"a statement":   func(d *desk, ctx context.Context) error { return d.insert(ctx) },
		"a statement that returns": func(d *desk, ctx context.Context) error {
			var id int
			return d.db.Conn(ctx).QueryRow(ctx, `INSERT INTO orders VALUES (1) RETURNING id`).Scan(&id)
		},
	} {
		t.Run("after the effect, "+name+": the repeat is refused", func(t *testing.T) {
			d := newDesk(t)
			d.crash(func(ctx context.Context) {
				if err := write(d, ctx); err != nil {
					t.Error(err)
				}
			})
			if _, _, err := d.store.Once(ctx, request, d.never); !errors.Is(err, idempotency.ErrAnswerLost) {
				t.Fatal(err)
			}
			other := request
			other.Fingerprint = "g"
			if _, _, err := d.store.Once(ctx, other, d.never); !errors.Is(err, idempotency.ErrMismatch) {
				t.Fatal(err)
			}
			if d.count("orders") != 1 {
				t.Fatalf("%d orders", d.count("orders"))
			}
		})
	}
	t.Run("while its lease holds: in progress", func(t *testing.T) {
		d := newDesk(t)
		d.crash(func(ctx context.Context) { _ = d.db.Tx(ctx, d.insert) })
		d.exec(`UPDATE gosei_idempotency SET leased_until = now() + interval '1 minute'`)
		if _, _, err := d.store.Once(ctx, request, d.never); !errors.Is(err, idempotency.ErrInProgress) {
			t.Fatal(err)
		}
	})
}

// TestARunThatLostItsKeyCommitsNothing: a run that was taken for dead —
// its instance frozen past the lease — cannot commit next to the repeat
// that took its key, nor replace its answer.
func TestARunThatLostItsKeyCommitsNothing(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	var late error
	_, _, err := d.store.Once(ctx, request, func(ctx context.Context) (idempotency.Response, bool) {
		d.exec(`UPDATE gosei_idempotency SET leased_until = now() - interval '1 second'`)
		if _, replayed, err := d.store.Once(context.Background(), request, d.place(201)); err != nil || replayed {
			t.Errorf("the repeat: %v %v", replayed, err)
		}
		late = d.db.Tx(ctx, d.insert)
		return idempotency.Response{Status: 500}, false
	})
	if err != nil || late == nil || d.count("orders") != 1 {
		t.Fatalf("%v, the late commit: %v, %d orders", err, late, d.count("orders"))
	}
	if res, replayed, err := d.store.Once(ctx, request, d.never); err != nil || !replayed || res.Status != 201 {
		t.Fatalf("%+v %v %v", res, replayed, err)
	}
}

// TestTheLeaseIsRenewedWhileTheHandlerRuns.
func TestTheLeaseIsRenewedWhileTheHandlerRuns(t *testing.T) {
	d := newDesk(t)
	tick := make(chan time.Time)
	d.store.RenewOn(tick)
	_, _, err := d.store.Once(context.Background(), request, func(context.Context) (idempotency.Response, bool) {
		d.exec(`UPDATE gosei_idempotency SET leased_until = now() - interval '1 second'`)
		tick <- time.Time{}
		tick <- time.Time{} // taken once the first renewal is done
		var held bool
		if err := d.db.Pool().QueryRow(context.Background(), `SELECT leased_until > now() FROM gosei_idempotency`).Scan(&held); err != nil || !held {
			t.Errorf("the lease holds: %v, %v", held, err)
		}
		return idempotency.Response{Status: 201}, true
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestAPanicFreesTheKey, or tells that the answer is lost when something
// was committed before it.
func TestAPanicFreesTheKey(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	panicking := func(before func(ctx context.Context) error) {
		defer func() { _ = recover() }()
		_, _, _ = d.store.Once(ctx, request, func(ctx context.Context) (idempotency.Response, bool) {
			if err := before(ctx); err != nil {
				t.Error(err)
			}
			panic("bug")
		})
	}
	panicking(func(context.Context) error { return nil })
	if n := d.count("gosei_idempotency"); n != 0 {
		t.Fatalf("%d keys", n)
	}
	panicking(func(ctx context.Context) error { return d.db.Tx(ctx, d.insert) })
	if _, _, err := d.store.Once(ctx, request, d.never); !errors.Is(err, idempotency.ErrAnswerLost) {
		t.Fatal(err)
	}
}

// TestAHandlerHoldsNoConnection: as many handlers as the pool has
// connections, and more, leave the pool free.
func TestAHandlerHoldsNoConnection(t *testing.T) {
	d := newDesk(t)
	n := int(d.db.Pool().Stat().MaxConns()) + 5
	var in, out sync.WaitGroup
	release := make(chan struct{})
	in.Add(n)
	for i := range n {
		out.Go(func() {
			r := request
			r.Key = fmt.Sprint("k", i)
			if _, _, err := d.store.Once(context.Background(), r, func(context.Context) (idempotency.Response, bool) {
				in.Done()
				<-release
				return idempotency.Response{Status: 201}, true
			}); err != nil {
				t.Error(err)
			}
		})
	}
	in.Wait() // every handler runs at once: none waits for a connection
	if held := d.db.Pool().Stat().AcquiredConns(); held != 0 {
		t.Errorf("%d connections held", held)
	}
	close(release)
	out.Wait()
}

// TestWhatTheHandlerLeavesRunningWrites: a goroutine that outlives the
// request writes with its context as ever.
func TestWhatTheHandlerLeavesRunningWrites(t *testing.T) {
	d := newDesk(t)
	var left context.Context
	if _, _, err := d.store.Once(context.Background(), request, func(ctx context.Context) (idempotency.Response, bool) {
		left = ctx
		return idempotency.Response{Status: 201}, true
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.db.Tx(left, d.insert); err != nil {
		t.Fatal(err)
	}
}

// TestAnInstanceOfTheVersionBeforeHoldsItsKey: v0.9 holds an advisory lock
// while its handler runs, during a rolling deployment.
func TestAnInstanceOfTheVersionBeforeHoldsItsKey(t *testing.T) {
	d := newDesk(t)
	err := pgx.BeginFunc(context.Background(), d.db.Pool(), func(tx pgx.Tx) error {
		lock := sha256.Sum256([]byte(request.Key))
		if _, err := tx.Exec(context.Background(), `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(lock[:8]))); err != nil {
			return err
		}
		_, _, err := d.store.Once(context.Background(), request, d.never)
		return err
	})
	if !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatal(err)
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
