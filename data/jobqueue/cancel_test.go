package jobqueue_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

// TestCancelIsPartOfTheCallersTransaction: a job is cancelled by its key
// with the change of the caller — the order is paid —, or not at all.
func TestCancelIsPartOfTheCallersTransaction(t *testing.T) {
	clock := jobstest.NewClock(sunday)
	got := newRecord()
	db, q := start(t, datatest.Config(t), jobqueue.Config{PollInterval: 100 * time.Millisecond}, []jobqueue.Option{jobqueue.WithClock(clock)}, handles(got.handle))
	ctx := context.Background()
	kind := Send{}.JobName()
	for i, key := range []string{"committed", "rolled back", "executor"} {
		if err := q.Enqueue(ctx, Send{Batch: i + 1}, jobs.Unique(key), jobs.After(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Tx(ctx, func(ctx context.Context) error { return q.Cancel(ctx, kind, "committed") }); err != nil {
		t.Fatal(err)
	}
	no := errors.New("no")
	if err := db.Tx(ctx, func(ctx context.Context) error {
		if err := q.Cancel(ctx, kind, "rolled back"); err != nil {
			return err
		}
		return no
	}); !errors.Is(err, no) {
		t.Fatal(err)
	}
	// Moved to another time in one transaction, as gormdb hands it over:
	// the key is free within it.
	tx, err := db.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gctx := db.WithTxExecutor(ctx, func(ctx context.Context, sql string, args ...any) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
	if err := q.Cancel(gctx, kind, "executor"); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(gctx, Send{Batch: 4}, jobs.Unique("executor"), jobs.After(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	clock.Advance(2 * time.Hour)
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{2}) {
		t.Errorf("ran %v, want the job whose cancellation rolled back", b)
	}
	clock.Advance(2 * time.Hour)
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{2, 4}) {
		t.Errorf("ran %v, want the job moved to its new time too", b)
	}
}
