package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/events/eventstest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

func TestMemoryBroker(t *testing.T) {
	eventstest.RunBrokerTests(t, func(t *testing.T) eventstest.BrokerHarness {
		b := events.NewMemoryBroker(events.BrokerConfig{}, events.WithAckWait(10*time.Second))
		return eventstest.BrokerHarness{Open: func(*testing.T) events.Broker { return b }, AckWait: 10 * time.Second}
	})
}

func TestMemoryBrokerDown(t *testing.T) {
	b := events.NewMemoryBroker(events.BrokerConfig{Prefix: "test"})
	ctx := context.Background()
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created")}
	if c.Subject != "test.orders.created" {
		t.Fatalf("subject %q", c.Subject)
	}
	down := errors.New("connection refused")
	b.SetDown(down)
	if err := b.Publish(ctx, events.BrokerMessage{ID: "1", Subject: c.Subject, Data: []byte("{}")}); !errors.Is(err, down) {
		t.Errorf("Publish while down: %v", err)
	}
	if err := b.Consume(ctx, c, nil); !errors.Is(err, down) {
		t.Errorf("Consume while down: %v", err)
	}
	b.SetDown(nil)
	if err := b.Publish(ctx, events.BrokerMessage{ID: "1", Subject: c.Subject, Data: []byte("{}")}); err != nil {
		t.Errorf("Publish after: %v", err)
	}
	if n := len(b.Published()); n != 1 {
		t.Errorf("%d published", n)
	}

	// A running Consume returns when the broker goes down.
	done := make(chan error, 1)
	go func() { done <- b.Consume(ctx, c, func(context.Context, events.BrokerMessage) error { return nil }) }()
	time.Sleep(50 * time.Millisecond)
	b.SetDown(down)
	select {
	case err := <-done:
		if !errors.Is(err, down) {
			t.Errorf("Consume returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Consume did not return when the broker went down")
	}
}

func TestBrokerConfig(t *testing.T) {
	if s := (events.BrokerConfig{}).Subject("orders.created"); s != "events.orders.created" {
		t.Errorf("default subject %q", s)
	}
	if s := (events.BrokerConfig{Prefix: "prod.events"}).Subject("orders.created"); s != "prod.events.orders.created" {
		t.Errorf("subject %q", s)
	}
	for _, bad := range []string{"Events", "events.", "events.>", "ev ents", "*"} {
		c := events.BrokerConfig{Prefix: bad}
		if err := c.Validate(); err == nil {
			t.Errorf("prefix %q accepted", bad)
		}
		var cfg struct{ Broker events.BrokerConfig }
		err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) { return bad, k == "BROKER__PREFIX" }))
		if err == nil || !strings.HasPrefix(err.Error(), "BROKER__PREFIX") || !strings.Contains(err.Error(), "e.g. prod.events") {
			t.Errorf("prefix %q: %v", bad, err)
		}
	}
}

