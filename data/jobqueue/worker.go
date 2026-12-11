package jobqueue

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/logger"
)

// The workers.
//
// One loop per instance claims as many due jobs as it has free workers, in
// one statement: it locks the oldest due rows it can (FOR UPDATE SKIP
// LOCKED, so instances never wait for each other or take the same row),
// marks them running, counts the attempt and sets a lease — run_at moves
// twice the timeout into the future. Each job then runs in a goroutine of
// its own, outside any transaction, and its outcome is recorded only if
// the row is still the attempt that was claimed. An instance that dies
// leaves its rows running; when the lease runs out another instance claims
// them again — at least once — and logs jobs.reclaimed (kind, job ID, the
// new attempt, when the lease ended). Since the attempt is counted at the claim, a
// job that kills the process every time is parked like any other failure.
//
// An instance never takes back a row it holds (relay.Held): from its claim
// until its outcome is written — its handler running, or returned with the
// outcome waiting for the recorder — the row is the instance's, however
// long that takes, and its claims leave it alone. Another instance takes
// it once the lease has run out, as at least once wants; the outcome of
// the first, written late, then changes nothing (see record.go).
//
// A kind with a concurrency or rate limit is claimed in a transaction of
// its own that first locks the row of the kind in gosei_jobs_limits: the
// instances apply the limit one after another, so it holds across all of
// them. The concurrency limit counts the rows of the kind that are running
// with a lease that has not run out; the rate limit keeps the start times
// it still counts in the row. A finished job of a kind with a concurrency
// limit wakes the other instances.

// claimDue claims due jobs of the kinds $2, of groups that are active,
// except the rows $5 the instance holds. It locks the row of the group of
// every job it takes, skipping a group whose row is being changed: a pause
// or a cancellation waits for the claims that took jobs of its group, and
// the claims after it see it. A job of a group without a row (enqueued by
// a version before groups were steered) is claimed; that is asked row by
// row (a count, which the planner does not turn into a scan of every
// group) and only when the group is not found active.
const claimDue = `WITH due AS (
	SELECT id, group_key, state, run_at FROM gosei_jobs j
	WHERE state IN ('pending', 'running') AND run_at <= $1 AND kind = ANY($2) AND id <> ALL($5::bigint[])
		AND NOT EXISTS (SELECT 1 FROM gosei_jobs_groups g WHERE g.group_key = j.group_key AND g.state <> 'active')
	ORDER BY run_at, id
	LIMIT $3
	FOR UPDATE SKIP LOCKED
), active AS (
	SELECT group_key FROM gosei_jobs_groups
	WHERE group_key IN (SELECT group_key FROM due) AND state = 'active'
	FOR SHARE SKIP LOCKED
)
UPDATE gosei_jobs j
SET state = 'running', attempts = j.attempts + 1, run_at = $1 + l.lease * interval '1 millisecond'
FROM due, unnest($2::text[], $4::bigint[]) AS l(kind, lease)
WHERE j.id = due.id AND l.kind = j.kind
	AND (due.group_key IS NULL OR due.group_key IN (SELECT group_key FROM active)
		OR (SELECT count(*) FROM gosei_jobs_groups g WHERE g.group_key = due.group_key) = 0)
RETURNING j.id, j.uid::text, j.kind, j.payload, j.attempts, coalesce(j.group_key, ''), j.request_id, j.trace_id, j.user_id, j.scheduled_at, j.enqueued_at,
	CASE WHEN due.state = 'running' THEN due.run_at END`

type claimed struct {
	id          int64  // the row
	uid         string // the ID the handler sees
	kind        *jobs.Kind
	payload     []byte
	attempt     int
	group       jobs.GroupID
	requestID   string
	traceID     string
	userID      string
	scheduledAt time.Time
	enqueuedAt  time.Time
	// leaseEnded is, for a job taken back — claimed while running, its
	// lease run out —, when the lease of the attempt before ended; nil for
	// a job that was pending.
	leaseEnded *time.Time
}

