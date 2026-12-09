package jobstest_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

type Send struct{ Campaign int64 }

func (Send) JobName() string { return "campaigns.send" }

type Build struct{}

func (Build) JobName() string { return "newsletter.build" }

type broken struct{ F func() }

func (broken) JobName() string { return "campaigns.broken" }

func TestRecorderRecordsWhatWasEnqueued(t *testing.T) {
	var rec jobstest.Recorder
	var q jobs.Enqueuer = &rec
	ctx := context.Background()
	if err := q.Enqueue(ctx, Send{Campaign: 1}, jobs.Group("campaigns.mailing", "c1"), jobs.Unique("k")); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Build{}, jobs.After(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Send{Campaign: 2}, jobs.Group("campaigns.mailing", "c1")); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, broken{}); err == nil || !strings.Contains(err.Error(), "does not encode to JSON") {
		t.Errorf("an invalid job: %v", err)
	}
	if got := jobstest.Enqueued[Send](&rec); len(got) != 2 || got[0].Campaign != 1 || got[1].Campaign != 2 {
		t.Errorf("Enqueued[Send] = %+v", got)
	}
	calls := rec.Calls()
	if len(calls) != 3 || calls[0].Options.Unique != "k" || calls[0].Options.Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "c1"}) || calls[1].Options.After != time.Hour {
		t.Errorf("Calls = %+v", calls)
	}
	if c, err := rec.Progress(ctx, "campaigns.mailing", "c1"); err != nil || c.Pending != 2 {
		t.Errorf("Progress = %+v %v", c, err)
	}
	rec.Reset()
	if len(rec.Calls()) != 0 {
		t.Error("Reset kept calls")
	}
}

type campaigns struct{ seen map[string]int }

func (m *campaigns) Name() string { return "campaigns" }
func (m *campaigns) Jobs(r *jobs.Registry) {
	jobs.On(r, func(ctx context.Context, s Send) error {
		info, _ := jobs.InfoFrom(ctx)
		if s.Campaign == 0 {
			return errors.New("no campaign")
		}
		if s.Campaign < 0 {
			panic("negative")
		}
		m.seen[info.ID]++
		return nil
	})
}

