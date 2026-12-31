package jobqueue_test

import (
	"context"
	"errors"
	"sync"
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
	waitParked(t, q) // batch 1 parked after 3 attempts, 2 and 3 done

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

// TestAJobInHandIsRunningNotRetrying: the claim counts the attempt, and a
// job in hand on its first attempt is running — retrying only once an
// attempt has failed.
func TestAJobInHandIsRunningNotRetrying(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	slow := fast
	slow.MinBackoff, slow.MaxBackoff = time.Hour, time.Hour
	_, q := start(t, datatest.Config(t), slow, nil, handles(func(context.Context, Send) error {
		entered <- struct{}{}
		<-release
		return errors.New("the mail server is down")
	}))
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free) // before the application stops
	ctx := context.Background()
	if err := q.Enqueue(ctx, Send{Batch: 1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the handler was never called")
	}
	stats := func() jobs.KindStats {
		t.Helper()
		list, err := q.KindStats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range list {
			if s.Kind == "campaigns.send" {
				return s
			}
		}
		t.Fatalf("no campaigns.send in %+v", list)
		return jobs.KindStats{}
	}
	if s := stats(); s.Running != 1 || s.Pending != 0 || s.Retrying != 0 {
		t.Errorf("a job in hand on its first attempt: %+v", s)
	}

	free()
	deadline := time.Now().Add(30 * time.Second)
	for s := stats(); s.Retrying != 1; s = stats() {
		if time.Now().After(deadline) {
			t.Fatalf("a job waiting after a failure: %+v", s)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := stats(); s.Running != 0 || s.Pending != 0 {
		t.Errorf("a job waiting after a failure: %+v", s)
	}
}
