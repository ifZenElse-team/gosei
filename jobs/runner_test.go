package jobs_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
	"github.com/ifzenelse-team/gosei/logger"
)

// isUUID reports whether id is a UUID of version 4, in lower case.
func isUUID(id string) bool {
	return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id)
}

// monday0855 is a Monday, 08:55 in Moscow.
var monday0855 = time.Date(2026, 12, 14, 5, 55, 0, 0, time.UTC)

// runs records what handlers got.
type runs struct {
	mu   sync.Mutex
	got  []jobs.Info
	jobs []Send
	ch   chan jobs.Info
}

func newRuns() *runs { return &runs{ch: make(chan jobs.Info, 1000)} }

func (r *runs) handle(ctx context.Context, s Send) error {
	info, _ := jobs.InfoFrom(ctx)
	r.mu.Lock()
	r.got = append(r.got, info)
	r.jobs = append(r.jobs, s)
	r.mu.Unlock()
	r.ch <- info
	return nil
}

func (r *runs) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

func (r *runs) next(t *testing.T) jobs.Info {
	t.Helper()
	select {
	case info := <-r.ch:
		return info
	case <-time.After(10 * time.Second):
		t.Fatal("no job ran within 10s")
		return jobs.Info{}
	}
}

func startRunner(t *testing.T, cfg jobs.RunnerConfig, clock jobs.Clock, modules ...gosei.Module) *jobs.Runner {
	t.Helper()
	var opts []jobs.RunnerOption
	if clock != nil {
		opts = append(opts, jobs.WithClock(clock))
	}
	r := jobs.NewRunner(cfg, opts...)
	app := goseitest.New()
	app.Use(modules...).Use(r)
	goseitest.Run(t, app)
	return r
}

func waitRunner(t *testing.T, r *jobs.Runner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

// waitRunnerParked is waitRunner where a job is parked.
func waitRunnerParked(t *testing.T, r *jobs.Runner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Wait(ctx); !errors.Is(err, jobs.ErrParked) {
		t.Fatalf("Wait with a parked job: %v", err)
	}
}

func TestRunnerRunsTypedJobs(t *testing.T) {
	got := newRuns()
	r := startRunner(t, jobs.RunnerConfig{}, nil, &worker{"campaigns", func(reg *jobs.Registry) { jobs.On(reg, got.handle) }})
	ctx, cancel := context.WithCancel(logger.WithRequestID(context.Background(), "req-9"))
	if err := r.Enqueue(ctx, Send{Campaign: 42, Batch: 1}, jobs.Group("campaigns.mailing", "campaign-42")); err != nil {
		t.Fatal(err)
	}
	cancel() // the request ends before the job runs
	info := got.next(t)
	if !isUUID(info.ID) || info.Kind != "campaigns.send" || info.Attempt != 1 || info.Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "campaign-42"}) || info.EnqueuedAt.IsZero() || info.RunAt.IsZero() {
		t.Errorf("info %+v", info)
	}
	waitRunner(t, r)
	if got.jobs[0] != (Send{Campaign: 42, Batch: 1}) {
		t.Errorf("job %+v", got.jobs[0])
	}
	c, err := r.Progress(context.Background(), "campaigns.mailing", "campaign-42")
	if err != nil || c != (jobs.Counts{Done: 1}) {
		t.Errorf("progress %+v %v", c, err)
	}

	if err := r.Enqueue(context.Background(), Build{}); err == nil || !strings.Contains(err.Error(), `no module handles "newsletter.build"`) {
		t.Errorf("a kind nobody handles: %v", err)
	}
	if err := r.Enqueue(context.Background(), badName{}); err == nil || !strings.Contains(err.Error(), "lower-case words") {
		t.Errorf("a bad name: %v", err)
	}
	if err := jobs.NewRunner(jobs.RunnerConfig{}).Enqueue(context.Background(), Send{}); err == nil || !strings.Contains(err.Error(), "not part of the application") {
		t.Errorf("before Init: %v", err)
	}
}

