package jobstest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/jobs"
)

// Implementation is what the suites of this package need of an
// implementation of jobs: the in-memory runner, the queue of the data
// module.
type Implementation interface {
	jobs.Enqueuer
	jobs.Canceler
	jobs.Tracker
	jobs.Groups
	jobs.Scheduler
	// Wait returns when nothing is running, due or waiting for a retry:
	// jobs.ErrParked when a job is parked, nil otherwise.
	Wait(ctx context.Context) error
}

// Start starts an application of the modules and an implementation that
// reads the time from clock, stopped when the test ends, and returns the
// implementation. Each call is a new application on new, empty storage.
type Start func(t *testing.T, clock jobs.Clock, modules ...gosei.Module) Implementation

// The kinds the suites use.
const (
	mailing = "campaigns.mailing"
	audit   = "audits.batch"
)

// Message is the job of the suites: one message of a campaign.
type Message struct {
	N int `json:"n"`
	// Fail makes the attempts up to this one fail.
	Fail int `json:"fail"`
	// As says how they fail: "permanent" with gosei.Permanent, "retryable"
	// with gosei.Retryable around it, "" with a plain error.
	As string `json:"as"`
	// Block makes the first attempt wait for the test.
	Block bool `json:"block"`
}

// JobName implements jobs.Job.
func (Message) JobName() string { return "campaigns.message" }

// Issue is the job of the dynamic schedules of the suites.
type Issue struct {
	Newsletter int `json:"newsletter"`
}

// JobName implements jobs.Job.
func (Issue) JobName() string { return "newsletters.issue" }

// suiteModule handles Message, Issue and the end of mailings, and
// records what ran.
type suiteModule struct {
	mu       sync.Mutex
	attempts map[int]int        // Message.N → attempts
	issues   []jobs.Info        // the runs of Issue
	payloads []Issue            // their jobs
	done     []jobs.GroupDone   // the ends of groups
	release  chan struct{}      // what a blocked attempt waits for
	running  chan int           // a blocked attempt started
	ends     map[string]int     // group key → ends handled
	infos    map[int]*jobs.Info // Message.N → the latest attempt
}

func newSuiteModule() *suiteModule {
	return &suiteModule{
		attempts: map[int]int{}, ends: map[string]int{}, infos: map[int]*jobs.Info{},
		release: make(chan struct{}), running: make(chan int, 100),
	}
}

func (m *suiteModule) Name() string { return "campaigns" }

func (m *suiteModule) Jobs(r *jobs.Registry) {
	jobs.On(r, m.message, jobs.MaxAttempts(3))
	jobs.On(r, m.issue)
	jobs.OnGroupDone(r, mailing, func(ctx context.Context, d jobs.GroupDone) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.done = append(m.done, d)
		m.ends[d.Group.Key]++
		return nil
	})
}

func (m *suiteModule) message(ctx context.Context, j Message) error {
	info, _ := jobs.InfoFrom(ctx)
	m.mu.Lock()
	m.attempts[j.N]++
	m.infos[j.N] = &info
	m.mu.Unlock()
	if j.Block && info.Attempt == 1 {
		m.running <- j.N
		<-m.release
	}
	if info.Attempt > j.Fail {
		return nil
	}
	err := fmt.Errorf("attempt %d of message %d fails", info.Attempt, j.N)
	switch j.As {
	case "permanent":
		return fmt.Errorf("send: %w", gosei.Permanent(err))
	case "retryable":
		return gosei.Retryable(fmt.Errorf("send: %w", gosei.Permanent(err)))
	}
	return err
}

func (m *suiteModule) issue(ctx context.Context, j Issue) error {
	info, _ := jobs.InfoFrom(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.issues = append(m.issues, info)
	m.payloads = append(m.payloads, j)
	return nil
}

// issued returns the runs of Issue and their jobs.
func (m *suiteModule) issued() ([]jobs.Info, []Issue) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]jobs.Info(nil), m.issues...), append([]Issue(nil), m.payloads...)
}

