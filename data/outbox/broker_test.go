package outbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

// Cancelled is an event the tests never make public.
type Cancelled struct{ ID int64 }

func (Cancelled) EventName() string { return "orders.cancelled" }

// Payment is an event of another service, as a module of this one declares
// it.
type Payment struct {
	Order  int64 `json:"order"`
	Amount int64 `json:"amount"`
}

func (Payment) EventName() string { return "payments.received" }

// payer is a module that reacts to Payment, an event of another service.
type payer struct {
	name   string
	handle func(ctx context.Context, e Payment) error
}

func (m *payer) Name() string { return m.name }
func (m *payer) Subscribe(s *events.Subscriptions) {
	events.OnExternal(s, m.handle)
}

// logBuffer is the log of an application, safe for concurrent use.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// records returns the log records with the given message.
func (l *logBuffer) records(msg string) []map[string]any {
	var out []map[string]any
	for line := range strings.SplitSeq(l.String(), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(line), &r) == nil && r["msg"] == msg {
			out = append(out, r)
		}
	}
	return out
}

// app runs an application named name on the database dbCfg with the
// modules and an outbox, and returns the database, the outbox and the log.
func app(t *testing.T, name string, dbCfg data.Config, cfg outbox.Config, opts []outbox.Option, modules ...gosei.Module) (*data.DB, *outbox.Outbox, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	if dbCfg.MaxConns == 0 {
		dbCfg.MaxConns = 4 // the test server is shared
	}
	db := data.New(dbCfg)
	box := outbox.New(db, cfg, opts...)
	a := gosei.New(gosei.Config{Name: name, Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: logs, Level: slog.LevelDebug})))
	a.Use(db).Use(modules...).Use(box)
	goseitest.Run(t, a)
	return db, box, logs
}

func envelopes(t *testing.T, b *events.MemoryBroker) []events.Envelope {
	t.Helper()
	var out []events.Envelope
	for _, m := range b.Published() {
		env, err := events.DecodeEnvelope(m.Data)
		if err != nil {
			t.Fatalf("the broker holds a message that is not an envelope: %v", err)
		}
		if m.ID != env.ID || m.Subject != "events."+env.Type {
			t.Errorf("message ID %q, subject %q for the event %s %s", m.ID, m.Subject, env.Type, env.ID)
		}
		out = append(out, env)
	}
	return out
}

const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"

func TestOnlyCommittedPublicEventsReachTheBroker(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newLog()
	db, box, _ := app(t, "orders", datatest.Config(t), fast,
		[]outbox.Option{outbox.WithBroker(broker, Created{})}, &subscriber{"mail", got.handle})
	ctx := logger.WithTraceID(logger.WithRequestID(context.Background(), "req-12345678"), traceID)

	place := func(id int64, fail bool) error {
		return db.Tx(ctx, func(ctx context.Context) error {
			if err := box.Publish(ctx, Created{ID: id, Name: "lamp"}, Cancelled{ID: id}); err != nil {
				return err
			}
			if fail {
				return errors.New("payment refused")
			}
			return nil
		})
	}
	if err := place(1, false); err != nil {
		t.Fatal(err)
	}
	if err := place(2, true); err == nil {
		t.Fatal("the transaction did not fail")
	}
	wait(t, box)

	envs := envelopes(t, broker)
	if len(envs) != 1 {
		t.Fatalf("%d events on the broker, want 1: the committed public one", len(envs))
	}
	env := envs[0]
	var e Created
	if err := json.Unmarshal(env.Data, &e); err != nil || e.ID != 1 || e.Name != "lamp" {
		t.Errorf("data %s: %v", env.Data, err)
	}
	if env.Source != "orders" || env.Type != "orders.created" || env.RequestID != "req-12345678" || env.TraceID() != traceID ||
		env.SpecVersion != "1.0" || env.DataContentType != "application/json" || env.Time.IsZero() {
		t.Errorf("envelope %+v", env)
	}
	// The event ID on the broker is the one the local subscriber got.
	got.mu.Lock()
	_, same := got.got[env.ID]
	got.mu.Unlock()
	if !same {
		t.Errorf("the event ID on the broker %s is not the one delivered locally: %v", env.ID, got.got)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE subscriber = 'broker:orders.created' AND state = 'delivered'"); n != 1 {
		t.Errorf("%d deliveries to the broker marked delivered", n)
	}

	out, err := command(t, box, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"broker:orders.created  0        0         0       1\n",
		`Broker (source and consumer group "orders"):`,
		"out        orders.created  events.orders.created  -",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
}

// A public event without any subscriber in the application is stored for
// the broker alone.
func TestAPublicEventWithoutLocalSubscribers(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{Prefix: "staging.events"})
	_, box, _ := app(t, "orders", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker, Created{})})
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	wait(t, box)
	ms := broker.Published()
	if len(ms) != 1 || ms[0].Subject != "staging.events.orders.created" {
		t.Errorf("published %+v", ms)
	}
}

