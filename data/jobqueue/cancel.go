package jobqueue

import (
	"context"
	"errors"
	"fmt"

	"github.com/ifzenelse-team/gosei/jobs"
)

// The cancellation of a job by its uniqueness key: four statements, because
// the end of a group is asked in a statement after its lock (groups.go), and
// because a transaction of gormdb hands back no rows — the job cancelled is
// named by its key until the last one, which frees the key.
const (
	// cancelKeyed cancels the waiting job of kind $1 with the key $2 at $3.
	// One cancelled before — by its ID, with its group — gives up its key
	// instead, so that only the job cancelled here is found by it below.
	cancelKeyed = `UPDATE gosei_jobs SET
	state = 'cancelled',
	finished_at = CASE WHEN state = 'pending' THEN $3::timestamptz ELSE finished_at END,
	unique_key = CASE WHEN state = 'pending' THEN unique_key END
WHERE kind = $1 AND unique_key = $2 AND state IN ('pending', 'cancelled')`

	// keyed are the jobs — one or none — cancelKeyed cancelled; $1 is the
	// kind and the key.
	keyed = `FROM gosei_jobs WHERE kind = ($1::text[])[1] AND unique_key = ($1::text[])[2] AND state = 'cancelled'`

	freeKey = `UPDATE gosei_jobs SET unique_key = NULL WHERE kind = $1 AND unique_key = $2 AND state = 'cancelled'`
)

var (
	lockGroupOfKeyed = lockGroupsOf(`SELECT id ` + keyed)
	endGroupOfKeyed  = endGroups(`SELECT group_key ` + keyed + ` AND group_key IS NOT NULL`)
)

// Cancel cancels the waiting job of the kind enqueued with the key, in the
// transaction ctx carries — of db.Tx or of gormdb's Tx — or at once: the
// order is paid and its expiry cancelled together, or neither. See
// jobs.Canceler.
func (q *Queue) Cancel(ctx context.Context, kind, key string) error {
	if q.kinds == nil {
		return errors.New("jobqueue: the queue is not part of the application; register it with app.Use")
	}
	if err := jobs.CheckUnique(kind, key); err != nil {
		return err
	}
	if q.kinds[kind] == nil {
		return fmt.Errorf("jobqueue: no module handles %q; Cancel takes the JobName of a job", kind)
	}
	now := q.clock.Now()
	job := []string{kind, key}
	err := q.inTx(ctx, "cancel the job "+kind+" by its key",
		statement{cancelKeyed, []any{kind, key, now}},
		statement{lockGroupOfKeyed, []any{job}},
		statement{endGroupOfKeyed, []any{job, q.hooked, now}},
		statement{freeKey, []any{kind, key}},
	)
	if err != nil {
		return err
	}
	q.log.DebugContext(ctx, "jobs.cancelled", "kind", kind, "unique", key)
	return nil
}