// started returns how many attempts of messages started.
func (m *suiteModule) started() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, a := range m.attempts {
		n += a
	}
	return n
}

func (m *suiteModule) ran(n int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attempts[n]
}

func (m *suiteModule) ended(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ends[key]
}

func (m *suiteModule) lastEnd(t *testing.T, key string) jobs.Counts {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.done) - 1; i >= 0; i-- {
		if m.done[i].Group.Key == key {
			if m.done[i].Group.Kind != mailing {
				t.Errorf("the end of %+v", m.done[i].Group)
			}
			return m.done[i].Counts
		}
	}
	t.Fatalf("group %s did not end", key)
	return jobs.Counts{}
}

// the time the suites start at: a Monday, 08:55 in Moscow.
var suiteStart = time.Date(2026, 12, 14, 5, 55, 0, 0, time.UTC)

func settle(t *testing.T, impl Implementation) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := impl.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

// settleParked is settle where a job is parked: Wait says so.
func settleParked(t *testing.T, impl Implementation) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := impl.Wait(ctx)
	if !errors.Is(err, jobs.ErrParked) {
		t.Fatalf("Wait with a parked job: %v, want jobs.ErrParked", err)
	}
	return err.Error()
}

// The clock of a suite moves only when no attempt is under way: none
// running, none whose handler returned and whose outcome is not yet
// recorded. A move past the lease of such an attempt would let the
// durable queue take the job back — on a slow machine, not on a fast one.
// settle, eventually or quiet comes before every move.

// drain moves the clock past the backoff of every retry of the group key
// until none of its jobs is left to do.
func drain(t *testing.T, impl Implementation, clock *Clock, m *suiteModule, key string) {
	t.Helper()
	started := 0
	for range 10 {
		c := quiet(t, impl, m, key, started)
		if c.Retrying == 0 {
			if c.Failed > 0 {
				settleParked(t, impl)
			} else {
				settle(t, impl)
			}
			return
		}
		// Every retry falls due: each starts an attempt.
		started = m.started() + c.Retrying
		clock.Advance(11 * time.Minute)
	}
	t.Fatalf("group %s: retries left after ten moves of the clock", key)
}

