package jobqueue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/jobs"
)

// The scheduler.
//
// Every schedule has a row in gosei_jobs_schedules holding its next tick
// not yet enqueued: a schedule of the code (jobs.Every) gets it from the
// instances that have it in their code, a dynamic one (Schedule) from the
// transaction that made it, with its job. The scheduler of every instance
// reads the due rows of the schedules of its code and the due dynamic
// ones of the kinds it handles; for each, it takes the latest tick at or
// before now — skipping the ticks before it, missed while no instance ran
// — and, in one transaction, moves the row to the tick after it, only if
// nobody moved or changed it meanwhile, and enqueues the job of the tick.
// The instance that moves the row enqueues; the others find it moved and
// do nothing. The job's uniqueness key (the schedule and the tick) makes a
// second enqueue of one tick impossible even so.
//
// A schedule of the code gets its row the first time an instance with it
// starts, with the first tick after that moment: ticks before a schedule
// existed are not missed ticks. When its cron expression or zone changes,
// the row starts again from the first tick of the new expression after
// that moment. A schedule removed from the code keeps its row, which no
// instance reads any more. A dynamic schedule is not part of any code:
// every instance reads it, until Unschedule deletes its row.

const upsertSchedule = `INSERT INTO gosei_jobs_schedules (name, spec, zone, next_tick) VALUES ($1, $2, $3, $4)
ON CONFLICT (name) DO UPDATE SET spec = EXCLUDED.spec, zone = EXCLUDED.zone, next_tick = EXCLUDED.next_tick
WHERE gosei_jobs_schedules.spec <> EXCLUDED.spec OR gosei_jobs_schedules.zone <> EXCLUDED.zone`

// upsertDynamic creates or changes the dynamic schedule $1. A change of
// the expression or the zone starts it again from $4, the first tick of
// the new one; a change of the job keeps the next tick.
const upsertDynamic = `INSERT INTO gosei_jobs_schedules AS s (name, spec, zone, next_tick, dynamic, kind, payload)
VALUES ($1, $2, $3, $4, true, $5, $6::jsonb)
ON CONFLICT (name) DO UPDATE SET spec = excluded.spec, zone = excluded.zone, kind = excluded.kind, payload = excluded.payload,
	next_tick = CASE WHEN s.spec <> excluded.spec OR s.zone <> excluded.zone THEN excluded.next_tick ELSE s.next_tick END
WHERE s.dynamic`

// mySchedules selects the rows of the schedules of the code ($1) and the
// dynamic schedules of the kinds the application handles ($2).
const mySchedules = `((name = ANY($1) AND NOT dynamic) OR (dynamic AND kind = ANY($2)))`

// Schedule creates or changes a dynamic schedule in the transaction ctx
// carries — of db.Tx or of gormdb's Tx — or at once without one. The
// schedulers are woken when it is committed. See jobs.Scheduler.
func (q *Queue) Schedule(ctx context.Context, name, spec, zone string, job jobs.Job) error {
	if q.kinds == nil {
		return errors.New("jobqueue: the queue is not part of the application; register it with app.Use")
	}
	s, err := jobs.NewSchedule(name, spec, zone, job)
	if err != nil {
		return err
	}
	if q.kinds[s.Kind] == nil {
		return fmt.Errorf("jobqueue: schedule %q: no module handles %q; register a handler with jobs.On in the module that executes it", name, s.Kind)
	}
	err = q.inTx(ctx, "store schedule "+name,
		statement{upsertDynamic, []any{s.Name, s.Spec, s.Zone, s.Next(q.clock.Now()), s.Kind, string(s.Payload)}},
		statement{notify, nil})
	if err != nil {
		return err
	}
	q.log.InfoContext(ctx, "jobs.schedule.stored", "schedule", name, "spec", spec, "zone", zone, "kind", s.Kind)
	return nil
}

// Unschedule deletes a dynamic schedule in the transaction ctx carries, or
// at once without one. See jobs.Scheduler.
func (q *Queue) Unschedule(ctx context.Context, name string) error {
	return q.inTx(ctx, "delete schedule "+name,
		statement{`DELETE FROM gosei_jobs_schedules WHERE name = $1 AND dynamic`, []any{name}})
}

// Scheduled returns a schedule of the code or a dynamic one, in the
// transaction of db.Tx ctx carries if there is one. See jobs.Scheduler.
func (q *Queue) Scheduled(ctx context.Context, name string) (jobs.ScheduleInfo, error) {
	found, err := q.ScheduledMany(ctx, name)
	if err != nil {
		return jobs.ScheduleInfo{}, err
	}
	info, ok := found[name]
	if !ok {
		return jobs.ScheduleInfo{}, jobs.ErrNoSchedule
	}
	return info, nil
}

