package jobs

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
)

// RunnerConfig is the configuration of Runner. Embed it as a section of
// the application config (JOBS__WORKERS, …). The zero value is usable:
// every field left at zero takes its default.
type RunnerConfig struct {
	Workers     int           `default:"8" doc:"jobs handled at once"`
	Timeout     time.Duration `default:"1m" doc:"time given to one attempt, unless the kind sets its own"`
	MaxAttempts int           `default:"10" doc:"attempts of one job before it is parked as failed, unless the kind sets its own"`
	MinBackoff  time.Duration `default:"1s" doc:"wait before the first retry; it doubles with every attempt, with jitter"`
	MaxBackoff  time.Duration `default:"10m" doc:"the longest wait between two attempts"`
	Retention   time.Duration `default:"1h" doc:"finished jobs are forgotten after this time"`
}

func (c RunnerConfig) withDefaults() RunnerConfig {
	if c.Workers <= 0 {
		c.Workers = 8
	}
	if c.Timeout <= 0 {
		c.Timeout = time.Minute
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 10
	}
	if c.MinBackoff <= 0 {
		c.MinBackoff = time.Second
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 10 * time.Minute
	}
	c.MaxBackoff = max(c.MaxBackoff, c.MinBackoff)
	if c.Retention <= 0 {
		c.Retention = time.Hour
	}
	return c
}

// RunnerOption customises a Runner.
type RunnerOption func(*Runner)

// WithClock gives the runner a clock other than the system's — in a test,
// a jobstest.Clock, to move time by hand.
func WithClock(c Clock) RunnerOption { return func(r *Runner) { r.clock = c } }

// Runner is the in-memory Enqueuer: a module of the application that runs
// the jobs of the modules in goroutines of its own.
//
// It honours everything a module declares — delays, retries with backoff,
// parking after the last attempt, the concurrency and rate limits of a
// kind, uniqueness keys, schedules, groups — within the process. What it
// does not do is keep anything: a job is queued at once, not in the
// transaction of whoever enqueues it, and what is queued, running or
// failed when the process stops is lost. Ticks of a schedule while the
// process is not running are not remembered. Several instances each run
// their own jobs, and each its own schedules.
//
// It suits an application without a database, and tests. When a job must
// not be lost, use the queue of the data module, which has the same
// Enqueuer interface.
//
// Register it after the modules whose jobs it runs, so that it stops
// before them, and before the HTTP server, so that it stops after it: Stop
// waits for the running jobs up to the shutdown deadline.
//
//	runner := jobs.NewRunner(cfg.Jobs)
//	app.Use(campaigns.New(runner))
//	app.Use(runner)
//	app.Use(web.New(cfg.Web))
type Runner struct {
	cfg   RunnerConfig
	clock Clock
	log   *slog.Logger

	mu        sync.Mutex
	kinds     map[string]*runnerKind // nil until Init
	schedules []*runnerSchedule
	jobs      map[int64]*entry
	unique    map[string]int64 // kind + "\x00" + key → job ID
	groups    map[string]map[int64]bool
	forgotten map[string]Counts // per group, the finished jobs the retention forgot
	finished  []*entry          // in the order they finished
	nextID    int64
	running   int
	started   bool
	stopped   bool

	wake    chan struct{} // receives when there may be something to do
	stop    context.CancelFunc
	base    context.Context // of the handlers; cancelled when Stop gives up
	cancel  context.CancelFunc
	loop    sync.WaitGroup
	workers sync.WaitGroup
}

type runnerKind struct {
	*Kind
	queue   entryHeap // pending jobs by due time
	running int
	starts  []time.Time
}

type runnerSchedule struct {
	*Schedule
	next time.Time
}

const (
	statePending   = "pending"
	stateRunning   = "running"
	stateDone      = "done"
	stateFailed    = "failed"
	stateCancelled = "cancelled"
)

type entry struct {
	id          int64  // the order of enqueueing
	uid         string // the ID handlers see
	kind        string
	payload     []byte
	state       string
	attempts    int
	runAt       time.Time // when it is due
	scheduledAt time.Time // when it was first due
	enqueuedAt  time.Time
	finishedAt  time.Time
	unique      string
	group       string
	ctx         context.Context // the correlation IDs of whoever enqueued it
	index       int             // in the heap
}