// quiet waits until at least started attempts of messages have started
// and no job of the group key is pending or running — every attempt
// recorded —, and returns its progress.
func quiet(t *testing.T, impl Implementation, m *suiteModule, key string, started int) jobs.Counts {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		// The attempts first: one counted has been claimed, so the
		// progress read after it shows it running or recorded.
		n := m.started()
		c := progress(t, impl, key)
		if n >= started && c.Pending == 0 && c.Running == 0 {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("group %s: %d of %d attempts started, progress %+v", key, n, started, c)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func progress(t *testing.T, impl Implementation, key string) jobs.Counts {
	t.Helper()
	c, err := impl.Progress(context.Background(), mailing, key)
	must(t, err)
	return c
}

// eventually waits until the progress of a group is want: the durable
// queue cancels the rows of a cancelled group in the background.
func eventually(t *testing.T, impl Implementation, key string, want jobs.Counts) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		c := progress(t, impl, key)
		if c == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("progress of %s: %+v, want %+v", key, c, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (m *suiteModule) blocked(t *testing.T) int {
	t.Helper()
	select {
	case n := <-m.running:
		return n
	case <-time.After(20 * time.Second):
		t.Fatal("no attempt started within 20s")
		return 0
	}
}

// RunGroupTests runs the behaviour of groups every implementation has:
// pause, resume, cancel, seal and the end of a group, with the progress
// staying right throughout.
func RunGroupTests(t *testing.T, start Start) {
	ctx := context.Background()
	retry := 11 * time.Minute // past the longest backoff of either implementation

	t.Run("PauseKeepsWaitingJobsUntilResume", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		// Paused before anything is enqueued: what comes later waits.
		must(t, impl.PauseGroup(ctx, mailing, "early"))
		for n := range 3 {
			must(t, impl.Enqueue(ctx, Message{N: n}, jobs.Group(mailing, "early")))
		}
		// Due later, paused before it is due.
		for n := 10; n < 12; n++ {
			must(t, impl.Enqueue(ctx, Message{N: n}, jobs.Group(mailing, "late"), jobs.At(suiteStart.Add(time.Minute))))
		}
		must(t, impl.Enqueue(ctx, Message{N: 20}, jobs.Group(mailing, "other")))
		must(t, impl.PauseGroup(ctx, mailing, "late"))
		must(t, impl.PauseGroup(ctx, mailing, "late")) // idempotent
		settle(t, impl)
		clock.Advance(time.Minute)
		settle(t, impl)
		if m.ran(0)+m.ran(1)+m.ran(2)+m.ran(10)+m.ran(11) != 0 || m.ran(20) != 1 {
			t.Fatalf("jobs of paused groups ran: %d %d %d %d %d", m.ran(0), m.ran(1), m.ran(2), m.ran(10), m.ran(11))
		}
		if c := progress(t, impl, "early"); c != (jobs.Counts{Paused: 3}) {
			t.Errorf("a paused group: %+v", c)
		}
		if c := progress(t, impl, "late"); c != (jobs.Counts{Paused: 2}) {
			t.Errorf("a group paused before its jobs were due: %+v", c)
		}
		must(t, impl.ResumeGroup(ctx, mailing, "early"))
		must(t, impl.ResumeGroup(ctx, mailing, "late"))
		must(t, impl.ResumeGroup(ctx, mailing, "late"))
		settle(t, impl)
		for _, n := range []int{0, 1, 2, 10, 11} {
			if m.ran(n) != 1 {
				t.Errorf("message %d ran %d times after the resume", n, m.ran(n))
			}
		}
		if c := progress(t, impl, "early"); c != (jobs.Counts{Done: 3}) {
			t.Errorf("after the resume: %+v", c)
		}
	})

	t.Run("ARunningJobFinishesAndAFailureWaitsForTheResume", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 1, Block: true, Fail: 1}, jobs.Group(mailing, "g")))
		must(t, impl.Enqueue(ctx, Message{N: 2, Block: true}, jobs.Group(mailing, "g")))
		m.blocked(t)
		m.blocked(t)
		if c := progress(t, impl, "g"); c != (jobs.Counts{Running: 2}) {
			t.Fatalf("running: %+v", c)
		}
		must(t, impl.PauseGroup(ctx, mailing, "g"))
		close(m.release) // both attempts finish: one done, one failed
		// Both recorded, before the clock moves.
		eventually(t, impl, "g", jobs.Counts{Paused: 1, Done: 1})
		clock.Advance(retry)
		settle(t, impl)
		if m.ran(1) != 1 {
			t.Fatalf("a failed job of a paused group was retried: %d attempts", m.ran(1))
		}
		// The retry fell due while the group was paused: it runs at once.
		// The clock stands still until it is recorded.
		must(t, impl.ResumeGroup(ctx, mailing, "g"))
		settle(t, impl)
		if m.ran(1) != 2 {
			t.Errorf("after the resume: %d attempts, want 2", m.ran(1))
		}
		if c := progress(t, impl, "g"); c != (jobs.Counts{Done: 2}) {
			t.Errorf("at the end: %+v", c)
		}
	})

	t.Run("CancelCancelsTheWaitingJobsForGood", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		// A parked job stays failed.
		must(t, impl.Enqueue(ctx, Message{N: 50, Fail: 3}, jobs.Group(mailing, "parked")))
		drain(t, impl, clock, m, "parked")
		if c := progress(t, impl, "parked"); c != (jobs.Counts{Failed: 1}) {
			t.Fatalf("parked: %+v", c)
		}
		must(t, impl.CancelGroup(ctx, mailing, "parked"))
		if c := progress(t, impl, "parked"); c != (jobs.Counts{Failed: 1}) {
			t.Errorf("a parked job of a cancelled group: %+v", c)
		}

		g := jobs.Group(mailing, "g")
		must(t, impl.Enqueue(ctx, Message{N: 1, Block: true, Fail: 1}, g))
		m.blocked(t)
		for n := 2; n < 5; n++ {
			must(t, impl.Enqueue(ctx, Message{N: n}, g, jobs.At(clock.Now().Add(time.Hour))))
		}
		must(t, impl.CancelGroup(ctx, mailing, "g"))
		if c := progress(t, impl, "g"); c != (jobs.Counts{Running: 1, Cancelled: 3}) {
			t.Errorf("at once after the cancellation: %+v", c)
		}
		close(m.release) // the running attempt fails: cancelled, not retried
		eventually(t, impl, "g", jobs.Counts{Cancelled: 4})
		must(t, impl.Enqueue(ctx, Message{N: 6}, g))
		must(t, impl.ResumeGroup(ctx, mailing, "g")) // stays cancelled
		must(t, impl.PauseGroup(ctx, mailing, "g"))
		must(t, impl.CancelGroup(ctx, mailing, "g"))
		clock.Advance(2 * time.Hour)
		settleParked(t, impl)
		for n := 2; n <= 6; n++ {
			if m.ran(n) != 0 {
				t.Errorf("message %d of a cancelled group ran", n)
			}
		}
		if m.ran(1) != 1 {
			t.Errorf("the failed attempt was retried: %d attempts", m.ran(1))
		}
		eventually(t, impl, "g", jobs.Counts{Cancelled: 5})
	})

	t.Run("ASealedGroupEndsOnceWhenEveryJobIsFinal", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		g := jobs.Group(mailing, "g")
		must(t, impl.EnqueueMany(ctx, []jobs.Item{
			{Job: Message{N: 1}, Options: []jobs.Option{g}},
			{Job: Message{N: 2, Fail: 1}, Options: []jobs.Option{g}},
			{Job: Message{N: 3, Fail: 3}, Options: []jobs.Option{g}},
		}))
		drain(t, impl, clock, m, "g")
		if m.ended("g") != 0 {
			t.Fatal("a group that is not sealed ended")
		}
		must(t, impl.SealGroup(ctx, mailing, "g"))
		settleParked(t, impl)
		must(t, impl.SealGroup(ctx, mailing, "g")) // idempotent
		settleParked(t, impl)
		if n := m.ended("g"); n != 1 {
			t.Fatalf("the group ended %d times, want 1", n)
		}
		if c := m.lastEnd(t, "g"); c != (jobs.Counts{Done: 2, Failed: 1}) {
			t.Errorf("the counts of the end: %+v", c)
		}

		// Sealed first: it ends when its last job is final.
		h := jobs.Group(mailing, "h")
		must(t, impl.Enqueue(ctx, Message{N: 10, Block: true}, h))
		must(t, impl.Enqueue(ctx, Message{N: 11}, h))
		m.blocked(t)
		must(t, impl.SealGroup(ctx, mailing, "h"))
		eventually(t, impl, "h", jobs.Counts{Running: 1, Done: 1})
		if m.ended("h") != 0 {
			t.Fatal("ended while a job was running")
		}
		close(m.release)
		settleParked(t, impl)
		if n := m.ended("h"); n != 1 {
			t.Fatalf("ended %d times, want 1", n)
		}
		// A job enqueued into an ended group opens it again.
		must(t, impl.Enqueue(ctx, Message{N: 12}, h))
		settleParked(t, impl)
		if n := m.ended("h"); n != 2 {
			t.Errorf("after a late job: ended %d times, want 2", n)
		}
		if c := m.lastEnd(t, "h"); c != (jobs.Counts{Done: 3}) {
			t.Errorf("the second end: %+v", c)
		}

		// An empty group ends when it is sealed.
		must(t, impl.SealGroup(ctx, mailing, "empty"))
		settleParked(t, impl)
		if m.ended("empty") != 1 || m.lastEnd(t, "empty") != (jobs.Counts{}) {
			t.Errorf("an empty group: %d ends", m.ended("empty"))
		}
		// A group of a kind nobody handles the end of ends silently.
		must(t, impl.Enqueue(ctx, Message{N: 13}, jobs.Group(audit, "a")))
		must(t, impl.SealGroup(ctx, audit, "a"))
		settleParked(t, impl)
	})

	t.Run("EndsAfterAPauseAndAfterACancellation", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.PauseGroup(ctx, mailing, "p"))
		for n := range 4 {
			must(t, impl.Enqueue(ctx, Message{N: n}, jobs.Group(mailing, "p")))
		}
		must(t, impl.SealGroup(ctx, mailing, "p"))
		settle(t, impl)
		if m.ended("p") != 0 {
			t.Fatal("a paused group with waiting jobs ended")
		}
		must(t, impl.ResumeGroup(ctx, mailing, "p"))
		settle(t, impl)
		if m.ended("p") != 1 || m.lastEnd(t, "p") != (jobs.Counts{Done: 4}) {
			t.Errorf("after the resume: %d ends", m.ended("p"))
		}

		for n := 10; n < 13; n++ {
			must(t, impl.Enqueue(ctx, Message{N: n}, jobs.Group(mailing, "c"), jobs.At(suiteStart.Add(time.Hour))))
		}
		must(t, impl.SealGroup(ctx, mailing, "c"))
		must(t, impl.CancelGroup(ctx, mailing, "c"))
		eventually(t, impl, "c", jobs.Counts{Cancelled: 3})
		settle(t, impl)
		if m.ended("c") != 1 || m.lastEnd(t, "c") != (jobs.Counts{Cancelled: 3}) {
			t.Errorf("a cancelled group: %d ends", m.ended("c"))
		}
	})

	t.Run("GroupsAreValidAndApart", func(t *testing.T) {
		m := newSuiteModule()
		impl := start(t, NewClock(suiteStart), m)
		must(t, impl.Enqueue(ctx, Message{N: 1}, jobs.Group(mailing, "1")))
		must(t, impl.Enqueue(ctx, Message{N: 2}, jobs.Group(audit, "1")))
		settle(t, impl)
		if c := progress(t, impl, "1"); c != (jobs.Counts{Done: 1}) {
			t.Errorf("one key in two kinds of groups: %+v", c)
		}
		if c := progress(t, impl, "nobody"); c != (jobs.Counts{}) {
			t.Errorf("an unknown group: %+v", c)
		}
		for _, bad := range []jobs.Option{jobs.Group("Campaigns Mailing", "1"), jobs.Group(mailing, "")} {
			if err := impl.Enqueue(ctx, Message{}, bad); err == nil {
				t.Errorf("enqueued into %+v", jobs.NewOptions(bad).Group)
			}
		}
		if err := impl.PauseGroup(ctx, "bad kind", "1"); err == nil || !strings.Contains(err.Error(), "not a name") {
			t.Errorf("paused a bad kind: %v", err)
		}
	})
}