func TestRunnerHandlerGetsTheRequestID(t *testing.T) {
	ch := make(chan string, 1)
	r := startRunner(t, jobs.RunnerConfig{}, nil, &worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, func(ctx context.Context, _ Send) error {
			ch <- logger.RequestID(ctx) + " " + errString(ctx.Err())
			return nil
		})
	}})
	ctx, cancel := context.WithCancel(logger.WithRequestID(context.Background(), "req-7"))
	if err := r.Enqueue(ctx, Send{}); err != nil {
		t.Fatal(err)
	}
	cancel()
	if got := <-ch; got != "req-7 <nil>" {
		t.Errorf("request ID and context error: %q", got)
	}
}

func errString(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func TestRunnerDelaysWithTheClock(t *testing.T) {
	clock := jobstest.NewClock(monday0855)
	got := newRuns()
	r := startRunner(t, jobs.RunnerConfig{}, clock, &worker{"campaigns", func(reg *jobs.Registry) { jobs.On(reg, got.handle) }})
	ctx := context.Background()
	if err := r.Enqueue(ctx, Send{Batch: 1}, jobs.After(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := r.Enqueue(ctx, Send{Batch: 2}, jobs.At(monday0855.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := r.Enqueue(ctx, Send{Batch: 3}, jobs.At(monday0855.Add(-time.Hour))); err != nil { // in the past: now
		t.Fatal(err)
	}
	waitRunner(t, r)
	if got.count() != 1 || got.jobs[0].Batch != 3 {
		t.Fatalf("before any delay ran: %+v", got.jobs)
	}
	clock.Advance(59 * time.Minute)
	waitRunner(t, r)
	if got.count() != 1 {
		t.Fatalf("a minute early: %+v", got.jobs)
	}
	clock.Advance(time.Minute)
	waitRunner(t, r)
	if got.count() != 2 || got.jobs[1].Batch != 1 || !got.got[1].RunAt.Equal(monday0855.Add(time.Hour)) {
		t.Fatalf("after an hour: %+v %+v", got.jobs, got.got)
	}
	clock.Advance(time.Hour)
	waitRunner(t, r)
	if got.count() != 3 || got.jobs[2].Batch != 2 {
		t.Fatalf("after two hours: %+v", got.jobs)
	}
}

func TestRunnerUniqueKey(t *testing.T) {
	clock := jobstest.NewClock(monday0855)
	got := newRuns()
	r := startRunner(t, jobs.RunnerConfig{Retention: time.Hour}, clock, &worker{"campaigns", func(reg *jobs.Registry) { jobs.On(reg, got.handle) }})
	ctx := context.Background()
	for range 3 {
		if err := r.Enqueue(ctx, Send{Campaign: 42}, jobs.Unique("campaign-42"), jobs.Group("campaigns.mailing", "g")); err != nil {
			t.Fatal(err)
		}
	}
	waitRunner(t, r)
	if err := r.Enqueue(ctx, Send{Campaign: 42}, jobs.Unique("campaign-42"), jobs.Group("campaigns.mailing", "g")); err != nil {
		t.Fatal(err)
	}
	waitRunner(t, r)
	if got.count() != 1 {
		t.Fatalf("one key, %d runs", got.count())
	}
	// Another kind or another key is another job.
	if err := r.Enqueue(ctx, Send{Campaign: 43}, jobs.Unique("campaign-43")); err != nil {
		t.Fatal(err)
	}
	waitRunner(t, r)
	if got.count() != 2 {
		t.Fatalf("two keys, %d runs", got.count())
	}
	// Once the finished job is forgotten, the key is free again.
	clock.Advance(time.Hour)
	waitRunner(t, r)
	if c, _ := r.Progress(ctx, "campaigns.mailing", "g"); c != (jobs.Counts{Done: 1}) {
		t.Errorf("after the retention: %+v; the progress of a group outlives its jobs", c)
	}
	if err := r.Enqueue(ctx, Send{Campaign: 42}, jobs.Unique("campaign-42")); err != nil {
		t.Fatal(err)
	}
	waitRunner(t, r)
	if got.count() != 3 {
		t.Fatalf("after the retention, %d runs", got.count())
	}
}

func TestRunnerRetriesAndParks(t *testing.T) {
	clock := jobstest.NewClock(monday0855)
	var attempts atomic.Int32
	tried := make(chan int, 10)
	r := startRunner(t, jobs.RunnerConfig{MinBackoff: time.Second, MaxBackoff: time.Minute}, clock, &worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, func(ctx context.Context, s Send) error {
			info, _ := jobs.InfoFrom(ctx)
			attempts.Add(1)
			tried <- info.Attempt
			if s.Batch == 1 {
				panic("boom")
			}
			return errors.New("the mail server is down")
		}, jobs.MaxAttempts(3))
	}})
	if err := r.Enqueue(context.Background(), Send{}, jobs.Group("campaigns.mailing", "g")); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 3; want++ {
		select {
		case got := <-tried:
			if got != want {
				t.Fatalf("attempt %d, want %d", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("attempt %d did not happen", want)
		}
		if want < 3 {
			waitFor(t, func() bool {
				c, _ := r.Progress(context.Background(), "campaigns.mailing", "g")
				return c.Retrying == 1
			})
			clock.Advance(time.Minute) // past any backoff
		}
	}
	waitRunnerParked(t, r)
	clock.Advance(time.Hour)
	waitRunnerParked(t, r)
	if n := attempts.Load(); n != 3 {
		t.Errorf("%d attempts, want 3", n)
	}
	if c, _ := r.Progress(context.Background(), "campaigns.mailing", "g"); c != (jobs.Counts{Failed: 1}) {
		t.Errorf("parked: %+v", c)
	}
	// A panic is a failure like another.
	if err := r.Enqueue(context.Background(), Send{Batch: 1}, jobs.Group("campaigns.mailing", "p")); err != nil {
		t.Fatal(err)
	}
	<-tried
	waitFor(t, func() bool {
		c, _ := r.Progress(context.Background(), "campaigns.mailing", "p")
		return c.Retrying == 1
	})
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come true within 10s")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunnerConcurrencyLimit(t *testing.T) {
	var running, peak atomic.Int32
	release := make(chan struct{})
	r := startRunner(t, jobs.RunnerConfig{Workers: 10}, nil, &worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, func(ctx context.Context, s Send) error {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-release
			running.Add(-1)
			return nil
		}, jobs.Concurrency(2))
	}})
	for i := range 6 {
		if err := r.Enqueue(context.Background(), Send{Batch: i}, jobs.Group("campaigns.mailing", "g")); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return running.Load() == 2 })
	if c, _ := r.Progress(context.Background(), "campaigns.mailing", "g"); c.Running != 2 || c.Pending != 4 {
		t.Errorf("progress: %+v", c)
	}
	close(release)
	waitRunner(t, r)
	if p := peak.Load(); p != 2 {
		t.Errorf("at most %d ran at once, want 2", p)
	}
}

