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
//	err := queue.Enqueue(ctx, campaigns.Send{Campaign: 42, Batch: 7}, jobs.Group("campaigns.mailing", "42"))
//
// Jobs enqueued into one group — the messages of a campaign — can be
// steered together while they run (Groups: pause, resume, cancel), report
// their progress (Tracker) and, once the producer has sealed the group and
// every job of it is final, enqueue the handler the module registered with
// OnGroupDone. Schedules declared in code (Every) have a counterpart for
// schedules that are data (Scheduler).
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
	"strings"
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

// Canceler cancels a job by the key it was enqueued with (Unique): the
// expiry of an order that has been paid. Both implementations satisfy it;
// a module that enqueues what it may have to take back asks for it next to
// Enqueuer.
type Canceler interface {
	// Cancel cancels, for good, the job of the kind (its JobName) that
	// waits — for its time, for a worker, for a retry — and was enqueued
	// with jobs.Unique(key). The key is free again: a job enqueued with it
	// afterwards is a new one. With the durable queue it happens in the
	// transaction ctx carries, like Enqueue.
	//
	// It leaves alone a job that is running — it finishes, and is retried
	// if it fails, so its handler still checks whether the work is wanted —
	// and one that is done or parked. That no such job waits is not an
	// error; a kind no module handles is, and so is an empty key.
	Cancel(ctx context.Context, kind, key string) error
}