// ScheduledMany returns the schedules of names that exist, in one
// statement, in the transaction of db.Tx ctx carries if there is one. See
// jobs.Scheduler.
func (q *Queue) ScheduledMany(ctx context.Context, names ...string) (map[string]jobs.ScheduleInfo, error) {
	found := make(map[string]jobs.ScheduleInfo, len(names))
	if len(names) == 0 {
		return found, nil
	}
	rows, err := q.db.Conn(ctx).Query(ctx, `SELECT name, spec, zone, next_tick, last_tick, dynamic, kind FROM gosei_jobs_schedules WHERE name = ANY($1)`, names)
	if err != nil {
		return nil, wrap("read schedules", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			info       jobs.ScheduleInfo
			next, last *time.Time
			kind       *string
		)
		if err := rows.Scan(&info.Name, &info.Spec, &info.Zone, &next, &last, &info.Dynamic, &kind); err != nil {
			return nil, wrap("read schedules", err)
		}
		code := q.schedules[info.Name]
		if !info.Dynamic && code == nil {
			continue // of the code of another version, which this one does not declare
		}
		if kind != nil {
			info.Kind = *kind
		} else {
			info.Kind = code.Kind
		}
		if next != nil {
			info.Next = *next
		}
		if last != nil {
			info.Last = *last
		}
		found[info.Name] = info
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("read schedules", err)
	}
	for _, name := range names {
		if _, ok := found[name]; !ok {
			if code := q.schedules[name]; code != nil {
				// Not yet registered by a running instance: its first tick.
				found[name] = jobs.ScheduleInfo{Name: name, Spec: code.Spec, Zone: code.Zone, Kind: code.Kind, Next: code.Next(q.clock.Now())}
			}
		}
	}
	return found, nil
}

// scheduler runs the schedules until ctx ends.
func (q *Queue) scheduler(ctx context.Context) {
	registered := len(q.scheduled) == 0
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
		wake := q.wake.Wait()
		next, err := q.fire(ctx)
		if err != nil {
			if ctx.Err() == nil {
				q.log.WarnContext(ctx, "jobs.queue.failed", "err", err)
			}
			relay.Sleep(ctx, min(q.cfg.PollInterval, time.Second))
			continue
		}
		now := q.clock.Now()
		if !next.IsZero() && !next.After(now) {
			// More is due, or a row could not be moved: look again soon.
			relay.Sleep(ctx, 100*time.Millisecond)
			continue
		}
		at := now.Add(q.cfg.PollInterval)
		if !next.IsZero() && next.Before(at) {
			at = next
		}
		select {
		case <-q.clock.WakeAt(at):
		case <-wake:
			// Woken by every enqueue and by a stored schedule: at most ten
			// looks a second.
			relay.Sleep(ctx, 100*time.Millisecond)
		case <-ctx.Done():
		}
	}
}

// register gives every schedule of the code its row.
func (q *Queue) register(ctx context.Context) error {
	now := q.clock.Now()
	batch := &pgx.Batch{}
	for _, name := range q.scheduled {
		s := q.schedules[name]
		batch.Queue(upsertSchedule, s.Name, s.Spec, s.Zone, s.Next(now))
	}
	return wrap("register the schedules", q.db.Pool().SendBatch(ctx, batch).Close())
}

// due is the row of a schedule whose tick has come.
type due struct {
	name, spec, zone string
	next             time.Time
	dynamic          bool
	kind             *string
	payload          []byte
}

// fire enqueues the due ticks and returns the earliest next tick.
func (q *Queue) fire(ctx context.Context) (time.Time, error) {
	now := q.clock.Now()
	rows, err := q.db.Pool().Query(ctx, `SELECT name, spec, zone, next_tick, dynamic, kind, payload FROM gosei_jobs_schedules
		WHERE `+mySchedules+` AND next_tick <= $3 ORDER BY next_tick LIMIT 1000`, q.scheduled, q.names, now)
	if err != nil {
		return time.Time{}, wrap("read the schedules", err)
	}
	ticks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (due, error) {
		var d due
		err := row.Scan(&d.name, &d.spec, &d.zone, &d.next, &d.dynamic, &d.kind, &d.payload)
		return d, err
	})
	if err != nil {
		return time.Time{}, wrap("read the schedules", err)
	}

	for _, d := range ticks {
		s := q.schedules[d.name]
		if d.dynamic {
			if s, err = jobs.RestoreSchedule(d.name, d.spec, d.zone, *d.kind, d.payload); err != nil {
				q.log.ErrorContext(ctx, "jobs.queue.failed", "schedule", d.name, "err", err)
				continue
			}
		}
		tick, skipped := s.Latest(d.next, now)
		following := s.Next(tick)
		var moved bool
		err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE gosei_jobs_schedules SET next_tick = $2, last_tick = $3
				WHERE name = $1 AND next_tick = $4 AND spec = $5 AND zone = $6`,
				d.name, following, tick, d.next, d.spec, d.zone)
			if err != nil {
				return err
			}
			if moved = tag.RowsAffected() == 1; !moved {
				return nil // another instance did it, or the schedule changed
			}
			var r jobRows
			r.add(s.Kind, s.Payload, tick, s.UniqueKey(tick), "")
			_, err = tx.Exec(ctx, insertJobs, r.args(context.Background(), now)...)
			return err
		})
		if err != nil {
			return time.Time{}, wrap("enqueue the tick of schedule "+d.name, err)
		}
		if moved {
			if skipped > 0 {
				q.log.WarnContext(ctx, "jobs.schedule.missed", "schedule", d.name, "skipped", skipped, "tick", tick)
			}
			q.log.InfoContext(ctx, "jobs.scheduled", "schedule", d.name, "kind", s.Kind, "tick", tick)
		}
	}
	if len(ticks) == 1000 {
		return now, nil // there is more
	}
	var earliest *time.Time
	err = q.db.Pool().QueryRow(ctx, `SELECT min(next_tick) FROM gosei_jobs_schedules WHERE `+mySchedules,
		q.scheduled, q.names).Scan(&earliest)
	if err != nil {
		return time.Time{}, wrap("read the schedules", err)
	}
	if earliest == nil {
		return time.Time{}, nil
	}
	return *earliest, nil
}
