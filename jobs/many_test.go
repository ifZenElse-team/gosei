package jobs_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
)

type Charge struct{}

func (Charge) JobName() string { return "billing.charge" }

func TestRunnerEnqueueManyEnqueuesAllOrNone(t *testing.T) {
	got := newRuns()
	r := startRunner(t, jobs.RunnerConfig{}, nil, &worker{"campaigns", func(reg *jobs.Registry) { jobs.On(reg, got.handle) }})
	ctx := context.Background()

	item := func(batch int, unique string) jobs.Item {
		return jobs.Item{Job: Send{Campaign: 1, Batch: batch}, Options: []jobs.Option{jobs.Group("campaigns.mailing", "g"), jobs.Unique(unique)}}
	}
	if err := r.EnqueueMany(ctx, []jobs.Item{item(1, "a"), {Job: Charge{}}}); err == nil || !strings.Contains(err.Error(), `item 1: no module handles "billing.charge"`) {
		t.Fatalf("an item nobody handles: %v", err)
	}
	if err := r.EnqueueMany(ctx, []jobs.Item{item(1, "a"), {Job: badName{}}}); err == nil || !strings.Contains(err.Error(), "item 1") {
		t.Fatalf("an invalid item: %v", err)
	}
	waitRunner(t, r)
	if n := got.count(); n != 0 {
		t.Fatalf("%d jobs ran of refused batches", n)
	}

	if err := r.EnqueueMany(ctx, []jobs.Item{item(1, "a"), item(2, "b"), item(3, "a")}); err != nil {
		t.Fatal(err)
	}
	waitRunner(t, r)
	got.mu.Lock()
	var batches []int
	for _, j := range got.jobs {
		batches = append(batches, j.Batch)
	}
	got.mu.Unlock()
	slices.Sort(batches)
	if !slices.Equal(batches, []int{1, 2}) {
		t.Fatalf("ran %v, want [1 2]: the first of a Unique key", batches)
	}
	if c, _ := r.Progress(ctx, "campaigns.mailing", "g"); c != (jobs.Counts{Done: 2}) {
		t.Fatalf("progress %+v", c)
	}
}

func TestRecorderEnqueueMany(t *testing.T) {
	var rec jobstest.Recorder
	ctx := context.Background()
	if err := rec.EnqueueMany(ctx, []jobs.Item{{Job: Send{Batch: 1}}, {Job: badName{}}}); err == nil {
		t.Fatal("an invalid item was taken")
	}
	if len(rec.Calls()) != 0 {
		t.Fatalf("a refused batch was recorded: %+v", rec.Calls())
	}
	if err := rec.EnqueueMany(ctx, []jobs.Item{
		{Job: Send{Batch: 1}, Options: []jobs.Option{jobs.Group("campaigns.mailing", "g")}},
		{Job: Send{Batch: 2}, Options: []jobs.Option{jobs.Group("campaigns.mailing", "g"), jobs.Unique("two")}},
	}); err != nil {
		t.Fatal(err)
	}
	calls := rec.Calls()
	if len(calls) != 2 || calls[1].Job != (Send{Batch: 2}) || calls[1].Options.Unique != "two" || calls[0].Options.Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "g"}) {
		t.Fatalf("calls %+v", calls)
	}
	if sends := jobstest.Enqueued[Send](&rec); len(sends) != 2 {
		t.Fatalf("Enqueued = %+v", sends)
	}
}