func TestWhileTheBrokerIsDownEventsWaitInOrder(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	broker.SetDown(errors.New("nats: no servers available for connection"))
	db, box, logs := app(t, "orders", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker, Created{})})
	for i := range 20 {
		if err := box.Publish(context.Background(), Created{ID: int64(i)}); err != nil {
			t.Fatalf("Publish while the broker is down: %v", err)
		}
	}
	// The relay keeps trying, quietly.
	time.Sleep(time.Second)
	if n := len(broker.Published()); n != 0 {
		t.Fatalf("%d published while down", n)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'pending'"); n != 20 {
		t.Errorf("%d pending deliveries, want 20", n)
	}
	out, err := command(t, box, "status")
	if err != nil || !strings.Contains(out, "broker:orders.created  19       1         0       0") ||
		!strings.Contains(out, "nats: no servers available for connection") {
		t.Errorf("status while down: %v\n%s", err, out)
	}
	if n := len(logs.records("events.broker.unavailable")); n != 1 {
		t.Errorf("%d records events.broker.unavailable, want one for the outage", n)
	}

	broker.SetDown(nil)
	wait(t, box)
	envs := envelopes(t, broker)
	if len(envs) != 20 {
		t.Fatalf("%d published after the broker came back, want 20", len(envs))
	}
	for i, env := range envs {
		var e Created
		_ = json.Unmarshal(env.Data, &e)
		if e.ID != int64(i) {
			t.Fatalf("event %d on the broker is order %d: not in the order of publication", i, e.ID)
		}
	}
	if recs := logs.records("events.broker.available"); len(recs) != 1 || recs[0]["failures"].(float64) < 1 {
		t.Errorf("records events.broker.available: %v", recs)
	}
}

// rejecting refuses for good the events whose payload contains bad.
type rejecting struct {
	*events.MemoryBroker
	bad string
}

func (r rejecting) Publish(ctx context.Context, m events.BrokerMessage) error {
	if strings.Contains(string(m.Data), r.bad) {
		return fmt.Errorf("nats: maximum payload exceeded: %w", events.ErrBrokerRejected)
	}
	return r.MemoryBroker.Publish(ctx, m)
}

func TestAnEventTheBrokerRejectsIsParked(t *testing.T) {
	broker := rejecting{events.NewMemoryBroker(events.BrokerConfig{}), "huge"}
	_, box, logs := app(t, "orders", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker, Created{})})
	if err := box.Publish(context.Background(), Created{ID: 1}, Created{ID: 2, Name: "huge"}, Created{ID: 3}); err != nil {
		t.Fatal(err)
	}
	wait(t, box)
	if n := len(broker.Published()); n != 2 {
		t.Errorf("%d published; want the two others, not held up by the rejected one", n)
	}
	out, err := command(t, box, "status")
	if err != nil || !strings.Contains(out, "broker:orders.created  0        0         1       2") ||
		!strings.Contains(out, "broker:orders.created  failed  1         -             nats: maximum payload exceeded") {
		t.Errorf("status: %v\n%s", err, out)
	}
	if len(logs.records("events.parked")) != 1 {
		t.Error("no events.parked record")
	}
	out, err = command(t, box, "retry", "broker")
	if err != nil || out != "re-queued 1 failed delivery of broker\n" {
		t.Errorf("retry broker: %v %q", err, out)
	}
}

// counting counts the calls of Publish per message ID: what the broker was
// asked to publish, before its de-duplication.
type counting struct {
	*events.MemoryBroker
	mu    sync.Mutex
	calls map[string]int
	// lose, when set, makes the first Publish of every n-th message lose
	// its answer: the broker stores it, the relay sees an error.
	lose int
	seen int
}

