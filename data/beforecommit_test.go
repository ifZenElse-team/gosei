package data_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/datatest"
)

// TestBeforeCommitRunsInEveryTransaction: with a context of
// WithBeforeCommit, each way of writing runs the function in its own
// transaction, and its error undoes the write.
func TestBeforeCommitRunsInEveryTransaction(t *testing.T) {
	db := datatest.New(t, accounts)
	refused := errors.New("refused")
	const add = "UPDATE accounts SET balance = balance + 1 WHERE id = 1"
	balance := func() int { return scalar[int](t, db.Pool(), "SELECT balance FROM accounts WHERE id = 1") }

	for name, write := range map[string]func(ctx context.Context) error{
		"Tx": func(ctx context.Context) error {
			return db.Tx(ctx, func(ctx context.Context) error {
				// A nested Tx joins: one commit, one run.
				return db.Tx(ctx, func(ctx context.Context) error { _, err := db.Conn(ctx).Exec(ctx, add); return err })
			})
		},
		"Exec": func(ctx context.Context) error { _, err := db.Conn(ctx).Exec(ctx, add); return err },
		"Query": func(ctx context.Context) error {
			rows, err := db.Conn(ctx).Query(ctx, add+" RETURNING balance")
			if err != nil {
				return err
			}
			_, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
			return err
		},
		"Query closed unread": func(ctx context.Context) error {
			rows, err := db.Conn(ctx).Query(ctx, add+" RETURNING balance")
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		},
		"QueryRow": func(ctx context.Context) error {
			var n int
			return db.Conn(ctx).QueryRow(ctx, add+" RETURNING balance").Scan(&n)
		},
		"SendBatch": func(ctx context.Context) error {
			b := &pgx.Batch{}
			b.Queue(add)
			b.Queue("SELECT 1")
			return db.Conn(ctx).SendBatch(ctx, b).Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			before, ran := balance(), 0
			if err := write(db.WithBeforeCommit(t.Context(), func(ctx context.Context) error {
				ran++
				if exec, ok := db.TxExecutor(ctx); !ok {
					t.Error("not in the transaction")
				} else if err := exec(ctx, "SELECT 1"); err != nil {
					t.Error(err)
				}
				if balance() != before {
					t.Error("the write is committed already")
				}
				return nil
			})); err != nil {
				t.Fatal(err)
			}
			if ran != 1 || balance() != before+1 {
				t.Fatalf("ran %d times, balance %d after %d", ran, balance(), before)
			}
			if err := write(db.WithBeforeCommit(t.Context(), func(context.Context) error { return refused })); !errors.Is(err, refused) {
				t.Fatalf("a refused commit: %v", err)
			}
			if balance() != before+1 {
				t.Fatal("a refused commit wrote")
			}
		})
	}

	// A copy, a statement that fails, a row that is not there.
	ctx := db.WithBeforeCommit(t.Context(), func(context.Context) error { return nil })
	if _, err := db.Conn(ctx).Exec(ctx, "SELECT nothing"); err == nil {
		t.Error("a statement that fails")
	}
	var n int
	if err := db.Conn(ctx).QueryRow(ctx, "SELECT balance FROM accounts WHERE id = -1").Scan(&n); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("no row: %v", err)
	}
	if held := db.Pool().Stat().AcquiredConns(); held != 0 {
		t.Errorf("%d connections are not given back", held)
	}
}

// TestAnExhaustedPoolIsNotADatabaseThatIsDown.
func TestAnExhaustedPoolIsNotADatabaseThatIsDown(t *testing.T) {
	db := datatest.New(t, accounts)
	if err := db.CheckHealth(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range db.Pool().Stat().MaxConns() {
		conn, err := db.Pool().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now()) // no wait: nobody gives a connection back
	defer cancel()
	if err := db.CheckHealth(ctx); err == nil || !strings.Contains(err.Error(), "the pool is exhausted") {
		t.Fatalf("%v", err)
	}
}