func TestRunnerRateLimit(t *testing.T) {
	clock := jobstest.NewClock(monday0855)
	got := newRuns()
	r := startRunner(t, jobs.RunnerConfig{}, clock, &worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, got.handle, jobs.Rate(3, time.Minute))
	}})
	for i := range 8 {
		if err := r.Enqueue(context.Background(), Send{Batch: i}, jobs.Group("campaigns.mailing", "g")); err != nil {
			t.Fatal(err)
		}
	}
	settled := func(want int) {
		t.Helper()
		waitFor(t, func() bool {
			c, _ := r.Progress(context.Background(), "campaigns.mailing", "g")
			return c.Done == want && c.Running == 0
		})
		time.Sleep(20 * time.Millisecond) // nothing else starts: the clock has not moved
		if n := got.count(); n != want {
			t.Fatalf("%d jobs ran, want %d", n, want)
		}
	}
	settled(3)
	clock.Advance(59 * time.Second)
	settled(3)
	clock.Advance(time.Second)
	settled(6)
	clock.Advance(time.Minute)
	waitRunner(t, r)
	settled(8)
}

func TestRunnerSchedules(t *testing.T) {
	clock := jobstest.NewClock(monday0855)
	got := newRuns()
	r := startRunner(t, jobs.RunnerConfig{}, clock, &worker{"newsletter", func(reg *jobs.Registry) {
		jobs.On(reg, got.handle)
		jobs.Every(reg, "weekly", "0 9 * * MON", "Europe/Moscow", Send{Campaign: 7})
	}})
	waitRunner(t, r)
	if got.count() != 0 {
		t.Fatal("fired before its time")
	}
	tick := monday0855.Add(5 * time.Minute) // 09:00 in Moscow
	clock.Set(tick)
	waitRunner(t, r)
	if got.count() != 1 || !got.got[0].RunAt.Equal(tick) || got.jobs[0].Campaign != 7 {
		t.Fatalf("at the tick: %+v %+v", got.got, got.jobs)
	}
	// Three weeks at once — two ticks missed: the latest runs, once.
	clock.Advance(3*7*24*time.Hour + time.Hour)
	waitRunner(t, r)
	if got.count() != 2 || !got.got[1].RunAt.Equal(tick.Add(3*7*24*time.Hour)) {
		t.Fatalf("after three weeks: %+v", got.got)
	}
}

