package jobs_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/jobs"
)

// Send is the job of the tests, as a module would declare it.
type Send struct {
	Campaign int64
	Batch    int
}

func (Send) JobName() string { return "campaigns.send" }

// Build is a second job.
type Build struct{ Week string }

func (Build) JobName() string { return "newsletter.build" }

type badName struct{}

func (badName) JobName() string { return "Campaigns Send" }

type unencodable struct{ F func() }

func (unencodable) JobName() string { return "campaigns.broken" }

// worker is a module that registers with the given function.
type worker struct {
	name     string
	register func(r *jobs.Registry)
}

func (m *worker) Name() string          { return m.name }
func (m *worker) Jobs(r *jobs.Registry) { m.register(r) }

func ok(context.Context, Send) error { return nil }

func TestRegistrationErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		modules []gosei.Module
		want    string
	}{
		{"twice in a module", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.On(r, ok)
		}}}, `module "campaigns" handles "campaigns.send" twice`},
		{"in two modules", []gosei.Module{
			&worker{"campaigns", func(r *jobs.Registry) { jobs.On(r, ok) }},
			&worker{"mailer", func(r *jobs.Registry) { jobs.On(r, ok) }},
		}, `"campaigns.send" is handled by module "campaigns" and by module "mailer"`},
		{"a pointer", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, func(context.Context, *Send) error { return nil })
		}}}, "handle the value type of the job, jobs_test.Send"},
		{"an interface", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, func(context.Context, jobs.Job) error { return nil })
		}}}, "handles the interface jobs.Job"},
		{"a nil handler", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On[Send](r, nil)
		}}}, "with a nil handler"},
		{"a bad name", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, func(context.Context, badName) error { return nil })
		}}}, `has the name "Campaigns Send"; a job name is lower-case words`},
		{"a bad setting", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok, jobs.Rate(10, 0))
		}}}, "Rate(10, 0s) needs a positive number and a positive period"},
		{"negative attempts", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok, jobs.MaxAttempts(-1))
		}}}, "MaxAttempts(-1) must be positive"},
		{"negative concurrency", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok, jobs.Concurrency(-2))
		}}}, "Concurrency(-2) must be positive"},
		{"a bad cron", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.Every(r, "nightly", "0 25 * * *", "UTC", Send{})
		}}}, `schedule "campaigns:nightly": cron "0 25 * * *": the hour field has 25`},
		{"no zone", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.Every(r, "nightly", "@daily", "", Send{})
		}}}, `schedule "campaigns:nightly" has no time zone`},
		{"the zone of the server", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.Every(r, "nightly", "@daily", "Local", Send{})
		}}}, `schedule "campaigns:nightly" has no time zone ("Local")`},
		{"a bad zone", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.Every(r, "nightly", "@daily", "Mars/Olympus", Send{})
		}}}, `unknown time zone "Mars/Olympus"`},
		{"a bad schedule name", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.Every(r, "Nightly Run", "@daily", "UTC", Send{})
		}}}, `a schedule named "Nightly Run"`},
		{"a schedule twice", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.On(r, ok)
			jobs.Every(r, "nightly", "@daily", "UTC", Send{})
			jobs.Every(r, "nightly", "@hourly", "UTC", Send{})
		}}}, `two schedules named "nightly"`},
		{"a schedule of a job nobody handles", []gosei.Module{&worker{"newsletter", func(r *jobs.Registry) {
			jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", Build{})
		}}}, `schedule "newsletter:weekly" enqueues "newsletter.build", which no module handles`},
		{"a schedule of an invalid job", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.Every(r, "weekly", "@weekly", "UTC", unencodable{})
		}}}, "does not encode to JSON"},
		{"the end of a bad kind of groups", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.OnGroupDone(r, "Mailing", func(context.Context, jobs.GroupDone) error { return nil })
		}}}, `handles the end of groups of kind "Mailing"; a kind of groups is lower-case words`},
		{"the end of a group with a nil handler", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.OnGroupDone(r, "campaigns.mailing", nil)
		}}}, "with a nil handler"},
		{"the end of a kind of groups twice", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.OnGroupDone(r, "campaigns.mailing", func(context.Context, jobs.GroupDone) error { return nil })
			jobs.OnGroupDone(r, "campaigns.mailing", func(context.Context, jobs.GroupDone) error { return nil })
		}}}, `handles the end of groups of kind "campaigns.mailing" twice`},
		{"the end of a kind of groups in two modules", []gosei.Module{
			&worker{"campaigns", func(r *jobs.Registry) {
				jobs.OnGroupDone(r, "campaigns.mailing", func(context.Context, jobs.GroupDone) error { return nil })
			}},
			&worker{"delivery", func(r *jobs.Registry) {
				jobs.OnGroupDone(r, "campaigns.mailing", func(context.Context, jobs.GroupDone) error { return nil })
			}},
		}, `"campaigns.mailing:done" is handled by module "campaigns" and by module "delivery"`},
		{"the end of a group with a bad setting", []gosei.Module{&worker{"campaigns", func(r *jobs.Registry) {
			jobs.OnGroupDone(r, "campaigns.mailing", func(context.Context, jobs.GroupDone) error { return nil }, jobs.MaxAttempts(-1))
		}}}, "MaxAttempts(-1) must be positive"},
	} {
		_, _, err := jobs.Collect(tc.modules...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v; want %q", tc.name, err, tc.want)
		}
	}

	// A schedule may enqueue the job of another module.
	kinds, schedules, err := jobs.Collect(
		&worker{"campaigns", func(r *jobs.Registry) { jobs.On(r, ok, jobs.Concurrency(2), jobs.Rate(5, time.Second)) }},
		&worker{"newsletter", func(r *jobs.Registry) { jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", Send{Campaign: 1}) }},
	)
	if err != nil {
		t.Fatal(err)
	}
	{
		if len(kinds) != 1 || kinds[0].Module != "campaigns" || kinds[0].Concurrency != 2 || kinds[0].Rate != 5 || !kinds[0].Limited() {
			t.Errorf("kinds: %+v", kinds[0])
		}
		if len(schedules) != 1 || schedules[0].Name != "newsletter:weekly" || schedules[0].Kind != "campaigns.send" || string(schedules[0].Payload) != `{"Campaign":1,"Batch":0}` {
			t.Errorf("schedules: %+v", schedules[0])
		}
	}
}

func TestEncode(t *testing.T) {
	if _, _, err := jobs.Encode(nil); err == nil || !strings.Contains(err.Error(), "nil job") {
		t.Errorf("nil: %v", err)
	}
	if _, _, err := jobs.Encode(unencodable{}); err == nil || !strings.Contains(err.Error(), `"campaigns.broken" (jobs_test.unencodable) does not encode to JSON`) {
		t.Errorf("unencodable: %v", err)
	}
	name, payload, err := jobs.Encode(Send{Campaign: 42, Batch: 3})
	if err != nil || name != "campaigns.send" || string(payload) != `{"Campaign":42,"Batch":3}` {
		t.Errorf("Encode: %q %s %v", name, payload, err)
	}
}

func TestKindRunDecodesAndRecoversAPanic(t *testing.T) {
	var got jobs.Info
	var job Send
	kinds, _, err := jobs.Collect(&worker{"campaigns", func(r *jobs.Registry) {
		jobs.On(r, func(ctx context.Context, s Send) error {
			got, _ = jobs.InfoFrom(ctx)
			job = s
			if s.Batch < 0 {
				panic("negative batch")
			}
			return nil
		})
	}})
	if err != nil {
		t.Fatal(err)
	}
	k := kinds[0]
	if err := k.Run(context.Background(), jobs.Info{ID: "job-7", Kind: "campaigns.send", Attempt: 2}, []byte(`{"Campaign":42,"Batch":1}`)); err != nil {
		t.Fatal(err)
	}
	if got.ID != "job-7" || got.Attempt != 2 || job.Campaign != 42 {
		t.Errorf("info %+v, job %+v", got, job)
	}
	var pe *gosei.PanicError
	if err := k.Run(context.Background(), jobs.Info{}, []byte(`{"Batch":-1}`)); !errors.As(err, &pe) {
		t.Errorf("a panic: %v", err)
	}
	if err := k.Run(context.Background(), jobs.Info{}, []byte(`[1]`)); err == nil || !strings.Contains(err.Error(), "does not decode into jobs_test.Send") {
		t.Errorf("a payload of another shape: %v", err)
	}
	if _, ok := jobs.InfoFrom(context.Background()); ok {
		t.Error("InfoFrom outside a handler")
	}
}

func TestAllowanceIsASlidingWindow(t *testing.T) {
	k := &jobs.Kind{Rate: 3, Per: time.Minute}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	n, kept, _ := k.Allowance(nil, t0)
	if n != 3 || len(kept) != 0 {
		t.Fatalf("empty: %d %v", n, kept)
	}
	starts := []time.Time{t0, t0.Add(10 * time.Second), t0.Add(20 * time.Second)}
	n, _, next := k.Allowance(starts, t0.Add(30*time.Second))
	if n != 0 || !next.Equal(t0.Add(time.Minute)) {
		t.Errorf("full: %d, next %s", n, next)
	}
	// At t0 + 1m the first start leaves the window: one may start.
	n, kept, _ = k.Allowance(starts, t0.Add(time.Minute))
	if n != 1 || len(kept) != 2 {
		t.Errorf("after a minute: %d %v", n, kept)
	}
	if n, _, _ := (&jobs.Kind{}).Allowance(starts, t0); n < 1<<30 {
		t.Errorf("without a limit: %d", n)
	}
}

func TestBackoffDoublesWithJitter(t *testing.T) {
	for _, tc := range []struct {
		attempt int
		r       float64
		want    time.Duration
	}{
		{1, 0, 500 * time.Millisecond},
		{1, 0.999999, time.Second},
		{2, 0, time.Second},
		{3, 0.5, 3 * time.Second},
		{20, 0, 5 * time.Second}, // capped at 10s, halved
	} {
		got := jobs.Backoff(time.Second, 10*time.Second, tc.attempt, func() float64 { return tc.r })
		if got.Round(time.Millisecond) != tc.want {
			t.Errorf("attempt %d, rand %v: %s, want %s", tc.attempt, tc.r, got, tc.want)
		}
	}
}

func TestOptions(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	o := jobs.NewOptions(jobs.After(time.Hour), jobs.Unique("k"), jobs.Group("campaigns.mailing", "g"), nil)
	if o.Unique != "k" || o.Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "g"}) || !o.RunAt(now).Equal(now.Add(time.Hour)) {
		t.Errorf("%+v", o)
	}
	at := now.Add(24 * time.Hour)
	if got := jobs.NewOptions(jobs.At(at), jobs.After(time.Hour)).RunAt(now); !got.Equal(at) {
		t.Errorf("At wins: %s", got)
	}
	if got := jobs.NewOptions().RunAt(now); !got.Equal(now) {
		t.Errorf("no option: %s", got)
	}
	if c := (jobs.Counts{Pending: 1, Paused: 7, Running: 2, Retrying: 3, Failed: 4, Done: 5, Cancelled: 6}); c.Total() != 28 || c.Final() != 15 {
		t.Errorf("Total: %d, Final: %d", c.Total(), c.Final())
	}
	for _, bad := range []jobs.Option{jobs.Group("", "1"), jobs.Group("Mailing", "1"), jobs.Group("campaigns.mailing", "")} {
		if err := jobs.NewOptions(bad).Validate(); err == nil {
			t.Errorf("%+v is valid", jobs.NewOptions(bad).Group)
		}
	}
	if err := jobs.NewOptions().Validate(); err != nil {
		t.Errorf("no group: %v", err)
	}
}

