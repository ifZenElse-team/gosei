package jobstest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/jobs"
)

// Garbled is Message as another version of the application has it: N is a
// text, so its payload does not decode into Message.
type Garbled struct {
	N string `json:"n"`
}

// JobName implements jobs.Job.
func (Garbled) JobName() string { return "campaigns.message" }

// RunFailureTests runs what a failure does in every implementation: a
// permanent one (gosei.Permanent) parks the job at once, any other is
// retried.
func RunFailureTests(t *testing.T, start Start) {
	ctx := context.Background()

	t.Run("APermanentFailureIsParkedAtOnce", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 1, Fail: 3, As: "permanent"}, jobs.Group(mailing, "g")))
		must(t, impl.SealGroup(ctx, mailing, "g"))
		if c := quiet(t, impl, m, "g", 1); c != (jobs.Counts{Failed: 1}) {
			t.Fatalf("after the first attempt: %+v, want it parked", c)
		}
		settleParked(t, impl)
		if m.ended("g") != 1 || m.lastEnd(t, "g") != (jobs.Counts{Failed: 1}) {
			t.Errorf("the group ended %d times", m.ended("g"))
		}
		clock.Advance(time.Hour)
		settleParked(t, impl)
		if n := m.ran(1); n != 1 {
			t.Errorf("%d attempts, want 1", n)
		}
	})

	t.Run("WaitSaysWhatIsParked", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 100}))
		settle(t, impl)
		must(t, impl.Enqueue(ctx, Message{N: 1, Fail: 3, As: "permanent"}))
		if got, want := settleParked(t, impl), ", attempt 1: permanent: send: attempt 1 of message 1 fails"; !strings.Contains(got, "\n  campaigns.message ") || !strings.HasSuffix(got, want) {
			t.Errorf("Wait says %q, want the job and %q", got, want)
		}
		for n := 2; n <= 7; n++ {
			must(t, impl.Enqueue(ctx, Message{N: n, Fail: 3, As: "permanent"}))
		}
		if got := settleParked(t, impl); strings.Count(got, "campaigns.message ") != 5 || !strings.HasSuffix(got, "\n  and 2 more") {
			t.Errorf("Wait with 7 parked jobs says %q", got)
		}
	})

	t.Run("APayloadThatDoesNotDecodeIsParkedAtOnce", func(t *testing.T) {
		m := newSuiteModule()
		impl := start(t, NewClock(suiteStart), m)
		must(t, impl.Enqueue(ctx, Garbled{N: "seven"}, jobs.Group(mailing, "g")))
		eventually(t, impl, "g", jobs.Counts{Failed: 1})
		if n := m.started(); n != 0 {
			t.Errorf("the handler got it %d times", n)
		}
	})

	t.Run("AnyOtherFailureIsRetried", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 1, Fail: 1}, jobs.Group(mailing, "g")))
		must(t, impl.Enqueue(ctx, Message{N: 2, Fail: 1, As: "retryable"}, jobs.Group(mailing, "g")))
		if c := quiet(t, impl, m, "g", 2); c != (jobs.Counts{Retrying: 2}) {
			t.Fatalf("after the first attempts: %+v, want both to be retried", c)
		}
		drain(t, impl, clock, m, "g")
		if c := progress(t, impl, "g"); c != (jobs.Counts{Done: 2}) {
			t.Errorf("at the end: %+v", c)
		}
	})
}

