// Package jobstest helps test the modules that enqueue and execute jobs.
//
// A test of a module that enqueues gives it a Recorder and asserts what
// was enqueued:
//
//	rec := &jobstest.Recorder{}
//	service := core.NewService(repo, rec)
//	…
//	sends := jobstest.Enqueued[campaigns.Send](rec)
//
// A test of a module that executes runs its handler synchronously with
// Run:
//
//	err := jobstest.Run(ctx, campaigns.New(db), campaigns.Send{Campaign: 42})
//
// A test of delays and schedules gives jobs.NewRunner (or the queue of the
// data module) a Clock and moves it by hand, instead of sleeping.
package jobstest

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/jobs"
)

// Call is one job given to a Recorder, with the options of its Enqueue (or
// of its item of EnqueueMany).
type Call struct {
	Job     jobs.Job
	Options jobs.Options
}

// Recorder is a jobs.Enqueuer that records the jobs it is given and runs
// none. It checks them as a real implementation does — a valid name, an
// encoding to JSON — but it cannot know which kinds the application
// handles. The zero value is ready to use; it is safe for concurrent use.
//
// It is a jobs.Tracker too: the jobs of a group are counted as pending.
type Recorder struct {
	mu    sync.Mutex
	calls []Call
}

var (
	_ jobs.Enqueuer = (*Recorder)(nil)
	_ jobs.Tracker  = (*Recorder)(nil)
)

// Enqueue records the job, unless it is invalid.
func (r *Recorder) Enqueue(_ context.Context, job jobs.Job, opts ...jobs.Option) error {
	if _, _, err := jobs.Encode(job); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Job: job, Options: jobs.NewOptions(opts...)})
	return nil
}

// EnqueueMany records the jobs, in order, as many calls, unless one of
// them is invalid: then it records none.
func (r *Recorder) EnqueueMany(_ context.Context, items []jobs.Item) error {
	calls := make([]Call, len(items))
	for i, it := range items {
		if _, _, err := jobs.Encode(it.Job); err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		calls[i] = Call{Job: it.Job, Options: jobs.NewOptions(it.Options...)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, calls...)
	return nil
}

// Progress counts the recorded jobs of the group, all as pending.
func (r *Recorder) Progress(_ context.Context, group string) (jobs.Counts, error) {
	var c jobs.Counts
	for _, call := range r.Calls() {
		if call.Options.Group == group {
			c.Pending++
		}
	}
	return c, nil
}

// Calls returns the jobs enqueued so far with their options, in order.
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call(nil), r.calls...)
}

// Reset forgets the jobs enqueued so far.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

// Enqueued returns the jobs of type J enqueued so far, in order.
func Enqueued[J jobs.Job](r *Recorder) []J {
	var out []J
	for _, c := range r.Calls() {
		if v, ok := c.Job.(J); ok {
			out = append(out, v)
		}
	}
	return out
}

// Run runs the handler module registered for job, synchronously, the way
// an implementation would: job goes through JSON, and the context carries
// an Info with a new ID (jobs.NewID) and attempt 1. It returns the error of the handler, a
// panic of the handler as a *gosei.PanicError, and an error when the
// module does not handle the job. The settings of the kind (timeout,
// limits) are not applied.
//
// To run one job twice — to test that the handler is idempotent — use
// RunWith with one Info.
func Run(ctx context.Context, module gosei.Module, job jobs.Job) error {
	return RunWith(ctx, module, job, jobs.Info{ID: jobs.NewID(), Attempt: 1})
}

// RunWith is Run with the given Info. Its Kind is set to the name of the
// job.
func RunWith(ctx context.Context, module gosei.Module, job jobs.Job, info jobs.Info) error {
	name, payload, err := jobs.Encode(job)
	if err != nil {
		return err
	}
	kinds, _, err := jobs.Collect(module)
	if err != nil {
		return err
	}
	for _, k := range kinds {
		if k.Name == name {
			info.Kind = name
			return k.Run(ctx, info, payload)
		}
	}
	return fmt.Errorf("jobstest: module %q does not handle %q", module.Name(), name)
}

// Clock is a jobs.Clock that moves only when told: Advance and Set. Give it
// to jobs.NewRunner (jobs.WithClock) or to the queue of the data module to
// test delays, retries and schedules without sleeping. It is safe for
// concurrent use.
type Clock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
}

type waiter struct {
	at time.Time
	ch chan time.Time
}

var _ jobs.Clock = (*Clock)(nil)

// NewClock returns a clock showing now.
func NewClock(now time.Time) *Clock { return &Clock{now: now} }

// Now returns the time the clock shows.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// WakeAt returns a channel that receives once the clock has been moved to
// t or later; at once if it shows t or later already.
func (c *Clock) WakeAt(t time.Time) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if !t.After(c.now) {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, waiter{at: t, ch: ch})
	return ch
}

// Advance moves the clock d forward and wakes what waits until then.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	t := c.now.Add(d)
	c.mu.Unlock()
	c.Set(t)
}

// Set moves the clock to t, which must not be before the time it shows,
// and wakes what waits until then.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.Before(c.now) {
		panic(fmt.Sprintf("jobstest: Clock.Set(%s) moves the clock back from %s", t, c.now))
	}
	c.now = t
	sort.Slice(c.waiters, func(i, j int) bool { return c.waiters[i].at.Before(c.waiters[j].at) })
	i := 0
	for ; i < len(c.waiters) && !c.waiters[i].at.After(t); i++ {
		c.waiters[i].ch <- t
	}
	c.waiters = c.waiters[i:]
}
