package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
)

// BusConfig is the configuration of Bus. Embed it as a section of the
// application config (EVENTS__WORKERS, …). The zero value is usable: every
// field left at zero takes its default.
type BusConfig struct {
	Workers int           `default:"8" doc:"handlers running at once"`
	Queue   int           `default:"1024" doc:"deliveries waiting for a worker; Publish waits when the queue is full"`
	Timeout time.Duration `default:"30s" doc:"time given to one handler; its context is cancelled after it"`
}

// Bus is the in-process Publisher: a module of the application that
// delivers every event to the handlers of the subscribing modules in
// goroutines of its own.
//
// Its guarantees are weak on purpose:
//
//   - delivery is asynchronous: Publish returns once the deliveries are
//     queued;
//   - at most once: a handler that fails is logged and not retried, and
//     what is queued or running when the process dies is lost;
//   - no ordering: up to Workers handlers run at once.
//
// It suits an application without a database, and tests. When an event must
// not be lost, use the outbox of the data module, which has the same
// Publisher interface.
//
// Register it after the modules that subscribe, so that it stops before
// them, and before the HTTP server, so that it stops after it: Stop waits
// for the queued and running handlers up to the shutdown deadline.
//
//	bus := events.NewBus(cfg.Events)
//	app.Use(orders.New(bus), notifications.New())
//	app.Use(bus)
//	app.Use(web.New(cfg.Web))
type Bus struct {
	cfg BusConfig
	log *slog.Logger

	mu       sync.RWMutex
	subs     map[string][]*Subscription // nil until Init
	unheard  Unheard
	stopped  bool
	stopping chan struct{}
	stopOnce sync.Once
	queue    chan busDelivery

	base    context.Context // of the handlers; cancelled when Stop gives up
	cancel  context.CancelFunc
	workers sync.WaitGroup
}

type busDelivery struct {
	sub *Subscription
	msg Message
	ctx context.Context // the correlation IDs of the publisher
}

