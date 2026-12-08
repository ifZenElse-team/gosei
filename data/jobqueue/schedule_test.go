package jobqueue_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

// sunday is a Sunday, 12:00 in Moscow; the schedule of the tests fires on
// Mondays at 09:00 there, 06:00 UTC.
var (
	sunday     = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	firstTick  = time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	week       = 7 * 24 * time.Hour
	weeklySpec = "0 9 * * MON"
)

// newsletter handles Send and schedules it weekly, when weekly is true.
func newsletter(got *record, weekly bool) *worker {
	return &worker{"newsletter", func(r *jobs.Registry) {
		jobs.On(r, got.handle)
		if weekly {
			jobs.Every(r, "weekly", weeklySpec, "Europe/Moscow", Send{Campaign: 7})
		}
	}}
}

// instance runs an application with a queue on the clock and returns a
// function that stops it.
func instance(t *testing.T, cfg data.Config, clock jobs.Clock, modules ...gosei.Module) (*data.DB, *jobqueue.Queue, func()) {
	t.Helper()
	cfg.MaxConns = 4
	db := data.New(cfg)
	q := jobqueue.New(db, jobqueue.Config{PollInterval: 100 * time.Millisecond}, jobqueue.WithClock(clock))
	app := goseitest.New()
	app.Use(db).Use(modules...).Use(q)
	started := make(chan struct{})
	app.OnStart("started", func(context.Context) error { close(started); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(ctx) }()
	select {
	case <-started:
	case err := <-stopped:
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-stopped; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(stop)
	return db, q, stop
}

// registered waits until the schedules of an instance have their rows.
func registered(t *testing.T, db *data.DB, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for count(t, db, "SELECT count(*) FROM gosei_jobs_schedules") < n {
		if time.Now().After(deadline) {
			t.Fatal("the schedule was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAScheduleFiresOncePerTickAcrossInstances(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(sunday)
	got := newRecord()
	var queues []*jobqueue.Queue
	var db *data.DB
	for range 4 {
		d, q, _ := instance(t, cfg, clock, newsletter(got, true))
		db, queues = d, append(queues, q)
	}
	registered(t, db, 1)
	wait(t, queues[0])
	if got.runs() != 0 {
		t.Fatal("fired before its time")
	}
	for i := range 3 {
		clock.Set(firstTick.Add(time.Duration(i) * week))
		wait(t, queues[i%4])
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.batches) != 3 {
		t.Fatalf("%d runs for three ticks on four instances: %+v", len(got.batches), got.got)
	}
	for _, infos := range got.got {
		if len(infos) != 1 || infos[0].RunAt.Sub(firstTick)%week != 0 {
			t.Errorf("a tick ran as %+v", infos)
		}
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs WHERE unique_key LIKE 'schedule:newsletter:weekly@%'"); n != 3 {
		t.Errorf("%d jobs of the schedule", n)
	}
}

func TestOnlyTheLatestMissedTickRuns(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(sunday)
	got := newRecord()
	db, _, stop := instance(t, cfg, clock, newsletter(got, true))
	registered(t, db, 1)
	stop()

	// Three ticks pass while nothing runs.
	latest := firstTick.Add(2 * week)
	clock.Set(latest.Add(3 * time.Hour))
	db, q, _ := instance(t, cfg, clock, newsletter(got, true))
	wait(t, q)
	deadline := time.Now().Add(10 * time.Second)
	for got.runs() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		wait(t, q)
	}
	got.mu.Lock()
	if len(got.batches) != 1 {
		t.Fatalf("%d runs after three missed ticks, want the latest once: %+v", len(got.batches), got.got)
	}
	for _, infos := range got.got {
		if !infos[0].RunAt.Equal(latest) {
			t.Errorf("ran the tick %s, want the latest, %s", infos[0].RunAt, latest)
		}
	}
	got.mu.Unlock()

	var next, last time.Time
	if err := db.Pool().QueryRow(context.Background(), "SELECT next_tick, last_tick FROM gosei_jobs_schedules").Scan(&next, &last); err != nil {
		t.Fatal(err)
	}
	if !next.Equal(latest.Add(week)) || !last.Equal(latest) {
		t.Errorf("next %s, last %s", next, last)
	}
	out, err := command(t, q, "status")
	if err != nil || !strings.Contains(out, "newsletter:weekly  0 9 * * MON  Europe/Moscow  campaigns.send  2027-01-04 06:00:00 UTC  2026-12-28 06:00:00 UTC") {
		t.Errorf("status: %v\n%s", err, out)
	}
}

func TestANewScheduleDoesNotFireForThePast(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(firstTick.Add(time.Hour)) // an hour after a tick
	got := newRecord()
	db, q, _ := instance(t, cfg, clock, newsletter(got, true))
	registered(t, db, 1)
	wait(t, q)
	if got.runs() != 0 {
		t.Errorf("a new schedule fired for a tick before it existed")
	}
}

func TestARemovedScheduleNoLongerFires(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(sunday)
	got := newRecord()
	db, _, stop := instance(t, cfg, clock, newsletter(got, true))
	registered(t, db, 1)
	stop()

	clock.Set(firstTick.Add(time.Hour))
	db, q, _ := instance(t, cfg, clock, newsletter(got, false))
	wait(t, q)
	time.Sleep(200 * time.Millisecond) // two poll intervals of the scheduler, had it one
	wait(t, q)
	if got.runs() != 0 {
		t.Errorf("a removed schedule fired")
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs"); n != 0 {
		t.Errorf("%d jobs enqueued", n)
	}
}

func TestAChangedScheduleStartsFromItsNewExpression(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(sunday)
	got := newRecord()
	db, _, stop := instance(t, cfg, clock, newsletter(got, true))
	registered(t, db, 1)
	stop()

	daily := &worker{"newsletter", func(r *jobs.Registry) {
		jobs.On(r, got.handle)
		jobs.Every(r, "weekly", "0 18 * * *", "UTC", Send{Campaign: 7})
	}}
	db, q, _ := instance(t, cfg, clock, daily)
	deadline := time.Now().Add(10 * time.Second)
	want := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	for {
		var next time.Time
		var spec string
		if err := db.Pool().QueryRow(context.Background(), "SELECT next_tick, spec FROM gosei_jobs_schedules").Scan(&next, &spec); err != nil {
			t.Fatal(err)
		}
		if next.Equal(want) && spec == "0 18 * * *" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("next tick %s, spec %q", next, spec)
		}
		time.Sleep(5 * time.Millisecond)
	}
	clock.Set(want)
	wait(t, q)
	if got.runs() != 1 {
		t.Errorf("%d runs at the first tick of the new expression", got.runs())
	}
}
