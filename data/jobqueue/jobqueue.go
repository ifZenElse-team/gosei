// Package jobqueue is the durable queue of jobs: a jobs.Enqueuer that
// writes every job into the database in the transaction of whoever
// enqueues it, and workers, in every instance of the application, that run
// it at least once.
//
//	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
//	app.Use(db)
//	queue := jobqueue.New(db, cfg.Jobs)
//	app.Use(campaigns.New(db, queue), mailer.New())
//	app.Use(queue)
//	app.Use(web.New(cfg.Web))
//
// What it guarantees:
//
//   - a job enqueued inside db.Tx (or gormdb's Tx) is stored with the
//     change of whoever enqueues it, or not at all when the transaction
//     rolls back; outside a transaction it is stored at once;
//   - every stored job runs at least once, including across a crash: a job
//     whose attempt is not recorded as finished runs again when its lease
//     (twice its timeout) runs out;
//   - a failing job is retried with exponential backoff and jitter and,
//     after its last attempt, parked as failed with its last error until
//     "jobs retry";
//   - several instances share the work: a job is claimed by one instance
//     at a time; without failures, every job runs exactly once;
//   - the concurrency and rate limits of a kind hold across all instances;
//   - every tick of a schedule is enqueued once, whatever the number of
//     instances; of the ticks missed while no instance ran, the latest is
//     enqueued once.
//
// What it does not guarantee: exactly once (a handler may run again for a
// job it has done — make it idempotent, with the job ID from
// jobs.InfoFrom); an order (jobs are claimed oldest due first, but run
// concurrently, and a retry comes after the jobs due since).
//
// The tables (gosei_jobs, gosei_jobs_limits, gosei_jobs_schedules) belong
// to the framework: the module ships their migrations (data.Migrator),
// applied when the database starts.
package jobqueue

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/logger"
)

// Config is the configuration of the queue. Embed it as a section of the
// application config (JOBS__WORKERS, …). The zero value is usable: every
// field left at zero takes its default.
type Config struct {
	Workers      int           `default:"10" doc:"jobs handled at once by one instance"`
	PollInterval time.Duration `default:"10s" doc:"how often the queue looks for work when no notification wakes it"`
	Timeout      time.Duration `default:"1m" doc:"time given to one attempt, unless the kind sets its own; a claimed job is retried after twice this time if the instance dies"`
	MaxAttempts  int           `default:"10" doc:"attempts of one job before it is parked as failed, unless the kind sets its own"`
	MinBackoff   time.Duration `default:"1s" doc:"wait before the first retry; it doubles with every attempt, with jitter"`
	MaxBackoff   time.Duration `default:"10m" doc:"the longest wait between two attempts"`
	Retention    time.Duration `default:"168h" doc:"finished jobs are deleted after this time"`
}

func (c Config) withDefaults() Config {
	if c.Workers <= 0 {
		c.Workers = 10
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 10 * time.Second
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
		c.Retention = 7 * 24 * time.Hour
	}
	return c
}

// Option customises a Queue.
type Option func(*Queue)

// WithClock gives the queue a clock other than the system's — in a test,
// a jobstest.Clock, to move time by hand. Every instance of an application
// on one database must see the same time: in production, the system clocks
// kept in step (NTP).
func WithClock(c jobs.Clock) Option { return func(q *Queue) { q.clock = c } }

// Queue is the module of the durable queue: the Enqueuer, its workers and
// its scheduler. Register it after the database and the modules whose jobs
// it runs, and before the HTTP server.
type Queue struct {
	db    *data.DB
	cfg   Config
	clock jobs.Clock
	log   *slog.Logger

	kinds      map[string]*jobs.Kind // nil until Init
	names      []string              // every kind, for queries
	free       []string              // the kinds without limits
	freeLeases []int64               // their leases, in milliseconds
	limited    []*jobs.Kind
	schedules  map[string]*jobs.Schedule
	scheduled  []string // the schedule names, for queries

	wake    *relay.Signal // a job was enqueued, or a limit freed
	slots   *relay.Signal // a worker finished
	running atomic.Int32

	mu       sync.Mutex
	stop     context.CancelFunc // ends the loops
	cancel   context.CancelFunc // ends the handlers still running
	loops    sync.WaitGroup
	handlers sync.WaitGroup
	outcomes chan *outcome // to the recorder
	recorder sync.WaitGroup
}

