package events_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

// Created is the event of the tests, as a module would declare it in its
// contract.
type Created struct {
	ID   int64
	Tags []string
}

func (Created) EventName() string { return "orders.created" }

// Cancelled is a second event.
type Cancelled struct{ ID int64 }

func (Cancelled) EventName() string { return "orders.cancelled" }

// subscriber is a module that subscribes with the given registration.
type subscriber struct {
	name      string
	subscribe func(s *events.Subscriptions)
}

func (m *subscriber) Name() string                      { return m.name }
func (m *subscriber) Subscribe(s *events.Subscriptions) { m.subscribe(s) }

// received collects what handlers got.
type received[E any] struct {
	mu  sync.Mutex
	got []E
	ch  chan E
}

func newReceived[E any]() *received[E] { return &received[E]{ch: make(chan E, 100)} }

func (r *received[E]) handle(_ context.Context, e E) error {
	r.mu.Lock()
	r.got = append(r.got, e)
	r.mu.Unlock()
	r.ch <- e
	return nil
}

func (r *received[E]) wait(t *testing.T) E {
	t.Helper()
	select {
	case e := <-r.ch:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("no delivery within 10s")
		panic("unreachable")
	}
}

func runBus(t *testing.T, cfg events.BusConfig, modules ...gosei.Module) *events.Bus {
	t.Helper()
	bus := events.NewBus(cfg)
	app := goseitest.New()
	app.Use(modules...).Use(bus)
	goseitest.Run(t, app)
	return bus
}

func TestBusDeliversTypedEventsToEverySubscriber(t *testing.T) {
	billing, mail := newReceived[Created](), newReceived[Created]()
	cancelled := newReceived[Cancelled]()
	bus := runBus(t, events.BusConfig{},
		&subscriber{"billing", func(s *events.Subscriptions) { events.On(s, billing.handle) }},
		&subscriber{"mail", func(s *events.Subscriptions) {
			events.On(s, mail.handle)
			events.On(s, cancelled.handle)
		}},
	)

	if err := bus.Publish(context.Background(), Created{ID: 7, Tags: []string{"a"}}, Cancelled{ID: 8}); err != nil {
		t.Fatal(err)
	}
	if e := billing.wait(t); e.ID != 7 || len(e.Tags) != 1 || e.Tags[0] != "a" {
		t.Errorf("billing got %+v", e)
	}
	if e := mail.wait(t); e.ID != 7 {
		t.Errorf("mail got %+v", e)
	}
	if e := cancelled.wait(t); e.ID != 8 {
		t.Errorf("mail got %+v", e)
	}
}

