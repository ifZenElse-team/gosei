package jobqueue_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

// blocking handles Send: batch 1 waits for the end of its context — or of
// the test — and says what ended it; any other is recorded.
type blocking struct {
	*record
	running chan jobs.Info
	ended   chan error
	over    <-chan struct{}
}

// newBlocking takes over, which the test closes before its instances stop.
func newBlocking(over <-chan struct{}) *blocking {
	return &blocking{record: newRecord(), running: make(chan jobs.Info, 10), ended: make(chan error, 10), over: over}
}

func (b *blocking) handle(ctx context.Context, s Send) error {
	if s.Batch != 1 {
		return b.record.handle(ctx, s)
	}
	info, _ := jobs.InfoFrom(ctx)
	b.running <- info
	select {
	case <-ctx.Done():
		b.ended <- context.Cause(ctx)
		return ctx.Err()
	case <-b.over:
		return nil
	}
}

// leased starts an instance on the clock; a job may take an hour, so its
// lease was two hours before there were beats.
func leased(t *testing.T, cfg data.Config, clock jobs.Clock, hold func(), b *blocking) (*data.DB, *jobqueue.Queue, *gosei.App) {
	t.Helper()
	cfg.MaxConns = 4
	db := data.New(cfg)
	q := jobqueue.New(db, jobqueue.Config{PollInterval: 100 * time.Millisecond}, jobqueue.WithClock(clock))
	if hold != nil {
		jobqueue.HoldBeats(q, hold)
	}
	app := goseitest.New()
	app.Use(db, handles(b.handle, jobs.Timeout(time.Hour)), q)
	goseitest.Run(t, app)
	return db, q, app
}

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: nothing within 30s", what)
		panic("unreachable")
	}
}

// TestALiveInstanceKeepsWhatItRuns: a handler runs for much longer than a
// lease. Its instance renews the lease, and another instance, looking for
// work all the time, leaves the job alone — until twice its timeout: a
// handler deaf to its cancelled context does not keep the job for ever.
func TestALiveInstanceKeepsWhatItRuns(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	over := make(chan struct{})
	defer close(over)
	first, second := newBlocking(over), newBlocking(over)
	db, q, _ := leased(t, cfg, clock, nil, first)
	if err := q.Enqueue(context.Background(), Send{Batch: 1}); err != nil {
		t.Fatal(err)
	}
	receive(t, first.running, "the job starts")
	_, other, _ := leased(t, cfg, clock, nil, second)

	for range 12 { // four leases
		clock.Advance(relay.Beat)
		waitUntil(t, "the lease is renewed", func() bool {
			return count(t, db, "SELECT count(*) FROM gosei_jobs WHERE state = 'running' AND attempts = 1 AND run_at = $1", clock.Now().Add(relay.Lease)) == 1
		})
	}
	// Both look for work now, and would take the older row first.
	for batch := 2; batch <= 5; batch++ {
		if err := other.Enqueue(context.Background(), Send{Batch: batch}); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the jobs after it run", func() bool { return first.runs()+second.runs() == 4 })
	if len(second.running) != 0 {
		t.Fatal("the other instance took the job of a live one")
	}

	clock.Advance(2 * time.Hour)
	if info := receive(t, second.running, "the job is taken back after twice its timeout"); info.Attempt != 2 {
		t.Errorf("taken back as %+v", info)
	}
}

// TestADeadInstanceLosesItsJobsAfterALease: the leases of an instance are
// no longer renewed — it died, or cannot reach the database. Another one
// takes its job after relay.Lease, not after twice the timeout of the job;
// and if the first lives after all, it cancels the handler at its next
// beat, whose outcome changes nothing.
func TestADeadInstanceLosesItsJobsAfterALease(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	hold, _, release := holding()
	defer release()
	over := make(chan struct{})
	defer close(over)
	first, second := newBlocking(over), newBlocking(over)
	db, q, app := leased(t, cfg, clock, hold, first)
	if err := q.Enqueue(context.Background(), Send{Batch: 1}); err != nil {
		t.Fatal(err)
	}
	receive(t, first.running, "the job starts")
	_, other, otherApp := leased(t, cfg, clock, nil, second)

	clock.Advance(relay.Lease - time.Second)
	if err := other.Enqueue(context.Background(), Send{Batch: 2}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the job after it runs", func() bool { return slices.Contains(append(first.sorted(), second.sorted()...), 2) })
	if len(second.running) != 0 {
		t.Fatal("taken back before the lease ran out")
	}
	clock.Advance(time.Second)
	if info := receive(t, second.running, "the job is taken back"); info.Attempt != 2 {
		t.Errorf("taken back as %+v", info)
	}
	if !slices.ContainsFunc(goseitest.Logs(otherApp, ""), func(l string) bool { return strings.Contains(l, "msg=jobs.reclaimed") }) {
		t.Error("the job taken back is not logged as such")
	}

	release()
	if cause := receive(t, first.ended, "the handler of the first is cancelled"); cause != relay.ErrLeaseLost {
		t.Errorf("cancelled because of %v", cause)
	}
	waitUntil(t, "the outcome of the first is superseded", func() bool {
		return slices.ContainsFunc(goseitest.Logs(app, ""), func(l string) bool { return strings.Contains(l, "msg=jobs.superseded") })
	})
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs WHERE state = 'running' AND attempts = 2"); n != 1 {
		t.Error("the late outcome changed the job of the other instance")
	}
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 30s: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestARetryRunsWhenItIsDue: a failed job runs again when its backoff is
// over, not when the instance next looks for work of its own accord.
func TestARetryRunsWhenItIsDue(t *testing.T) {
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	attempts, release := make(chan int, 10), make(chan struct{})
	db, q := start(t, datatest.Config(t), jobqueue.Config{PollInterval: 24 * time.Hour}, []jobqueue.Option{jobqueue.WithClock(clock)},
		handles(func(ctx context.Context, _ Send) error {
			info, _ := jobs.InfoFrom(ctx)
			attempts <- info.Attempt
			if info.Attempt == 1 {
				<-release
				return errors.New("the mail server is down")
			}
			return nil
		}))
	if err := q.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	receive(t, attempts, "the first attempt")
	// Time for the loop to find nothing else to do and wait: the test holds
	// without it too, but would miss a retry that wakes nobody.
	time.Sleep(50 * time.Millisecond)
	close(release)
	waitUntil(t, "the failure is recorded", func() bool {
		return count(t, db, "SELECT count(*) FROM gosei_jobs WHERE state = 'pending' AND attempts = 1") == 1
	})
	clock.Advance(time.Second)
	if n := receive(t, attempts, "the retry"); n != 2 {
		t.Errorf("attempt %d", n)
	}
	wait(t, q)
}