// claimResult is what one round of claiming found.
type claimResult struct {
	jobs     []*claimed
	blocked  map[string]bool // kinds at their concurrency limit or out of rate
	rateNext time.Time       // when the next job of a kind out of rate may start
}

// fetch claims jobs and runs them until loops ends. Handlers run with a
// context derived from handlers.
func (q *Queue) fetch(loops, handlers context.Context) {
	for loops.Err() == nil {
		// Before looking, so that no wake-up is missed.
		wake, slot := q.wake.Wait(), q.slots.Wait()
		free := q.cfg.Workers - int(q.running.Load())
		if free <= 0 {
			select {
			case <-slot:
			case <-loops.Done():
			}
			continue
		}
		// A claim is not cut by the stop: one cancelled after the database
		// committed it would hold its jobs for a lease.
		res, err := q.claim(handlers, free)
		if err != nil {
			if loops.Err() != nil {
				return
			}
			q.log.WarnContext(loops, "jobs.queue.failed", "err", err)
			relay.Sleep(loops, min(q.cfg.PollInterval, time.Second))
			continue
		}
		for _, c := range res.jobs {
			q.held.Hold(c.id, c)
		}
		if loops.Err() != nil {
			return // held: Stop releases them
		}
		for _, c := range res.jobs {
			q.running.Add(1)
			q.handlers.Go(func() {
				q.execute(handlers, c)
				q.running.Add(-1)
				q.slots.Broadcast()
			})
		}
		if len(res.jobs) == free {
			continue // there may be more
		}
		at := q.nextDue(loops, res)
		timer := q.clock.WakeAt(at)
		if !at.After(q.clock.Now()) {
			// Due, but locked by another instance claiming it: look again soon.
			timer = time.After(10 * time.Millisecond)
		}
		select {
		case <-wake:
		case <-timer:
		case <-loops.Done():
		}
	}
}

// claim claims up to free due jobs: first of the kinds with limits, as far
// as the limits allow, then of the others.
func (q *Queue) claim(ctx context.Context, free int) (claimResult, error) {
	res := claimResult{blocked: map[string]bool{}}
	for _, k := range q.limited {
		if free == 0 {
			break
		}
		got, blocked, next, err := q.claimLimited(ctx, k, free)
		if err != nil {
			return res, err
		}
		if blocked {
			res.blocked[k.Name] = true
		}
		if !next.IsZero() && (res.rateNext.IsZero() || next.Before(res.rateNext)) {
			res.rateNext = next
		}
		res.jobs = append(res.jobs, got...)
		free -= len(got)
	}
	if free > 0 && len(q.free) > 0 {
		var got []*claimed
		err := q.unflushed(ctx, claimDue, []any{q.clock.Now(), q.free, free, q.freeLeases, q.held.IDs()}, func(rows pgx.Rows) (err error) {
			got, err = q.scan(rows)
			return err
		})
		if err != nil {
			return res, wrap("claim jobs", err)
		}
		res.jobs = append(res.jobs, got...)
	}
	return res, nil
}