func TestGroupIDs(t *testing.T) {
	g := jobs.GroupID{Kind: "campaigns.mailing", Key: "42:a"}
	if g.String() != "campaigns.mailing:42:a" || (jobs.GroupID{}).String() != "" {
		t.Errorf("String: %q", g.String())
	}
	if back, err := jobs.ParseGroup(g.String()); err != nil || back != g {
		t.Errorf("ParseGroup: %+v %v", back, err)
	}
	for _, bad := range []string{"campaigns.mailing", "campaigns.mailing:", "Bad:1", ":1"} {
		if _, err := jobs.ParseGroup(bad); err == nil {
			t.Errorf("ParseGroup(%q) accepted", bad)
		}
	}
}

func TestGroupDoneIsAJobOfItsOwn(t *testing.T) {
	var got jobs.GroupDone
	kinds, _, err := jobs.Collect(&worker{"campaigns", func(r *jobs.Registry) {
		jobs.OnGroupDone(r, "campaigns.mailing", func(ctx context.Context, d jobs.GroupDone) error {
			got = d
			return nil
		}, jobs.MaxAttempts(3))
	}})
	if err != nil {
		t.Fatal(err)
	}
	k := kinds[0]
	if k.Name != "campaigns.mailing:done" || k.GroupDone != "campaigns.mailing" || k.MaxAttempts != 3 || k.Module != "campaigns" {
		t.Errorf("the kind: %+v", k)
	}
	payload := `{"group":{"kind":"campaigns.mailing","key":"42"},"counts":{"done":5,"failed":1,"cancelled":2}}`
	if err := k.Run(context.Background(), jobs.Info{}, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if got.Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "42"}) || got.Counts != (jobs.Counts{Done: 5, Failed: 1, Cancelled: 2}) {
		t.Errorf("the handler got %+v", got)
	}
}

func TestNewScheduleIsNamedAfterTheModuleOfItsJob(t *testing.T) {
	s, err := jobs.NewSchedule("campaigns.weekly-42", "0 9 * * MON", "Europe/Moscow", Send{Campaign: 42})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Dynamic || s.Module != "" || s.Kind != "campaigns.send" || string(s.Payload) != `{"Campaign":42,"Batch":0}` {
		t.Errorf("%+v", s)
	}
	for _, name := range []string{"weekly", "campaigns", "newsletter.weekly", "campaigns:weekly", "Campaigns.Weekly"} {
		if _, err := jobs.NewSchedule(name, "@daily", "UTC", Send{}); err == nil || !strings.Contains(err.Error(), `starts with "campaigns."`) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := jobs.NewSchedule("campaigns.x", "@daily", "UTC", unencodable{}); err == nil {
		t.Error("an invalid job")
	}
	r, err := jobs.RestoreSchedule("campaigns.x", "@daily", "UTC", "campaigns.send", []byte(`{}`))
	if err != nil || !r.Dynamic || r.Next(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) != time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) {
		t.Errorf("RestoreSchedule: %+v %v", r, err)
	}
}
