package jobqueue_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

// holding returns a hold for jobqueue.HoldOutcomes: every write of the
// recorder waits until release is called, and says on writing that it
// waits. Defer release, so that the stop at the end of the test does not
// wait for it.
func holding() (hold func(), writing <-chan struct{}, release func()) {
	w, r := make(chan struct{}, 100), make(chan struct{})
	var once sync.Once
	return func() {
			select {
			case w <- struct{}{}:
			default:
			}
			<-r
		}, w, func() {
			once.Do(func() { close(r) })
		}
}

// heldQueue starts a queue whose recorder holds its writes with hold.
func heldQueue(t *testing.T, cfg data.Config, clock jobs.Clock, hold func(), module *worker) (*jobqueue.Queue, func() []string) {
	t.Helper()
	cfg.MaxConns = 4
	db := data.New(cfg)
	q := jobqueue.New(db, jobqueue.Config{PollInterval: 100 * time.Millisecond}, jobqueue.WithClock(clock))
	if hold != nil {
		jobqueue.HoldOutcomes(q, hold)
	}
	app := goseitest.New()
	app.Use(db, module, q)
	goseitest.Run(t, app)
	return q, func() []string { return goseitest.Logs(app, "") }
}

// TestAnInstanceNeverTakesBackAJobItHolds: the handler of a job has
// returned and its outcome waits for the recorder — a slow database, a
// long batch — past the lease of the claim. The instance knows it holds
// the row: its claims leave it alone, and the job runs once.
func TestAnInstanceNeverTakesBackAJobItHolds(t *testing.T) {
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	got := newRecord()
	hold, writing, release := holding()
	defer release()
	q, logs := heldQueue(t, datatest.Config(t), clock, hold, handles(got.handle, jobs.Timeout(time.Minute)))
	ctx := context.Background()
	if err := q.Enqueue(ctx, Send{Batch: 1}); err != nil {
		t.Fatal(err)
	}
	// The handler returned; the outcome is not recorded. The clock moves
	// past the lease of two minutes.
	<-writing
	clock.Advance(3 * time.Minute)
	// Due after the row held: a claim that takes it has seen the lease
	// run out, and takes the older row first if it takes it at all.
	if err := q.Enqueue(ctx, Send{Batch: 2}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !slices.Contains(got.sorted(), 2) {
		if time.Now().After(deadline) {
			t.Fatal("the second job did not run")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if b := got.sorted(); !slices.Equal(b, []int{1, 2}) {
		t.Fatalf("while the outcome waited: ran %v; the job held was taken back", b)
	}
	release()
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{1, 2}) {
		t.Errorf("ran %v, want each job once", b)
	}
	for _, line := range logs() {
		if strings.Contains(line, "msg=jobs.reclaimed") {
			t.Errorf("taken back by the instance that held it: %s", line)
		}
	}
}

// TestALateOutcomeChangesNothing: the outcome of an instance waits past
// the lease; another instance takes the job back, as at least once wants,
// records it and ends its group. The late outcome then changes nothing:
// not the job, not the end of the group — which runs once — and it is
// logged as such, not as done.
func TestALateOutcomeChangesNothing(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	got, e := newRecord(), newEnds()
	hold, writing, release := holding()
	defer release()
	slow, slowLogs := heldQueue(t, cfg, clock, hold, mailer(got.handle, e, jobs.Timeout(time.Minute)))
	ctx := context.Background()
	if err := slow.Enqueue(ctx, Send{Batch: 1}, jobs.Group(mailing, "g")); err != nil {
		t.Fatal(err)
	}
	if err := slow.SealGroup(ctx, mailing, "g"); err != nil {
		t.Fatal(err)
	}
	<-writing
	clock.Advance(3 * time.Minute) // past the lease
	other, otherLogs := heldQueue(t, cfg, clock, nil, mailer(got.handle, e, jobs.Timeout(time.Minute)))
	deadline := time.Now().Add(20 * time.Second)
	for len(e.of("g")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the group did not end")
		}
		time.Sleep(5 * time.Millisecond)
	}
	release()
	stopped, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := slow.Stop(stopped); err != nil { // returns once its recorder wrote
		t.Fatal(err)
	}
	wait(t, other)
	if n := len(e.of("g")); n != 1 {
		t.Errorf("the group ended %d times, want once", n)
	}
	got.mu.Lock()
	for _, infos := range got.got {
		if len(infos) != 2 || infos[1].Attempt != 2 {
			t.Errorf("the job ran as %+v; want its first attempt, then the second taken back", infos)
		}
	}
	got.mu.Unlock()
	reclaimed := 0
	for _, line := range otherLogs() {
		if strings.Contains(line, "msg=jobs.reclaimed") {
			reclaimed++
		}
	}
	if reclaimed != 1 {
		t.Errorf("%d jobs.reclaimed records on the other instance, want 1", reclaimed)
	}
	superseded := 0
	for _, line := range slowLogs() {
		if strings.Contains(line, "kind=campaigns.send") && strings.Contains(line, "msg=jobs.done") {
			t.Errorf("an outcome not recorded is logged as done: %s", line)
		}
		if strings.Contains(line, "msg=jobs.superseded") && strings.Contains(line, "kind=campaigns.send") && strings.Contains(line, "attempt=1") {
			superseded++
		}
	}
	if superseded != 1 {
		t.Errorf("%d jobs.superseded records for the late outcome, want 1", superseded)
	}
}
