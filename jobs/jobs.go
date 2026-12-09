// Package jobs lets a module hand work to the background: work that must
// be done, outside the request that asks for it, and must not be lost.
//
// A job is a Go value type with a stable name, declared by the module that
// executes it:
//
//	// Send sends one batch of a campaign.
//	type Send struct {
//		Campaign int64
//		Batch    int
//	}
//
//	func (Send) JobName() string { return "campaigns.send" }
//
// The module implements Worker and registers a typed handler with On, with
// the settings of the kind — attempts, timeout, limits — and its
// schedules with Every:
//
//	func (m *Module) Jobs(r *jobs.Registry) {
//		jobs.On(r, m.service.Send, jobs.Rate(100, time.Second), jobs.Concurrency(8))
//		jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", Weekly{})
//	}
//
// Whoever asks for the work enqueues it through an Enqueuer given to its
// constructor:
//
//	err := queue.Enqueue(ctx, campaigns.Send{Campaign: 42, Batch: 7}, jobs.Group("campaign-42"))
//
// main.go chooses the implementation. Runner, in this package, keeps the
// jobs in memory: what is queued when the process dies is lost. The queue
// of the data module (package github.com/ifzenelse-team/gosei/data/jobqueue)
// stores every job in the transaction of whoever enqueues it and runs it
// at least once, across restarts and instances. A module cannot tell which
// one it has; its handlers must be idempotent either way.
//
// Events and jobs differ in who decides: an event says that something
// happened and the subscribers decide what to do; a job says what must be
// done, and exactly one handler does it.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/ifzenelse-team/gosei"
)

// Job is a piece of work. The type is declared by the module that
// executes it, is serialisable to JSON, and only ever gains fields: a
// stored job is decoded by the code of a later version.
//
// JobName returns the stable name of the kind of job, e.g.
// "campaigns.send": lower-case words separated by dots, conventionally the
// module name first. The name is what is stored and matched, not the Go
// type, so renaming the type is safe and renaming the job is not. It must
// not depend on the value: it is called on the zero value.
type Job interface {
	JobName() string
}

// Enqueuer enqueues jobs. A module takes it in its constructor and cannot
// tell which implementation it has. Enqueue returns once the job is handed
// over — queued (Runner) or written (the queue of the data module) — not
// when it has run.
//
// Enqueue fails when the job has an invalid name, does not encode to JSON,
// or is of a kind no module of the application handles. A job with the
// Unique key of a job that is still kept is not enqueued again, and that
// is not an error.
//
// EnqueueMany enqueues many jobs at once — the hundred batches of a
// campaign, the chunks of an import — as Enqueue would each, in the order
// given: one statement of the durable queue, in the transaction ctx
// carries. It enqueues all of them or, when one would fail Enqueue, none.
// Of the items that share a Unique key of one kind, the first is enqueued.
type Enqueuer interface {
	Enqueue(ctx context.Context, job Job, opts ...Option) error
	EnqueueMany(ctx context.Context, items []Item) error
}

// Item is one job of EnqueueMany, with the options of its own:
//
//	items := make([]jobs.Item, 0, len(batches))
//	for i := range batches {
//		items = append(items, jobs.Item{
//			Job:     campaigns.Send{Campaign: id, Batch: i},
//			Options: []jobs.Option{jobs.Group(group), jobs.Unique(fmt.Sprintf("%s-%d", group, i))},
//		})
//	}
//	err := queue.EnqueueMany(ctx, items)
type Item struct {
	Job     Job
	Options []Option
}

// Tracker reports the progress of a group of jobs: those enqueued with the
// same Group key.
type Tracker interface {
	// Progress counts the jobs of the group by state. A finished job
	// stays counted after the retention deleted it: the progress of a
	// group that is done keeps saying so. A group nobody enqueued into
	// has no jobs: every count is zero.
	Progress(ctx context.Context, group string) (Counts, error)
}

