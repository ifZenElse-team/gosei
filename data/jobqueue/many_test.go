package jobqueue_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/logger"
)

func TestEnqueueManyStoresAllOrNoneInTheTransaction(t *testing.T) {
	got := newRecord()
	db, q := start(t, datatest.Config(t), fast, nil, handles(got.handle))
	ctx := logger.WithRequestID(context.Background(), "req-many")

	items := func(from, n int) []jobs.Item {
		var out []jobs.Item
		for i := from; i < from+n; i++ {
			out = append(out, jobs.Item{
				Job:     Send{Campaign: 7, Batch: i},
				Options: []jobs.Option{jobs.Group("campaigns.mailing", "campaign-7"), jobs.Unique(fmt.Sprintf("campaign-7-%d", i))},
			})
		}
		return out
	}

	// Rolled back with the transaction.
	errRollback := errors.New("rolled back")
	if err := db.Tx(ctx, func(ctx context.Context) error {
		if err := q.EnqueueMany(ctx, items(0, 3)); err != nil {
			return err
		}
		return errRollback
	}); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs"); n != 0 {
		t.Fatalf("%d jobs stored by a rolled-back transaction", n)
	}

	// An invalid item: none is stored.
	bad := append(items(0, 2), jobs.Item{Job: unknownJob{}})
	if err := q.EnqueueMany(ctx, bad); err == nil || !strings.Contains(err.Error(), `item 2: no module handles "billing.charge"`) {
		t.Fatalf("an item nobody handles: %v", err)
	}
	if err := q.EnqueueMany(ctx, []jobs.Item{{Job: Send{}}, {Job: badName{}}}); err == nil || !strings.Contains(err.Error(), "item 1") {
		t.Fatalf("an item with a bad name: %v", err)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs"); n != 0 {
		t.Fatalf("%d jobs stored from a refused batch", n)
	}

	// Committed: every job, in the order given, with the correlation IDs.
	if err := db.Tx(ctx, func(ctx context.Context) error {
		if err := q.Enqueue(ctx, Send{Campaign: 7, Batch: 1}, jobs.Unique("campaign-7-1"), jobs.Group("campaigns.mailing", "campaign-7")); err != nil {
			return err
		}
		// 1 is kept already, 3 is given twice: the first of each is stored.
		return q.EnqueueMany(ctx, append(items(0, 5), items(3, 1)...))
	}); err != nil {
		t.Fatal(err)
	}
	var batches []int
	rows, err := db.Pool().Query(context.Background(), "SELECT (payload->>'Batch')::int FROM gosei_jobs WHERE request_id = 'req-many' ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var b int
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(batches, []int{1, 0, 2, 3, 4}) {
		t.Fatalf("stored batches %v, want [1 0 2 3 4]: the order given, each key once", batches)
	}
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("ran %v", b)
	}
	got.mu.Lock()
	for id, infos := range got.got {
		if !isUUID(id) || infos[0].Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "campaign-7"}) {
			t.Errorf("job %q ran with %+v", id, infos[0])
		}
	}
	got.mu.Unlock()
	if c, err := q.Progress(context.Background(), "campaigns.mailing", "campaign-7"); err != nil || c != (jobs.Counts{Done: 5}) {
		t.Fatalf("progress %+v, %v", c, err)
	}

	// Outside a transaction, and nothing at all.
	if err := q.EnqueueMany(context.Background(), items(10, 2)); err != nil {
		t.Fatal(err)
	}
	if err := q.EnqueueMany(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if n := got.runs(); n != 7 {
		t.Fatalf("%d runs, want 7", n)
	}
}
