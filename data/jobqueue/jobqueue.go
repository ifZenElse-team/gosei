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
//     runs out: 30 seconds after the instance that ran it died (twice the
//     timeout of the job, if that is shorter);
//   - a failing job is retried with exponential backoff and jitter and,
//     after its last attempt — or at once, when the failure is permanent
//     (gosei.Permanent) —, parked as failed with its last error until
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
// The tables (gosei_jobs, gosei_jobs_limits, gosei_jobs_schedules,
// gosei_jobs_groups) belong to the framework: the module ships their
// migrations (data.Migrator), applied when the database starts.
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
	Timeout      time.Duration `default:"1m" doc:"time given to one attempt, unless the kind sets its own; its context is cancelled after it"`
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
	hooked     []string // the kinds of groups whose end a module handles
	schedules  map[string]*jobs.Schedule
	scheduled  []string // the names of the schedules of the code, for queries

	wake    *relay.Signal // a job was enqueued, or a limit freed
	slots   *relay.Signal // a worker finished
	running atomic.Int32

	mu       sync.Mutex
	stop     context.CancelFunc   // ends the loops
	cancel   context.CancelFunc   // ends the handlers still running
	held     relay.Held[*claimed] // claimed jobs whose outcome is not recorded
	counted  relay.Outcomes       // the outcomes this instance recorded, by kind
	loops    sync.WaitGroup
	handlers sync.WaitGroup
	outcomes chan *outcome // to the recorder
	recorder sync.WaitGroup
	beating  sync.WaitGroup // the renewal of the leases

	// beforeWrite, when a test sets it, runs before the recorder writes a
	// batch: it holds the outcomes unrecorded.
	beforeWrite func()
	// beforeBeat, when a test sets it, runs before the leases are renewed:
	// it keeps them from being renewed.
	beforeBeat func()
}

