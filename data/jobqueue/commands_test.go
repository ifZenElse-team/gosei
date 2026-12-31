package jobqueue_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

func TestJobsStatusWideShowsTheWholeError(t *testing.T) {
	long := strings.Repeat("the mail server at smtp.example.com refused the message: ", 3)
	_, q := start(t, datatest.Config(t), jobqueue.Config{MaxAttempts: 1}, nil, handles(func(context.Context, Send) error {
		return errors.New(long)
	}))
	if err := q.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q)
	out, err := command(t, q, "status")
	if err != nil || strings.Contains(out, long) || !strings.Contains(out, "jobs status --wide") {
		t.Errorf("status: %v\n%s", err, out)
	}
	out, err = command(t, q, "status", "--wide")
	if err != nil || !strings.Contains(out, strings.TrimSpace(long)) || strings.Contains(out, "--wide") {
		t.Errorf("status --wide: %v\n%s", err, out)
	}
}

// "jobs run" enqueues one run of a schedule now — a schedule of the code or
// a dynamic one — the way a tick does; its next tick does not move, and a
// run of the same second is not enqueued twice.
func TestJobsRunRunsASchedulesJobNow(t *testing.T) {
	got := newRecord()
	clock := jobstest.NewClock(sunday)
	db, q := start(t, datatest.Config(t), jobqueue.Config{PollInterval: 100 * time.Millisecond}, []jobqueue.Option{jobqueue.WithClock(clock)}, newsletter(got, true))
	registered(t, db, 1)

	out, err := command(t, q, "run", "weekly")
	if err != nil || !strings.Contains(out, "schedule newsletter:weekly: enqueued job") || !strings.Contains(out, "(campaigns.send) to run now") {
		t.Fatalf("run: %v\n%s", err, out)
	}
	wait(t, q)
	if got.runs() != 1 {
		t.Errorf("runs = %d, want 1", got.runs())
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs_schedules WHERE name = 'newsletter:weekly' AND next_tick = $1", firstTick); n != 1 {
		t.Error("the next tick of the schedule moved")
	}
	// The same second again: nothing added.
	if out, err := command(t, q, "run", "weekly"); err != nil || !strings.Contains(out, "queued already; nothing added") {
		t.Errorf("run again: %v\n%s", err, out)
	}

	// A dynamic schedule.
	if err := q.Schedule(context.Background(), "campaigns.weekly-9", "0 8 * * *", "UTC", Send{Campaign: 9}); err != nil {
		t.Fatal(err)
	}
	if out, err := command(t, q, "run", "campaigns.weekly-9"); err != nil || !strings.Contains(out, "enqueued job") {
		t.Errorf("run of a dynamic schedule: %v\n%s", err, out)
	}
	wait(t, q)
	if got.runs() != 2 {
		t.Errorf("runs = %d, want 2", got.runs())
	}

	if _, err := command(t, q, "run", "nightly"); err == nil || !strings.Contains(err.Error(), `no schedule "nightly"`) || !strings.Contains(err.Error(), "weekly") {
		t.Errorf("an unknown schedule: %v", err)
	}
	if _, err := command(t, q, "run"); err == nil || !strings.Contains(err.Error(), "name the schedule") {
		t.Errorf("no name: %v", err)
	}
}
