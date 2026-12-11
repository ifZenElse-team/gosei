package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/logger"
)

// BrokerSubscriber is the module part of the name of the deliveries to the
// broker: "broker:orders.created". It is the name of the broker adapters'
// module, so no module of an application can have it.
const BrokerSubscriber = "broker"

// WithBroker connects the outbox to a broker, in both directions.
//
// Outgoing: the events listed in public — values of their types, e.g.
// orders.Created{} — are relayed to the broker after they are stored,
// under the subject Broker.Subject gives their name, in the envelope of the
// framework (events.Envelope) with the application name as its source.
// Every other event stays in the application: an event leaves only when
// main.go lists it. Publish stores, besides the deliveries to the modules,
// one delivery to the broker ("broker:<event>"); one relay at a time, of
// any instance, publishes them in the order they were stored, at least
// once, and marks them delivered. While the broker is unavailable the
// events wait in the table, in order, and nothing else is held up; a
// message the broker refuses for good (events.ErrBrokerRejected) is parked
// like a failed delivery.
//
// Incoming: for every event a module subscribes to with events.OnExternal,
// the outbox consumes the subject of that event as the consumer group named
// after the application, so that its instances share the messages. A
// message is stored as an event — de-duplicated by its event ID — with one
// delivery for every module subscribed to it, and acknowledged to the
// broker only then; the deliveries go through the same relay as the
// events of the application: retries, parking, "events status|retry",
// Wait. A message that is not an envelope, or an event no module
// subscribes to, is kept in gosei_outbox_rejected with the reason and
// acknowledged, so that it does not block the ones after it; "events
// status" lists them.
//
// Register the broker before the outbox, so that it starts before and
// stops after it.
func WithBroker(b events.Broker, public ...events.Event) Option {
	return func(o *Outbox) {
		o.broker = b
		o.public = public
	}
}

// checkBroker checks the wiring of the broker in Init.
func (o *Outbox) checkBroker(app *gosei.App, subs []*events.Subscription) error {
	o.publicNames, o.toBroker = nil, nil
	if o.broker == nil {
		if len(o.foreign) > 0 {
			for _, s := range subs {
				if s.External {
					return fmt.Errorf("outbox: module %q subscribes to %q, an event of another service (events.OnExternal), but the outbox has no broker; "+
						"connect one in main.go with outbox.New(db, cfg.Events, outbox.WithBroker(broker, …))", s.Module, s.Event)
				}
			}
		}
		return nil
	}
	for _, m := range app.Modules() {
		if m.Name() == BrokerSubscriber {
			if _, ok := m.(events.Subscriber); ok {
				return fmt.Errorf("outbox: a module named %q subscribes to events; the name is the one of the deliveries to the broker — rename the module", BrokerSubscriber)
			}
		}
	}
	for _, e := range o.public {
		msg, err := events.NewMessage(e)
		if err != nil {
			return fmt.Errorf("outbox: WithBroker lists an event that cannot be published: %w", err)
		}
		if subs := o.external[msg.Name]; len(subs) > 0 {
			return fmt.Errorf("outbox: %q is listed as an event of this application in WithBroker, and module %q subscribes to it as an event of another service (events.OnExternal); "+
				"an event has one publisher", msg.Name, subs[0].Module)
		}
		if !slices.Contains(o.publicNames, msg.Name) {
			o.publicNames = append(o.publicNames, msg.Name)
		}
	}
	slices.Sort(o.publicNames)
	for _, name := range o.publicNames {
		o.toBroker = append(o.toBroker, BrokerSubscriber+":"+name)
	}
	return nil
}

// startBroker starts the relay to the broker and a consumer for every
// external event. It declares the consumer groups first, so that a message
// published once Start has returned is kept for the application; a broker
// that does not answer is logged and does not fail the start.
func (o *Outbox) startBroker(loops, handlers context.Context) {
	if len(o.toBroker) > 0 {
		o.running.Go(func() { o.relayToBroker(loops, handlers) })
	}
	if len(o.foreign) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(loops, min(o.cfg.Timeout, 5*time.Second))
	for _, name := range o.foreign {
		if err := o.broker.Declare(ctx, o.consumer(name)); err != nil {
			o.state.failed(loops, err)
			break
		}
	}
	cancel()
	for _, name := range o.foreign {
		o.running.Go(func() { o.consume(loops, name) })
	}
}

