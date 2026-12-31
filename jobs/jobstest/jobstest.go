// Package jobstest helps test the modules that enqueue and execute jobs.
//
// A test of a module that enqueues gives it a Recorder and asserts what
// was enqueued:
//
//	rec := &jobstest.Recorder{}
//	module := campaigns.New(db, rec)
//	…
//	sends := jobstest.Enqueued[campaigns.Send](rec)
//
// A test of a module that executes runs its handler synchronously with
// Run:
//
//	err := jobstest.Run(ctx, campaigns.New(db), campaigns.Send{Campaign: 42})
//
// A test of delays, schedules and rate limits gives jobs.NewRunner (or the
// queue of the data module) a Clock and moves it by hand, instead of
// sleeping. A rate limit counts the claims of jobs, at the time the clock
// shows; with a Clock that stands still, the number of jobs that run is
// exactly what the rate allows, whatever the delays between a claim and
// the start of its handler:
//
//	clock := jobstest.NewClock(start)
//	runner := jobs.NewRunner(jobs.RunnerConfig{}, jobs.WithClock(clock))
//	… enqueue 25 jobs of a kind with jobs.Rate(10, time.Minute) …
//	runner.Wait(ctx)          // 10 ran: the clock has not moved
//	clock.Advance(time.Minute)
//	runner.Wait(ctx)          // 20
//
// RunFailureTests, RunCancelTests, RunGroupTests and RunScheduleTests are
// the behaviour every implementation has — what a failure does, the
// cancellation of a job by its key, groups, dynamic schedules; the tests of
// both implementations run them.
package jobstest

import (
	"context"
	"encoding/json"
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
// encoding to JSON, a valid group — but it cannot know which kinds the
// application handles. The zero value is ready to use; it is safe for
// concurrent use.
//
// It records what it was told to cancel by key (Cancels). It is a
// jobs.Tracker, a jobs.Groups and a jobs.Scheduler too: it
// remembers the state of the groups it is told to steer (GroupState) and
// the dynamic schedules (Schedules), and counts the jobs of a group as
// pending — paused in a paused group, cancelled in a cancelled one.
type Recorder struct {
	mu        sync.Mutex
	calls     []Call
	cancels   []Cancel
	groups    map[jobs.GroupID]GroupState
	schedules map[string]RecordedSchedule
}

var (
	_ jobs.Enqueuer  = (*Recorder)(nil)
	_ jobs.Canceler  = (*Recorder)(nil)
	_ jobs.Tracker   = (*Recorder)(nil)
	_ jobs.Groups    = (*Recorder)(nil)
	_ jobs.Scheduler = (*Recorder)(nil)
)

// Cancel is one cancellation by key a Recorder was told of.
type Cancel struct{ Kind, Key string }

// Cancel records the cancellation, unless the key is empty. The jobs
// recorded stay in Calls: whether one of them still waited is not known
// here.
func (r *Recorder) Cancel(_ context.Context, kind, key string) error {
	if err := jobs.CheckUnique(kind, key); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancels = append(r.cancels, Cancel{Kind: kind, Key: key})
	return nil
}

// Cancels returns the cancellations by key so far, in order.
func (r *Recorder) Cancels() []Cancel {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Cancel(nil), r.cancels...)
}

// GroupState is what a Recorder was told about a group.
type GroupState struct {
	Paused, Cancelled, Sealed bool
}

// RecordedSchedule is a dynamic schedule given to a Recorder.
type RecordedSchedule struct {
	Name, Spec, Zone string
	Job              jobs.Job
}

// Enqueue records the job, unless it is invalid.
func (r *Recorder) Enqueue(_ context.Context, job jobs.Job, opts ...jobs.Option) error {
	if _, _, err := jobs.Encode(job); err != nil {
		return err
	}
	o := jobs.NewOptions(opts...)
	if err := o.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Job: job, Options: o})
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
		o := jobs.NewOptions(it.Options...)
		if err := o.Validate(); err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		calls[i] = Call{Job: it.Job, Options: o}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, calls...)
	return nil
}

// Progress counts the recorded jobs of the group as pending — as paused
// in a paused group, as cancelled in a cancelled one.
func (r *Recorder) Progress(_ context.Context, kind, key string) (jobs.Counts, error) {
	id := jobs.GroupID{Kind: kind, Key: key}
	state := r.GroupState(kind, key)
	var c jobs.Counts
	for _, call := range r.Calls() {
		if call.Options.Group != id {
			continue
		}
		switch {
		case state.Cancelled:
			c.Cancelled++
		case state.Paused:
			c.Paused++
		default:
			c.Pending++
		}
	}
	return c, nil
}