func (c *counting) Publish(ctx context.Context, m events.BrokerMessage) error {
	c.mu.Lock()
	c.calls[m.ID]++
	first := c.calls[m.ID] == 1
	if first {
		c.seen++
	}
	lose := c.lose > 0 && first && c.seen%c.lose == 0
	c.mu.Unlock()
	if err := c.MemoryBroker.Publish(ctx, m); err != nil {
		return err
	}
	if lose {
		return errors.New("nats: timeout waiting for the acknowledgement")
	}
	return nil
}

func TestSeveralInstancesPublishEachEventOnce(t *testing.T) {
	cfg := datatest.Config(t)
	broker := &counting{MemoryBroker: events.NewMemoryBroker(events.BrokerConfig{}), calls: map[string]int{}}
	var boxes []*outbox.Outbox
	for range 3 {
		_, box, _ := app(t, "orders", cfg, outbox.Config{Workers: 2, PollInterval: 100 * time.Millisecond},
			[]outbox.Option{outbox.WithBroker(broker, Created{})})
		boxes = append(boxes, box)
	}
	const n = 90
	var publishers sync.WaitGroup
	for i, box := range boxes {
		publishers.Go(func() {
			for j := range n / len(boxes) {
				if err := box.Publish(context.Background(), Created{ID: int64(i*1000 + j)}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	publishers.Wait()
	wait(t, boxes[0])
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if len(broker.calls) != n {
		t.Errorf("%d events published, want %d", len(broker.calls), n)
	}
	for id, calls := range broker.calls {
		if calls != 1 {
			t.Errorf("event %s published %d times without a failure", id, calls)
		}
	}
}

// A publication whose acknowledgement is lost is published again; the
// broker drops the copy by the event ID.
func TestALostAcknowledgementIsAbsorbedByTheBroker(t *testing.T) {
	broker := &counting{MemoryBroker: events.NewMemoryBroker(events.BrokerConfig{}), calls: map[string]int{}, lose: 3}
	_, box, _ := app(t, "orders", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker, Created{})})
	for i := range 10 {
		if err := box.Publish(context.Background(), Created{ID: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	wait(t, box)
	envs := envelopes(t, broker.MemoryBroker)
	if len(envs) != 10 {
		t.Fatalf("%d events on the broker, want each of the 10 once", len(envs))
	}
	for i, env := range envs {
		var e Created
		_ = json.Unmarshal(env.Data, &e)
		if e.ID != int64(i) {
			t.Errorf("event %d on the broker is order %d", i, e.ID)
		}
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	again := 0
	for _, calls := range broker.calls {
		if calls > 1 {
			again++
		}
	}
	if again != 3 {
		t.Errorf("%d events published again, want the 3 whose acknowledgement was lost", again)
	}
}

// received records what the payer module handled.
type received struct {
	mu    sync.Mutex
	calls []receivedCall
	ch    chan struct{}
}

type receivedCall struct {
	e         Payment
	d         events.Delivery
	requestID string
	traceID   string
}

func newReceived() *received { return &received{ch: make(chan struct{}, 100)} }

func (r *received) handle(ctx context.Context, e Payment) error {
	d, _ := events.DeliveryFrom(ctx)
	r.mu.Lock()
	r.calls = append(r.calls, receivedCall{e, d, logger.RequestID(ctx), logger.TraceID(ctx)})
	r.mu.Unlock()
	r.ch <- struct{}{}
	return nil
}

func (r *received) list() []receivedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedCall(nil), r.calls...)
}

// waitFor waits until the handler ran n times in total.
func (r *received) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for len(r.list()) < n {
		select {
		case <-r.ch:
		case <-deadline:
			t.Fatalf("the handler ran %d times, want %d", len(r.list()), n)
		}
	}
}

// paymentFrom publishes to broker what the billing service would: a
// Payment in its envelope.
func paymentFrom(t *testing.T, broker events.Broker, p Payment, brokerID bool) events.Envelope {
	t.Helper()
	msg, err := events.NewMessage(p)
	if err != nil {
		t.Fatal(err)
	}
	env := events.NewEnvelope(msg, "billing", "req-from-billing", traceID)
	inject(t, broker, env, brokerID)
	return env
}

// inject publishes env; without brokerID the broker cannot recognise a
// copy, as when it delivers a message again.
func inject(t *testing.T, broker events.Broker, env events.Envelope, brokerID bool) {
	t.Helper()
	data, err := env.Encode()
	if err != nil {
		t.Fatal(err)
	}
	m := events.BrokerMessage{Subject: broker.Subject(env.Type), Data: data}
	if brokerID {
		m.ID = env.ID
	}
	if err := broker.Publish(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func TestAnEventOfAnotherServiceReachesItsHandlerOnce(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newReceived()
	db, box, logs := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)}, &payer{"orders", got.handle})

	env := paymentFrom(t, broker, Payment{Order: 7, Amount: 4200}, true)
	got.waitFor(t, 1)
	call := got.list()[0]
	if call.e != (Payment{Order: 7, Amount: 4200}) {
		t.Errorf("handled %+v", call.e)
	}
	d := call.d
	// The time of the event goes through PostgreSQL, which keeps microseconds;
	// the clock of Linux gives nanoseconds, that of macOS does not.
	if d.ID != env.ID || d.Event != "payments.received" || d.Subscriber != "orders:payments.received" || d.Source != "billing" ||
		d.Attempt != 1 || !d.PublishedAt.Equal(env.Time.Truncate(time.Microsecond)) {
		t.Errorf("delivery %+v, envelope %+v", d, env)
	}
	if call.requestID != "req-from-billing" || call.traceID != traceID {
		t.Errorf("request ID %q, trace ID %q", call.requestID, call.traceID)
	}

	// The broker delivers it again (an acknowledgement lost): it is stored
	// once, handled once.
	inject(t, broker, env, false)
	paymentFrom(t, broker, Payment{Order: 8}, true)
	got.waitFor(t, 2)
	wait(t, box)
	time.Sleep(200 * time.Millisecond)
	if n := len(got.list()); n != 2 {
		t.Errorf("the handler ran %d times for two events, one of them delivered twice", n)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_events WHERE source = 'billing'"); n != 2 {
		t.Errorf("%d events stored", n)
	}
	if n := len(logs.records("events.duplicate")); n != 1 {
		t.Errorf("%d records events.duplicate", n)
	}
	recs := logs.records("events.received")
	if len(recs) != 2 || recs[0]["request_id"] != "req-from-billing" || recs[0]["source"] != "billing" {
		t.Errorf("records events.received: %v", recs)
	}
	if strings.Contains(logs.String(), `"amount"`) || strings.Contains(logs.String(), "4200") {
		t.Error("the payload is in the log")
	}

	out, err := command(t, box, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"orders:payments.received  0        0         0       2\n",
		`Broker (source and consumer group "shop"):`,
		"in         payments.received  events.payments.received  2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
}

func TestAFailingHandlerOfAnExternalEventIsRetriedAndParked(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	var attempts atomic.Int32
	failing := &payer{"orders", func(ctx context.Context, e Payment) error {
		if e.Order == 1 {
			attempts.Add(1)
			return errors.New("the order is locked")
		}
		return nil
	}}
	healthy := newReceived()
	_, box, _ := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)},
		failing, &payer{"ledger", healthy.handle})
	paymentFrom(t, broker, Payment{Order: 1}, true)
	paymentFrom(t, broker, Payment{Order: 2}, true)
	healthy.waitFor(t, 2)
	wait(t, box)
	if n := attempts.Load(); n != 3 {
		t.Errorf("%d attempts of the failing handler, want MaxAttempts = 3", n)
	}
	out, err := command(t, box, "status")
	if err != nil || !strings.Contains(out, "orders:payments.received  0        0         1       1") ||
		!strings.Contains(out, "ledger:payments.received  0        0         0       2") {
		t.Errorf("status: %v\n%s", err, out)
	}
	if out, err := command(t, box, "retry", "orders"); err != nil || out != "re-queued 1 failed delivery of orders\n" {
		t.Errorf("retry: %v %q", err, out)
	}
}

func TestAMessageTheApplicationCannotTakeIsKeptAndSkipped(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newReceived()
	db, box, logs := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)}, &payer{"orders", got.handle})
	subject := broker.Subject("payments.received")
	ctx := context.Background()

	// Not an envelope; twice, as a redelivery would.
	for range 2 {
		if err := broker.Publish(ctx, events.BrokerMessage{Subject: subject, Data: []byte("payment 7: 42 EUR")}); err != nil {
			t.Fatal(err)
		}
	}
	// Another event on the subject of this one.
	other, _ := events.NewMessage(Created{ID: 1})
	data, _ := events.NewEnvelope(other, "billing", "", "").Encode()
	if err := broker.Publish(ctx, events.BrokerMessage{ID: other.ID, Subject: subject, Data: data}); err != nil {
		t.Fatal(err)
	}
	// JSON the database refuses.
	bad, _ := events.NewMessage(Payment{Order: 3})
	bad.Payload = []byte(`{"order":3,"note":"\u0000"}`)
	data, _ = events.NewEnvelope(bad, "billing", "", "").Encode()
	if err := broker.Publish(ctx, events.BrokerMessage{ID: bad.ID, Subject: subject, Data: data}); err != nil {
		t.Fatal(err)
	}
	// The next good message is not held up.
	paymentFrom(t, broker, Payment{Order: 9}, true)
	got.waitFor(t, 1)

	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_rejected"); n != 3 {
		t.Errorf("%d rejected messages kept, want 3", n)
	}
	out, err := command(t, box, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Messages of the broker the application could not take, newest first:",
		"events.payments.received  -                  -        events: the message is not a CloudEvents JSON envelope",
		`events.payments.received  orders.created     billing  no module of this application subscribes to "orders.created"`,
		"the database refuses the event",
		"DELETE FROM gosei_outbox_rejected",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if n := len(logs.records("events.rejected")); n != 3 {
		t.Errorf("%d records events.rejected", n)
	}
	if strings.Contains(logs.String(), "42 EUR") {
		t.Error("the data of a rejected message is in the log")
	}
}

