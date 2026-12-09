package jobqueue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/jobs"
)

// The scheduler.
//
// Every schedule has a row in gosei_jobs_schedules holding its next tick
// not yet enqueued. The scheduler of every instance reads the rows of the
// schedules of the application; for each whose next tick has come, it
// takes the latest tick at or before now — skipping the ticks before it,
// missed while no instance ran — and, in one transaction, moves the row
// to the tick after it, only if nobody moved it meanwhile, and enqueues
// the job of the tick. The instance that moves the row enqueues; the
// others find it moved and do nothing. The job's uniqueness key (the
// schedule and the tick) makes a second enqueue of one tick impossible
// even so.
//
// A schedule gets its row the first time an instance with it starts, with
// the first tick after that moment: ticks before a schedule existed are
// not missed ticks. When its cron expression or zone changes, the row
// starts again from the first tick of the new expression after that
// moment. A schedule removed from the code keeps its row, which no
// instance reads any more.

const upsertSchedule = `INSERT INTO gosei_jobs_schedules (name, spec, zone, next_tick) VALUES ($1, $2, $3, $4)
ON CONFLICT (name) DO UPDATE SET spec = EXCLUDED.spec, zone = EXCLUDED.zone, next_tick = EXCLUDED.next_tick
WHERE gosei_jobs_schedules.spec <> EXCLUDED.spec OR gosei_jobs_schedules.zone <> EXCLUDED.zone`

// schedule runs the scheduler until ctx ends.
func (q *Queue) schedule(ctx context.Context) {
	registered := false
	for ctx.Err() == nil {
		if !registered {
			if err := q.register(ctx); err != nil {
				if ctx.Err() == nil {
					q.log.WarnContext(ctx, "jobs.queue.failed", "err", err)
				}
				relay.Sleep(ctx, min(q.cfg.PollInterval, time.Second))
				continue
			}
			registered = true
		}
		next, err := q.fire(ctx)
		if err != nil {
			if ctx.Err() == nil {
				q.log.WarnContext(ctx, "jobs.queue.failed", "err", err)
			}
			relay.Sleep(ctx, min(q.cfg.PollInterval, time.Second))
			continue
		}
		at := q.clock.Now().Add(q.cfg.PollInterval)
		if !next.IsZero() && next.Before(at) {
			at = next
		}
		select {
		case <-q.clock.WakeAt(at):
		case <-ctx.Done():
		}
	}
}

// register gives every schedule of the application its row.
func (q *Queue) register(ctx context.Context) error {
	now := q.clock.Now()
	batch := &pgx.Batch{}
	for _, name := range q.scheduled {
		s := q.schedules[name]
		batch.Queue(upsertSchedule, s.Name, s.Spec, s.Zone, s.Next(now))
	}
	return wrap("register the schedules", q.db.Pool().SendBatch(ctx, batch).Close())
}

// fire enqueues the due ticks and returns the earliest next tick.
func (q *Queue) fire(ctx context.Context) (time.Time, error) {
	rows, err := q.db.Pool().Query(ctx, `SELECT name, next_tick FROM gosei_jobs_schedules WHERE name = ANY($1)`, q.scheduled)
	if err != nil {
		return time.Time{}, wrap("read the schedules", err)
	}
	ticks := map[string]time.Time{}
	for rows.Next() {
		var name string
		var next time.Time
		if err := rows.Scan(&name, &next); err != nil {
			rows.Close()
			return time.Time{}, wrap("read the schedules", err)
		}
		ticks[name] = next
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, wrap("read the schedules", err)
	}

	now := q.clock.Now()
	var earliest time.Time
	for name, next := range ticks {
		s := q.schedules[name]
		if next.After(now) {
			if earliest.IsZero() || next.Before(earliest) {
				earliest = next
			}
			continue
		}
		tick, skipped := s.Latest(next, now)
		following := s.Next(tick)
		var moved bool
		err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE gosei_jobs_schedules SET next_tick = $2, last_tick = $3 WHERE name = $1 AND next_tick = $4`,
				name, following, tick, next)
			if err != nil {
				return err
			}
			if moved = tag.RowsAffected() == 1; !moved {
				return nil // another instance did it
			}
			_, err = tx.Exec(ctx, insertJob, s.Kind, string(s.Payload), tick, s.UniqueKey(tick), "", "", "", "", now, jobs.NewID())
			return err
		})
		if err != nil {
			return time.Time{}, wrap("enqueue the tick of schedule "+name, err)
		}
		if moved {
			if skipped > 0 {
				q.log.WarnContext(ctx, "jobs.schedule.missed", "schedule", name, "skipped", skipped, "tick", tick)
			}
			q.log.InfoContext(ctx, "jobs.scheduled", "schedule", name, "kind", s.Kind, "tick", tick)
		}
		if !following.IsZero() && (earliest.IsZero() || following.Before(earliest)) {
			earliest = following
		}
	}
	return earliest, nil
}