// RunCancelTests runs the cancellation of a job by its uniqueness key
// (jobs.Canceler) as every implementation has it.
func RunCancelTests(t *testing.T, start Start) {
	ctx := context.Background()
	const kind = "campaigns.message"
	later := jobs.At(suiteStart.Add(time.Hour))

	t.Run("AWaitingJobIsCancelledForGood", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 1}, jobs.Unique("a"), later, jobs.Group(mailing, "g")))
		must(t, impl.Enqueue(ctx, Message{N: 2}, jobs.Unique("b"), later, jobs.Group(mailing, "g")))
		must(t, impl.Enqueue(ctx, Issue{Newsletter: 3}, jobs.Unique("a"), later)) // the key of another kind
		must(t, impl.Cancel(ctx, kind, "a"))
		must(t, impl.Cancel(ctx, kind, "a"))       // idempotent
		must(t, impl.Cancel(ctx, kind, "nothing")) // nor is a key nobody used an error
		if c := progress(t, impl, "g"); c != (jobs.Counts{Pending: 1, Cancelled: 1}) {
			t.Errorf("after the cancellation: %+v", c)
		}
		clock.Advance(2 * time.Hour)
		settle(t, impl)
		if runs, _ := m.issued(); m.ran(1) != 0 || m.ran(2) != 1 || len(runs) != 1 {
			t.Errorf("ran %d, %d and %d times; want 0, 1, 1", m.ran(1), m.ran(2), len(runs))
		}
	})

	t.Run("TheKeyIsFreeAgain", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		g := jobs.Group(mailing, "g")
		must(t, impl.Enqueue(ctx, Message{N: 1}, jobs.Unique("a"), later, g))
		must(t, impl.Cancel(ctx, kind, "a"))
		must(t, impl.Enqueue(ctx, Message{N: 2}, jobs.Unique("a"), later, g))
		must(t, impl.Enqueue(ctx, Message{N: 3}, jobs.Unique("a"), later, g)) // taken by the second
		clock.Advance(2 * time.Hour)
		settle(t, impl)
		if m.ran(1) != 0 || m.ran(2) != 1 || m.ran(3) != 0 {
			t.Errorf("ran %d, %d, %d times; want the second only", m.ran(1), m.ran(2), m.ran(3))
		}
		// So is the key of a job cancelled with its group.
		must(t, impl.Enqueue(ctx, Message{N: 5}, jobs.Unique("c"), jobs.After(time.Hour), jobs.Group(mailing, "h")))
		must(t, impl.CancelGroup(ctx, mailing, "h"))
		must(t, impl.Cancel(ctx, kind, "c"))
		must(t, impl.Enqueue(ctx, Message{N: 6}, jobs.Unique("c")))
		settle(t, impl)
		if m.ran(5) != 0 || m.ran(6) != 1 {
			t.Errorf("after the cancellation of a group: ran %d and %d times", m.ran(5), m.ran(6))
		}
		// Done keeps its key: there is nothing left to cancel.
		must(t, impl.Cancel(ctx, kind, "a"))
		must(t, impl.Enqueue(ctx, Message{N: 4}, jobs.Unique("a"), g))
		settle(t, impl)
		if m.ran(4) != 0 {
			t.Error("the cancellation freed the key of a job that is done")
		}
		if c := progress(t, impl, "g"); c != (jobs.Counts{Done: 1, Cancelled: 1}) {
			t.Errorf("at the end: %+v", c)
		}
	})

	t.Run("ARunningJobFinishes", func(t *testing.T) {
		m := newSuiteModule()
		impl := start(t, NewClock(suiteStart), m)
		must(t, impl.Enqueue(ctx, Message{N: 1, Block: true}, jobs.Unique("a"), jobs.Group(mailing, "g")))
		m.blocked(t)
		must(t, impl.Cancel(ctx, kind, "a"))
		if c := progress(t, impl, "g"); c != (jobs.Counts{Running: 1}) {
			t.Errorf("while it runs: %+v", c)
		}
		close(m.release)
		settle(t, impl)
		if c := progress(t, impl, "g"); c != (jobs.Counts{Done: 1}) {
			t.Errorf("at the end: %+v", c)
		}
	})

	t.Run("ARetryIsCancelledAndAParkedJobStays", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 1, Fail: 1}, jobs.Unique("a"), jobs.Group(mailing, "g")))
		must(t, impl.Enqueue(ctx, Message{N: 2, Fail: 1, As: "permanent"}, jobs.Unique("b"), jobs.Group(mailing, "g")))
		if c := quiet(t, impl, m, "g", 2); c != (jobs.Counts{Retrying: 1, Failed: 1}) {
			t.Fatalf("after the first attempts: %+v", c)
		}
		must(t, impl.Cancel(ctx, kind, "a"))
		must(t, impl.Cancel(ctx, kind, "b"))
		clock.Advance(time.Hour)
		settleParked(t, impl)
		if c := progress(t, impl, "g"); c != (jobs.Counts{Failed: 1, Cancelled: 1}) || m.ran(1) != 1 {
			t.Errorf("at the end: %+v, %d attempts", c, m.ran(1))
		}
	})

	t.Run("ItEndsTheGroupOfTheJob", func(t *testing.T) {
		clock := NewClock(suiteStart)
		m := newSuiteModule()
		impl := start(t, clock, m)
		must(t, impl.Enqueue(ctx, Message{N: 1}, jobs.Unique("a"), later, jobs.Group(mailing, "g")))
		must(t, impl.SealGroup(ctx, mailing, "g"))
		must(t, impl.PauseGroup(ctx, mailing, "g")) // waiting in a paused group is waiting
		must(t, impl.Cancel(ctx, kind, "a"))
		must(t, impl.Cancel(ctx, kind, "a"))
		must(t, impl.ResumeGroup(ctx, mailing, "g"))
		clock.Advance(2 * time.Hour)
		settle(t, impl)
		if m.ran(1) != 0 || m.ended("g") != 1 || m.lastEnd(t, "g") != (jobs.Counts{Cancelled: 1}) {
			t.Errorf("ran %d times, the group ended %d times", m.ran(1), m.ended("g"))
		}
	})

	t.Run("WhatIsRefused", func(t *testing.T) {
		impl := start(t, NewClock(suiteStart), newSuiteModule())
		if err := impl.Cancel(ctx, kind, ""); err == nil || !strings.Contains(err.Error(), "key") {
			t.Errorf("an empty key: %v", err)
		}
		if err := impl.Cancel(ctx, "campaigns.mesage", "a"); err == nil || !strings.Contains(err.Error(), `no module handles "campaigns.mesage"`) {
			t.Errorf("a kind nobody handles: %v", err)
		}
	})
}