// While the broker is down nothing is received; when it is back the
// consumer resumes, and the instance was ready all along.
func TestTheConsumerResumesWhenTheBrokerIsBack(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newReceived()
	_, _, logs := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)}, &payer{"orders", got.handle})
	paymentFrom(t, broker, Payment{Order: 1}, true)
	got.waitFor(t, 1)

	broker.SetDown(errors.New("nats: connection closed"))
	time.Sleep(300 * time.Millisecond)
	broker.SetDown(nil)
	paymentFrom(t, broker, Payment{Order: 2}, true)
	got.waitFor(t, 2)
	if len(logs.records("events.broker.unavailable")) != 1 || len(logs.records("events.broker.available")) != 1 {
		t.Errorf("the outage is not logged once each way:\n%s", logs.String())
	}
}

// Two instances of an application consume as one group: each event is
// stored and handled once.
func TestTwoInstancesHandleEachExternalEventOnce(t *testing.T) {
	cfg := datatest.Config(t)
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newReceived()
	var by [2]atomic.Int32
	for i := range 2 {
		app(t, "shop", cfg, fast, []outbox.Option{outbox.WithBroker(broker)}, &payer{"orders", func(ctx context.Context, e Payment) error {
			by[i].Add(1)
			return got.handle(ctx, e)
		}})
	}
	const n = 40
	for i := range n {
		paymentFrom(t, broker, Payment{Order: int64(i)}, true)
	}
	got.waitFor(t, n)
	time.Sleep(300 * time.Millisecond)
	seen := map[string]int{}
	for _, c := range got.list() {
		seen[c.d.ID]++
	}
	if len(seen) != n || len(got.list()) != n {
		t.Errorf("%d events handled %d times, want %d once each", len(seen), len(got.list()), n)
	}
}