// steer records a change of the state of a group.
func (r *Recorder) steer(kind, key string, change func(*GroupState)) error {
	id := jobs.GroupID{Kind: kind, Key: key}
	if err := id.Check(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.groups == nil {
		r.groups = map[jobs.GroupID]GroupState{}
	}
	g := r.groups[id]
	change(&g)
	r.groups[id] = g
	return nil
}

// PauseGroup records that the group is paused, unless it is cancelled.
func (r *Recorder) PauseGroup(_ context.Context, kind, key string) error {
	return r.steer(kind, key, func(g *GroupState) { g.Paused = !g.Cancelled })
}

// ResumeGroup records that the group is no longer paused.
func (r *Recorder) ResumeGroup(_ context.Context, kind, key string) error {
	return r.steer(kind, key, func(g *GroupState) { g.Paused = false })
}

// CancelGroup records that the group is cancelled.
func (r *Recorder) CancelGroup(_ context.Context, kind, key string) error {
	return r.steer(kind, key, func(g *GroupState) { g.Paused, g.Cancelled = false, true })
}

// SealGroup records that the group is sealed.
func (r *Recorder) SealGroup(_ context.Context, kind, key string) error {
	return r.steer(kind, key, func(g *GroupState) { g.Sealed = true })
}

// GroupState returns what the recorder was told about a group.
func (r *Recorder) GroupState(kind, key string) GroupState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.groups[jobs.GroupID{Kind: kind, Key: key}]
}

// Schedule records the schedule, unless it is invalid (jobs.NewSchedule).
func (r *Recorder) Schedule(_ context.Context, name, spec, zone string, job jobs.Job) error {
	if _, err := jobs.NewSchedule(name, spec, zone, job); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.schedules == nil {
		r.schedules = map[string]RecordedSchedule{}
	}
	r.schedules[name] = RecordedSchedule{Name: name, Spec: spec, Zone: zone, Job: job}
	return nil
}

// Unschedule forgets the schedule.
func (r *Recorder) Unschedule(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.schedules, name)
	return nil
}

// Scheduled returns the schedule, with its next tick after the time of the
// system, or jobs.ErrNoSchedule.
func (r *Recorder) Scheduled(_ context.Context, name string) (jobs.ScheduleInfo, error) {
	r.mu.Lock()
	rs, ok := r.schedules[name]
	r.mu.Unlock()
	if !ok {
		return jobs.ScheduleInfo{}, jobs.ErrNoSchedule
	}
	s, err := jobs.NewSchedule(rs.Name, rs.Spec, rs.Zone, rs.Job)
	if err != nil {
		return jobs.ScheduleInfo{}, err
	}
	return jobs.ScheduleInfo{Name: s.Name, Spec: s.Spec, Zone: s.Zone, Kind: s.Kind, Next: s.Next(time.Now()), Dynamic: true}, nil
}

// Schedules returns the dynamic schedules recorded, by name.
func (r *Recorder) Schedules() []RecordedSchedule {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RecordedSchedule, 0, len(r.schedules))
	for _, s := range r.schedules {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Calls returns the jobs enqueued so far with their options, in order.
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call(nil), r.calls...)
}

// Reset forgets the jobs enqueued and cancelled so far, the groups and the
// schedules.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls, r.cancels, r.groups, r.schedules = nil, nil, nil, nil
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

// RunGroupDone runs the handler module registered with jobs.OnGroupDone
// for the kind of done.Group, synchronously, the way an implementation
// would: done goes through JSON, and the context carries an Info with a
// new ID and attempt 1. It returns the error of the handler, and an error
// when the module handles no end of groups of that kind.
func RunGroupDone(ctx context.Context, module gosei.Module, done jobs.GroupDone) error {
	payload, err := json.Marshal(done)
	if err != nil {
		return err
	}
	kinds, _, err := jobs.Collect(module)
	if err != nil {
		return err
	}
	name := jobs.GroupDoneKind(done.Group.Kind)
	for _, k := range kinds {
		if k.Name == name {
			return k.Run(ctx, jobs.Info{ID: jobs.NewID(), Kind: name, Attempt: 1}, payload)
		}
	}
	return fmt.Errorf("jobstest: module %q does not handle the end of groups of kind %q", module.Name(), done.Group.Kind)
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