var (
	_ jobs.Enqueuer         = (*Queue)(nil)
	_ jobs.Tracker          = (*Queue)(nil)
	_ data.Migrator         = (*Queue)(nil)
	_ gosei.CommandProvider = (*Queue)(nil)
)

// New creates the queue on the database module.
func New(db *data.DB, cfg Config, opts ...Option) *Queue {
	q := &Queue{
		db: db, cfg: cfg.withDefaults(), clock: jobs.SystemClock(), log: slog.New(slog.DiscardHandler),
		wake: relay.NewSignal(), slots: relay.NewSignal(),
	}
	for _, opt := range opts {
		opt(q)
	}
	return q
}

// Name implements gosei.Module.
func (q *Queue) Name() string { return "jobs" }

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements data.Migrator: the tables of the queue, recorded
// in gosei_migrations_jobs.
func (q *Queue) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}

// Init collects the kinds of job and the schedules of the modules of the
// application. A module registering wrongly fails the start.
func (q *Queue) Init(app *gosei.App) error {
	q.log = app.Logger()
	kinds, schedules, err := jobs.Collect(app.Modules()...)
	if err != nil {
		return err
	}
	q.kinds = map[string]*jobs.Kind{}
	q.names, q.free, q.freeLeases, q.limited = nil, nil, nil, nil
	for _, k := range kinds {
		q.kinds[k.Name] = k
		q.names = append(q.names, k.Name)
		if k.Limited() {
			q.limited = append(q.limited, k)
		} else {
			q.free = append(q.free, k.Name)
			q.freeLeases = append(q.freeLeases, q.lease(k).Milliseconds())
		}
	}
	q.schedules = map[string]*jobs.Schedule{}
	q.scheduled = nil
	for _, s := range schedules {
		q.schedules[s.Name] = s
		q.scheduled = append(q.scheduled, s.Name)
	}
	return nil
}

func (q *Queue) timeout(k *jobs.Kind) time.Duration {
	if k.Timeout > 0 {
		return k.Timeout
	}
	return q.cfg.Timeout
}

func (q *Queue) maxAttempts(k *jobs.Kind) int {
	if k.MaxAttempts > 0 {
		return k.MaxAttempts
	}
	return q.cfg.MaxAttempts
}

// lease is how long a claimed job belongs to the instance that claimed
// it: after that, another instance takes it.
func (q *Queue) lease(k *jobs.Kind) time.Duration { return 2 * q.timeout(k) }

const (
	notifyChannel = "gosei_jobs"

	insertJob = `WITH job AS (
	INSERT INTO gosei_jobs (uid, kind, payload, run_at, scheduled_at, unique_key, group_key, request_id, trace_id, user_id, enqueued_at)
	VALUES ($10::uuid, $1, $2::jsonb, $3, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7, $8, $9)
	ON CONFLICT (kind, unique_key) WHERE unique_key IS NOT NULL DO NOTHING
	RETURNING 1
)
SELECT pg_notify('` + notifyChannel + `', '') FROM job`
)

// Enqueue stores the job in the transaction ctx carries — of db.Tx or of
// gormdb's Tx — so that it is committed or rolled back with the change of
// whoever enqueues it. Without a transaction in ctx it stores it at once.
// The workers are woken when it is committed. A job with the Unique key of
// a job of the same kind that is still in the table is not stored, and
// that is not an error.
func (q *Queue) Enqueue(ctx context.Context, job jobs.Job, opts ...jobs.Option) error {
	if q.kinds == nil {
		return errors.New("jobqueue: the queue is not part of the application; register it with app.Use")
	}
	kind, payload, err := jobs.Encode(job)
	if err != nil {
		return err
	}
	if q.kinds[kind] == nil {
		return fmt.Errorf("jobqueue: no module handles %q; register a handler with jobs.On in the module that executes it", kind)
	}
	o := jobs.NewOptions(opts...)
	now := q.clock.Now()
	runAt := o.RunAt(now)
	id := jobs.NewID()
	args := []any{kind, string(payload), runAt, o.Unique, o.Group, logger.RequestID(ctx), logger.TraceID(ctx), logger.UserID(ctx), now, id}
	if exec, ok := q.db.TxExecutor(ctx); ok {
		err = exec(ctx, insertJob, args...)
	} else {
		_, err = q.db.Pool().Exec(ctx, insertJob, args...)
	}
	if err != nil {
		return wrap("store the job "+kind, err)
	}
	q.log.DebugContext(ctx, "jobs.enqueued", "kind", kind, "job_id", id, "run_at", runAt, "group", o.Group, "unique", o.Unique)
	return nil
}