func TestTheWiringOfABrokerIsChecked(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	external := &payer{"orders", func(context.Context, Payment) error { return nil }}
	for _, tc := range []struct {
		name    string
		opts    []outbox.Option
		modules []gosei.Module
		want    string
	}{
		{"external without a broker", nil, []gosei.Module{external}, `module "orders" subscribes to "payments.received", an event of another service (events.OnExternal), but the outbox has no broker`},
		{"public and external", []outbox.Option{outbox.WithBroker(broker, Payment{})}, []gosei.Module{external}, `"payments.received" is listed as an event of this application in WithBroker, and module "orders" subscribes to it`},
		{"invalid public event", []outbox.Option{outbox.WithBroker(broker, badName{})}, nil, "WithBroker lists an event that cannot be published"},
		{"a module named broker", []outbox.Option{outbox.WithBroker(broker)}, []gosei.Module{&subscriber{"broker", newLog().handle}}, `a module named "broker" subscribes to events`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := data.New(data.Config{URL: "postgres://localhost:1/none"})
			a := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
			a.Use(db).Use(tc.modules...).Use(outbox.New(db, outbox.Config{}, tc.opts...))
			err := a.Execute(context.Background(), []string{"help"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("start: %v\nwant %q", err, tc.want)
			}
		})
	}
}