var (
	_ jobs.Enqueuer         = (*Queue)(nil)
	_ jobs.Canceler         = (*Queue)(nil)
	_ jobs.Tracker          = (*Queue)(nil)
	_ jobs.Groups           = (*Queue)(nil)
	_ jobs.Scheduler        = (*Queue)(nil)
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
	q.names, q.free, q.freeLeases, q.limited, q.hooked = nil, nil, nil, nil, []string{}
	for _, k := range kinds {
		q.kinds[k.Name] = k
		q.names = append(q.names, k.Name)
		if k.GroupDone != "" {
			q.hooked = append(q.hooked, k.GroupDone)
		}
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

// lease is how long a claimed job belongs to the instance that claimed it
// without a beat: after that, another instance takes it.
func (q *Queue) lease(k *jobs.Kind) time.Duration { return relay.LeaseFor(q.timeout(k)) }

const (
	notifyChannel = "gosei_jobs"

	// insertJobs stores jobs given as arrays, in their order (the IDs of
	// the rows, the order of the queue, follow it). Of the rows that share
	// a uniqueness key of one kind, with each other or with a row kept in
	// the table, the first is stored. A group gets its row with its first
	// job (without locking a row that exists); a job of a cancelled group
	// is stored cancelled.
	insertJobs = `WITH j AS (
	SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::text[], $6::text[])
		WITH ORDINALITY AS j(uid, kind, payload, run_at, unique_key, group_key, n)
), g AS (
	INSERT INTO gosei_jobs_groups (group_key)
	SELECT DISTINCT group_key FROM j WHERE group_key <> ''
	ON CONFLICT DO NOTHING
), job AS (
	INSERT INTO gosei_jobs (uid, kind, payload, state, run_at, scheduled_at, finished_at, unique_key, group_key, request_id, trace_id, user_id, enqueued_at)
	SELECT j.uid::uuid, j.kind, j.payload::jsonb,
		CASE WHEN gr.state = 'cancelled' THEN 'cancelled' ELSE 'pending' END,
		j.run_at, j.run_at,
		CASE WHEN gr.state = 'cancelled' THEN $10::timestamptz END,
		NULLIF(j.unique_key, ''), NULLIF(j.group_key, ''), $7, $8, $9, $10
	FROM j LEFT JOIN gosei_jobs_groups gr ON gr.group_key = j.group_key
	ORDER BY j.n
	ON CONFLICT (kind, unique_key) WHERE unique_key IS NOT NULL DO NOTHING
	RETURNING 1
)
SELECT pg_notify('` + notifyChannel + `', '') FROM (SELECT 1 FROM job LIMIT 1) AS stored`
)

// jobRows are jobs to store, as the arrays of insertJobs.
type jobRows struct {
	ids, kinds, payloads, uniques, groups []string
	runAts                                []time.Time
}

func (r *jobRows) add(kind string, payload []byte, runAt time.Time, unique, group string) string {
	id := jobs.NewID()
	r.ids, r.kinds, r.payloads = append(r.ids, id), append(r.kinds, kind), append(r.payloads, string(payload))
	r.runAts, r.uniques, r.groups = append(r.runAts, runAt), append(r.uniques, unique), append(r.groups, group)
	return id
}

// args are the arguments of insertJobs, with the correlation IDs of ctx.
func (r *jobRows) args(ctx context.Context, now time.Time) []any {
	return []any{r.ids, r.kinds, r.payloads, r.runAts, r.uniques, r.groups,
		logger.RequestID(ctx), logger.TraceID(ctx), logger.UserID(ctx), now}
}

// insert stores the rows in the transaction ctx carries, or at once.
func (q *Queue) insert(ctx context.Context, r *jobRows, now time.Time) error {
	if exec, ok := q.db.TxExecutor(ctx); ok {
		return exec(ctx, insertJobs, r.args(ctx, now)...)
	}
	_, err := q.db.Conn(ctx).Exec(ctx, insertJobs, r.args(ctx, now)...)
	return err
}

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
	if err := o.Validate(); err != nil {
		return err
	}
	now := q.clock.Now()
	runAt := o.RunAt(now)
	var r jobRows
	id := r.add(kind, payload, runAt, o.Unique, o.Group.String())
	if err := q.insert(ctx, &r, now); err != nil {
		return wrap("store the job "+kind, err)
	}
	q.log.DebugContext(ctx, "jobs.enqueued", "kind", kind, "job_id", id, "run_at", runAt, "group", o.Group.String(), "unique", o.Unique)
	return nil
}

// EnqueueMany stores the jobs, as Enqueue would each, with one statement in
// the transaction ctx carries — or, without one, in a statement of its
// own: all of them or none. It fails, storing nothing, when one of them is
// invalid or of a kind no module handles.
func (q *Queue) EnqueueMany(ctx context.Context, items []jobs.Item) error {
	if q.kinds == nil {
		return errors.New("jobqueue: the queue is not part of the application; register it with app.Use")
	}
	if len(items) == 0 {
		return nil
	}
	now := q.clock.Now()
	var r jobRows
	for i, it := range items {
		kind, payload, err := jobs.Encode(it.Job)
		if err != nil {
			return fmt.Errorf("jobqueue: item %d: %w", i, err)
		}
		if q.kinds[kind] == nil {
			return fmt.Errorf("jobqueue: item %d: no module handles %q; register a handler with jobs.On in the module that executes it", i, kind)
		}
		o := jobs.NewOptions(it.Options...)
		if err := o.Validate(); err != nil {
			return fmt.Errorf("jobqueue: item %d: %w", i, err)
		}
		r.add(kind, payload, o.RunAt(now), o.Unique, o.Group.String())
	}
	if err := q.insert(ctx, &r, now); err != nil {
		return wrap(fmt.Sprintf("store %d jobs", len(items)), err)
	}
	q.log.DebugContext(ctx, "jobs.enqueued", "jobs", len(items))
	return nil
}

// Progress counts the jobs of a group by state, in the transaction of
// db.Tx ctx carries if there is one. The finished jobs the retention
// deleted are counted from gosei_jobs_groups; the waiting jobs of a paused
// group are Paused, those of a cancelled group Cancelled.
func (q *Queue) Progress(ctx context.Context, kind, key string) (jobs.Counts, error) {
	group := jobs.GroupID{Kind: kind, Key: key}
	if err := group.Check(); err != nil {
		return jobs.Counts{}, err
	}
	var c jobs.Counts
	err := q.db.Conn(ctx).QueryRow(ctx, countGroup, group.String()).
		Scan(&c.Pending, &c.Paused, &c.Running, &c.Retrying, &c.Failed, &c.Done, &c.Cancelled)
	if err != nil {
		return jobs.Counts{}, wrap("count the jobs of group "+group.String(), err)
	}
	return c, nil
}

// countGroup counts the jobs of the group $1 by state.
const countGroup = `WITH g AS (
	SELECT coalesce(max(state), 'active') AS state, coalesce(max(done), 0) AS done, coalesce(max(cancelled), 0) AS cancelled
	FROM gosei_jobs_groups WHERE group_key = $1
)
SELECT
	count(j.id) FILTER (WHERE j.state = 'pending' AND j.attempts = 0 AND g.state = 'active'),
	count(j.id) FILTER (WHERE j.state = 'pending' AND g.state = 'paused'),
	count(j.id) FILTER (WHERE j.state = 'running'),
	count(j.id) FILTER (WHERE j.state = 'pending' AND j.attempts > 0 AND g.state = 'active'),
	count(j.id) FILTER (WHERE j.state = 'failed'),
	count(j.id) FILTER (WHERE j.state = 'done') + g.done,
	count(j.id) FILTER (WHERE j.state = 'cancelled' OR (j.state = 'pending' AND g.state = 'cancelled')) + g.cancelled
FROM g LEFT JOIN gosei_jobs j ON j.group_key = $1
GROUP BY g.state, g.done, g.cancelled`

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
	started := q.clock.Now()
	q.beating.Go(func() { q.beats(handlers, started) })
	q.loops.Go(func() { q.fetch(loops, handlers) })
	q.loops.Go(func() { q.sweeper(loops) })
	q.loops.Go(func() { q.scheduler(loops) })
	return nil
}