func TestBusHandlersGetACopy(t *testing.T) {
	got := newReceived[Created]()
	bus := runBus(t, events.BusConfig{}, &subscriber{"mail", func(s *events.Subscriptions) { events.On(s, got.handle) }})

	e := Created{ID: 1, Tags: []string{"before"}}
	if err := bus.Publish(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	e.Tags[0] = "after" // the publisher keeps changing its value
	if d := got.wait(t); d.Tags[0] != "before" {
		t.Errorf("the handler sees the change of the publisher: %+v", d)
	}
}

func TestBusFailingHandlersDoNotAffectOthers(t *testing.T) {
	var log bytes.Buffer
	var logMu sync.Mutex
	ok := newReceived[Created]()
	bus := events.NewBus(events.BusConfig{})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(slog.New(slog.NewJSONHandler(lockedWriter{&logMu, &log}, nil))))
	app.Use(
		&subscriber{"broken", func(s *events.Subscriptions) {
			events.On(s, func(context.Context, Created) error { return errors.New("mail server down") })
		}},
		&subscriber{"panicking", func(s *events.Subscriptions) {
			events.On(s, func(context.Context, Created) error { panic("boom") })
		}},
		&subscriber{"ok", func(s *events.Subscriptions) { events.On(s, ok.handle) }},
		bus,
	)
	goseitest.Run(t, app)

	for i := range 3 {
		if err := bus.Publish(context.Background(), Created{ID: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[int64]bool{}
	for range 3 {
		seen[ok.wait(t).ID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("the healthy subscriber got %v", seen)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		logMu.Lock()
		out := log.String()
		logMu.Unlock()
		if strings.Count(out, `"msg":"events.failed"`) == 6 {
			for _, want := range []string{`"subscriber":"broken:orders.created"`, `mail server down`, `"subscriber":"panicking:orders.created"`, `panic: boom`} {
				if !strings.Contains(out, want) {
					t.Errorf("the log lacks %s:\n%s", want, out)
				}
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("want 6 failures logged:\n%s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// An event nobody subscribes to is not an error, but it is delivered to
// nobody: the first one of every name is logged at WARN, once.
func TestBusEventWithoutSubscribersIsNotAnErrorAndIsLoggedOnce(t *testing.T) {
	var out syncBuffer
	bus := events.NewBus(events.BusConfig{})
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.New(logger.Config{Output: &out, Format: logger.FormatText})))
	app.Use(&subscriber{"billing", func(s *events.Subscriptions) { events.On(s, newReceived[Cancelled]().handle) }}, bus)
	goseitest.Run(t, app)

	for range 3 {
		if err := bus.Publish(context.Background(), Created{ID: 1}); err != nil {
			t.Fatalf("an event nobody subscribes to: %v", err)
		}
	}
	if err := bus.Publish(context.Background(), Cancelled{ID: 1}); err != nil {
		t.Fatal(err)
	}
	log := out.String()
	if strings.Count(log, "events.unheard") != 1 || !strings.Contains(log, "level=WARN msg=events.unheard event=orders.created") {
		t.Errorf("want one warning about orders.created and none about the subscribed orders.cancelled:\n%s", log)
	}
}

// syncBuffer is a bytes.Buffer safe for the goroutines of a logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestBusRejectsADuplicateSubscriptionAtStartup(t *testing.T) {
	app := goseitest.New()
	app.Use(&subscriber{"mail", func(s *events.Subscriptions) {
		events.On(s, func(context.Context, Created) error { return nil })
		events.On(s, func(context.Context, Created) error { return nil })
	}}, events.NewBus(events.BusConfig{}))
	err := app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), `module "mail" subscribes to "orders.created" twice`) {
		t.Fatalf("Run: %v", err)
	}
}

func TestBusRejectsAPointerSubscription(t *testing.T) {
	app := goseitest.New()
	app.Use(&subscriber{"mail", func(s *events.Subscriptions) {
		events.On(s, func(context.Context, *Created) error { return nil })
	}}, events.NewBus(events.BusConfig{}))
	err := app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "subscribe to the value type of the event, events_test.Created") {
		t.Fatalf("Run: %v", err)
	}
}

type badName struct{}

func (badName) EventName() string { return "Orders Created" }

type notJSON struct{ C chan int }

func (notJSON) EventName() string { return "orders.weird" }

func TestBusRefusesEventsItCannotPublish(t *testing.T) {
	got := newReceived[Created]()
	bus := runBus(t, events.BusConfig{}, &subscriber{"mail", func(s *events.Subscriptions) { events.On(s, got.handle) }})

	if err := bus.Publish(context.Background(), Created{ID: 1}, badName{}); err == nil || !strings.Contains(err.Error(), `lower-case words separated by dots`) {
		t.Errorf("bad name: %v", err)
	}
	if err := bus.Publish(context.Background(), notJSON{}); err == nil || !strings.Contains(err.Error(), "does not encode to JSON") {
		t.Errorf("not JSON: %v", err)
	}
	if err := bus.Publish(context.Background(), nil); err == nil {
		t.Error("a nil event was published")
	}
	// Nothing of the refused call was published.
	if err := bus.Publish(context.Background(), Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	if e := got.wait(t); e.ID != 2 {
		t.Errorf("the first event of a refused call was delivered: %+v", e)
	}
}

func TestBusHandlerContextIsNotThePublishers(t *testing.T) {
	type seen struct {
		err       error
		requestID string
		delivery  events.Delivery
		ok        bool
	}
	ch := make(chan seen, 1)
	release := make(chan struct{})
	bus := runBus(t, events.BusConfig{}, &subscriber{"mail", func(s *events.Subscriptions) {
		events.On(s, func(ctx context.Context, _ Created) error {
			<-release
			d, ok := events.DeliveryFrom(ctx)
			ch <- seen{ctx.Err(), logger.RequestID(ctx), d, ok}
			return nil
		})
	}})

	ctx, cancel := context.WithCancel(logger.WithRequestID(context.Background(), "req-1"))
	if err := bus.Publish(ctx, Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	cancel() // the request is over
	close(release)

	got := <-ch
	if got.err != nil {
		t.Errorf("the handler's context ended with the request: %v", got.err)
	}
	if got.requestID != "req-1" {
		t.Errorf("request ID in the handler: %q", got.requestID)
	}
	if !got.ok || got.delivery.ID == "" || got.delivery.Event != "orders.created" || got.delivery.Subscriber != "mail:orders.created" || got.delivery.Attempt != 1 {
		t.Errorf("delivery: %+v, %v", got.delivery, got.ok)
	}
	if _, ok := events.DeliveryFrom(context.Background()); ok {
		t.Error("a delivery outside a handler")
	}
}

func TestBusStopWaitsForHandlers(t *testing.T) {
	var mu sync.Mutex
	done := 0
	bus := events.NewBus(events.BusConfig{Workers: 2})
	app := goseitest.New()
	app.Use(&subscriber{"slow", func(s *events.Subscriptions) {
		events.On(s, func(context.Context, Created) error {
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			done++
			mu.Unlock()
			return nil
		})
	}}, bus)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	app.OnStart("started", func(context.Context) error { close(started); return nil })
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(ctx) }()
	<-started

	for i := range 6 {
		if err := bus.Publish(context.Background(), Created{ID: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if done != 6 {
		t.Errorf("%d of 6 handlers finished before the application stopped", done)
	}
	if err := bus.Publish(context.Background(), Created{ID: 9}); !errors.Is(err, events.ErrStopped) {
		t.Errorf("Publish after Stop: %v", err)
	}
}

func TestBusStopGivesUpAtTheDeadline(t *testing.T) {
	cancelled := make(chan struct{})
	bus := events.NewBus(events.BusConfig{Workers: 1})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 200 * time.Millisecond}, gosei.WithLogger(logger.Discard()))
	app.Use(&subscriber{"stuck", func(s *events.Subscriptions) {
		var once sync.Once
		events.On(s, func(ctx context.Context, _ Created) error {
			<-ctx.Done() // the second one runs only after the first was cancelled
			once.Do(func() { close(cancelled) })
			return ctx.Err()
		})
	}}, bus)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	started := make(chan struct{})
	app.OnStart("started", func(context.Context) error { close(started); return nil })
	go func() { stopped <- app.Run(ctx) }()
	<-started
	if err := bus.Publish(context.Background(), Created{ID: 1}, Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	// Wait until the worker holds the first one and the second is queued.
	time.Sleep(50 * time.Millisecond)
	cancel()
	err := <-stopped
	if err == nil || !strings.Contains(err.Error(), "still running at the shutdown deadline") || !strings.Contains(err.Error(), "1 queued deliveries are lost") {
		t.Fatalf("Run: %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler's context was not cancelled")
	}
}

func TestBusPublishWaitsForRoomInTheQueue(t *testing.T) {
	release := make(chan struct{})
	bus := runBus(t, events.BusConfig{Workers: 1, Queue: 1}, &subscriber{"slow", func(s *events.Subscriptions) {
		events.On(s, func(context.Context, Created) error { <-release; return nil })
	}})
	t.Cleanup(func() { close(release) })

	// One running, one queued: the third waits, and gives up with its context.
	if err := bus.Publish(context.Background(), Created{ID: 1}, Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := bus.Publish(ctx, Created{ID: 3}); err == nil || !strings.Contains(err.Error(), "the queue of the bus is full") {
		// The worker may not have taken the first one yet; then the second
		// call found room. Wait until it has, and try again.
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			err = bus.Publish(ctx, Created{ID: 4})
		}
		if err == nil || !strings.Contains(err.Error(), "the queue of the bus is full") {
			t.Fatalf("Publish into a full queue: %v", err)
		}
	}
}

func TestBusConcurrentPublishAndStop(t *testing.T) {
	var mu sync.Mutex
	delivered := 0
	bus := events.NewBus(events.BusConfig{Workers: 4, Queue: 8})
	app := goseitest.New()
	app.Use(&subscriber{"count", func(s *events.Subscriptions) {
		events.On(s, func(context.Context, Created) error { mu.Lock(); delivered++; mu.Unlock(); return nil })
	}}, bus)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	app.OnStart("started", func(context.Context) error { close(started); return nil })
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(ctx) }()
	<-started

	var publishers sync.WaitGroup
	var mu2 sync.Mutex
	accepted := 0
	for range 8 {
		publishers.Go(func() {
			for i := range 50 {
				if err := bus.Publish(context.Background(), Created{ID: int64(i)}); err != nil {
					if !errors.Is(err, events.ErrStopped) {
						t.Errorf("Publish: %v", err)
					}
					return
				}
				mu2.Lock()
				accepted++
				mu2.Unlock()
			}
		})
	}
	time.Sleep(time.Millisecond)
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	publishers.Wait()
	mu.Lock()
	defer mu.Unlock()
	if delivered != accepted {
		t.Errorf("%d events accepted, %d delivered: Stop must deliver what it accepted", accepted, delivered)
	}
}