func TestEnvelopeRoundTrip(t *testing.T) {
	msg, err := events.NewMessage(Created{ID: 7})
	if err != nil {
		t.Fatal(err)
	}
	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	env := events.NewEnvelope(msg, "orders", "req-12345678", traceID)
	data, err := env.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{
		"specversion":     "1.0",
		"id":              msg.ID,
		"source":          "orders",
		"type":            "orders.created",
		"datacontenttype": "application/json",
		"requestid":       "req-12345678",
	} {
		if raw[k] != want {
			t.Errorf("%s = %v, want %v", k, raw[k], want)
		}
	}
	if tp, _ := raw["traceparent"].(string); !strings.HasPrefix(tp, "00-"+traceID+"-") {
		t.Errorf("traceparent %q", tp)
	}
	if d, _ := raw["data"].(map[string]any); d["ID"] != float64(7) {
		t.Errorf("data %v", raw["data"])
	}
	if _, err := time.Parse(time.RFC3339Nano, raw["time"].(string)); err != nil {
		t.Errorf("time %v: %v", raw["time"], err)
	}

	back, err := events.DecodeEnvelope(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.TraceID() != traceID || back.RequestID != "req-12345678" || back.Source != "orders" {
		t.Errorf("decoded %+v", back)
	}
	m := back.Message()
	if m.ID != msg.ID || m.Name != msg.Name || string(m.Payload) != string(msg.Payload) || !m.PublishedAt.Equal(msg.PublishedAt) {
		t.Errorf("message %+v, want %+v", m, msg)
	}

	// Without a W3C trace ID and a request, the attributes are absent.
	plain, _ := events.NewEnvelope(msg, "orders", "", "not-w3c").Encode()
	if strings.Contains(string(plain), "traceparent") || strings.Contains(string(plain), "requestid") {
		t.Errorf("envelope without IDs: %s", plain)
	}
}

// The names of the attributes are the ones package logger declares.
func TestEnvelopeAttributesAreTheLoggerNames(t *testing.T) {
	tags := map[string]bool{}
	et := reflect.TypeFor[events.Envelope]()
	for i := range et.NumField() {
		name, _, _ := strings.Cut(et.Field(i).Tag.Get("json"), ",")
		tags[name] = true
	}
	for _, name := range []string{logger.AttributeRequestID, logger.AttributeTraceparent} {
		if !tags[name] {
			t.Errorf("the envelope has no attribute %q", name)
		}
	}
}

func TestDecodeEnvelopeRefusesWhatIsNotAnEvent(t *testing.T) {
	good := `{"specversion":"1.0","id":"7700cddf-a1cb-439b-82fc-23ee6f94d65e","source":"orders","type":"orders.created","time":"2026-12-09T10:00:00Z","datacontenttype":"application/json","data":{"id":1}}`
	if _, err := events.DecodeEnvelope([]byte(good)); err != nil {
		t.Fatalf("a good envelope: %v", err)
	}
	for _, tc := range []struct{ name, data, want string }{
		{"not JSON", `hello`, "not a CloudEvents JSON envelope"},
		{"version", strings.Replace(good, `"1.0"`, `"0.3"`, 1), "specversion"},
		{"id", strings.Replace(good, `7700cddf-a1cb-439b-82fc-23ee6f94d65e`, `42`, 1), "UUID"},
		{"source", strings.Replace(good, `"orders",`, `"",`, 1), "no source"},
		{"type", strings.Replace(good, `"orders.created"`, `"Orders Created"`, 1), "not an event name"},
		{"time", strings.Replace(good, `"time":"2026-12-09T10:00:00Z",`, ``, 1), "no time"},
		{"content type", strings.Replace(good, `"application/json"`, `"text/xml"`, 1), "datacontenttype"},
		{"data", strings.Replace(good, `"data":{"id":1}`, `"data":null`, 1), "no data"},
	} {
		if _, err := events.DecodeEnvelope([]byte(tc.data)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v; want %q", tc.name, err, tc.want)
		}
	}
}

// foreign is an event another service publishes, declared by the module
// that reacts to it.
type foreign struct{ ID string }

func (foreign) EventName() string { return "payments.received" }

func TestOnExternal(t *testing.T) {
	m := &module{name: "billing", subscribe: func(s *events.Subscriptions) {
		events.OnExternal(s, func(context.Context, foreign) error { return nil })
		events.On(s, func(context.Context, Created) error { return nil })
	}}
	subs, err := events.Collect(m)
	if err != nil {
		t.Fatal(err)
	}
	if !subs[0].External || subs[1].External || subs[0].Name != "billing:payments.received" {
		t.Errorf("subscriptions %+v %+v", subs[0], subs[1])
	}
	if names := events.External(subs); len(names) != 1 || names[0] != "payments.received" {
		t.Errorf("External = %v", names)
	}
	// The handler is called by eventstest.Deliver like any other.
	if err := eventstest.Deliver(context.Background(), m, foreign{ID: "p1"}); err != nil {
		t.Error(err)
	}
}

func TestOneEventIsLocalOrExternalNotBoth(t *testing.T) {
	local := &module{name: "audit", subscribe: func(s *events.Subscriptions) {
		events.On(s, func(context.Context, foreign) error { return nil })
	}}
	external := &module{name: "billing", subscribe: func(s *events.Subscriptions) {
		events.OnExternal(s, func(context.Context, foreign) error { return nil })
	}}
	_, err := events.Collect(local, external)
	if err == nil || !strings.Contains(err.Error(), `module "audit" subscribes to "payments.received" as an event of this application`) ||
		!strings.Contains(err.Error(), `module "billing" as an event of another service`) {
		t.Errorf("Collect: %v", err)
	}
}

func TestTheBusRefusesAnExternalSubscription(t *testing.T) {
	app := goseitest.New()
	app.Use(&module{name: "billing", subscribe: func(s *events.Subscriptions) {
		events.OnExternal(s, func(context.Context, foreign) error { return nil })
	}}, events.NewBus(events.BusConfig{}))
	err := app.Execute(context.Background(), []string{"help"})
	if err == nil || !strings.Contains(err.Error(), "outbox.WithBroker") {
		t.Errorf("start with an external subscription on the bus: %v", err)
	}
}

// module is a module that subscribes with subscribe.
type module struct {
	name      string
	subscribe func(s *events.Subscriptions)
}

func (m *module) Name() string                      { return m.name }
func (m *module) Subscribe(s *events.Subscriptions) { m.subscribe(s) }

var _ gosei.Module = (*module)(nil)
