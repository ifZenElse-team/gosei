package outbox

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/logger"
)

// The relay.
//
// A worker claims one due delivery at a time with a short statement: it
// locks the first pending row it can (FOR UPDATE SKIP LOCKED, so relays of
// several instances never wait for each other or take the same row),
// counts the attempt and moves the next attempt a lease into the future.
// Then, outside any transaction, it runs the handler, and records the
// outcome only if the delivery is still the one it claimed. A relay that
// dies leaves the row pending; when the lease runs out another relay
// claims it again — at least once. Since the attempt is counted at the
// claim, an event that kills the process every time is parked like any
// other failure.
//
// A relay never takes back a delivery its instance holds (relay.Held):
// from the claim until the outcome is written — the handler running, or
// returned with the outcome on its way to the database — the delivery is
// the instance's, however long that takes. Another instance takes it once
// the lease has run out; the outcome of the first, written late, then
// changes nothing, and is logged as events.superseded, not as delivered.

const claim = `UPDATE gosei_outbox_deliveries d
SET attempts = d.attempts + 1, next_attempt_at = now() + $2 * interval '1 millisecond'
FROM gosei_outbox_events e
WHERE e.id = d.event_id AND d.id = (
	SELECT id FROM gosei_outbox_deliveries
	WHERE state = 'pending' AND next_attempt_at <= now() AND subscriber = ANY($1) AND id <> ALL($3::bigint[])
	ORDER BY id
	LIMIT 1
	FOR UPDATE SKIP LOCKED
)
RETURNING d.id, d.subscriber, d.attempts, e.id::text, e.name, e.payload, e.request_id, e.trace_id, e.user_id, e.published_at, e.source`

type claimed struct {
	id          int64
	subscriber  string
	attempt     int
	eventID     string
	event       string
	payload     []byte
	requestID   string
	traceID     string
	userID      string
	publishedAt time.Time
	source      string
}

// work claims and delivers until loops ends. Handlers run with a context
// derived from handlers.
func (o *Outbox) work(loops, handlers context.Context) {
	for loops.Err() == nil {
		wake := o.wake.Wait() // before the claim, so no wake-up is missed
		// A claim is not cut by the stop: one cancelled after the database
		// committed it would hold the delivery for a lease.
		d, err := o.claim(handlers)
		if err != nil {
			if loops.Err() != nil {
				return
			}
			o.log.WarnContext(loops, "events.relay.failed", "err", err)
			relay.Sleep(loops, min(o.cfg.PollInterval, time.Second))
			continue
		}
		if d == nil {
			timer := time.NewTimer(o.untilDue(loops))
			select {
			case <-wake:
			case <-timer.C:
			case <-loops.Done():
			}
			timer.Stop()
			continue
		}
		o.held.Hold(d.id, d)
		if loops.Err() != nil {
			return // held: Stop releases it
		}
		o.deliver(handlers, d)
	}
}

