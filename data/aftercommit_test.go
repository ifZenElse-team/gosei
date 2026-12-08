package data_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/data/datatest"
)

func TestAfterCommitRunsAfterTheOutermostCommitOnly(t *testing.T) {
	db := datatest.New(t, accounts)
	ctx := context.Background()
	balance := func() int {
		return scalar[int](t, db.Pool(), "SELECT balance FROM accounts WHERE id = 1")
	}
	var seen []string

	// Committed: the functions run after the commit, in order, and see the
	// change from another connection.
	err := db.Tx(ctx, func(ctx context.Context) error {
		if _, err := db.Conn(ctx).Exec(ctx, "UPDATE accounts SET balance = 50 WHERE id = 1"); err != nil {
			return err
		}
		db.AfterCommit(ctx, func(ctx context.Context) {
			if db.InTx(ctx) {
				t.Error("AfterCommit runs with the context of the transaction")
			}
			seen = append(seen, fmt.Sprintf("first %d", balance()))
		})
		// A nested Tx joins: its functions wait for the outer commit.
		err := db.Tx(ctx, func(ctx context.Context) error {
			db.AfterCommit(ctx, func(context.Context) { seen = append(seen, "nested") })
			return nil
		})
		if len(seen) != 0 {
			t.Error("AfterCommit ran when the nested Tx returned, before the commit")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "first 50,nested" {
		t.Fatalf("after the commit: %q; want the functions in order, seeing the change", seen)
	}

	// Rolled back: nothing runs.
	seen = nil
	_ = db.Tx(ctx, func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { seen = append(seen, "rolled back") })
		return errors.New("no")
	})
	if len(seen) != 0 {
		t.Fatalf("AfterCommit ran after a rollback: %q", seen)
	}

	// Outside a transaction: at once.
	db.AfterCommit(ctx, func(context.Context) { seen = append(seen, "now") })
	if strings.Join(seen, ",") != "now" {
		t.Fatalf("outside a transaction: %q", seen)
	}
}