// Counts are numbers of jobs by state.
type Counts struct {
	// Pending jobs wait for their first attempt (perhaps for a later
	// time, given with At or After).
	Pending int
	// Running jobs are being handled.
	Running int
	// Retrying jobs failed at least once and will be tried again.
	Retrying int
	// Failed jobs failed on every attempt and are parked until they are
	// retried by hand.
	Failed int
	// Done jobs succeeded.
	Done int
	// Cancelled jobs were cancelled before they ran.
	Cancelled int
}

// Total is the number of jobs counted.
func (c Counts) Total() int {
	return c.Pending + c.Running + c.Retrying + c.Failed + c.Done + c.Cancelled
}

// Option is an option of one Enqueue call.
type Option func(*Options)

// Options are the options of one Enqueue call, resolved. Implementations
// of Enqueuer read them with NewOptions; a module uses the functions that
// return an Option.
type Options struct {
	// At is when the job is due; zero means now, or After from now.
	At time.Time
	// After delays the job by this duration from the moment it is enqueued.
	After time.Duration
	// Unique is the uniqueness key; "" means none.
	Unique string
	// Group is the group key; "" means none.
	Group string
}

// NewOptions applies opts.
func NewOptions(opts ...Option) Options {
	var o Options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// RunAt returns when the job is due, given the time it is enqueued.
func (o Options) RunAt(now time.Time) time.Time {
	if !o.At.IsZero() {
		return o.At
	}
	return now.Add(o.After)
}

// At makes the job due at t, not before. A time in the past means now.
func At(t time.Time) Option { return func(o *Options) { o.At = t } }

// After makes the job due d after it is enqueued.
func After(d time.Duration) Option { return func(o *Options) { o.After = d } }

// Unique gives the job a uniqueness key: as long as a job of the same kind
// with the same key is kept — waiting, running, failed, or finished and not
// yet deleted by the retention — another one is not enqueued. Use it for
// the same logical piece of work: "campaign-42", the ID of the event that
// asked for it.
func Unique(key string) Option { return func(o *Options) { o.Unique = key } }

// Group puts the job into a group, whose progress Tracker.Progress reports:
// all the jobs of campaign 42, say, "campaign-42".
func Group(key string) Option { return func(o *Options) { o.Group = key } }

// Worker is implemented by modules that execute jobs. Jobs is called once,
// in the Init phase of the application, and registers the handlers with On
// and the schedules with Every.
type Worker interface {
	Jobs(r *Registry)
}

// Registry collects the handlers and schedules of one module. It is given
// to Worker.Jobs.
type Registry struct {
	module    string
	kinds     []*Kind
	schedules []*Schedule
	err       error
}

// Setting is a setting of one kind of job, given to On.
type Setting func(*Kind)

// MaxAttempts sets how many times a job of the kind is attempted before it
// is parked as failed. Without it the implementation's default applies.
func MaxAttempts(n int) Setting { return func(k *Kind) { k.MaxAttempts = n } }

// Timeout sets the time one attempt is given; its context is cancelled
// after it. Without it the implementation's default applies.
func Timeout(d time.Duration) Setting { return func(k *Kind) { k.Timeout = d } }

// Concurrency allows at most n jobs of the kind to run at once — across
// all instances, with the queue of the data module.
func Concurrency(n int) Setting { return func(k *Kind) { k.Concurrency = n } }

// Rate allows at most n jobs of the kind to start in any period of length
// per — across all instances, with the queue of the data module:
// jobs.Rate(100, time.Second), jobs.Rate(5000, time.Hour).
func Rate(n int, per time.Duration) Setting {
	return func(k *Kind) { k.Rate, k.Per = n, per }
}

// On registers handle as the handler of jobs of type J. J must be a value
// type (campaigns.Send, not *campaigns.Send). One kind of job has one
// handler in the application: a second registration of the same name, in
// this module or another, fails the start of the application, and so does
// an invalid setting.
//
// A handler runs with a context of its own, not the one that enqueued the
// job; it carries the request, trace and user IDs for logs, the Info of
// the job (see InfoFrom) and the deadline of the timeout. Its work is its
// own transaction. It may run more than once for one job, so it must be
// idempotent: InfoFrom(ctx).ID identifies the job.
func On[J Job](r *Registry, handle func(ctx context.Context, job J) error, settings ...Setting) {
	if r.err != nil {
		return
	}
	t := reflect.TypeFor[J]()
	switch t.Kind() {
	case reflect.Pointer:
		r.err = fmt.Errorf("jobs: module %q handles %v; handle the value type of the job, %v", r.module, t, t.Elem())
		return
	case reflect.Interface:
		r.err = fmt.Errorf("jobs: module %q handles the interface %v; handle the type of one job", r.module, t)
		return
	}
	if handle == nil {
		r.err = fmt.Errorf("jobs: module %q handles %v with a nil handler", r.module, t)
		return
	}
	var zero J
	name := zero.JobName()
	if err := checkName(t, name); err != nil {
		r.err = fmt.Errorf("jobs: module %q handles %v: %w", r.module, t, err)
		return
	}
	for _, k := range r.kinds {
		if k.Name == name {
			r.err = fmt.Errorf("jobs: module %q handles %q twice; a kind of job has one handler — merge the two", r.module, name)
			return
		}
	}
	k := &Kind{
		Name:   name,
		Module: r.module,
		handle: func(ctx context.Context, payload []byte) error {
			var j J
			if err := json.Unmarshal(payload, &j); err != nil {
				return fmt.Errorf("jobs: the payload of %q does not decode into %v: %w", name, t, err)
			}
			return handle(ctx, j)
		},
	}
	for _, s := range settings {
		if s != nil {
			s(k)
		}
	}
	if err := k.check(); err != nil {
		r.err = fmt.Errorf("jobs: module %q, %q: %w", r.module, name, err)
		return
	}
	r.kinds = append(r.kinds, k)
}

// Every registers a schedule of the module: job is enqueued at every time
// the cron expression spec fires in the time zone zone ("UTC",
// "Europe/Moscow"; see Cron for the syntax). name identifies the schedule
// within the module — lower-case words, like the name of a job — and is
// stored: renaming it makes a new schedule.
//
// Every tick is enqueued once, whatever the number of instances. A tick
// missed while the application was not running is enqueued late, once:
// the latest missed tick, not every one. A schedule removed from the code
// no longer fires. The kind of job must be handled by a module of the
// application; an invalid spec, zone or name fails the start.
func Every(r *Registry, name, spec, zone string, job Job) {
	if r.err != nil {
		return
	}
	if !validName.MatchString(name) {
		r.err = fmt.Errorf("jobs: module %q has a schedule named %q; a schedule name is lower-case words, e.g. \"weekly-newsletter\"", r.module, name)
		return
	}
	full := r.module + ":" + name
	for _, s := range r.schedules {
		if s.Name == full {
			r.err = fmt.Errorf("jobs: module %q has two schedules named %q", r.module, name)
			return
		}
	}
	cron, err := ParseCron(spec)
	if err != nil {
		r.err = fmt.Errorf("jobs: schedule %q: %w", full, err)
		return
	}
	if zone == "" || zone == "Local" {
		r.err = fmt.Errorf("jobs: schedule %q has no time zone (%q); name one, e.g. \"UTC\" or \"Europe/Moscow\": the zone of the server is not part of the code", full, zone)
		return
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		r.err = fmt.Errorf("jobs: schedule %q: unknown time zone %q (the zone database of the system, or import _ \"time/tzdata\" in main.go): %w", full, zone, err)
		return
	}
	kind, payload, err := Encode(job)
	if err != nil {
		r.err = fmt.Errorf("jobs: schedule %q: %w", full, err)
		return
	}
	r.schedules = append(r.schedules, &Schedule{
		Name: full, Module: r.module, Spec: spec, Zone: zone, Kind: kind, Payload: payload,
		cron: cron, loc: loc,
	})
}

// Kind is one kind of job with its handler and settings. The
// implementations of this package and of the data module use it; a module
// never does.
type Kind struct {
	// Name is the name of the job, e.g. "campaigns.send".
	Name string
	// Module is the name of the module that handles it.
	Module string
	// MaxAttempts, Timeout: 0 means the implementation's default.
	MaxAttempts int
	Timeout     time.Duration
	// Concurrency: at most this many running at once; 0 means no limit.
	Concurrency int
	// Rate and Per: at most Rate starting in any period of length Per; 0
	// means no limit.
	Rate int
	Per  time.Duration

	handle func(ctx context.Context, payload []byte) error
}

func (k *Kind) check() error {
	switch {
	case k.MaxAttempts < 0:
		return fmt.Errorf("MaxAttempts(%d) must be positive", k.MaxAttempts)
	case k.Timeout < 0:
		return fmt.Errorf("Timeout(%s) must be positive", k.Timeout)
	case k.Concurrency < 0:
		return fmt.Errorf("Concurrency(%d) must be positive", k.Concurrency)
	case k.Rate < 0 || (k.Rate > 0) != (k.Per > 0):
		return fmt.Errorf("Rate(%d, %s) needs a positive number and a positive period", k.Rate, k.Per)
	}
	return nil
}

// Limited reports whether the kind has a concurrency or rate limit.
func (k *Kind) Limited() bool { return k.Concurrency > 0 || k.Rate > 0 }

// Allowance applies the rate limit: given the start times of the jobs of
// the kind started so far (any order; older than Per ago they no longer
// count) it returns how many more may start at now, the start times that
// still count, and — when none may start — when the next one may.
// Without a rate limit every job may start.
func (k *Kind) Allowance(starts []time.Time, now time.Time) (n int, kept []time.Time, next time.Time) {
	if k.Rate <= 0 {
		return int(^uint(0) >> 1), nil, time.Time{}
	}
	from := now.Add(-k.Per)
	for _, s := range starts {
		if s.After(from) {
			kept = append(kept, s)
		}
	}
	n = k.Rate - len(kept)
	if n > 0 {
		return n, kept, time.Time{}
	}
	oldest := kept[0]
	for _, s := range kept {
		if s.Before(oldest) {
			oldest = s
		}
	}
	return 0, kept, oldest.Add(k.Per)
}

// Run decodes payload and runs the handler with ctx, which carries info
// (see InfoFrom). A panic in the handler is returned as a
// *gosei.PanicError.
func (k *Kind) Run(ctx context.Context, info Info, payload []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &gosei.PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return k.handle(context.WithValue(ctx, infoKey{}, info), payload)
}

// Schedule is one schedule of one module. The implementations of this
// package and of the data module use it; a module never does.
type Schedule struct {
	// Name identifies the schedule in storage, logs and commands:
	// "<module>:<name>", e.g. "newsletter:weekly".
	Name string
	// Module is the name of the module that declared it.
	Module string
	// Spec and Zone are the cron expression and the time zone as given.
	Spec, Zone string
	// Kind and Payload are the job enqueued at every tick.
	Kind    string
	Payload []byte

	cron *Cron
	loc  *time.Location
}

// Next returns the first tick strictly after t.
func (s *Schedule) Next(t time.Time) time.Time { return s.cron.Next(t, s.loc) }

// Latest returns the latest tick at or before now, starting from the tick
// next (which is at or before now), and the number of ticks between the
// two that are skipped.
func (s *Schedule) Latest(next, now time.Time) (tick time.Time, skipped int) {
	tick = next
	for {
		n := s.Next(tick)
		if n.IsZero() || n.After(now) {
			return tick, skipped
		}
		tick = n
		skipped++
	}
}

// UniqueKey is the uniqueness key of the job enqueued for tick: the same
// for every instance, so a tick is enqueued once.
func (s *Schedule) UniqueKey(tick time.Time) string {
	return "schedule:" + s.Name + "@" + tick.UTC().Format(time.RFC3339)
}

// Collect returns the kinds of job and the schedules of the modules that
// implement Worker, in module order. It fails when a module registers
// wrongly, when two modules handle one kind, and when a schedule enqueues
// a kind no module handles. Implementations call it in their Init.
func Collect(modules ...gosei.Module) ([]*Kind, []*Schedule, error) {
	var kinds []*Kind
	var schedules []*Schedule
	byName := map[string]*Kind{}
	for _, m := range modules {
		w, ok := m.(Worker)
		if !ok {
			continue
		}
		r := &Registry{module: m.Name()}
		w.Jobs(r)
		if r.err != nil {
			return nil, nil, r.err
		}
		for _, k := range r.kinds {
			if other, dup := byName[k.Name]; dup {
				return nil, nil, fmt.Errorf("jobs: %q is handled by module %q and by module %q; a kind of job has one handler, in the module that executes it", k.Name, other.Module, k.Module)
			}
			byName[k.Name] = k
		}
		kinds = append(kinds, r.kinds...)
		schedules = append(schedules, r.schedules...)
	}
	seen := map[string]bool{}
	for _, s := range schedules {
		if seen[s.Name] {
			return nil, nil, fmt.Errorf("jobs: schedule %q is registered twice: two modules are named %q", s.Name, s.Module)
		}
		seen[s.Name] = true
		if byName[s.Kind] == nil {
			return nil, nil, fmt.Errorf("jobs: schedule %q enqueues %q, which no module handles; register a handler with jobs.On", s.Name, s.Kind)
		}
	}
	return kinds, schedules, nil
}

// Info describes the job a handler runs for.
type Info struct {
	// ID identifies the job: a UUID, the same on every attempt, unique
	// beyond the database — like the ID of an event, so that one column
	// of one type records what was done for either, and it can be sent to
	// another service as an idempotency key. Use it to recognise a job
	// already done.
	ID string
	// Kind is the name of the job.
	Kind string
	// Attempt is 1 for the first attempt and grows with every retry.
	Attempt int
	// Group is the group key the job was enqueued with, or "".
	Group string
	// RunAt is when the job was due: when it was enqueued, the time given
	// with At or After, or the tick of a schedule.
	RunAt time.Time
	// EnqueuedAt is when the job was enqueued.
	EnqueuedAt time.Time
}

type infoKey struct{}

// InfoFrom returns the Info the context of a handler carries. ok is false
// outside a handler.
func InfoFrom(ctx context.Context) (info Info, ok bool) {
	info, ok = ctx.Value(infoKey{}).(Info)
	return info, ok
}

// NewID returns a random UUID (version 4), the ID of a job. Implementations
// of Enqueuer give every job one.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Encode checks the name of job and encodes it to JSON.
func Encode(job Job) (name string, payload []byte, err error) {
	if job == nil {
		return "", nil, errors.New("jobs: Enqueue was given a nil job")
	}
	name = job.JobName()
	if err := checkName(reflect.TypeOf(job), name); err != nil {
		return "", nil, err
	}
	payload, err = json.Marshal(job)
	if err != nil {
		return "", nil, fmt.Errorf("jobs: %q (%T) does not encode to JSON: %w", name, job, err)
	}
	return name, payload, nil
}

var validName = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

func checkName(t reflect.Type, name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("jobs: %v has the name %q; a job name is lower-case words separated by dots, e.g. \"campaigns.send\"", t, name)
	}
	return nil
}

// Backoff returns the wait after the given failed attempt (1, 2, …):
// minimum doubled with every attempt, at most maximum, then with jitter —
// a random duration between half of it and all of it, so that jobs that
// failed together are not retried together. rand returns a number in
// [0, 1).
func Backoff(minimum, maximum time.Duration, attempt int, rand func() float64) time.Duration {
	d := minimum
	for i := 1; i < attempt && d < maximum; i++ {
		d *= 2
	}
	d = min(d, maximum)
	return d/2 + time.Duration(rand()*float64(d/2))
}