func (o *Outbox) consumer(event string) events.BrokerConsumer {
	return events.BrokerConsumer{Group: o.app, Subject: o.broker.Subject(event), RetryDelay: o.cfg.MinBackoff}
}

// The relay to the broker.
//
// One relay at a time publishes: it takes a transaction-scoped advisory
// lock, reads the oldest pending deliveries to the broker, publishes them
// one after the other, and marks the published ones delivered in the same
// transaction. The relays of other instances find the lock taken and wait
// for the next wake-up. A relay that dies before the commit leaves the
// deliveries pending; the next one publishes them again, and the broker
// drops the copies by their event ID. A failure that is not a rejection
// stops the batch at the event that failed, so that the order is kept.

const (
	brokerLock  = `SELECT pg_try_advisory_xact_lock(hashtext('gosei_outbox_broker'))`
	brokerBatch = 100

	pendingToBroker = `SELECT d.id, e.id::text, e.name, e.payload, e.request_id, e.trace_id, e.published_at
FROM gosei_outbox_deliveries d JOIN gosei_outbox_events e ON e.id = d.event_id
WHERE d.state = 'pending' AND d.subscriber = ANY($1)
ORDER BY d.id
LIMIT $2`
)

type outgoing struct {
	delivery    int64
	eventID     string
	event       string
	payload     []byte
	requestID   string
	traceID     string
	publishedAt time.Time
}