// NewRunner creates the in-memory runner.
func NewRunner(cfg RunnerConfig, opts ...RunnerOption) *Runner {
	base, cancel := context.WithCancel(context.Background())
	r := &Runner{
		cfg:    cfg.withDefaults(),
		clock:  SystemClock(),
		log:    slog.New(slog.DiscardHandler),
		jobs:   map[int64]*entry{},
		unique: map[string]int64{},
		groups: map[string]map[int64]bool{},

		forgotten: map[string]Counts{},
		wake:      make(chan struct{}, 1),
		base:      base,
		cancel:    cancel,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Name implements gosei.Module.
func (r *Runner) Name() string { return "jobs" }

// Init collects the kinds of job and the schedules of the modules. A
// module registering wrongly fails the start.
func (r *Runner) Init(app *gosei.App) error {
	r.log = app.Logger()
	kinds, schedules, err := Collect(app.Modules()...)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds = map[string]*runnerKind{}
	for _, k := range kinds {
		r.kinds[k.Name] = &runnerKind{Kind: k}
	}
	r.schedules = nil
	for _, s := range schedules {
		r.schedules = append(r.schedules, &runnerSchedule{Schedule: s})
	}
	return nil
}

// Start starts the schedules and the loop that runs the jobs.
func (r *Runner) Start(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	for _, s := range r.schedules {
		s.next = s.Next(now)
	}
	loop, stop := context.WithCancel(context.Background())
	r.stop = stop
	r.started = true
	r.loop.Go(func() { r.run(loop) })
	return nil
}

// ErrStopped is returned by Enqueue once the runner is stopping.
var ErrStopped = errors.New("jobs: the runner is stopped; the job was not enqueued")

// Enqueue queues the job. It runs when it is due and the limits of its
// kind allow. With a Unique key that a job of the kind still kept has, it
// does nothing.
func (r *Runner) Enqueue(ctx context.Context, job Job, opts ...Option) error {
	kind, payload, err := Encode(job)
	if err != nil {
		return err
	}
	o := NewOptions(opts...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kinds == nil {
		return errors.New("jobs: the runner is not part of the application; register it with app.Use")
	}
	if r.stopped {
		return ErrStopped
	}
	if r.kinds[kind] == nil {
		return fmt.Errorf("jobs: no module handles %q; register a handler with jobs.On in the module that executes it", kind)
	}
	r.prune(r.clock.Now()) // frees the keys of jobs past the retention
	r.enqueue(ctx, kind, payload, o)
	return nil
}

// EnqueueMany queues the jobs, as Enqueue would each, or none of them when
// one is invalid or of a kind no module handles.
func (r *Runner) EnqueueMany(ctx context.Context, items []Item) error {
	type encoded struct {
		kind    string
		payload []byte
		o       Options
	}
	all := make([]encoded, len(items))
	for i, it := range items {
		kind, payload, err := Encode(it.Job)
		if err != nil {
			return fmt.Errorf("jobs: item %d: %w", i, err)
		}
		all[i] = encoded{kind, payload, NewOptions(it.Options...)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kinds == nil {
		return errors.New("jobs: the runner is not part of the application; register it with app.Use")
	}
	if r.stopped {
		return ErrStopped
	}
	for i, e := range all {
		if r.kinds[e.kind] == nil {
			return fmt.Errorf("jobs: item %d: no module handles %q; register a handler with jobs.On in the module that executes it", i, e.kind)
		}
	}
	r.prune(r.clock.Now())
	for _, e := range all {
		r.enqueue(ctx, e.kind, e.payload, e.o)
	}
	return nil
}

// enqueue adds a job; r.mu is held.
func (r *Runner) enqueue(ctx context.Context, kind string, payload []byte, o Options) {
	if o.Unique != "" {
		if _, dup := r.unique[kind+"\x00"+o.Unique]; dup {
			r.log.DebugContext(ctx, "jobs.enqueued", "kind", kind, "unique", o.Unique, "duplicate", true)
			return
		}
	}
	now := r.clock.Now()
	r.nextID++
	e := &entry{
		id: r.nextID, uid: NewID(), kind: kind, payload: payload, state: statePending,
		runAt: o.RunAt(now), enqueuedAt: now, unique: o.Unique, group: o.Group,
		ctx: handlerContext(context.Background(), ctx),
	}
	e.scheduledAt = e.runAt
	r.jobs[e.id] = e
	if e.unique != "" {
		r.unique[kind+"\x00"+e.unique] = e.id
	}
	if e.group != "" {
		if r.groups[e.group] == nil {
			r.groups[e.group] = map[int64]bool{}
		}
		r.groups[e.group][e.id] = true
	}
	heap.Push(&r.kinds[kind].queue, e)
	r.log.DebugContext(ctx, "jobs.enqueued", "kind", kind, "job_id", e.uid, "run_at", e.runAt)
	r.signal()
}

func (r *Runner) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// run starts the jobs that are due, fires the schedules and forgets old
// jobs, until loop ends.
func (r *Runner) run(loop context.Context) {
	for {
		r.mu.Lock()
		now := r.clock.Now()
		r.tick(now)
		r.prune(now)
		for r.running < r.cfg.Workers {
			k := r.pick(now)
			if k == nil {
				break
			}
			e := heap.Pop(&k.queue).(*entry)
			e.state = stateRunning
			e.attempts++
			k.running++
			if k.Rate > 0 {
				k.starts = append(k.starts, now)
			}
			r.running++
			r.workers.Go(func() { r.execute(k, e) })
		}
		next := r.nextWake(now)
		r.mu.Unlock()

		var timer <-chan time.Time
		if !next.IsZero() {
			timer = r.clock.WakeAt(next)
		}
		select {
		case <-r.wake:
		case <-timer:
		case <-loop.Done():
			return
		}
	}
}

// pick returns the kind whose next job is due earliest among those the
// limits let start one now; r.mu is held.
func (r *Runner) pick(now time.Time) *runnerKind {
	var best *runnerKind
	for _, k := range r.kinds {
		if len(k.queue) == 0 || k.queue[0].runAt.After(now) {
			continue
		}
		if k.Concurrency > 0 && k.running >= k.Concurrency {
			continue
		}
		if k.Rate > 0 {
			n, kept, _ := k.Allowance(k.starts, now)
			k.starts = kept
			if n <= 0 {
				continue
			}
		}
		if best == nil || k.queue[0].less(best.queue[0]) {
			best = k
		}
	}
	return best
}

// nextWake is when the loop has something to do next without being woken;
// r.mu is held. Zero means never.
func (r *Runner) nextWake(now time.Time) time.Time {
	var next time.Time
	earliest := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	if r.running < r.cfg.Workers {
		for _, k := range r.kinds {
			if len(k.queue) == 0 || (k.Concurrency > 0 && k.running >= k.Concurrency) {
				continue // a finishing job wakes the loop
			}
			due := k.queue[0].runAt
			if k.Rate > 0 {
				if n, _, at := k.Allowance(k.starts, now); n <= 0 {
					due = later(due, at)
				}
			}
			earliest(due)
		}
	}
	for _, s := range r.schedules {
		earliest(s.next)
	}
	if len(r.finished) > 0 {
		earliest(r.finished[0].finishedAt.Add(r.cfg.Retention))
	}
	return next
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// tick enqueues the due ticks of the schedules; r.mu is held.
func (r *Runner) tick(now time.Time) {
	if r.stopped {
		return
	}
	for _, s := range r.schedules {
		if s.next.IsZero() || s.next.After(now) {
			continue
		}
		tick, skipped := s.Latest(s.next, now)
		ctx := context.Background()
		if skipped > 0 {
			r.log.WarnContext(ctx, "jobs.schedule.missed", "schedule", s.Name, "skipped", skipped, "tick", tick)
		}
		r.log.InfoContext(ctx, "jobs.scheduled", "schedule", s.Name, "kind", s.Kind, "tick", tick)
		r.enqueue(ctx, s.Kind, s.Payload, Options{At: tick, Unique: s.UniqueKey(tick)})
		s.next = s.Next(tick)
	}
}

// prune forgets the jobs finished longer than the retention ago; r.mu is
// held.
func (r *Runner) prune(now time.Time) {
	cut := now.Add(-r.cfg.Retention)
	i := 0
	for ; i < len(r.finished) && !r.finished[i].finishedAt.After(cut); i++ {
		e := r.finished[i]
		delete(r.jobs, e.id)
		if e.unique != "" {
			delete(r.unique, e.kind+"\x00"+e.unique)
		}
		if e.group != "" {
			delete(r.groups[e.group], e.id)
			if len(r.groups[e.group]) == 0 {
				delete(r.groups, e.group)
			}
			c := r.forgotten[e.group]
			if e.state == stateCancelled {
				c.Cancelled++
			} else {
				c.Done++
			}
			r.forgotten[e.group] = c
		}
	}
	r.finished = r.finished[i:]
}

func (r *Runner) execute(k *runnerKind, e *entry) {
	timeout := r.cfg.Timeout
	if k.Timeout > 0 {
		timeout = k.Timeout
	}
	maxAttempts := r.cfg.MaxAttempts
	if k.MaxAttempts > 0 {
		maxAttempts = k.MaxAttempts
	}
	ctx, cancel := context.WithTimeout(handlerContext(r.base, e.ctx), timeout)
	info := Info{ID: e.uid, Kind: e.kind, Attempt: e.attempts, Group: e.group, RunAt: e.scheduledAt, EnqueuedAt: e.enqueuedAt}
	attrs := []any{"kind", e.kind, "job_id", e.uid, "attempt", e.attempts}
	started := time.Now()
	err := k.Run(ctx, info, e.payload)
	cancel()

	r.mu.Lock()
	defer r.mu.Unlock()
	defer r.signal()
	r.running--
	k.running--
	now := r.clock.Now()
	switch {
	case err == nil:
		e.state, e.finishedAt = stateDone, now
		r.finished = append(r.finished, e)
		r.log.InfoContext(ctx, "jobs.done", append(attrs, "duration", time.Since(started))...)
	case e.attempts >= maxAttempts:
		e.state, e.finishedAt = stateFailed, now
		r.log.ErrorContext(ctx, "jobs.parked", append(attrs, "err", err)...)
	default:
		wait := Backoff(r.cfg.MinBackoff, r.cfg.MaxBackoff, e.attempts, rand.Float64)
		e.state, e.runAt = statePending, now.Add(wait)
		heap.Push(&k.queue, e)
		r.log.WarnContext(ctx, "jobs.retry", append(attrs, "retry_in", wait, "err", err)...)
	}
}

// Progress counts the jobs of a group by state, the finished ones the
// retention forgot included, for as long as the process runs.
func (r *Runner) Progress(_ context.Context, group string) (Counts, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(r.clock.Now())
	c := r.forgotten[group]
	for id := range r.groups[group] {
		e := r.jobs[id]
		switch {
		case e.state == statePending && e.attempts == 0:
			c.Pending++
		case e.state == statePending:
			c.Retrying++
		case e.state == stateRunning:
			c.Running++
		case e.state == stateDone:
			c.Done++
		case e.state == stateFailed:
			c.Failed++
		case e.state == stateCancelled:
			c.Cancelled++
		}
	}
	return c, nil
}

// Wait returns when no job is running, due or waiting for a retry, and no
// schedule is due — or with an error when ctx ends first. A job enqueued
// for later (At, After) that is not yet due is not waited for. It is meant
// for tests: enqueue (or move the clock), Wait, then assert what the
// handlers did.
func (r *Runner) Wait(ctx context.Context) error {
	for {
		busy := r.busy()
		if busy == "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("jobs: %s: %w", busy, ctx.Err())
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// busy says what the runner still has to do, or "".
func (r *Runner) busy() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	var what []string
	if r.running > 0 {
		what = append(what, fmt.Sprintf("%d jobs are running", r.running))
	}
	due, retrying := 0, 0
	for _, k := range r.kinds {
		for _, e := range k.queue {
			switch {
			case e.attempts > 0:
				retrying++
			case !e.runAt.After(now):
				due++
			}
		}
	}
	if due > 0 {
		what = append(what, fmt.Sprintf("%d jobs are due", due))
	}
	if retrying > 0 {
		what = append(what, fmt.Sprintf("%d jobs wait for a retry", retrying))
	}
	for _, s := range r.schedules {
		if r.started && !s.next.IsZero() && !s.next.After(now) {
			what = append(what, fmt.Sprintf("schedule %s is due", s.Name))
		}
	}
	return strings.Join(what, ", ")
}

// Stop stops accepting jobs and waits for the running ones until ctx ends;
// then their context is cancelled. What is queued is lost, and logged as
// jobs.lost with the number of jobs.
func (r *Runner) Stop(ctx context.Context) error {
	r.mu.Lock()
	stop := r.stop
	r.stopped = true
	r.mu.Unlock()
	if stop != nil {
		stop()
		r.loop.Wait()
	}
	done := make(chan struct{})
	go func() { r.workers.Wait(); close(done) }()
	select {
	case <-done:
		r.cancel()
	case <-ctx.Done():
		r.cancel()
		return errors.New("jobs: jobs were still running at the shutdown deadline and were cancelled")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if lost := r.queued(); lost > 0 {
		// By design: the runner keeps jobs in memory only.
		r.log.Warn("jobs.lost", "queued", lost)
	}
	return nil
}

func (r *Runner) queued() int {
	n := 0
	for _, k := range r.kinds {
		n += len(k.queue)
	}
	return n
}

// handlerContext returns the context a handler runs with: base, which the
// implementation controls, with the request, trace and user IDs of from,
// the context of whoever enqueued the job, so that the logs of the handler
// can be traced back to the request. The deadline and cancellation of from
// are not carried over.
func handlerContext(base, from context.Context) context.Context {
	ctx := base
	if id := logger.RequestID(from); id != "" {
		ctx = logger.WithRequestID(ctx, id)
	}
	if id := logger.TraceID(from); id != "" {
		ctx = logger.WithTraceID(ctx, id)
	}
	if id := logger.UserID(from); id != "" {
		ctx = logger.WithUserID(ctx, id)
	}
	return ctx
}

// entryHeap orders pending jobs by due time, then by ID.
type entryHeap []*entry

func (e *entry) less(o *entry) bool {
	if !e.runAt.Equal(o.runAt) {
		return e.runAt.Before(o.runAt)
	}
	return e.id < o.id
}

func (h entryHeap) Len() int           { return len(h) }
func (h entryHeap) Less(i, j int) bool { return h[i].less(h[j]) }
func (h entryHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *entryHeap) Push(x any) {
	e := x.(*entry)
	e.index = len(*h)
	*h = append(*h, e)
}
func (h *entryHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	return e
}
