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
// job runs again when its lease runs out.

// outcome is the result of one attempt, to be recorded.
type outcome struct {
	id      int64
	attempt int
	state   string    // done, failed or pending (a retry)
	at      time.Time // when it finished, or when it is retried
	err     *string   // the first line of the error; nil when done
	notify  bool      // the kind has a concurrency limit: tell the others
	attrs   []any     // for the log
}

// maxBatch bounds one statement of the recorder.
const maxBatch = 1000

const recordOutcomes = `WITH o AS (
	SELECT * FROM unnest($1::bigint[], $2::integer[], $3::text[], $4::timestamptz[], $5::text[], $6::boolean[])
		AS o(id, attempt, state, at, err, notify)
), j AS (
	UPDATE gosei_jobs j SET
		state = o.state,
		attempts = CASE WHEN o.state = 'failed' THEN o.attempt ELSE j.attempts END,
		run_at = CASE WHEN o.state = 'pending' THEN o.at ELSE j.run_at END,
		finished_at = CASE WHEN o.state = 'pending' THEN NULL ELSE o.at END,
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
	for i, o := range batch {
		ids[i], attempts[i], states[i], ats[i], errs[i], notify[i] = o.id, int32(o.attempt), o.state, o.at, o.err, o.notify
	}
	// Written even when the handlers were cancelled at shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := q.unflushed(ctx, recordOutcomes, []any{ids, attempts, states, ats, errs, notify}, nil); err != nil {
		for _, o := range batch {
			q.log.ErrorContext(ctx, "jobs.queue.failed", append(o.attrs, "err", wrap("record the outcome of a job", err))...)
		}
	}
}
