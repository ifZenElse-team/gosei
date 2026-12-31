package jobqueue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/jobs"
)

// Groups.
//
// A group has a row in gosei_jobs_groups from its first job (or its first
// steering) on: its state — active, paused, cancelled —, whether it is
// sealed, and the counts of its jobs the retention deleted. Steering a
// group changes that row only, never the rows of its jobs, so it costs the
// same for ten jobs and for a million:
//
//   - the claim takes no job of a group that is not active, and locks the
//     row of the group of every job it takes (FOR SHARE SKIP LOCKED): a
//     pause or a cancellation, which updates the row, waits for the claims
//     under way, and a claim skips a group whose row is being changed. So
//     no job of a group is claimed once its pause is committed;
//   - the progress counts the waiting jobs of a paused group as paused, of
//     a cancelled one as cancelled; the cleaner moves the rows of the
//     latter to "cancelled" in the background (sweep);
//   - an outcome that would retry a job of a cancelled group cancels it.
//
// The end of a group: a transaction that moves jobs of a group to a final
// state (an outcome, the sweep, "jobs cancel"), or seals it, then takes a
// lock of the group (an advisory lock, so that claims are not held up) and,
// in a statement of its own — which sees what the transactions it waited
// for committed —, enqueues the end of the group when the group is sealed
// and none of its jobs is pending or running. Of two transactions that
// finish the last two jobs, the second sees the first; the first sees the
// second's job still running. So, without failures, a group ends once each
// time it becomes done.
//
// A transaction that finishes jobs first locks the rows of their groups
// FOR SHARE, skipping a row being changed, and takes the advisory lock of
// every group except those it found not sealed: a seal, which updates the
// row, then waits for it, and sees its jobs final when it checks. So the
// jobs of a group that is not sealed yet — a fan-out still enqueueing —
// are recorded without waiting for each other.

// lockGroups locks the rows of the groups of the jobs $1 that are final
// FOR SHARE and takes the advisory lock of those it did not find unsealed.
var lockGroups = lockGroupsOf(`SELECT unnest($1::bigint[])`)

// lockGroupsOf is lockGroups for the jobs of source, a query of their IDs
// with the parameter $1.
func lockGroupsOf(source string) string {
	return `WITH touched AS (
	SELECT DISTINCT group_key FROM gosei_jobs
	WHERE id IN (` + source + `) AND group_key IS NOT NULL AND state IN ('done', 'failed', 'cancelled')
), open AS (
	SELECT group_key FROM gosei_jobs_groups
	WHERE group_key IN (SELECT group_key FROM touched) AND sealed_at IS NULL
	FOR SHARE SKIP LOCKED
)
SELECT pg_advisory_xact_lock(hashtextextended('gosei_jobs_groups:' || k, 0))
FROM (SELECT group_key AS k FROM touched WHERE group_key NOT IN (SELECT group_key FROM open) ORDER BY 1) AS g`
}

// lockGroup takes the lock of the group $1.
const lockGroup = `SELECT pg_advisory_xact_lock(hashtextextended('gosei_jobs_groups:' || $1::text, 0))`

// endGroups enqueues the end of every group of source (a query of
// group_key, with the parameter $1) that is sealed, of a kind of groups in
// $2 and has no job pending or running, as a job of the kind
// "<kind>:done" due at $3, with the final counts.
func endGroups(source string) string {
	return `WITH ended AS (
	SELECT g.group_key, split_part(g.group_key, ':', 1) AS kind,
		substr(g.group_key, strpos(g.group_key, ':') + 1) AS key, g.done, g.cancelled
	FROM gosei_jobs_groups g
	WHERE g.group_key IN (` + source + `) AND g.sealed_at IS NOT NULL
		AND split_part(g.group_key, ':', 1) = ANY($2::text[])
		-- Asked group by group (a scalar subquery, which the planner does
		-- not turn into an anti-join over every waiting job of the table).
		AND (SELECT count(*) FROM (SELECT 1 FROM gosei_jobs j
			WHERE j.group_key = g.group_key AND j.state IN ('pending', 'running') LIMIT 1) AS waiting) = 0
), job AS (
	INSERT INTO gosei_jobs (uid, kind, payload, run_at, scheduled_at, enqueued_at)
	SELECT gen_random_uuid(), e.kind || ':done',
		jsonb_build_object(
			'group', jsonb_build_object('kind', e.kind, 'key', e.key),
			'counts', jsonb_build_object('pending', 0, 'paused', 0, 'running', 0, 'retrying', 0,
				'failed', c.failed, 'done', c.done + e.done, 'cancelled', c.cancelled + e.cancelled)),
		$3, $3, $3
	FROM ended e, LATERAL (SELECT
		count(*) FILTER (WHERE state = 'failed') AS failed,
		count(*) FILTER (WHERE state = 'done') AS done,
		count(*) FILTER (WHERE state = 'cancelled') AS cancelled
		FROM gosei_jobs WHERE group_key = e.group_key) AS c
	RETURNING 1
)
SELECT pg_notify('` + notifyChannel + `', '') FROM (SELECT 1 FROM job LIMIT 1) AS ended`
}

var (
	// endGroupsOfJobs ends the groups of the jobs $1.
	endGroupsOfJobs = endGroups(`SELECT group_key FROM gosei_jobs WHERE id = ANY($1) AND group_key IS NOT NULL`)
	// endSealed ends the group the token $1 sealed.
	endSealed = endGroups(`SELECT group_key FROM gosei_jobs_groups WHERE seal_token = $1::uuid`)
)