// The name of the application is the source of the events on the broker:
// without it, the application does not start — its commands run.
func TestWithABrokerTheApplicationNeedsAName(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	newApp := func() *gosei.App {
		db := data.New(data.Config{URL: "postgres://localhost:1/none"})
		a := gosei.New(gosei.Config{}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
		return a.Use(db, outbox.New(db, outbox.Config{}, outbox.WithBroker(broker)))
	}
	if err := newApp().Execute(context.Background(), []string{"help"}); err != nil {
		t.Errorf("a command without APP__NAME: %v", err)
	}
	o := outbox.New(data.New(data.Config{}), outbox.Config{}, outbox.WithBroker(broker))
	if err := o.Init(gosei.New(gosei.Config{}, gosei.WithLogger(logger.Discard()))); err != nil {
		t.Fatal(err)
	}
	if err := o.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "APP__NAME") {
		t.Errorf("the start without APP__NAME: %v", err)
	}
}

// An application whose modules subscribe to nothing still wakes its relay
// to the broker when a transaction commits a public event: it does not wait
// for the poll.
func TestTheRelayToTheBrokerIsWokenByTheCommit(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	_, box, _ := app(t, "orders", datatest.Config(t), outbox.Config{PollInterval: time.Hour}, []outbox.Option{outbox.WithBroker(broker, Created{})})
	time.Sleep(200 * time.Millisecond) // the relay has looked, found nothing, and sleeps
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := box.Wait(ctx); err != nil {
		t.Fatalf("the relay was not woken: %v", err)
	}
}

// holding is a broker that holds the first message it receives until the
// context of Consume ends — the application stops — and then hands it to
// the outbox with that ended context, as an adapter that cancels its
// handler with Consume would.
type holding struct {
	*events.MemoryBroker
	taken chan struct{}
	once  sync.Once
}

func (h *holding) Consume(ctx context.Context, c events.BrokerConsumer, handle func(context.Context, events.BrokerMessage) error) error {
	return h.MemoryBroker.Consume(ctx, c, func(_ context.Context, m events.BrokerMessage) error {
		h.once.Do(func() { close(h.taken) })
		<-ctx.Done()
		return handle(ctx, m)
	})
}

// TestAMessageInHandAtTheShutdownIsStored stops an application while it
// stores a message of the broker: the message is stored, not failed with
// "context canceled" and left to the acknowledgement timeout.
func TestAMessageInHandAtTheShutdownIsStored(t *testing.T) {
	cfg := datatest.Config(t)
	broker := &holding{MemoryBroker: events.NewMemoryBroker(events.BrokerConfig{}), taken: make(chan struct{})}
	logs := &logBuffer{}
	db := data.New(cfg)
	box := outbox.New(db, fast, outbox.WithBroker(broker))
	a := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: time.Minute},
		gosei.WithLogger(logger.New(logger.Config{Output: logs, Level: slog.LevelDebug})))
	a.Use(db, &payer{"orders", func(context.Context, Payment) error { return nil }}, box)
	// Declared before the application starts, so that the message waits.
	if err := broker.Declare(context.Background(), events.BrokerConsumer{Group: "shop", Subject: broker.Subject("payments.received")}); err != nil {
		t.Fatal(err)
	}
	env := paymentFrom(t, broker, Payment{Order: 7}, true)
	stop := running(t, a)
	<-broker.taken
	if err := stop(); err != nil {
		t.Fatalf("the shutdown failed: %v", err)
	}
	if recs := logs.records("events.relay.failed"); len(recs) > 0 {
		t.Errorf("the store failed: %v", recs)
	}
	conn, err := pgx.Connect(context.Background(), cfg.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var n int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM gosei_outbox_events WHERE id = $1", env.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("the message in hand at the shutdown was not stored")
	}
}

// PaymentRenamed is Payment as a publisher sends it after renaming a
// member.
type PaymentRenamed struct {
	OrderID int64 `json:"order_id"`
	Amount  int64 `json:"amount"`
}

func (PaymentRenamed) EventName() string { return "payments.received" }