// CheckUnique reports whether kind and key can name a job for
// Canceler.Cancel. The implementations use it; a module never does.
func CheckUnique(kind, key string) error {
	if key == "" {
		return fmt.Errorf("jobs: Cancel of %q was given an empty key; give the key the job was enqueued with (jobs.Unique)", kind)
	}
	return nil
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
// same Group kind and key.
type Tracker interface {
	// Progress counts the jobs of the group by state, in the transaction
	// ctx carries if there is one. A finished job stays counted after the
	// retention deleted it: the progress of a group that is done keeps
	// saying so. A group nobody enqueued into has no jobs: every count is
	// zero.
	Progress(ctx context.Context, kind, key string) (Counts, error)
}

// Counts are numbers of jobs by state. Every job of a group is in exactly
// one of them, so Total stays the number of jobs enqueued through a pause,
// a resume, a cancellation and the retention.
type Counts struct {
	// Pending jobs wait for their first attempt (perhaps for a later
	// time, given with At or After).
	Pending int `json:"pending"`
	// Paused jobs wait in a paused group — for their first attempt or for
	// a retry; ResumeGroup makes them Pending or Retrying again.
	Paused int `json:"paused"`
	// Running jobs are being handled.
	Running int `json:"running"`
	// Retrying jobs failed at least once and will be tried again.
	Retrying int `json:"retrying"`
	// Failed jobs failed on every attempt, or for good (gosei.Permanent),
	// and are parked until they are retried by hand.
	Failed int `json:"failed"`
	// Done jobs succeeded.
	Done int `json:"done"`
	// Cancelled jobs were cancelled before they ran — one by one, or with
	// their group — or failed in a cancelled group.
	Cancelled int `json:"cancelled"`
}

// Total is the number of jobs counted.
func (c Counts) Total() int {
	return c.Pending + c.Paused + c.Running + c.Retrying + c.Failed + c.Done + c.Cancelled
}

// Final is the number of jobs in a final state: done, failed (parked) or
// cancelled.
func (c Counts) Final() int { return c.Failed + c.Done + c.Cancelled }

// Groups steers groups of jobs while they run. Both implementations
// satisfy it; the module that owns a kind of groups takes it in its
// constructor.
//
// With the durable queue every method runs in the transaction ctx carries
// — of db.Tx or of gormdb's Tx — so that the group changes together with
// the module's own row (the campaign that is paused) or not at all;
// without a transaction it is committed at once. Every method is
// idempotent and costs the same whatever the number of jobs in the group,
// and none touches a job that is running: its attempt finishes. A group
// that does not exist yet is created by any of them, so that jobs
// enqueued into it afterwards find it paused, cancelled or sealed.
type Groups interface {
	// PauseGroup keeps the waiting jobs of the group — pending, and those
	// waiting for a retry — from starting, until ResumeGroup. Once it is
	// committed, no job of the group is claimed. A running job that fails
	// afterwards waits for its retry with the others; jobs enqueued into
	// a paused group wait too. Progress counts them as Paused. A
	// cancelled group stays cancelled.
	PauseGroup(ctx context.Context, kind, key string) error
	// ResumeGroup lets the jobs of a paused group start again. A
	// cancelled group stays cancelled.
	ResumeGroup(ctx context.Context, kind, key string) error
	// CancelGroup cancels the waiting jobs of the group, for good: once
	// it is committed none of them starts, and Progress counts them as
	// Cancelled. A running job finishes its attempt; if it fails, it is
	// cancelled instead of retried. Jobs enqueued into a cancelled group
	// are cancelled. Failed (parked) jobs stay failed. The durable queue
	// moves the rows of the waiting jobs to "cancelled" in the background,
	// within JOBS__POLL_INTERVAL.
	CancelGroup(ctx context.Context, kind, key string) error
	// SealGroup declares that every job of the group has been enqueued.
	// A group is done when it is sealed and every job of it is final —
	// done, failed or cancelled; then the handler the application
	// registered with OnGroupDone for its kind is enqueued, once per time
	// the group becomes done. A group that is never sealed is never done.
	SealGroup(ctx context.Context, kind, key string) error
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
	// Group is the group; the zero GroupID means none.
	Group GroupID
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
// asked for it. The key is also what a waiting job is cancelled by (see
// Canceler).
func Unique(key string) Option { return func(o *Options) { o.Unique = key } }

// Group puts the job into the group key of the kind of groups kind: the
// messages of campaign 42 are jobs.Group("campaigns.mailing", "42"). The
// kind is named like a job — lower-case words separated by dots, the
// module that owns the groups first — and is the namespace of the keys:
// two modules cannot meet in one group by accident. The module that owns
// the kind steers its groups (Groups), reads their progress (Tracker) and
// is told when one is done (OnGroupDone). The key is any non-empty
// string, usually the ID of what the jobs work for.
func Group(kind, key string) Option {
	return func(o *Options) { o.Group = GroupID{Kind: kind, Key: key} }
}

// GroupID identifies a group of jobs: its kind and its key.
type GroupID struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// String returns the group as it is stored and shown by "jobs status":
// "campaigns.mailing:42"; "" for none.
func (g GroupID) String() string {
	if g == (GroupID{}) {
		return ""
	}
	return g.Kind + ":" + g.Key
}

// ParseGroup reads a group in the form String returns.
func ParseGroup(s string) (GroupID, error) {
	kind, key, ok := strings.Cut(s, ":")
	if !ok {
		return GroupID{}, fmt.Errorf("jobs: %q is not a group; a group is written <kind>:<key>, e.g. \"campaigns.mailing:42\"", s)
	}
	g := GroupID{Kind: kind, Key: key}
	return g, g.Check()
}

// Check reports whether the group is valid: a kind named like a job, and
// a key.
func (g GroupID) Check() error {
	if !validName.MatchString(g.Kind) {
		return fmt.Errorf("jobs: the kind of group %q is not a name; it is lower-case words separated by dots, the module first, e.g. \"campaigns.mailing\"", g.Kind)
	}
	if g.Key == "" {
		return fmt.Errorf("jobs: a group of kind %q has an empty key", g.Kind)
	}
	return nil
}

// Validate checks the options: the group, when one is given.
func (o Options) Validate() error {
	if o.Group == (GroupID{}) {
		return nil
	}
	return o.Group.Check()
}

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
// is parked as failed. Without it the implementation's default applies. A
// permanent failure (gosei.Permanent) parks it before.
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
//
// What is counted is the claim of a job, when the limit is applied; the
// handler starts right after it — within milliseconds, more on a loaded
// machine. So the start times of the handlers, and what reaches the
// service the limit protects, may bunch slightly: in a window of length
// per, a few more than n handlers may start when the claims at its two
// ends were followed by different delays. Set the rate a little below a
// limit the other side counts strictly. A test of the rate counts with a
// jobstest.Clock, which no delay moves (see the package jobstest).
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
//
// An error it returns, and a panic, is a failure: the job is tried again
// after a backoff and parked after its last attempt — or at once, when the
// error says that trying again cannot help (gosei.Permanent; an answer of
// another service that refuses the call for good, see package httpclient).
// A payload that does not decode into J is such a failure.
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
				return gosei.Permanent(fmt.Errorf("jobs: the payload of %q does not decode into %v: %w", name, t, err))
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
	kind, payload, err := Encode(job)
	if err != nil {
		r.err = fmt.Errorf("jobs: schedule %q: %w", full, err)
		return
	}
	sched, err := compile(full, spec, zone, kind, payload)
	if err != nil {
		r.err = err
		return
	}
	sched.Module = r.module
	r.schedules = append(r.schedules, sched)
}

// compile parses the cron expression and loads the zone of a schedule.
func compile(name, spec, zone, kind string, payload []byte) (*Schedule, error) {
	cron, err := ParseCron(spec)
	if err != nil {
		return nil, fmt.Errorf("jobs: schedule %q: %w", name, err)
	}
	if zone == "" || zone == "Local" {
		return nil, fmt.Errorf("jobs: schedule %q has no time zone (%q); name one, e.g. \"UTC\" or \"Europe/Moscow\": the zone of the server is not part of the code", name, zone)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("jobs: schedule %q: unknown time zone %q (the zone database of the system, or import _ \"time/tzdata\" in main.go): %w", name, zone, err)
	}
	return &Schedule{Name: name, Spec: spec, Zone: zone, Kind: kind, Payload: payload, cron: cron, loc: loc}, nil
}

// Scheduler keeps schedules that are data: a newsletter's own weekly time,
// chosen by a user. Both implementations satisfy it; a module takes it in
// its constructor.
//
// A schedule made with Schedule fires like one declared with Every — the
// same cron syntax, a named time zone, the same rules for the changes of
// the clocks, every tick enqueued once whatever the number of instances,
// and of the ticks missed while no instance ran the latest once — and is
// listed by "jobs status", marked dynamic. It is not part of the code: a
// version of the application that does not declare it keeps it firing.
// With the durable queue, Schedule and Unschedule run in the transaction
// ctx carries — of db.Tx or of gormdb's Tx — so a newsletter and its
// schedule are created, changed and deleted together.
type Scheduler interface {
	// Schedule creates the schedule name, or changes it: job is enqueued
	// at every tick of the cron expression spec in the time zone zone.
	// name is lower-case words separated by dots, of which the first is
	// the first of the name of the job — the module that executes it:
	// "newsletters.issue-3f2b8c1e-…" for a newsletters.issue job. That is
	// its namespace: names of two modules cannot meet, and none can meet
	// a schedule of Every ("<module>:<name>").
	//
	// A new schedule fires first at the first tick after the moment it is
	// committed. A change of spec or zone starts again from the first tick
	// of the new expression after that moment (the tick due under the old
	// one is not enqueued); a change of the job only takes the next tick
	// and those after it. The job must be of a kind the application
	// handles; an invalid name, spec or zone is an error.
	Schedule(ctx context.Context, name, spec, zone string, job Job) error
	// Unschedule deletes the schedule name: it fires no more. A job it
	// already enqueued stays enqueued. Deleting one that does not exist is
	// not an error.
	Unschedule(ctx context.Context, name string) error
	// Scheduled returns the schedule name with its next and last tick, or
	// ErrNoSchedule.
	Scheduled(ctx context.Context, name string) (ScheduleInfo, error)
}

// ErrParked is the error of Wait — of the runner and of the durable queue —
// when a job is parked: it failed for good (gosei.Permanent) or on its last
// attempt.
var ErrParked = errors.New("jobs: jobs are parked as failed")

// ErrNoSchedule is returned by Scheduler.Scheduled for a schedule that
// does not exist.
var ErrNoSchedule = errors.New("jobs: no such schedule")

// ScheduleInfo describes a schedule.
type ScheduleInfo struct {
	// Name, Spec and Zone are as given.
	Name, Spec, Zone string
	// Kind is the name of the job enqueued at every tick.
	Kind string
	// Next is the next tick not yet enqueued; Last the latest enqueued,
	// zero when none was.
	Next, Last time.Time
	// Dynamic is true for a schedule made with Scheduler.Schedule.
	Dynamic bool
}

// NewSchedule checks a schedule given to Scheduler.Schedule and returns
// it. The implementations of this package and of the data module use it;
// a module never does.
func NewSchedule(name, spec, zone string, job Job) (*Schedule, error) {
	kind, payload, err := Encode(job)
	if err != nil {
		return nil, fmt.Errorf("jobs: schedule %q: %w", name, err)
	}
	module, _, _ := strings.Cut(kind, ".")
	first, _, dotted := strings.Cut(name, ".")
	if !validName.MatchString(name) || !dotted || first != module {
		return nil, fmt.Errorf("jobs: a schedule of %q named %q; its name is lower-case words separated by dots that starts with %q, the module of the job: e.g. \"%s.weekly-42\"", kind, name, module+".", module)
	}
	return RestoreSchedule(name, spec, zone, kind, payload)
}

// RestoreSchedule returns a dynamic schedule as stored. The
// implementations of this package and of the data module use it; a module
// never does.
func RestoreSchedule(name, spec, zone, kind string, payload []byte) (*Schedule, error) {
	sched, err := compile(name, spec, zone, kind, payload)
	if err != nil {
		return nil, err
	}
	sched.Dynamic = true
	return sched, nil
}

// GroupDone is what the handler registered with OnGroupDone is given: the
// group that is done and its final counts — Pending, Paused, Running and
// Retrying are zero.
type GroupDone struct {
	Group  GroupID `json:"group"`
	Counts Counts  `json:"counts"`
}

// OnGroupDone registers handle as what runs when a group of the kind of
// groups kind is done: sealed (Groups.SealGroup) and every job of it final
// — done, failed or cancelled. The implementation enqueues it as a job of
// its own, in the transaction that made the group done, so it is stored
// with the outcome of the last job (or with the seal, or the
// cancellation) and runs at least once, with the settings given here, like
// any job; jobs.InfoFrom(ctx).Kind is "<kind>:done".
//
// It runs once each time the group becomes done: when "jobs retry" puts a
// failed job of a done group back, or a job is enqueued into it after it
// was done, the group is open again and, once that job is final, done
// again. It may run more than once for one time, like any job: make it
// idempotent (the group is the key).
//
// A kind of groups has one such handler in the application, registered by
// the module that owns the kind; a second registration fails the start.
// A group of a kind without one is done all the same, silently.
//
//	jobs.OnGroupDone(r, "campaigns.mailing", m.service.MailingDone)
func OnGroupDone(r *Registry, kind string, handle func(ctx context.Context, done GroupDone) error, settings ...Setting) {
	if r.err != nil {
		return
	}
	if !validName.MatchString(kind) {
		r.err = fmt.Errorf("jobs: module %q handles the end of groups of kind %q; a kind of groups is lower-case words separated by dots, the module first, e.g. \"campaigns.mailing\"", r.module, kind)
		return
	}
	if handle == nil {
		r.err = fmt.Errorf("jobs: module %q handles the end of groups of kind %q with a nil handler", r.module, kind)
		return
	}
	name := GroupDoneKind(kind)
	for _, k := range r.kinds {
		if k.Name == name {
			r.err = fmt.Errorf("jobs: module %q handles the end of groups of kind %q twice; merge the two handlers", r.module, kind)
			return
		}
	}
	k := &Kind{
		Name:      name,
		Module:    r.module,
		GroupDone: kind,
		handle: func(ctx context.Context, payload []byte) error {
			var d GroupDone
			if err := json.Unmarshal(payload, &d); err != nil {
				return gosei.Permanent(fmt.Errorf("jobs: the payload of %q does not decode: %w", name, err))
			}
			return handle(ctx, d)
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

// GroupDoneKind returns the name of the job OnGroupDone registers for a
// kind of groups: "<kind>:done", which no job declared with JobName can
// have.
func GroupDoneKind(kind string) string { return kind + ":done" }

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
	// GroupDone is, for the handler registered with OnGroupDone, the kind
	// of groups whose end it handles; "" for any other kind.
	GroupDone string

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
	// "<module>:<name>" for a schedule of Every, e.g. "newsletter:weekly";
	// the name given to Scheduler.Schedule for a dynamic one.
	Name string
	// Module is the name of the module that declared it.
	Module string
	// Spec and Zone are the cron expression and the time zone as given.
	Spec, Zone string
	// Kind and Payload are the job enqueued at every tick.
	Kind    string
	Payload []byte
	// Dynamic is true for a schedule of Scheduler.Schedule, whose Module
	// is "".
	Dynamic bool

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
	// Group is the group the job was enqueued into; zero for none.
	Group GroupID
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