// claimLimited claims up to free due jobs of a kind with limits, under the
// lock of its row in gosei_jobs_limits. blocked tells that the limits
// allow none; next, when the rate allows none, when it allows one again.
func (q *Queue) claimLimited(ctx context.Context, k *jobs.Kind, free int) (got []*claimed, blocked bool, next time.Time, err error) {
	err = pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
		got, blocked, next = nil, false, time.Time{}
		if _, err := tx.Exec(ctx, unflushedCommit); err != nil {
			return err
		}
		var starts []time.Time
		err := tx.QueryRow(ctx, `SELECT starts FROM gosei_jobs_limits WHERE kind = $1 FOR UPDATE`, k.Name).Scan(&starts)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := tx.Exec(ctx, `INSERT INTO gosei_jobs_limits (kind) VALUES ($1) ON CONFLICT DO NOTHING`, k.Name); err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `SELECT starts FROM gosei_jobs_limits WHERE kind = $1 FOR UPDATE`, k.Name).Scan(&starts)
		}
		if err != nil {
			return err
		}
		// The time is taken once the row is locked: an instance that waited
		// for the lock must not record starts before those of the instance
		// it waited for.
		now := q.clock.Now()
		held := q.held.IDs()
		allowed := free
		if k.Concurrency > 0 {
			// A row this instance holds counts even past its lease: no
			// claim takes it back, and its handler may still run.
			var running int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM gosei_jobs WHERE kind = $1 AND state = 'running' AND (run_at > $2 OR id = ANY($3))`,
				k.Name, now, held).Scan(&running); err != nil {
				return err
			}
			allowed = min(allowed, k.Concurrency-running)
		}
		n, kept, at := k.Allowance(starts, now)
		allowed = min(allowed, n)
		if allowed <= 0 {
			blocked, next = true, at
			return nil
		}
		rows, err := tx.Query(ctx, claimDue, now, []string{k.Name}, allowed, []int64{q.lease(k).Milliseconds()}, held)
		if err != nil {
			return err
		}
		if got, err = q.scan(rows); err != nil {
			return err
		}
		if k.Rate > 0 && len(got) > 0 {
			for range got {
				kept = append(kept, now)
			}
			if _, err := tx.Exec(ctx, `UPDATE gosei_jobs_limits SET starts = $2 WHERE kind = $1`, k.Name, kept); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, time.Time{}, wrap("claim jobs of "+k.Name, err)
	}
	return got, blocked, next, nil
}

func (q *Queue) scan(rows pgx.Rows) ([]*claimed, error) {
	defer rows.Close()
	var out []*claimed
	for rows.Next() {
		var c claimed
		var kind, group string
		if err := rows.Scan(&c.id, &c.uid, &kind, &c.payload, &c.attempt, &group, &c.requestID, &c.traceID, &c.userID, &c.scheduledAt, &c.enqueuedAt, &c.leaseEnded); err != nil {
			return nil, err
		}
		if group != "" {
			// A key of a version before kinds of groups has no kind.
			if g, err := jobs.ParseGroup(group); err == nil {
				c.group = g
			} else {
				c.group = jobs.GroupID{Key: group}
			}
		}
		c.kind = q.kinds[kind]
		out = append(out, &c)
	}
	return out, rows.Err()
}

// nextDue is until when the loop waits when it found less than it could
// take: until the next job falls due (or a lease runs out), or the rate of
// a kind allows one again, at most PollInterval from now. Kinds blocked by
// a limit are left out: a finished job wakes the loop. So are the rows the
// instance holds, which its claims leave alone.
func (q *Queue) nextDue(ctx context.Context, res claimResult) time.Time {
	at := q.clock.Now().Add(q.cfg.PollInterval)
	if !res.rateNext.IsZero() && res.rateNext.Before(at) {
		at = res.rateNext
	}
	var open []string
	for _, name := range q.names {
		if !res.blocked[name] {
			open = append(open, name)
		}
	}
	if len(open) == 0 {
		return at
	}
	// The first in the order of the index, not min(): the jobs of a group
	// that is not active are skipped from the front, not all counted.
	var next time.Time
	err := q.db.Pool().QueryRow(ctx, `SELECT run_at FROM gosei_jobs j WHERE state IN ('pending', 'running') AND kind = ANY($1)
		AND id <> ALL($2::bigint[])
		AND NOT EXISTS (SELECT 1 FROM gosei_jobs_groups g WHERE g.group_key = j.group_key AND g.state <> 'active')
		ORDER BY run_at LIMIT 1`,
		open, q.held.IDs()).Scan(&next)
	if err != nil || !next.Before(at) {
		return at // none (pgx.ErrNoRows), or later
	}
	return next
}

func (q *Queue) execute(handlers context.Context, c *claimed) {
	ctx := handlers
	if c.requestID != "" {
		ctx = logger.WithRequestID(ctx, c.requestID)
	}
	if c.traceID != "" {
		ctx = logger.WithTraceID(ctx, c.traceID)
	}
	if c.userID != "" {
		ctx = logger.WithUserID(ctx, c.userID)
	}
	k := c.kind
	attrs := []any{"kind", k.Name, "job_id", c.uid, "attempt", c.attempt}
	if c.group != (jobs.GroupID{}) {
		attrs = append(attrs, "group", c.group.String())
	}
	maxAttempts := q.maxAttempts(k)
	if c.leaseEnded != nil {
		// The attempt before was claimed and never recorded: the instance
		// that ran it is gone, or its handler outlived the lease. Without
		// this record an operator would see only the next attempt.
		q.log.WarnContext(ctx, "jobs.reclaimed", append(attrs, "lease_ended", *c.leaseEnded,
			"detail", "taken back after its lease ran out: the instance that ran the attempt before stopped without recording it, or its handler outlived the lease (twice the timeout)")...)
	}

	var err error
	started := time.Now()
	switch {
	case c.attempt > maxAttempts:
		// The last attempt was claimed and never recorded.
		err = errors.New("the last attempt did not finish: the instance stopped or the handler outlived its lease (twice the timeout)")
		c.attempt = maxAttempts
	default:
		hctx, cancel := context.WithTimeout(ctx, q.timeout(k))
		var finished bool
		finished, err = relay.Run(handlers, func() error {
			return k.Run(hctx, jobs.Info{
				ID: c.uid, Kind: k.Name, Attempt: c.attempt, Group: c.group, RunAt: c.scheduledAt, EnqueuedAt: c.enqueuedAt,
			}, c.payload)
		})
		cancel()
		if !finished || err != nil && handlers.Err() != nil {
			// Cut by the shutdown — the handler abandoned if it did not
			// return —: not a failure of the handler. The job stays held,
			// and Stop releases it.
			return
		}
	}

	o := &outcome{id: c.id, kind: k.Name, attempt: c.attempt, at: q.clock.Now(), ctx: ctx, attrs: attrs, grouped: c.group != (jobs.GroupID{}),
		// A finished job of a kind with a concurrency limit frees a place:
		// the other instances are told.
		notify: k.Concurrency > 0}
	// Logged by the recorder, once the outcome is written.
	switch {
	case err == nil:
		o.state = "done"
		o.level, o.msg, o.extra = slog.LevelInfo, "jobs.done", []any{"duration", time.Since(started)}
	case c.attempt >= maxAttempts:
		msg := relay.FirstLine(err.Error())
		o.state, o.err = "failed", &msg
		o.level, o.msg, o.extra = slog.LevelError, "jobs.parked", []any{"err", err}
	default:
		msg := relay.FirstLine(err.Error())
		wait := jobs.Backoff(q.cfg.MinBackoff, q.cfg.MaxBackoff, c.attempt, rand.Float64)
		o.state, o.err, o.at = "pending", &msg, o.at.Add(wait)
		o.level, o.msg, o.extra = slog.LevelWarn, "jobs.retry", []any{"retry_in", wait, "err", err}
	}
	q.outcomes <- o
}

// releaseHeld gives back what the instance holds at its stop — jobs
// claimed whose outcome is not recorded: their handler was cut, or never
// ran. The attempt does not count, and the job is due at once on the clock
// of the queue; the queues of every instance are woken, so that another
// one runs it now, not after the lease. It runs past the deadline of the
// shutdown, on its own context (relay.ReleaseTimeout). It returns how many
// it released.
func (q *Queue) releaseHeld(reason string) int {
	held := q.held.Take()
	ids, attempts := make([]int64, len(held)), make([]int32, len(held))
	for i, c := range held {
		ids[i], attempts[i] = c.id, int32(c.attempt)
	}
	ctx, cancel := context.WithTimeout(context.Background(), relay.ReleaseTimeout)
	defer cancel()
	var released []int64
	err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE gosei_jobs j SET state = 'pending', attempts = j.attempts - 1, run_at = $3
			FROM unnest($1::bigint[], $2::integer[]) AS h(id, attempt)
			WHERE j.id = h.id AND j.attempts = h.attempt AND j.state = 'running'
			RETURNING j.id`, ids, attempts, q.clock.Now())
		if err != nil {
			return err
		}
		if released, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('`+notifyChannel+`', '')`) // delivered at the commit
		return err
	})
	if err != nil {
		// Their leases run out, and another instance takes them then.
		q.log.Error("jobs.queue.failed", "held", len(held), "err", wrap("release the jobs held at the stop", err))
		return 0
	}
	byID := make(map[int64]*claimed, len(held))
	for _, c := range held {
		byID[c.id] = c
	}
	for _, id := range released {
		c := byID[id]
		q.log.Info("jobs.released", "kind", c.kind.Name, "job_id", c.uid, "reason", reason)
	}
	return len(released)
}

// clean deletes finished jobs older than the retention, at start and then
// periodically.
func (q *Queue) clean(ctx context.Context) {
	every := min(max(q.cfg.Retention, time.Second), time.Hour)
	for {
		q.prune(ctx)
		if !relay.Sleep(ctx, every) {
			return
		}
	}
}

// pruneJobs deletes up to 1 000 finished jobs older than $1 and adds those
// of a group to its counts in gosei_jobs_groups, so that its progress
// stays whole. It returns how many it deleted.
const pruneJobs = `WITH gone AS (
	DELETE FROM gosei_jobs WHERE id IN (
		SELECT id FROM gosei_jobs WHERE state IN ('done', 'cancelled') AND finished_at < $1 LIMIT 1000)
	RETURNING group_key, state
), counted AS (
	INSERT INTO gosei_jobs_groups AS g (group_key, done, cancelled)
	SELECT group_key, count(*) FILTER (WHERE state = 'done'), count(*) FILTER (WHERE state = 'cancelled')
	FROM gone WHERE group_key IS NOT NULL GROUP BY group_key
	ON CONFLICT (group_key) DO UPDATE SET done = g.done + excluded.done, cancelled = g.cancelled + excluded.cancelled
)
SELECT count(*) FROM gone`

func (q *Queue) prune(ctx context.Context) {
	for {
		var n int
		err := q.db.Pool().QueryRow(ctx, pruneJobs, q.clock.Now().Add(-q.cfg.Retention)).Scan(&n)
		if err != nil {
			if ctx.Err() == nil {
				q.log.WarnContext(ctx, "jobs.queue.failed", "err", wrap("delete old jobs", err))
			}
			return
		}
		if n < 1000 {
			return
		}
	}
}

// unflushedCommit makes a transaction of the queue commit without waiting
// for its commit to reach the disk. A crash of the database server may
// lose the last such commits — claims and outcomes of a fraction of a
// second — and that is safe: a lost claim leaves the job to be claimed
// again, a lost outcome leaves it running until its lease runs out, so it
// runs again; at least once holds. In return a claim or an outcome costs
// no flush of the write-ahead log, which bounds the throughput on a slow
// disk. Enqueue does not use it: it writes in the caller's transaction.
const unflushedCommit = "SET LOCAL synchronous_commit = off"

// unflushed runs sql, then the statements after, in a transaction of its
// own with unflushedCommit, in one round trip, and hands the rows of sql
// to scan (which may be nil).
func (q *Queue) unflushed(ctx context.Context, sql string, args []any, scan func(pgx.Rows) error, after ...statement) error {
	b := &pgx.Batch{}
	b.Queue("BEGIN")
	b.Queue(unflushedCommit)
	b.Queue(sql, args...)
	for _, st := range after {
		b.Queue(st.sql, st.args...)
	}
	b.Queue("COMMIT")
	br := q.db.Pool().SendBatch(ctx, b)
	defer func() { _ = br.Close() }()
	for range 2 {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	rows, err := br.Query()
	if err != nil {
		return err
	}
	if scan != nil {
		err = scan(rows)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		return err
	}
	for range len(after) + 1 { // and the commit
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return br.Close()
}
