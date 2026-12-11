package jobqueue_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/jobs"
)

func TestTheJobsAreCountedForMetrics(t *testing.T) {
	db, q := start(t, datatest.Config(t), fast, nil, handles(func(_ context.Context, s Send) error {
		if s.Batch == 1 {
			return errors.New("the mail server is down")
		}
		return nil
	}))
	var _ jobs.Monitored = q
	ctx := context.Background()
	for _, b := range []int{1, 2, 3} {
		if err := q.Enqueue(ctx, Send{Batch: b}); err != nil {
			t.Fatal(err)
		}
	}
	wait(t, q) // batch 1 parked after 3 attempts, 2 and 3 done

	// A job of a kind this application does not handle waits, an hour
	// past its time.
	if _, err := db.Pool().Exec(ctx, `INSERT INTO gosei_jobs (kind, payload, run_at, scheduled_at, enqueued_at)
		VALUES ('gone.kind', '{}', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour')`); err != nil {
		t.Fatal(err)
	}

	list, err := q.KindStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stats := map[string]jobs.KindStats{}
	for _, s := range list {
		stats[s.Kind] = s
	}
	if s := stats["campaigns.send"]; s.Parked != 1 || s.Pending != 0 || s.Running != 0 || s.Retrying != 0 || s.Done != 2 || s.Retried != 2 || s.ParkedHere != 1 || s.Late != 0 {
		t.Errorf("campaigns.send: %+v", s)
	}
	if s := stats["gone.kind"]; s.Pending != 1 || s.Late < time.Hour || s.Late > 2*time.Hour {
		t.Errorf("a late job: %+v", s)
	}
	if len(list) != 2 || list[0].Kind != "campaigns.send" {
		t.Errorf("the kinds, in order: %+v", list)
	}
}
