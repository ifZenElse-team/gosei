package jobqueue

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// The outcomes of attempts are recorded in batches: a worker hands its
// outcome to the recorder of the instance and is free at once; the
// recorder writes every outcome waiting at that moment with one statement.
// Under load the batches grow by themselves — while one is written, the
// next gathers — and when the queue is quiet an outcome is written alone,
// without waiting. An outcome is written only if the row is still the
// attempt that was claimed; one that cannot be written is logged, and the
// job runs again when its lease runs out. When jobs of groups are among
// the batch, the same transaction takes the locks of their groups and
// enqueues the end of those that are done (see groups.go).
//
// An outcome is logged (jobs.done, jobs.retry, jobs.parked) once it is
// written, not when the handler returns: the log never says done of an
// attempt the database does not have. An outcome that comes too late —
// its lease ran out and another instance took the job back, or the job
// was changed by hand meanwhile — finds the row no longer the attempt it
// claimed: it changes nothing, neither the job nor the end of its group,
// and is logged as jobs.superseded.

// outcome is the result of one attempt, to be recorded.
type outcome struct {
	id      int64
	kind    string
	attempt int
	state   string    // done, failed or pending (a retry)
	at      time.Time // when it finished, or when it is retried
	err     *string   // the first line of the error; nil when done
	notify  bool      // the kind has a concurrency limit: tell the others
	grouped bool      // the job belongs to a group

	// The record logged once the outcome is written.
	ctx   context.Context
	level slog.Level
	msg   string
	attrs []any // kind, job ID, attempt, group
	extra []any // what the record adds: the duration, the error, the wait
}

// maxBatch bounds one statement of the recorder.
const maxBatch = 1000

// recordOutcomes writes the outcomes; a retry of a job of a cancelled
// group ($7 is the time) cancels it instead. It returns the IDs of the
// rows it wrote: an outcome whose row is no longer the attempt claimed is
// not written.
const recordOutcomes = `WITH o AS (
	SELECT o.*, CASE WHEN o.state = 'pending' AND EXISTS (SELECT 1 FROM gosei_jobs_groups g
			WHERE g.group_key = (SELECT group_key FROM gosei_jobs WHERE id = o.id) AND g.state = 'cancelled')
		THEN true ELSE false END AS cancel
	FROM unnest($1::bigint[], $2::integer[], $3::text[], $4::timestamptz[], $5::text[], $6::boolean[])
		AS o(id, attempt, state, at, err, notify)
)
UPDATE gosei_jobs j SET
	state = CASE WHEN o.cancel THEN 'cancelled' ELSE o.state END,
	attempts = CASE WHEN o.state = 'failed' THEN o.attempt ELSE j.attempts END,
	run_at = CASE WHEN o.state = 'pending' THEN o.at ELSE j.run_at END,
	finished_at = CASE WHEN o.cancel THEN $7::timestamptz WHEN o.state = 'pending' THEN NULL ELSE o.at END,
	last_error = o.err
FROM o
WHERE j.id = o.id AND j.state = 'running'
	AND (j.attempts = o.attempt OR (o.state = 'failed' AND j.attempts >= o.attempt))
RETURNING j.id`

// written is the rows of the jobs $1 that the transaction itself wrote:
// those whose outcome the recorder recorded, not those whose outcome came
// too late. The end of a group is asked for those only — a late outcome
// asking for it would end again a group that another instance ended.
const written = `SELECT id FROM gosei_jobs WHERE id = ANY($1) AND xmin = pg_current_xact_id()::xid`

var (
	// notifyWritten wakes the other instances when an outcome of the jobs
	// $1 (of kinds with a concurrency limit) was written.
	notifyWritten = `SELECT pg_notify('` + notifyChannel + `', '') FROM (` + written + ` LIMIT 1) AS freed`
	// endGroupsOfWritten ends the groups of the jobs $1 whose outcome was
	// written.
	endGroupsOfWritten = endGroups(`SELECT group_key FROM gosei_jobs WHERE id IN (` + written + `) AND group_key IS NOT NULL`)
)

// recordLoop writes the outcomes handed to it until the channel is closed
// and empty.
func (q *Queue) recordLoop() {
	for first := range q.outcomes {
		batch := []*outcome{first}
	gather:
		for len(batch) < maxBatch {
			select {
			case o, ok := <-q.outcomes:
				if !ok {
					break gather
				}
				batch = append(batch, o)
			default:
				break gather
			}
		}
		q.write(batch)
	}
}

func (q *Queue) write(batch []*outcome) {
	if q.beforeWrite != nil {
		q.beforeWrite()
	}
	n := len(batch)
	ids, attempts, states := make([]int64, n), make([]int32, n), make([]string, n)
	ats, errs, notify := make([]time.Time, n), make([]*string, n), make([]bool, n)
	var grouped, notified []int64
	for i, o := range batch {
		ids[i], attempts[i], states[i], ats[i], errs[i], notify[i] = o.id, int32(o.attempt), o.state, o.at, o.err, o.notify
		if o.grouped {
			grouped = append(grouped, o.id)
		}
		if o.notify {
			notified = append(notified, o.id)
		}
	}
	// Written even when the handlers were cancelled at shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := q.clock.Now()
	var after []statement
	if len(notified) > 0 {
		after = append(after, statement{notifyWritten, []any{notified}})
	}
	if len(grouped) > 0 {
		after = append(after,
			statement{lockGroups, []any{grouped}},
			statement{endGroupsOfWritten, []any{grouped, q.hooked, now}})
	}
	var wrote []int64
	err := q.unflushed(ctx, recordOutcomes, []any{ids, attempts, states, ats, errs, notify, now}, func(rows pgx.Rows) (err error) {
		wrote, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}, after...)
	if err != nil {
		for _, o := range batch {
			q.log.ErrorContext(ctx, "jobs.queue.failed", append(o.attrs, "err", wrap("record the outcome of a job", err))...)
		}
		return // still held: released at the stop, or taken back after the lease
	}
	recorded := make(map[int64]bool, len(wrote))
	for _, id := range wrote {
		recorded[id] = true
	}
	retries := false
	for _, o := range batch {
		retries = retries || o.state == "pending"
		if recorded[o.id] {
			q.counted.Add(o.kind, o.msg)
		}
		q.held.Drop(o.id)
		if recorded[o.id] {
			q.log.Log(o.ctx, o.level, o.msg, append(o.attrs, o.extra...)...)
			continue
		}
		q.log.WarnContext(o.ctx, "jobs.superseded", append(o.attrs, "outcome", o.msg,
			"detail", "the outcome came after the lease ran out and another instance took the job back, or after the job was changed by hand: it was not recorded")...)
	}
	if retries {
		// The loop may be waiting for a later moment than the retry's.
		q.wake.Broadcast()
	}
}
