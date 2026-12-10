package jobqueue

import (
	"context"
	"time"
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

// outcome is the result of one attempt, to be recorded.
type outcome struct {
	id      int64
	attempt int
	state   string    // done, failed or pending (a retry)
	at      time.Time // when it finished, or when it is retried
	err     *string   // the first line of the error; nil when done
	notify  bool      // the kind has a concurrency limit: tell the others
	grouped bool      // the job belongs to a group
	attrs   []any     // for the log
}

// maxBatch bounds one statement of the recorder.
const maxBatch = 1000

// recordOutcomes writes the outcomes; a retry of a job of a cancelled
// group ($7 is the time) cancels it instead.
const recordOutcomes = `WITH o AS (
	SELECT o.*, CASE WHEN o.state = 'pending' AND EXISTS (SELECT 1 FROM gosei_jobs_groups g
			WHERE g.group_key = (SELECT group_key FROM gosei_jobs WHERE id = o.id) AND g.state = 'cancelled')
		THEN true ELSE false END AS cancel
	FROM unnest($1::bigint[], $2::integer[], $3::text[], $4::timestamptz[], $5::text[], $6::boolean[])
		AS o(id, attempt, state, at, err, notify)
), j AS (
	UPDATE gosei_jobs j SET
		state = CASE WHEN o.cancel THEN 'cancelled' ELSE o.state END,
		attempts = CASE WHEN o.state = 'failed' THEN o.attempt ELSE j.attempts END,
		run_at = CASE WHEN o.state = 'pending' THEN o.at ELSE j.run_at END,
		finished_at = CASE WHEN o.cancel THEN $7::timestamptz WHEN o.state = 'pending' THEN NULL ELSE o.at END,
		last_error = o.err
	FROM o
	WHERE j.id = o.id AND j.state = 'running'
		AND (j.attempts = o.attempt OR (o.state = 'failed' AND j.attempts >= o.attempt))
	RETURNING o.notify
)
SELECT pg_notify('` + notifyChannel + `', '') FROM (SELECT 1 FROM j WHERE notify LIMIT 1) AS freed`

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
	n := len(batch)
	ids, attempts, states := make([]int64, n), make([]int32, n), make([]string, n)
	ats, errs, notify := make([]time.Time, n), make([]*string, n), make([]bool, n)
	var grouped []int64
	for i, o := range batch {
		ids[i], attempts[i], states[i], ats[i], errs[i], notify[i] = o.id, int32(o.attempt), o.state, o.at, o.err, o.notify
		if o.grouped {
			grouped = append(grouped, o.id)
		}
	}
	// Written even when the handlers were cancelled at shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := q.clock.Now()
	stmts := []statement{{recordOutcomes, []any{ids, attempts, states, ats, errs, notify, now}}}
	if len(grouped) > 0 {
		stmts = append(stmts,
			statement{lockGroups, []any{grouped}},
			statement{endGroupsOfJobs, []any{grouped, q.hooked, now}})
	}
	if err := q.unflushedExec(ctx, stmts...); err != nil {
		for _, o := range batch {
			q.log.ErrorContext(ctx, "jobs.queue.failed", append(o.attrs, "err", wrap("record the outcome of a job", err))...)
		}
		return // still held: released at the stop, or taken back after the lease
	}
	for _, o := range batch {
		q.held.Drop(o.id)
	}
}