func (o *Outbox) relayToBroker(ctx, handlers context.Context) {
	failures := 0
	for ctx.Err() == nil {
		wake := o.wake.Wait()
		// A batch under way when the application stops is finished.
		n, busy, err := o.relayBatch(handlers)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			failures++
			if be, ok := errors.AsType[*brokerError](err); ok {
				o.state.failed(ctx, be.err)
			} else {
				o.log.WarnContext(ctx, "events.relay.failed", "err", err) // the database
			}
			relay.Sleep(ctx, min(o.cfg.backoff(failures), o.cfg.PollInterval))
			continue
		case n > 0:
			failures = 0
			o.state.ok(ctx)
			if n == brokerBatch {
				continue
			}
		}
		_ = busy // another instance relays; it is woken like this one
		timer := time.NewTimer(o.cfg.PollInterval)
		select {
		case <-wake:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
}

// relayBatch publishes one batch. It returns how many it published, and
// busy when another relay holds the lock.
func (o *Outbox) relayBatch(ctx context.Context) (n int, busy bool, err error) {
	tx, err := o.db.Pool().Begin(ctx)
	if err != nil {
		return 0, false, wrap("begin the relay to the broker", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var locked bool
	if err := tx.QueryRow(ctx, brokerLock).Scan(&locked); err != nil {
		return 0, false, wrap("lock the relay to the broker", err)
	}
	if !locked {
		return 0, true, nil
	}
	rows, err := tx.Query(ctx, pendingToBroker, o.toBroker, brokerBatch)
	if err != nil {
		return 0, false, wrap("read the events for the broker", err)
	}
	batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (outgoing, error) {
		var m outgoing
		err := r.Scan(&m.delivery, &m.eventID, &m.event, &m.payload, &m.requestID, &m.traceID, &m.publishedAt)
		return m, err
	})
	if err != nil {
		return 0, false, wrap("read the events for the broker", err)
	}
	if len(batch) == 0 {
		return 0, false, nil
	}

	var done []int64
	var failure error
	var counted [][2]string // subscriber, outcome: counted once committed
	for _, m := range batch {
		sub := BrokerSubscriber + ":" + m.event
		attrs := []any{"event", m.event, "event_id", m.eventID, "subscriber", sub}
		pctx := logger.WithTraceID(logger.WithRequestID(ctx, m.requestID), m.traceID)
		err := o.publishToBroker(ctx, m)
		if err == nil {
			done = append(done, m.delivery)
			counted = append(counted, [2]string{sub, "events.delivered"})
			o.log.InfoContext(pctx, "events.relayed", append(attrs, "subject", o.broker.Subject(m.event))...)
			continue
		}
		msg := relay.FirstLine(err.Error())
		if errors.Is(err, events.ErrBrokerRejected) {
			if _, err := tx.Exec(ctx, `UPDATE gosei_outbox_deliveries SET state = 'failed', attempts = attempts + 1, last_error = $2 WHERE id = $1`,
				m.delivery, msg); err != nil {
				return 0, false, wrap("park an event the broker rejected", err)
			}
			counted = append(counted, [2]string{sub, "events.parked"})
			o.log.ErrorContext(pctx, "events.parked", append(attrs, "err", err)...)
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE gosei_outbox_deliveries SET attempts = attempts + 1, last_error = $2 WHERE id = $1`,
			m.delivery, msg); err != nil {
			return 0, false, wrap("record a failure of the broker", err)
		}
		counted = append(counted, [2]string{sub, "events.retry"})
		failure = err
		break
	}
	if len(done) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE gosei_outbox_deliveries SET state = 'delivered', delivered_at = now(), attempts = attempts + 1, last_error = NULL
			WHERE id = ANY($1)`, done); err != nil {
			return 0, false, wrap("mark the events relayed", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, wrap("mark the events relayed", err)
	}
	for _, c := range counted {
		o.counted.Add(c[0], c[1])
	}
	if failure != nil {
		return len(done), false, &brokerError{failure}
	}
	return len(done), false, nil
}

// brokerError is a failure of the broker, not of the database: it is
// logged as the broker being unavailable.
type brokerError struct{ err error }

func (e *brokerError) Error() string { return "outbox: publish to the broker: " + e.err.Error() }
func (e *brokerError) Unwrap() error { return e.err }

func (o *Outbox) publishToBroker(ctx context.Context, m outgoing) error {
	env := events.NewEnvelope(events.Message{ID: m.eventID, Name: m.event, Payload: m.payload, PublishedAt: m.publishedAt},
		o.app, m.requestID, m.traceID)
	data, err := env.Encode()
	if err != nil {
		return fmt.Errorf("encode the envelope: %w: %w", err, events.ErrBrokerRejected)
	}
	pctx, cancel := context.WithTimeout(ctx, o.cfg.Timeout)
	defer cancel()
	return o.broker.Publish(pctx, events.BrokerMessage{ID: m.eventID, Subject: o.broker.Subject(m.event), Data: data})
}

// The inbox.

// consume receives the messages of one external event until ctx ends,
// and tries again after a failure of the broker.
func (o *Outbox) consume(ctx context.Context, event string) {
	c := o.consumer(event)
	failures := 0
	for ctx.Err() == nil {
		err := o.broker.Declare(ctx, c)
		if err == nil {
			o.state.ok(ctx)
			err = o.broker.Consume(ctx, c, o.receive)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			o.state.failed(ctx, err)
		} else {
			failures = 0
		}
		relay.Sleep(ctx, min(o.cfg.backoff(max(failures, 1)), o.cfg.PollInterval))
	}
}

const storeReceived = `WITH event AS (
	INSERT INTO gosei_outbox_events (id, name, payload, request_id, trace_id, published_at, source)
	VALUES ($1::uuid, $2, $3::jsonb, $4, $5, $6, $7)
	ON CONFLICT (id) DO NOTHING
	RETURNING id
), deliveries AS (
	INSERT INTO gosei_outbox_deliveries (event_id, subscriber)
	SELECT event.id, s FROM event, jsonb_array_elements_text($8::jsonb) AS s
	RETURNING 1
)
SELECT count(*) FROM event`

// receive stores a message of the broker. It returns an error — the
// broker delivers the message again — only when the database fails. A
// message in hand when the application stops is stored, whatever the
// broker does with ctx: only the cut of the shutdown (the handlers'
// context) or the timeout ends it.
func (o *Outbox) receive(ctx context.Context, m events.BrokerMessage) error {
	o.mu.Lock()
	handlers := o.handlers
	o.mu.Unlock()
	ctx, cancel := relay.Bound(ctx, handlers, o.cfg.Timeout)
	defer cancel()
	env, subs, reason := o.accept(m)
	if reason != "" {
		return o.reject(ctx, m, env, reason)
	}
	stored, err := o.store(ctx, env, subs)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && strings.HasPrefix(pgErr.Code, "22") {
		// The database refuses the data itself (say, a \u0000 in the
		// JSON): delivering it again would not help.
		return o.reject(ctx, m, env, "the database refuses the event: "+pgErr.Message)
	}
	if err != nil {
		o.log.WarnContext(ctx, "events.relay.failed", "subject", m.Subject, "err", err)
		return err
	}
	rctx := logger.WithTraceID(logger.WithRequestID(ctx, keptRequestID(env)), env.TraceID())
	attrs := []any{"event", env.Type, "event_id", env.ID, "source", env.Source}
	if !stored {
		o.log.DebugContext(rctx, "events.duplicate", attrs...)
		return nil
	}
	o.log.InfoContext(rctx, "events.received", append(attrs, "subscribers", len(subs))...)
	return nil
}

// accept decodes and checks a message: it returns the envelope and the
// subscriptions it goes to, or the reason it cannot be stored. Since the
// application consumes the subject of each event it subscribes to, an
// event without subscribers came on the subject of another event.
func (o *Outbox) accept(m events.BrokerMessage) (events.Envelope, []*events.Subscription, string) {
	env, err := events.DecodeEnvelope(m.Data)
	if err != nil {
		return events.Envelope{}, nil, err.Error()
	}
	subs := o.external[env.Type]
	if len(subs) == 0 {
		return env, nil, fmt.Sprintf("no module of this application subscribes to %q with events.OnExternal", env.Type)
	}
	if want := o.subject(env.Type); m.Subject != "" && m.Subject != want {
		return env, nil, fmt.Sprintf("the event %q came on the subject %q; its subject is %q", env.Type, m.Subject, want)
	}
	return env, subs, ""
}

func (o *Outbox) subject(event string) string {
	if o.broker == nil {
		return ""
	}
	return o.broker.Subject(event)
}

// keptRequestID returns the request ID of the envelope when it is one a
// server would keep: the log never carries what another party chose.
func keptRequestID(env events.Envelope) string {
	if logger.ValidRequestID(env.RequestID) {
		return env.RequestID
	}
	return ""
}

// store writes the event and its deliveries, unless an event with its ID
// is stored already. It reports whether it wrote them.
func (o *Outbox) store(ctx context.Context, env events.Envelope, subs []*events.Subscription) (bool, error) {
	names := make([]string, len(subs))
	for i, s := range subs {
		names[i] = s.Name
	}
	list, _ := json.Marshal(names)
	var n int
	err := pgx.BeginFunc(ctx, o.db.Pool(), func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, storeReceived, env.ID, env.Type, string(env.Data), keptRequestID(env), env.TraceID(),
			env.Time, env.Source, string(list)).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		_, err := tx.Exec(ctx, notify)
		return err
	})
	if err != nil {
		return false, wrap("store an event received from the broker", err)
	}
	return n > 0, nil
}

// reject keeps a message that cannot be stored as an event, once.
func (o *Outbox) reject(ctx context.Context, m events.BrokerMessage, env events.Envelope, reason string) error {
	h := sha256.New()
	h.Write([]byte(m.Subject))
	h.Write([]byte{0})
	h.Write(m.Data)
	tag, err := o.db.Pool().Exec(ctx, `INSERT INTO gosei_outbox_rejected (subject, event, event_id, source, data, digest, error)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (digest) DO NOTHING`,
		m.Subject, env.Type, env.ID, env.Source, m.Data, h.Sum(nil), relay.FirstLine(reason))
	if err != nil {
		err = wrap("keep a message the application cannot take", err)
		o.log.WarnContext(ctx, "events.relay.failed", "subject", m.Subject, "err", err)
		return err
	}
	attrs := []any{"subject", m.Subject, "event", env.Type, "event_id", env.ID, "source", env.Source, "err", reason}
	if tag.RowsAffected() == 0 {
		o.log.DebugContext(ctx, "events.duplicate", attrs...) // kept already
		return nil
	}
	o.log.WarnContext(ctx, "events.rejected", attrs...)
	return nil
}

// brokerState logs when the broker stops and starts answering — once per
// change, not per attempt — with the failures and the time in between.
type brokerState struct {
	o         *Outbox
	mu        sync.Mutex
	down      bool
	since     time.Time
	failures  int
	lastError string
}

func newBrokerState(o *Outbox) *brokerState { return &brokerState{o: o} }

func (s *brokerState) failed(ctx context.Context, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures++
	s.lastError = err.Error()
	if s.down {
		return
	}
	s.down, s.since = true, time.Now()
	s.o.log.WarnContext(ctx, "events.broker.unavailable", "err", err)
}

func (s *brokerState) ok(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.down {
		return
	}
	s.o.log.InfoContext(ctx, "events.broker.available", "failures", s.failures, "down_for", time.Since(s.since).Round(time.Millisecond))
	s.down, s.failures = false, 0
}