// RunScheduleTests runs the behaviour of dynamic schedules every
// implementation has.
func RunScheduleTests(t *testing.T, start Start) {
	ctx := context.Background()
	moscow, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	nine := time.Date(2026, 12, 14, 9, 0, 0, 0, moscow)
	week := 7 * 24 * time.Hour

	t.Run("ADynamicScheduleFiresAtItsTicks", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Schedule(ctx, "newsletters.weekly-1", "0 9 * * MON", "Europe/Moscow", Issue{Newsletter: 1}))
		info, err := impl.Scheduled(ctx, "newsletters.weekly-1")
		must(t, err)
		if !info.Dynamic || info.Kind != "newsletters.issue" || !info.Next.Equal(nine) || !info.Last.IsZero() || info.Spec != "0 9 * * MON" || info.Zone != "Europe/Moscow" {
			t.Errorf("Scheduled: %+v", info)
		}
		settle(t, impl)
		if runs, _ := m.issued(); len(runs) != 0 {
			t.Fatal("fired before its time")
		}
		clock.Set(nine.UTC())
		settle(t, impl)
		if runs, issues := m.issued(); len(runs) != 1 || !runs[0].RunAt.Equal(nine) || issues[0].Newsletter != 1 {
			t.Fatalf("at the tick: %+v", runs)
		}
		info, err = impl.Scheduled(ctx, "newsletters.weekly-1")
		must(t, err)
		if !info.Last.Equal(nine) || !info.Next.Equal(nine.Add(week)) {
			t.Errorf("after the tick: %+v", info)
		}
		// Three weeks at once: the latest missed tick, once.
		clock.Advance(3*week + time.Hour)
		settle(t, impl)
		if runs, _ := m.issued(); len(runs) != 2 || !runs[1].RunAt.Equal(nine.Add(3*week)) {
			t.Errorf("after three weeks: %+v", runs)
		}
	})

	t.Run("AChangeAndADeletion", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Schedule(ctx, "newsletters.n-1", "0 9 * * MON", "Europe/Moscow", Issue{Newsletter: 1}))
		// Another job, the same time: the next tick is the same and
		// enqueues the new job.
		must(t, impl.Schedule(ctx, "newsletters.n-1", "0 9 * * MON", "Europe/Moscow", Issue{Newsletter: 2}))
		info, err := impl.Scheduled(ctx, "newsletters.n-1")
		must(t, err)
		if !info.Next.Equal(nine) {
			t.Errorf("a change of the job moved the tick: %+v", info)
		}
		clock.Set(nine.UTC())
		settle(t, impl)
		if _, issues := m.issued(); len(issues) != 1 || issues[0].Newsletter != 2 {
			t.Fatalf("after a change of the job: %+v", issues)
		}
		// Another time: the first tick of the new expression after now.
		must(t, impl.Schedule(ctx, "newsletters.n-1", "30 18 * * *", "UTC", Issue{Newsletter: 2}))
		info, err = impl.Scheduled(ctx, "newsletters.n-1")
		must(t, err)
		if want := time.Date(2026, 12, 14, 18, 30, 0, 0, time.UTC); !info.Next.Equal(want) || !info.Last.Equal(nine) {
			t.Errorf("after a change of the time: %+v, want next %s", info, want)
		}
		must(t, impl.Unschedule(ctx, "newsletters.n-1"))
		must(t, impl.Unschedule(ctx, "newsletters.n-1"))
		if _, err := impl.Scheduled(ctx, "newsletters.n-1"); !errors.Is(err, jobs.ErrNoSchedule) {
			t.Errorf("a deleted schedule: %v", err)
		}
		clock.Advance(week)
		settle(t, impl)
		if _, issues := m.issued(); len(issues) != 1 {
			t.Errorf("a deleted schedule fired: %+v", issues)
		}
	})

	t.Run("WhatIsRefused", func(t *testing.T) {
		impl := start(t, NewClock(suiteStart), newSuiteModule())
		for _, tc := range []struct {
			name, spec, zone string
			job              jobs.Job
			want             string
		}{
			{"weekly", "0 9 * * MON", "UTC", Issue{}, `starts with "newsletters."`},
			{"campaigns.weekly", "0 9 * * MON", "UTC", Issue{}, `starts with "newsletters."`},
			{"newsletters:weekly", "0 9 * * MON", "UTC", Issue{}, `starts with "newsletters."`},
			{"newsletters.weekly", "0 25 * * *", "UTC", Issue{}, "hour"},
			{"newsletters.weekly", "0 9 * * MON", "", Issue{}, "no time zone"},
			{"newsletters.weekly", "0 9 * * MON", "Mars/Olympus", Issue{}, "unknown time zone"},
			{"billing.weekly", "0 9 * * MON", "UTC", unhandled{}, `no module handles "billing.charge"`},
		} {
			err := impl.Schedule(ctx, tc.name, tc.spec, tc.zone, tc.job)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Schedule(%q, %q, %q): %v, want %q", tc.name, tc.spec, tc.zone, err, tc.want)
			}
		}
		if _, err := impl.Scheduled(ctx, "newsletters.nothing"); !errors.Is(err, jobs.ErrNoSchedule) {
			t.Errorf("an unknown schedule: %v", err)
		}
	})
}

type unhandled struct{}

func (unhandled) JobName() string { return "billing.charge" }
