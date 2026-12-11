package jobqueue

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ifzenelse-team/gosei/jobs"
)

var _ jobs.Monitored = (*Queue)(nil)

// KindStats implements jobs.Monitored: the jobs in the table by kind — those
// of this application, and any other the table holds — and the outcomes
// this instance recorded. The web module serves them as metrics
// (jobs_queued, jobs_late_seconds, jobs_outcomes_total). Late is measured on
// the clock of the queue.
func (q *Queue) KindStats(ctx context.Context) ([]jobs.KindStats, error) {
	rows, err := q.db.Pool().Query(ctx, `SELECT kind,
		count(*) FILTER (WHERE state = 'pending' AND attempts = 0),
		count(*) FILTER (WHERE state = 'running'),
		count(*) FILTER (WHERE state = 'pending' AND attempts > 0),
		count(*) FILTER (WHERE state = 'failed'),
		coalesce(EXTRACT(EPOCH FROM $1 - min(run_at) FILTER (WHERE state = 'pending' AND run_at <= $1)), 0)::float8
		FROM gosei_jobs WHERE state IN ('pending', 'running', 'failed') GROUP BY kind`, q.clock.Now())
	if err != nil {
		return nil, wrap("read the jobs", err)
	}
	defer rows.Close()
	byKind := map[string]*jobs.KindStats{}
	stat := func(kind string) *jobs.KindStats {
		if byKind[kind] == nil {
			byKind[kind] = &jobs.KindStats{Kind: kind}
		}
		return byKind[kind]
	}
	for rows.Next() {
		var kind string
		var pending, running, retrying, parked int64
		var late float64
		if err := rows.Scan(&kind, &pending, &running, &retrying, &parked, &late); err != nil {
			return nil, wrap("read the jobs", err)
		}
		s := stat(kind)
		s.Pending, s.Running, s.Retrying, s.Parked = pending, running, retrying, parked
		s.Late = max(time.Duration(late*float64(time.Second)), 0)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("read the jobs", err)
	}
	for _, kind := range append(append([]string(nil), q.names...), q.counted.Names()...) {
		stat(kind)
	}
	out := make([]jobs.KindStats, 0, len(byKind))
	for kind, s := range byKind {
		s.Done = q.counted.Get(kind, "jobs.done")
		s.Retried = q.counted.Get(kind, "jobs.retry")
		s.ParkedHere = q.counted.Get(kind, "jobs.parked")
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b jobs.KindStats) int { return strings.Compare(a.Kind, b.Kind) })
	return out, nil
}