// TestAnEventThatDoesNotDecodeIsParkedAtOnce: a payload without a member
// the handler requires is parked at the first attempt, with an error that
// names the member and the publisher — retrying it cannot help.
func TestAnEventThatDoesNotDecodeIsParkedAtOnce(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newReceived()
	_, box, logs := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)}, &payer{"orders", got.handle})

	msg, err := events.NewMessage(PaymentRenamed{OrderID: 7, Amount: 100})
	if err != nil {
		t.Fatal(err)
	}
	inject(t, broker, events.NewEnvelope(msg, "billing", "", ""), true)
	deadline := time.Now().Add(10 * time.Second)
	for len(logs.records("events.parked")) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("not parked: %s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	rec := logs.records("events.parked")[0]
	if rec["attempt"] != float64(1) || !strings.Contains(rec["err"].(string), `payments.received from billing carries no "order"`) {
		t.Fatalf("parked: %v", rec)
	}
	if len(got.list()) != 0 || len(logs.records("events.retry")) != 0 {
		t.Fatalf("handled %d times, %d retries", len(got.list()), len(logs.records("events.retry")))
	}
	out, err := command(t, box, "status")
	if err != nil || !strings.Contains(out, "orders:payments.received  0        0         1       0") || !strings.Contains(out, `carries no "order"`) {
		t.Fatalf("status: %v\n%s", err, out)
	}
}

func TestTheContractOfThePublicEventsIsWrittenAndChecked(t *testing.T) {
	t.Chdir(t.TempDir())
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	_, box, _ := app(t, "orders", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker, Created{}, Cancelled{})})

	_, none, _ := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)})
	if out, err := command(t, none, "contract", "--check"); err != nil || !strings.Contains(out, "no contract") {
		t.Fatalf("check without public events: %v %q", err, out)
	}
	if _, err := command(t, box, "contract", "--check"); err == nil || !strings.Contains(err.Error(), "events.json does not exist") {
		t.Fatalf("check without a file: %v", err)
	}
	printed, err := command(t, box, "contract")
	if err != nil || !strings.Contains(printed, `"source": "orders"`) || !strings.Contains(printed, `"orders.cancelled"`) {
		t.Fatalf("contract: %v\n%s", err, printed)
	}
	if out, err := command(t, box, "contract", "--write"); err != nil || !strings.Contains(out, "wrote events.json") {
		t.Fatalf("write: %v %q", err, out)
	}
	if written, _ := os.ReadFile("events.json"); string(written) != printed {
		t.Fatalf("written:\n%s", written)
	}
	if _, err := command(t, box, "contract", "--check"); err != nil {
		t.Fatalf("check: %v", err)
	}

	// A member renamed in the committed file: the code no longer sends
	// what it promised, and writing refuses to forget the promise.
	renamed := strings.ReplaceAll(printed, `"ID"`, `"OrderID"`)
	if err := os.WriteFile("events.json", []byte(renamed), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := command(t, box, "contract", "--check"); err == nil || !strings.Contains(err.Error(), `"OrderID" is not sent any more`) {
		t.Fatalf("check of a breaking change: %v", err)
	}
	if _, err := command(t, box, "contract", "--write"); err == nil || !strings.Contains(err.Error(), "new event name") {
		t.Fatalf("write of a breaking change: %v", err)
	}
	if written, _ := os.ReadFile("events.json"); string(written) != renamed {
		t.Fatal("a breaking change was written")
	}
}

// TestATestPlaysAnotherServiceWithoutPolling: Announce publishes as the
// other service, Wait of the broker returns once the inbox stored it, Wait
// of the outbox once it is handled.
func TestATestPlaysAnotherServiceWithoutPolling(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	got := newReceived()
	_, box, _ := app(t, "shop", datatest.Config(t), fast, []outbox.Option{outbox.WithBroker(broker)}, &payer{"orders", got.handle})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = logger.WithRequestID(ctx, "req-of-the-test")
	if err := broker.Announce(ctx, "billing", Payment{Order: 1}, Payment{Order: 2}); err != nil {
		t.Fatal(err)
	}
	if err := broker.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := box.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	calls := got.list()
	if len(calls) != 2 || calls[0].d.Source != "billing" || calls[0].requestID != "req-of-the-test" {
		t.Fatalf("handled %+v", calls)
	}
}