func TestRunRunsTheHandlerSynchronously(t *testing.T) {
	m := &campaigns{seen: map[string]int{}}
	ctx := context.Background()
	if err := jobstest.Run(ctx, m, Send{Campaign: 42}); err != nil {
		t.Fatal(err)
	}
	if err := jobstest.Run(ctx, m, Send{}); err == nil || !strings.Contains(err.Error(), "no campaign") {
		t.Errorf("the error of the handler: %v", err)
	}
	var pe *gosei.PanicError
	if err := jobstest.Run(ctx, m, Send{Campaign: -1}); !errors.As(err, &pe) {
		t.Errorf("a panic: %v", err)
	}
	if err := jobstest.Run(ctx, m, Build{}); err == nil || !strings.Contains(err.Error(), `module "campaigns" does not handle "newsletter.build"`) {
		t.Errorf("a job the module does not handle: %v", err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := jobstest.RunWith(ctx, m, Send{Campaign: 7}, jobs.Info{ID: "4f6c2a8e-55d1-4c1e-9b7a-3d2f1e0a9c88", Attempt: attempt}); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.seen) != 2 || m.seen["4f6c2a8e-55d1-4c1e-9b7a-3d2f1e0a9c88"] != 2 {
		t.Errorf("seen %v; want the job of Run once under an ID of its own, the one of RunWith twice", m.seen)
	}
	for id := range m.seen {
		if !uuid.MatchString(id) {
			t.Errorf("Run gave the ID %q; want a UUID", id)
		}
	}
}

func TestRecorderSteersGroupsAndKeepsSchedules(t *testing.T) {
	var rec jobstest.Recorder
	ctx := context.Background()
	for i := range 2 {
		if err := rec.Enqueue(ctx, Send{Campaign: int64(i)}, jobs.Group("campaigns.mailing", "1")); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Enqueue(ctx, Send{}, jobs.Group("campaigns.mailing", "")); err == nil {
		t.Error("a group without a key")
	}
	if err := rec.PauseGroup(ctx, "campaigns.mailing", "1"); err != nil {
		t.Fatal(err)
	}
	if c, _ := rec.Progress(ctx, "campaigns.mailing", "1"); c != (jobs.Counts{Paused: 2}) {
		t.Errorf("paused: %+v", c)
	}
	_ = rec.SealGroup(ctx, "campaigns.mailing", "1")
	_ = rec.CancelGroup(ctx, "campaigns.mailing", "1")
	_ = rec.PauseGroup(ctx, "campaigns.mailing", "1")
	if s := rec.GroupState("campaigns.mailing", "1"); s != (jobstest.GroupState{Cancelled: true, Sealed: true}) {
		t.Errorf("state: %+v", s)
	}
	if c, _ := rec.Progress(ctx, "campaigns.mailing", "1"); c != (jobs.Counts{Cancelled: 2}) {
		t.Errorf("cancelled: %+v", c)
	}
	if err := rec.PauseGroup(ctx, "Bad", "1"); err == nil {
		t.Error("a bad kind")
	}

	if err := rec.Schedule(ctx, "campaigns.weekly-1", "0 9 * * MON", "UTC", Send{Campaign: 1}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Schedule(ctx, "weekly", "0 9 * * MON", "UTC", Send{}); err == nil {
		t.Error("a name outside the module of the job")
	}
	if got := rec.Schedules(); len(got) != 1 || got[0].Job != (Send{Campaign: 1}) || got[0].Spec != "0 9 * * MON" {
		t.Errorf("Schedules: %+v", got)
	}
	if info, err := rec.Scheduled(ctx, "campaigns.weekly-1"); err != nil || !info.Dynamic || info.Next.Weekday() != time.Monday {
		t.Errorf("Scheduled: %+v %v", info, err)
	}
	_ = rec.Unschedule(ctx, "campaigns.weekly-1")
	if _, err := rec.Scheduled(ctx, "campaigns.weekly-1"); !errors.Is(err, jobs.ErrNoSchedule) {
		t.Errorf("after Unschedule: %v", err)
	}
}

type mailings struct{ got []jobs.GroupDone }

func (m *mailings) Name() string { return "campaigns" }
func (m *mailings) Jobs(r *jobs.Registry) {
	jobs.OnGroupDone(r, "campaigns.mailing", func(ctx context.Context, d jobs.GroupDone) error {
		if info, ok := jobs.InfoFrom(ctx); !ok || info.Kind != "campaigns.mailing:done" || info.Attempt != 1 {
			return fmt.Errorf("info %+v", info)
		}
		m.got = append(m.got, d)
		return nil
	})
}

func TestRunGroupDoneRunsTheEndOfAGroup(t *testing.T) {
	m := &mailings{}
	done := jobs.GroupDone{Group: jobs.GroupID{Kind: "campaigns.mailing", Key: "42"}, Counts: jobs.Counts{Done: 3, Failed: 1}}
	if err := jobstest.RunGroupDone(context.Background(), m, done); err != nil {
		t.Fatal(err)
	}
	if len(m.got) != 1 || m.got[0] != done {
		t.Errorf("got %+v", m.got)
	}
	other := jobs.GroupDone{Group: jobs.GroupID{Kind: "imports.chunk", Key: "1"}}
	if err := jobstest.RunGroupDone(context.Background(), m, other); err == nil || !strings.Contains(err.Error(), `does not handle the end of groups of kind "imports.chunk"`) {
		t.Errorf("another kind: %v", err)
	}
}

func TestClockMovesOnlyWhenTold(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := jobstest.NewClock(t0)
	if !c.Now().Equal(t0) {
		t.Fatal(c.Now())
	}
	now := c.WakeAt(t0)
	past := c.WakeAt(t0.Add(-time.Hour))
	soon := c.WakeAt(t0.Add(time.Minute))
	later := c.WakeAt(t0.Add(time.Hour))
	for _, ch := range []<-chan time.Time{now, past} {
		select {
		case <-ch:
		default:
			t.Error("a wake-up at or before now did not fire at once")
		}
	}
	c.Advance(30 * time.Second)
	select {
	case <-soon:
		t.Error("fired early")
	default:
	}
	c.Advance(30 * time.Second)
	if got := <-soon; !got.Equal(t0.Add(time.Minute)) {
		t.Errorf("fired with %s", got)
	}
	c.Set(t0.Add(2 * time.Hour))
	<-later
	defer func() {
		if recover() == nil {
			t.Error("moving the clock back did not panic")
		}
	}()
	c.Set(t0)
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