// Stop stops claiming jobs and lets the running ones finish until the
// deadline of ctx. At the deadline it cuts what still runs (a handler that
// ignores its cancelled context is abandoned) and releases the jobs it
// holds: due at once, the attempt given back. Then it wakes the queues of
// every instance, so that another one runs them now, not after their
// lease. The release runs past the deadline, on its own context: a stop
// that cuts work takes at most relay.CutGrace + relay.ReleaseTimeout (3 s)
// longer than ctx allows, and returns before the database is closed.
// It returns an error only when the deadline cut work; an instance that
// holds nothing stops without one, whatever the deadline.
func (q *Queue) Stop(ctx context.Context) error {
	q.mu.Lock()
	stop, cancel := q.stop, q.cancel
	q.stop = nil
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
	// Cut is what the deadline interrupted: work held, or loops that did
	// not end within the grace. A deadline that was over before an idle
	// instance stopped interrupts nothing, and the stop succeeds.
	cut := false
	select {
	case <-done:
	case <-ctx.Done():
		cancel()
		select {
		case <-done:
		case <-time.After(relay.CutGrace):
			cut = true
		}
		cut = cut || len(q.held.IDs()) > 0
	}
	cancel()
	q.beating.Wait() // its query is cancelled: nothing uses the pool after the stop
	released := q.releaseHeld("the instance stopped before the job finished")
	if cut {
		return fmt.Errorf("jobqueue: jobs were still running at the shutdown deadline; they were cut and %d released for another instance", released)
	}
	return nil
}

// Wait returns when no job of a kind of the application is running, due
// or waiting for a retry, no schedule of the application is due, and this
// instance holds no job whose outcome it has not finished recording — or
// with an error when ctx ends first. A job enqueued for later (At, After)
// that is not yet due is not waited for, nor is one of a paused group; a waiting job of a cancelled group is, until the queue has
// cancelled it. A job due when it was enqueued — the end of a group, a
// job without At or After — is waited for even when another instance's
// clock enqueued it a moment after this one read the time. When it returns
// and a job of these kinds is parked, the error is jobs.ErrParked, naming
// the jobs and why they failed; a test of a failure expects it (errors.Is).
// It is meant for tests: enqueue (or move the clock), Wait, then assert what
// the handlers did.
func (q *Queue) Wait(ctx context.Context) error {
	for {
		now := q.clock.Now()
		var busy, due int
		err := q.db.Pool().QueryRow(ctx, `SELECT
			(SELECT count(*) FROM gosei_jobs j WHERE kind = ANY($1)
				AND (state = 'running' OR (state = 'pending' AND (
					((run_at <= $2 OR run_at <= enqueued_at OR attempts > 0)
						AND (group_key IS NULL OR group_key NOT IN (SELECT group_key FROM gosei_jobs_groups WHERE state = 'paused')))
					OR group_key IN (SELECT group_key FROM gosei_jobs_groups WHERE state = 'cancelled'))))),
			(SELECT count(*) FROM gosei_jobs_schedules WHERE (name = ANY($3) OR (dynamic AND kind = ANY($1))) AND next_tick <= $2)`,
			q.names, now, q.scheduled).Scan(&busy, &due)
		if err != nil {
			return wrap("count the jobs to do", err)
		}
		if busy == 0 && due == 0 && len(q.held.IDs()) == 0 {
			err := relay.Parked(ctx, q.db.Pool(), jobs.ErrParked, `SELECT kind || ' ' || uid::text, attempts, coalesce(last_error, ''), count(*) OVER ()
				FROM gosei_jobs WHERE state = 'failed' AND kind = ANY($1) ORDER BY id LIMIT $2`, q.names, relay.MostParked)
			if err != nil && !errors.Is(err, jobs.ErrParked) {
				return wrap("read the parked jobs", err)
			}
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("jobqueue: %d jobs are still to do and %d schedules due: %w", busy, due, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}