func TestRunnerStopWaitsForRunningJobsAndRefusesNewOnes(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool
	r := jobs.NewRunner(jobs.RunnerConfig{})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second}, gosei.WithLogger(logger.Discard()))
	app.Use(&worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, func(ctx context.Context, s Send) error {
			close(started)
			<-release
			finished.Store(true)
			return nil
		})
	}}, r)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	app.OnStart("enqueue", func(context.Context) error { return r.Enqueue(context.Background(), Send{}) })
	go func() { done <- app.Run(ctx) }()
	<-started
	cancel()
	time.Sleep(20 * time.Millisecond)
	if err := r.Enqueue(context.Background(), Send{}); !errors.Is(err, jobs.ErrStopped) {
		t.Errorf("Enqueue while stopping: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !finished.Load() {
		t.Error("Stop returned before the running job finished")
	}
}

func TestRunnerStopCancelsJobsAtTheDeadline(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan error, 1)
	r := jobs.NewRunner(jobs.RunnerConfig{})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 50 * time.Millisecond}, gosei.WithLogger(logger.Discard()))
	app.Use(&worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, func(ctx context.Context, s Send) error {
			close(started)
			<-ctx.Done()
			cancelled <- ctx.Err()
			return ctx.Err()
		})
	}}, r)
	app.OnStart("enqueue", func(context.Context) error { return r.Enqueue(context.Background(), Send{}) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	<-started
	cancel()
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "still running at the shutdown deadline") {
		t.Errorf("Run: %v", err)
	}
	if err := <-cancelled; !errors.Is(err, context.Canceled) {
		t.Errorf("the handler's context: %v", err)
	}
}

func TestRunnerTimeout(t *testing.T) {
	errs := make(chan error, 1)
	r := startRunner(t, jobs.RunnerConfig{MaxAttempts: 1}, nil, &worker{"campaigns", func(reg *jobs.Registry) {
		jobs.On(reg, func(ctx context.Context, s Send) error {
			<-ctx.Done()
			errs <- ctx.Err()
			return ctx.Err()
		}, jobs.Timeout(10*time.Millisecond))
	}})
	if err := r.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the handler's context: %v", err)
	}
	waitRunnerParked(t, r)
}

func startSuiteRunner(t *testing.T, clock jobs.Clock, modules ...gosei.Module) jobstest.Implementation {
	return startRunner(t, jobs.RunnerConfig{}, clock, modules...)
}

func TestRunnerFailures(t *testing.T) { jobstest.RunFailureTests(t, startSuiteRunner) }

func TestRunnerCancelByKey(t *testing.T) { jobstest.RunCancelTests(t, startSuiteRunner) }

func TestRunnerGroups(t *testing.T) { jobstest.RunGroupTests(t, startSuiteRunner) }

func TestRunnerDynamicSchedules(t *testing.T) { jobstest.RunScheduleTests(t, startSuiteRunner) }
