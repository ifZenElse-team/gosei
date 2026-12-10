package outbox

import (
	"context"
	"errors"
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

const claim = `UPDATE gosei_outbox_deliveries d
SET attempts = d.attempts + 1, next_attempt_at = now() + $2 * interval '1 millisecond'
FROM gosei_outbox_events e
WHERE e.id = d.event_id AND d.id = (
	SELECT id FROM gosei_outbox_deliveries
	WHERE state = 'pending' AND next_attempt_at <= now() AND subscriber = ANY($1)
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
		if loops.Err() != nil {
			o.release(handlers, d, "the instance stopped before the handler ran")
			return
		}
		o.deliver(handlers, d)
	}
}

// release gives back a claimed delivery whose handler did not run or was
// cut by the shutdown: the attempt does not count, and the delivery is due
// at once — for another instance, which the commit wakes.
func (o *Outbox) release(ctx context.Context, d *claimed, why string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := o.db.Pool().Exec(ctx, `WITH r AS (
		UPDATE gosei_outbox_deliveries SET attempts = attempts - 1, next_attempt_at = now()
		WHERE id = $1 AND attempts = $2 AND state = 'pending' RETURNING 1
	) SELECT pg_notify('`+notifyChannel+`', '') FROM r`, d.id, d.attempt)
	attrs := []any{"event", d.event, "event_id", d.eventID, "subscriber", d.subscriber}
	if err != nil {
		// The lease runs out, and another instance takes it then.
		o.log.ErrorContext(ctx, "events.relay.failed", append(attrs, "err", wrap("release a delivery at shutdown", err))...)
		return
	}
	o.log.InfoContext(ctx, "events.released", append(attrs, "reason", why)...)
}

func (o *Outbox) claim(ctx context.Context) (*claimed, error) {
	var d claimed
	err := o.db.Pool().QueryRow(ctx, claim, o.names, o.cfg.lease().Milliseconds()).Scan(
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
// retry falls due, at most PollInterval.
func (o *Outbox) untilDue(ctx context.Context) time.Duration {
	var seconds *float64
	err := o.db.Pool().QueryRow(ctx,
		`SELECT EXTRACT(EPOCH FROM min(next_attempt_at) - now())::float8 FROM gosei_outbox_deliveries
		WHERE state = 'pending' AND subscriber = ANY($1)`, o.names).Scan(&seconds)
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
		err = sub.Deliver(hctx, events.Delivery{
			ID: d.eventID, Event: d.event, Subscriber: d.subscriber, Attempt: d.attempt, PublishedAt: d.publishedAt, Source: d.source,
		}, d.payload)
		cancel()
		if err != nil && handlers.Err() != nil {
			// Cut by the shutdown: not a failure of the handler.
			o.release(ctx, d, "the instance stopped during the handler: "+relay.FirstLine(err.Error()))
			return
		}
	}

	// Recorded even when the handlers were cancelled at shutdown.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err == nil {
		o.record(rctx, attrs, `UPDATE gosei_outbox_deliveries SET state = 'delivered', delivered_at = now(), last_error = NULL
			WHERE id = $1 AND attempts = $2 AND state = 'pending'`, d.id, d.attempt)
		o.log.InfoContext(ctx, "events.delivered", append(attrs, "duration", time.Since(started))...)
		return
	}
	msg := relay.FirstLine(err.Error())
	if d.attempt >= o.cfg.MaxAttempts {
		o.record(rctx, attrs, `UPDATE gosei_outbox_deliveries SET state = 'failed', attempts = $2, last_error = $3
			WHERE id = $1 AND attempts >= $2 AND state = 'pending'`, d.id, d.attempt, msg)
		o.log.ErrorContext(ctx, "events.parked", append(attrs, "err", err)...)
		return
	}
	wait := o.cfg.backoff(d.attempt)
	o.record(rctx, attrs, `UPDATE gosei_outbox_deliveries SET next_attempt_at = now() + $3 * interval '1 millisecond', last_error = $4
		WHERE id = $1 AND attempts = $2 AND state = 'pending'`, d.id, d.attempt, wait.Milliseconds(), msg)
	o.log.WarnContext(ctx, "events.retry", append(attrs, "retry_in", wait, "err", err)...)
}

// record stores the outcome of a delivery. When it fails the lease runs
// out and the delivery is tried again.
func (o *Outbox) record(ctx context.Context, attrs []any, sql string, args ...any) {
	if _, err := o.db.Pool().Exec(ctx, sql, args...); err != nil {
		o.log.ErrorContext(ctx, "events.relay.failed", append(attrs, "err", wrap("record the outcome of a delivery", err))...)
	}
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