const (
	// steerGroup sets the state of the group $1 to $2, creating its row;
	// a cancelled group stays cancelled. The row is locked even when it
	// does not change, so that the claims under way finish first.
	steerGroup = `INSERT INTO gosei_jobs_groups AS g (group_key, state) VALUES ($1, $2)
ON CONFLICT (group_key) DO UPDATE SET state = excluded.state WHERE g.state <> 'cancelled'`

	// sealGroup seals the group $1 with the token $3 at $2, unless it is
	// sealed.
	sealGroup = `INSERT INTO gosei_jobs_groups AS g (group_key, sealed_at, seal_token) VALUES ($1, $2, $3::uuid)
ON CONFLICT (group_key) DO UPDATE SET sealed_at = excluded.sealed_at, seal_token = excluded.seal_token WHERE g.sealed_at IS NULL`

	notify = `SELECT pg_notify('` + notifyChannel + `', '')`
)

// inTx runs the statements in the transaction ctx carries — of db.Tx or
// of gormdb's Tx — or in one of their own.
func (q *Queue) inTx(ctx context.Context, doing string, stmts ...statement) error {
	if exec, ok := q.db.TxExecutor(ctx); ok {
		for _, st := range stmts {
			if err := exec(ctx, st.sql, st.args...); err != nil {
				return wrap(doing, err)
			}
		}
		return nil
	}
	err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
		for _, st := range stmts {
			if _, err := tx.Exec(ctx, st.sql, st.args...); err != nil {
				return err
			}
		}
		return nil
	})
	return wrap(doing, err)
}

type statement struct {
	sql  string
	args []any
}

func (q *Queue) steer(ctx context.Context, kind, key, state, record string, wake bool) error {
	group := jobs.GroupID{Kind: kind, Key: key}
	if err := group.Check(); err != nil {
		return err
	}
	stmts := []statement{{steerGroup, []any{group.String(), state}}}
	if wake {
		stmts = append(stmts, statement{notify, nil})
	}
	if err := q.inTx(ctx, "set group "+group.String()+" "+state, stmts...); err != nil {
		return err
	}
	q.log.InfoContext(ctx, record, "group", group.String())
	return nil
}

// PauseGroup keeps the waiting jobs of the group from starting until
// ResumeGroup, in the transaction ctx carries. See jobs.Groups.
func (q *Queue) PauseGroup(ctx context.Context, kind, key string) error {
	return q.steer(ctx, kind, key, "paused", "jobs.group.paused", false)
}

// ResumeGroup lets the jobs of a paused group start again, in the
// transaction ctx carries; the workers are woken when it commits. See
// jobs.Groups.
func (q *Queue) ResumeGroup(ctx context.Context, kind, key string) error {
	return q.steer(ctx, kind, key, "active", "jobs.group.resumed", true)
}

// CancelGroup cancels the waiting jobs of the group for good, in the
// transaction ctx carries. Their rows are moved to "cancelled" in the
// background, within JOBS__POLL_INTERVAL; the progress counts them as
// cancelled at once. See jobs.Groups.
func (q *Queue) CancelGroup(ctx context.Context, kind, key string) error {
	return q.steer(ctx, kind, key, "cancelled", "jobs.group.cancelled", true)
}

// SealGroup declares that every job of the group has been enqueued, in
// the transaction ctx carries; when every job of it is final already, its
// end is enqueued in that transaction. See jobs.Groups.
func (q *Queue) SealGroup(ctx context.Context, kind, key string) error {
	group := jobs.GroupID{Kind: kind, Key: key}
	if err := group.Check(); err != nil {
		return err
	}
	token := jobs.NewID()
	return q.inTx(ctx, "seal group "+group.String(),
		statement{sealGroup, []any{group.String(), q.clock.Now(), token}},
		statement{lockGroup, []any{group.String()}},
		statement{endSealed, []any{token, q.hooked, q.clock.Now()}},
	)
}

// sweepGroups moves to "cancelled" the waiting jobs of cancelled groups —
// and the running ones whose lease ran out —, 1 000 at a time, and ends
// the groups that are done by it. It returns how many it moved.
const sweepGroups = `UPDATE gosei_jobs SET state = 'cancelled', finished_at = $1 WHERE id IN (
	SELECT j.id FROM gosei_jobs_groups g JOIN gosei_jobs j ON j.group_key = g.group_key
	WHERE g.state = 'cancelled' AND j.state IN ('pending', 'running') AND (j.state = 'pending' OR j.run_at <= $1)
	LIMIT 1000 FOR UPDATE OF j SKIP LOCKED)
RETURNING id`

func (q *Queue) sweep(ctx context.Context) (int, error) {
	var n int
	err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, unflushedCommit); err != nil {
			return err
		}
		now := q.clock.Now()
		rows, err := tx.Query(ctx, sweepGroups, now)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil || len(ids) == 0 {
			return err
		}
		n = len(ids)
		if _, err := tx.Exec(ctx, lockGroups, ids); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, endGroupsOfJobs, ids, q.hooked, now)
		return err
	})
	return n, wrap("cancel the jobs of cancelled groups", err)
}

// sweeper runs the sweep every poll interval, and when woken, until ctx
// ends.
func (q *Queue) sweeper(ctx context.Context) {
	for ctx.Err() == nil {
		wake := q.wake.Wait()
		n, err := q.sweep(ctx)
		if err != nil {
			if ctx.Err() == nil {
				q.log.WarnContext(ctx, "jobs.queue.failed", "err", err)
			}
		} else if n == 1000 {
			continue // there is more
		}
		select {
		case <-wake:
			// Woken by every enqueue: at most ten sweeps a second.
			relay.Sleep(ctx, 100*time.Millisecond)
		case <-time.After(q.cfg.PollInterval):
		case <-ctx.Done():
		}
	}
}