// releaseHeld gives back what the instance holds at its stop — deliveries
// claimed whose outcome is not recorded: their handler was cut, or never
// ran. The attempt does not count, and the delivery is due at once; the
// relays of every instance are woken, so that another one takes it now,
// not after the lease. It runs past the deadline of the shutdown, on its
// own context (relay.ReleaseTimeout). It returns how many it released.
func (o *Outbox) releaseHeld(reason string) int {
	held := o.held.Take()
	ids, attempts := make([]int64, len(held)), make([]int32, len(held))
	for i, d := range held {
		ids[i], attempts[i] = d.id, int32(d.attempt)
	}
	ctx, cancel := context.WithTimeout(context.Background(), relay.ReleaseTimeout)
	defer cancel()
	var released []int64
	err := pgx.BeginFunc(ctx, o.db.Pool(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE gosei_outbox_deliveries d SET attempts = d.attempts - 1, next_attempt_at = now()
			FROM unnest($1::bigint[], $2::integer[]) AS h(id, attempt)
			WHERE d.id = h.id AND d.attempts = h.attempt AND d.state = 'pending'
			RETURNING d.id`, ids, attempts)
		if err != nil {
			return err
		}
		if released, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, notify) // delivered at the commit
		return err
	})
	if err != nil {
		// Their leases run out, and another instance takes them then.
		o.log.Error("events.relay.failed", "held", len(held), "err", wrap("release the deliveries held at the stop", err))
		return 0
	}
	byID := make(map[int64]*claimed, len(held))
	for _, d := range held {
		byID[d.id] = d
	}
	for _, id := range released {
		d := byID[id]
		o.log.Info("events.released", "event", d.event, "event_id", d.eventID, "subscriber", d.subscriber, "reason", reason)
	}
	return len(released)
}

func (o *Outbox) claim(ctx context.Context) (*claimed, error) {
	var d claimed
	err := o.db.Pool().QueryRow(ctx, claim, o.names, o.cfg.lease().Milliseconds(), o.held.IDs()).Scan(
		&d.id, &d.subscriber, &d.attempt, &d.eventID, &d.event, &d.payload, &d.requestID, &d.traceID, &d.userID, &d.publishedAt, &d.source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrap("claim a delivery", err)
	}
	return &d, nil
}

// untilDue is how long a worker with nothing to do sleeps: until the next
// retry falls due, at most PollInterval. The deliveries the instance
// holds, which its claims leave alone, are left out.
func (o *Outbox) untilDue(ctx context.Context) time.Duration {
	var seconds *float64
	err := o.db.Pool().QueryRow(ctx,
		`SELECT EXTRACT(EPOCH FROM min(next_attempt_at) - now())::float8 FROM gosei_outbox_deliveries
		WHERE state = 'pending' AND subscriber = ANY($1) AND id <> ALL($2::bigint[])`, o.names, o.held.IDs()).Scan(&seconds)
	if err != nil || seconds == nil {
		return o.cfg.PollInterval
	}
	return min(max(time.Duration(*seconds*float64(time.Second)), 10*time.Millisecond), o.cfg.PollInterval)
}

func (o *Outbox) deliver(handlers context.Context, d *claimed) {
	ctx := handlers
	if d.requestID != "" {
		ctx = logger.WithRequestID(ctx, d.requestID)
	}
	if d.traceID != "" {
		ctx = logger.WithTraceID(ctx, d.traceID)
	}
	if d.userID != "" {
		ctx = logger.WithUserID(ctx, d.userID)
	}
	attrs := []any{"event", d.event, "event_id", d.eventID, "subscriber", d.subscriber, "attempt", d.attempt}
	if d.source != "" {
		attrs = append(attrs, "source", d.source)
	}

	sub := o.subs[d.subscriber]
	var err error
	started := time.Now()
	switch {
	case d.attempt > o.cfg.MaxAttempts:
		// The last attempt was claimed and never recorded.
		err = errors.New("the last attempt did not finish: the instance stopped or the handler outlived its lease (twice the timeout)")
		d.attempt = o.cfg.MaxAttempts
	default:
		hctx, cancel := context.WithTimeout(ctx, o.cfg.Timeout)
		var finished bool
		finished, err = relay.Run(handlers, func() error {
			return sub.Deliver(hctx, events.Delivery{
				ID: d.eventID, Event: d.event, Subscriber: d.subscriber, Attempt: d.attempt, PublishedAt: d.publishedAt, Source: d.source,
			}, d.payload)
		})
		cancel()
		if !finished || err != nil && handlers.Err() != nil {
			// Cut by the shutdown — the handler abandoned if it did not
			// return —: not a failure of the handler. The delivery stays
			// held, and Stop releases it.
			return
		}
	}
	defer o.held.Drop(d.id)

	// Recorded even when the handlers were cancelled at shutdown, and
	// logged once it is.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err == nil {
		o.record(ctx, rctx, attrs, "events.delivered", slog.LevelInfo, []any{"duration", time.Since(started)},
			`UPDATE gosei_outbox_deliveries SET state = 'delivered', delivered_at = now(), last_error = NULL
			WHERE id = $1 AND attempts = $2 AND state = 'pending'`, d.id, d.attempt)
		return
	}
	msg := relay.FirstLine(err.Error())
	if d.attempt >= o.cfg.MaxAttempts || errors.Is(err, events.ErrUndecodable) {
		// The last attempt, or a payload that will not decode however
		// often it is tried.
		o.record(ctx, rctx, attrs, "events.parked", slog.LevelError, []any{"err", err},
			`UPDATE gosei_outbox_deliveries SET state = 'failed', attempts = $2, last_error = $3
			WHERE id = $1 AND attempts >= $2 AND state = 'pending'`, d.id, d.attempt, msg)
		return
	}
	wait := o.cfg.backoff(d.attempt)
	o.record(ctx, rctx, attrs, "events.retry", slog.LevelWarn, []any{"retry_in", wait, "err", err},
		`UPDATE gosei_outbox_deliveries SET next_attempt_at = now() + $3 * interval '1 millisecond', last_error = $4
		WHERE id = $1 AND attempts = $2 AND state = 'pending'`, d.id, d.attempt, wait.Milliseconds(), msg)
}

// record stores the outcome of a delivery with sql, and then logs it as
// msg. When it fails the lease runs out and the delivery is tried again.
// When the delivery is no longer the attempt claimed — another instance
// took it back after the lease, or it was changed by hand — nothing is
// stored, and the outcome is logged as events.superseded.
func (o *Outbox) record(ctx, rctx context.Context, attrs []any, msg string, level slog.Level, extra []any, sql string, args ...any) {
	if o.beforeRecord != nil {
		o.beforeRecord()
	}
	tag, err := o.db.Pool().Exec(rctx, sql, args...)
	switch {
	case err != nil:
		o.log.ErrorContext(ctx, "events.relay.failed", append(attrs, "err", wrap("record the outcome of a delivery", err))...)
	case tag.RowsAffected() == 0:
		o.log.WarnContext(ctx, "events.superseded", append(attrs, "outcome", msg,
			"detail", "the outcome came after the lease ran out and another instance took the delivery back, or after the delivery was changed by hand: it was not recorded")...)
	default:
		o.counted.Add(subscriberOf(attrs), msg)
		o.log.Log(ctx, level, msg, append(attrs, extra...)...)
	}
}

// subscriberOf is the subscriber the attributes of a record of a delivery
// name.
func subscriberOf(attrs []any) string {
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i] == "subscriber" {
			s, _ := attrs[i+1].(string)
			return s
		}
	}
	return ""
}

// listen wakes the workers when a transaction that published events
// commits. While it cannot listen, the workers still poll.
func (o *Outbox) listen(ctx context.Context) {
	relay.Listen(ctx, o.db.Pool(), notifyChannel, o.wake.Broadcast, func(err error) {
		o.log.WarnContext(ctx, "events.relay.failed", "err", wrap("listen for notifications", err))
	}, o.cfg.PollInterval)
}

// clean deletes delivered deliveries older than the retention, then the
// events left without deliveries, at start and then periodically.
func (o *Outbox) clean(ctx context.Context) {
	every := min(max(o.cfg.Retention, time.Second), time.Hour)
	for {
		o.prune(ctx)
		if !relay.Sleep(ctx, every) {
			return
		}
	}
}

func (o *Outbox) prune(ctx context.Context) {
	ms := o.cfg.Retention.Milliseconds()
	for _, sql := range []string{
		`DELETE FROM gosei_outbox_deliveries WHERE id IN (
			SELECT id FROM gosei_outbox_deliveries
			WHERE state = 'delivered' AND delivered_at < now() - $1 * interval '1 millisecond' LIMIT 1000)`,
		`DELETE FROM gosei_outbox_events WHERE id IN (
			SELECT e.id FROM gosei_outbox_events e
			WHERE e.published_at < now() - $1 * interval '1 millisecond'
			AND NOT EXISTS (SELECT 1 FROM gosei_outbox_deliveries d WHERE d.event_id = e.id) LIMIT 1000)`,
		`DELETE FROM gosei_outbox_unheard WHERE id IN (
			SELECT id FROM gosei_outbox_unheard
			WHERE published_at < now() - $1 * interval '1 millisecond' LIMIT 1000)`,
	} {
		for {
			tag, err := o.db.Pool().Exec(ctx, sql, ms)
			if err != nil {
				if ctx.Err() == nil {
					o.log.WarnContext(ctx, "events.relay.failed", "err", wrap("delete old deliveries", err))
				}
				return
			}
			if tag.RowsAffected() < 1000 {
				break
			}
		}
	}
}