// NewBus creates the in-process bus.
func NewBus(cfg BusConfig) *Bus {
	if cfg.Workers <= 0 {
		cfg.Workers = 8
	}
	if cfg.Queue <= 0 {
		cfg.Queue = 1024
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	base, cancel := context.WithCancel(context.Background())
	return &Bus{
		cfg:      cfg,
		log:      slog.New(slog.DiscardHandler),
		stopping: make(chan struct{}),
		queue:    make(chan busDelivery, cfg.Queue),
		base:     base,
		cancel:   cancel,
	}
}

// Name implements gosei.Module.
func (b *Bus) Name() string { return "events" }

// Init collects the subscriptions of the modules of the application. A
// module subscribing twice to one event fails the start, and so does one
// subscribing to an event of another service (OnExternal): the bus cannot
// receive from a broker.
func (b *Bus) Init(app *gosei.App) error {
	b.log = app.Logger()
	subs, err := Collect(app.Modules()...)
	if err != nil {
		return err
	}
	for _, s := range subs {
		if s.External {
			return fmt.Errorf("events: module %q subscribes to %q, an event of another service (events.OnExternal), "+
				"but the in-process bus cannot receive events from a broker; use the outbox of the data module with outbox.WithBroker", s.Module, s.Event)
		}
	}
	b.mu.Lock()
	b.subs = ByEvent(subs)
	b.mu.Unlock()
	return nil
}

// Start starts the workers.
func (b *Bus) Start(context.Context) error {
	for range b.cfg.Workers {
		b.workers.Go(b.work)
	}
	return nil
}

// ErrStopped is returned by Publish once the publisher is stopping.
var ErrStopped = errors.New("events: the publisher is stopped; the event was not published")

// Publish queues one delivery of every event to every subscriber of it. It
// waits while the queue is full, until ctx ends. The first event of a name
// no module subscribes to is logged at WARN (events.unheard): it is
// delivered to nobody. The events are checked
// first: if one of them does not encode, none is published.
func (b *Bus) Publish(ctx context.Context, events ...Event) error {
	msgs := make([]Message, 0, len(events))
	for _, e := range events {
		msg, err := NewMessage(e)
		if err != nil {
			return err
		}
		msgs = append(msgs, msg)
	}

	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.subs == nil {
		return errors.New("events: the bus is not part of the application; register it with app.Use")
	}
	if b.stopped {
		return ErrStopped
	}
	for _, msg := range msgs {
		subs := b.subs[msg.Name]
		b.log.DebugContext(ctx, "events.published", "event", msg.Name, "event_id", msg.ID, "subscribers", len(subs))
		if len(subs) == 0 {
			b.unheard.Warn(ctx, b.log, msg.Name)
		}
		for _, sub := range subs {
			select {
			case b.queue <- busDelivery{sub: sub, msg: msg, ctx: ctx}:
			case <-b.stopping:
				return ErrStopped
			case <-ctx.Done():
				return fmt.Errorf("events: the queue of the bus is full and %w; raise EVENTS__QUEUE or EVENTS__WORKERS", ctx.Err())
			}
		}
	}
	return nil
}

func (b *Bus) work() {
	for d := range b.queue {
		b.deliver(d)
	}
}

func (b *Bus) deliver(d busDelivery) {
	ctx, cancel := context.WithTimeout(HandlerContext(b.base, d.ctx), b.cfg.Timeout)
	defer cancel()
	delivery := Delivery{ID: d.msg.ID, Event: d.msg.Name, Subscriber: d.sub.Name, Attempt: 1, PublishedAt: d.msg.PublishedAt}
	attrs := []any{"event", d.msg.Name, "event_id", d.msg.ID, "subscriber", d.sub.Name, "attempt", 1}
	started := time.Now()
	if err := d.sub.Deliver(ctx, delivery, d.msg.Payload); err != nil {
		// At most once: the bus does not retry.
		b.log.ErrorContext(ctx, "events.failed", append(attrs, "err", err)...)
		return
	}
	b.log.InfoContext(ctx, "events.delivered", append(attrs, "duration", time.Since(started))...)
}

// Stop stops accepting events and waits for the queued and running
// handlers until ctx ends. Then the context of the handlers still running
// is cancelled, and what is still queued is lost.
func (b *Bus) Stop(ctx context.Context) error {
	b.stopOnce.Do(func() {
		close(b.stopping) // releases a Publish waiting for room in the queue
		b.mu.Lock()
		b.stopped = true
		close(b.queue) // no Publish holds the read lock: nobody sends any more
		b.mu.Unlock()
	})
	done := make(chan struct{})
	go func() { b.workers.Wait(); close(done) }()
	select {
	case <-done:
		b.cancel()
		return nil
	case <-ctx.Done():
		b.cancel()
		lost := len(b.queue)
		return fmt.Errorf("events: handlers were still running at the shutdown deadline and were cancelled; %d queued deliveries are lost", lost)
	}
}

// HandlerContext returns the context a handler runs with: base, which the
// publisher controls, with the request, trace and user IDs of from, the
// context of the publisher, so that the logs of the handler can be traced
// back to the request that published the event. The deadline and
// cancellation of from are not carried over.
func HandlerContext(base, from context.Context) context.Context {
	ctx := base
	if id := logger.RequestID(from); id != "" {
		ctx = logger.WithRequestID(ctx, id)
	}
	if id := logger.TraceID(from); id != "" {
		ctx = logger.WithTraceID(ctx, id)
	}
	if id := logger.UserID(from); id != "" {
		ctx = logger.WithUserID(ctx, id)
	}
	return ctx
}

// Unheard remembers the events published while no module subscribed to
// them, so that a publisher logs the first one of every name, once. The
// zero value is ready for use, by several goroutines at once. The
// publishers of this package and of the outbox use it; a module never
// does.
type Unheard struct {
	mu   sync.Mutex
	seen map[string]bool
}

// Warn logs at WARN, the first time for the name, that an event was
// published while no module subscribes to it and it is not public: it is
// delivered to nobody, now or later.
func (u *Unheard) Warn(ctx context.Context, log *slog.Logger, name string) {
	u.mu.Lock()
	first := !u.seen[name]
	if first {
		if u.seen == nil {
			u.seen = map[string]bool{}
		}
		u.seen[name] = true
	}
	u.mu.Unlock()
	if first {
		log.WarnContext(ctx, "events.unheard", "event", name,
			"reason", "no module subscribes to it, so it is delivered to nobody, and a subscriber added later never gets it; logged once per event")
	}
}