// Progress counts the jobs of a group by state, in the transaction ctx
// carries if there is one. Finished jobs are counted until the retention
// deletes them.
func (q *Queue) Progress(ctx context.Context, group string) (jobs.Counts, error) {
	var c jobs.Counts
	err := q.db.Conn(ctx).QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE state = 'pending' AND attempts = 0),
		count(*) FILTER (WHERE state = 'running'),
		count(*) FILTER (WHERE state = 'pending' AND attempts > 0),
		count(*) FILTER (WHERE state = 'failed'),
		count(*) FILTER (WHERE state = 'done'),
		count(*) FILTER (WHERE state = 'cancelled')
		FROM gosei_jobs WHERE group_key = $1`, group).
		Scan(&c.Pending, &c.Running, &c.Retrying, &c.Failed, &c.Done, &c.Cancelled)
	if err != nil {
		return jobs.Counts{}, wrap("count the jobs of group "+group, err)
	}
	return c, nil
}

// wrap names what failed, and explains a missing table.
func wrap(doing string, err error) error {
	if err == nil {
		return nil
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "42P01" {
		return fmt.Errorf("jobqueue: %s: the tables of the queue do not exist; they are created when the application starts "+
			"with the queue registered (or by the \"migrate up\" command): %w", doing, err)
	}
	return fmt.Errorf("jobqueue: %s: %w", doing, err)
}

// Start starts the workers, the listener that wakes them when jobs are
// enqueued, the scheduler and the removal of old jobs.
func (q *Queue) Start(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	loops, stop := context.WithCancel(context.Background())
	handlers, cancel := context.WithCancel(context.Background())
	q.stop, q.cancel = stop, cancel
	q.outcomes = make(chan *outcome, 2*q.cfg.Workers)
	q.recorder.Go(q.recordLoop)

	q.loops.Go(func() { q.clean(loops) })
	if len(q.names) == 0 {
		return nil // nothing to run
	}
	q.loops.Go(func() {
		relay.Listen(loops, q.db.Pool(), notifyChannel, q.wake.Broadcast, func(err error) {
			q.log.WarnContext(loops, "jobs.queue.failed", "err", wrap("listen for notifications", err))
		}, q.cfg.PollInterval)
	})
	q.loops.Go(func() { q.fetch(loops, handlers) })
	if len(q.scheduled) > 0 {
		q.loops.Go(func() { q.schedule(loops) })
	}
	return nil
}

// Stop stops claiming jobs and waits for the running ones until ctx ends;
// then their context is cancelled. A job that did not finish runs again
// later.
func (q *Queue) Stop(ctx context.Context) error {
	q.mu.Lock()
	stop, cancel := q.stop, q.cancel
	q.mu.Unlock()
	if stop == nil {
		return nil
	}
	stop()
	done := make(chan struct{})
	go func() {
		q.loops.Wait()
		q.handlers.Wait()
		close(q.outcomes) // nobody sends any more
		q.recorder.Wait()
		close(done)
	}()
	select {
	case <-done:
		cancel()
		return nil
	case <-ctx.Done():
		cancel()
		// The cancelled handlers return; their outcomes are recorded, if
		// the database allows it within a moment.
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return errors.New("jobqueue: jobs were still running at the shutdown deadline and were cancelled; they will be retried")
	}
}

// Wait returns when no job of a kind of the application is running, due
// or waiting for a retry, and no schedule of the application is due — or
// with an error when ctx ends first. A job enqueued for later (At, After)
// that is not yet due is not waited for; a parked one is not either. It is
// meant for tests: enqueue (or move the clock), Wait, then assert what the
// handlers did.
func (q *Queue) Wait(ctx context.Context) error {
	for {
		now := q.clock.Now()
		var busy, due int
		err := q.db.Pool().QueryRow(ctx, `SELECT
			(SELECT count(*) FROM gosei_jobs WHERE kind = ANY($1)
				AND (state = 'running' OR (state = 'pending' AND (run_at <= $2 OR attempts > 0)))),
			(SELECT count(*) FROM gosei_jobs_schedules WHERE name = ANY($3) AND next_tick <= $2)`,
			q.names, now, q.scheduled).Scan(&busy, &due)
		if err != nil {
			return wrap("count the jobs to do", err)
		}
		if busy == 0 && due == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("jobqueue: %d jobs are still to do and %d schedules due: %w", busy, due, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}
