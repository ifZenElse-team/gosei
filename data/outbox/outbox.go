// Package outbox is the transactional outbox of events: an
// events.Publisher that writes every event into the database in the
// transaction of the publisher, and a relay that delivers it to the
// subscribing modules at least once.
//
//	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
//	app.Use(db)
//	bus := outbox.New(db, cfg.Events)
//	app.Use(orders.New(db, bus), notifications.New(db))
//	app.Use(bus)
//	app.Use(web.New(cfg.Web))
//
// What it guarantees:
//
//   - an event published inside db.Tx (or gormdb's Tx) is stored with the
//     change of the publisher, or not at all when the transaction rolls
//     back; outside a transaction it is stored in a transaction of its own;
//   - every subscriber gets every stored event at least once, including
//     across a crash: a delivery not recorded as done is delivered again,
//     30 seconds after the instance that had it died (twice the timeout,
//     if that is shorter);
//   - delivery is tracked per subscriber: a failing handler is retried
//     with exponential backoff and, after MaxAttempts — or at once, when
//     the failure is permanent (gosei.Permanent) —, parked as failed with
//     its last error, without holding back or re-running the other
//     subscribers of the event;
//   - several instances of the application share the work: a delivery is
//     claimed by one relay at a time.
//
// What it does not guarantee: exactly once (a handler may run again for an
// event it has handled — make it idempotent, with the event ID from
// events.DeliveryFrom); a global order (per subscriber, events are claimed
// in publication order, but handlers run concurrently and a retry comes
// after the events published since).
//
// The tables (gosei_outbox_events, gosei_outbox_deliveries,
// gosei_outbox_unheard) belong to the framework: the module ships their
// migrations (data.Migrator), applied when the database starts.
package outbox

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/logger"
)

// Config is the configuration of the outbox. Embed it as a section of the
// application config (EVENTS__WORKERS, …). The zero value is usable: every
// field left at zero takes its default.
type Config struct {
	Workers      int           `default:"4" doc:"deliveries handled at once by one instance"`
	PollInterval time.Duration `default:"10s" doc:"how often the relay looks for work when no notification wakes it"`
	Timeout      time.Duration `default:"30s" doc:"time given to one handler; its context is cancelled after it"`
	MaxAttempts  int           `default:"10" doc:"attempts of one delivery before it is parked as failed"`
	MinBackoff   time.Duration `default:"1s" doc:"wait before the first retry; it doubles with every attempt"`
	MaxBackoff   time.Duration `default:"10m" doc:"the longest wait between two attempts"`
	Retention    time.Duration `default:"168h" doc:"delivered events are deleted after this time"`
}

func (c Config) withDefaults() Config {
	if c.Workers <= 0 {
		c.Workers = 4
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 10 * time.Second
	}
	if c.Timeout <= 0 {
		c.Timeout = 30 * time.Second
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 10
	}
	if c.MinBackoff <= 0 {
		c.MinBackoff = time.Second
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 10 * time.Minute
	}
	c.MaxBackoff = max(c.MaxBackoff, c.MinBackoff)
	if c.Retention <= 0 {
		c.Retention = 7 * 24 * time.Hour
	}
	return c
}

// backoff is the wait after the given failed attempt (1, 2, …).
func (c Config) backoff(attempt int) time.Duration {
	d := c.MinBackoff
	for i := 1; i < attempt && d < c.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, c.MaxBackoff)
}

// Outbox is the module of the outbox: the Publisher and its relay.
// Register it after the database and the modules that subscribe, and before
// the HTTP server.
type Outbox struct {
	db  *data.DB
	cfg Config
	log *slog.Logger

	subs   map[string]*events.Subscription // by subscription name; nil until Init
	byName map[string][]*events.Subscription
	names  []string // the subscription names, for queries

	wake    *relay.Signal
	unheard events.Unheard

	held relay.Held[*claimed] // claimed deliveries whose outcome is not recorded
	// counted are the outcomes this instance recorded, by subscriber.
	counted relay.Outcomes

	// beforeRecord, when a test sets it, runs before the outcome of a
	// delivery is recorded: it holds the outcome unrecorded.
	beforeRecord func()
	// nextBeat receives when the leases are to be renewed; those of
	// deliveries claimed less than beatAfter ago are left alone. A test
	// gives beats of its own.
	nextBeat  func() <-chan time.Time
	beatAfter time.Duration

	mu       sync.Mutex
	stop     context.CancelFunc // ends the loops of the relay
	cancel   context.CancelFunc // ends the handlers still running
	handlers context.Context    // the work in hand: cancelled by cancel
	running  sync.WaitGroup
	beating  sync.WaitGroup // the renewal of the leases
}

var (
	_ events.Publisher      = (*Outbox)(nil)
	_ data.Migrator         = (*Outbox)(nil)
	_ gosei.CommandProvider = (*Outbox)(nil)
)

// New creates the outbox on the database module.
func New(db *data.DB, cfg Config) *Outbox {
	return &Outbox{db: db, cfg: cfg.withDefaults(), log: slog.New(slog.DiscardHandler), wake: relay.NewSignal(),
		nextBeat: func() <-chan time.Time { return time.After(relay.Beat) }, beatAfter: relay.Beat / 2}
}

// Name implements gosei.Module.
func (o *Outbox) Name() string { return "outbox" }

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations implements data.Migrator: the tables of the outbox, recorded
// in gosei_migrations_outbox.
func (o *Outbox) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}

// Init collects the subscriptions of the modules of the application. A
// module subscribing twice to one event fails the start.
func (o *Outbox) Init(app *gosei.App) error {
	o.log = app.Logger()
	subs, err := events.Collect(app.Modules()...)
	if err != nil {
		return err
	}
	o.subs = map[string]*events.Subscription{}
	o.names = nil
	for _, s := range subs {
		o.subs[s.Name] = s
		o.names = append(o.names, s.Name)
	}
	o.byName = events.ByEvent(subs)
	return nil
}

const (
	notifyChannel = "gosei_outbox"

	insertEvent = `WITH event AS (
	INSERT INTO gosei_outbox_events (id, name, payload, request_id, trace_id, user_id)
	VALUES ($1::uuid, $2, $3::jsonb, $4, $5, $6)
)
INSERT INTO gosei_outbox_deliveries (event_id, subscriber)
SELECT $1::uuid, s FROM jsonb_array_elements_text($7::jsonb) AS s`

	notify = `SELECT pg_notify('` + notifyChannel + `', '')`

	insertUnheard = `INSERT INTO gosei_outbox_unheard (name) VALUES ($1)`
)

// Publish stores the events, one delivery for every subscriber of each, in
// the transaction ctx carries — of db.Tx or of gormdb's Tx — so that they
// are committed or rolled back with the change of the publisher. Without a
// transaction in ctx it stores them in a transaction of its own. An event
// no module subscribes to is not stored: only
// that it was published is recorded, in the same transaction, for "events
// status", and the first one of each name is logged at WARN
// (events.unheard), so that publishing into nothing does not go unnoticed.
// The relays are woken when the transaction commits, and the events are
// logged (events.published, events.unheard) then: an event whose
// transaction rolls back is neither.
//
// Publish must not be called inside the transaction of another module: a
// module publishes its own facts, in its own transaction.
func (o *Outbox) Publish(ctx context.Context, evs ...events.Event) error {
	if o.subs == nil {
		return errors.New("outbox: the outbox is not part of the application; register it with app.Use")
	}
	type row struct {
		msg  events.Message
		subs []byte
	}
	var (
		rows    []row
		unheard []string
		// What is logged of the events once their transaction commits: an
		// event rolled back was never published, nor unheard.
		published []func(context.Context)
	)
	for _, e := range evs {
		msg, err := events.NewMessage(e)
		if err != nil {
			return err
		}
		var names []string
		for _, s := range o.byName[msg.Name] {
			names = append(names, s.Name)
		}
		if len(names) == 0 {
			unheard = append(unheard, msg.Name)
			published = append(published, func(ctx context.Context) {
				o.log.DebugContext(ctx, "events.published", "event", msg.Name, "event_id", msg.ID, "subscribers", 0)
				o.unheard.Warn(ctx, o.log, msg.Name)
			})
			continue
		}
		published = append(published, func(ctx context.Context) {
			o.log.DebugContext(ctx, "events.published", "event", msg.Name, "event_id", msg.ID, "subscribers", len(names))
		})
		subs, _ := json.Marshal(names)
		rows = append(rows, row{msg, subs})
	}
	if len(rows)+len(unheard) == 0 {
		return nil
	}
	write := func(ctx context.Context, exec data.Executor) error {
		for _, r := range rows {
			if err := exec(ctx, insertEvent, r.msg.ID, r.msg.Name, string(r.msg.Payload),
				logger.RequestID(ctx), logger.TraceID(ctx), logger.UserID(ctx), string(r.subs)); err != nil {
				return wrap("store the event "+r.msg.Name, err)
			}
		}
		for _, name := range unheard {
			if err := exec(ctx, insertUnheard, name); err != nil {
				return wrap("count the event "+name+", which no module subscribes to", err)
			}
		}
		for _, log := range published {
			o.db.AfterCommit(ctx, log)
		}
		if len(rows) == 0 {
			return nil
		}
		// Delivered to the listeners when the transaction commits.
		return wrap("notify the relays", exec(ctx, notify))
	}
	if exec, ok := o.db.TxExecutor(ctx); ok {
		return write(ctx, exec)
	}
	return o.db.Tx(ctx, func(ctx context.Context) error {
		exec, _ := o.db.TxExecutor(ctx)
		return write(ctx, exec)
	})
}

// wrap names what failed, and explains a missing table.
func wrap(doing string, err error) error {
	if err == nil {
		return nil
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "42P01" {
		return fmt.Errorf("outbox: %s: the tables of the outbox do not exist; they are created when the application starts "+
			"with the outbox registered (or by the \"migrate up\" command): %w", doing, err)
	}
	return fmt.Errorf("outbox: %s: %w", doing, err)
}

// Start starts the relay: the workers that deliver, a listener that wakes
// them when events are published, and the removal of old deliveries.
func (o *Outbox) Start(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	loops, stop := context.WithCancel(context.Background())
	handlers, cancel := context.WithCancel(context.Background())
	o.stop, o.cancel, o.handlers = stop, cancel, handlers

	o.running.Go(func() { o.clean(loops) })
	if len(o.names) == 0 {
		return nil // nothing to deliver
	}
	o.beating.Go(func() { o.beats(handlers) })
	o.running.Go(func() { o.listen(loops) })
	for range o.cfg.Workers {
		o.running.Go(func() { o.work(loops, handlers) })
	}
	return nil
}

// Stop stops claiming deliveries and lets the handlers that are running
// finish until the deadline of ctx. At the deadline it cuts what still runs (a handler that ignores
// its cancelled context is abandoned) and releases the deliveries it holds:
// due at once, the attempt given back. Then it wakes the relays of every
// instance, so that another one takes them now, not after their lease.
// The release runs past the deadline, on its own context: a stop that
// cuts work takes at most relay.CutGrace + relay.ReleaseTimeout (3 s)
// longer than ctx allows, and returns before the database is closed.
// It returns an error only when the deadline cut work; an instance that
// holds nothing stops without one, whatever the deadline.
func (o *Outbox) Stop(ctx context.Context) error {
	o.mu.Lock()
	stop, cancel := o.stop, o.cancel
	o.stop = nil
	o.mu.Unlock()
	if stop == nil {
		return nil
	}
	stop()
	done := make(chan struct{})
	go func() { o.running.Wait(); close(done) }()
	// Cut is what the deadline interrupted: work held, or loops that did
	// not end within the grace. A deadline that was over before an idle
	// instance stopped interrupts nothing, and the stop succeeds.
	cut := false
	select {
	case <-done:
	case <-ctx.Done():
		cancel()
		select {
		case <-done:
		case <-time.After(relay.CutGrace):
			cut = true
		}
		cut = cut || len(o.held.IDs()) > 0
	}
	cancel()
	o.beating.Wait() // its query is cancelled: nothing uses the pool after the stop
	released := o.releaseHeld("the instance stopped before the handler finished")
	if cut {
		return fmt.Errorf("outbox: handlers were still running at the shutdown deadline; they were cut and %d deliveries released for another instance", released)
	}
	return nil
}

// Wait returns when no delivery to a subscriber of the application is
// pending and this instance holds none whose outcome it has not finished
// recording, or with an error when ctx ends first. When it returns and a
// delivery to one of these subscribers is parked, the error is
// events.ErrParked, naming the deliveries and why they failed; a test of a
// failure expects it (errors.Is). It is meant for tests: publish, Wait,
// then assert what the subscribers did.
func (o *Outbox) Wait(ctx context.Context) error {
	for {
		var pending int
		err := o.db.Pool().QueryRow(ctx,
			"SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'pending' AND subscriber = ANY($1)", o.names).Scan(&pending)
		if err != nil {
			return wrap("count the pending deliveries", err)
		}
		if pending == 0 && len(o.held.IDs()) == 0 {
			err := relay.Parked(ctx, o.db.Pool(), events.ErrParked, `SELECT e.name || ' to ' || d.subscriber, d.attempts, coalesce(d.last_error, ''), count(*) OVER ()
				FROM gosei_outbox_deliveries d JOIN gosei_outbox_events e ON e.id = d.event_id
				WHERE d.state = 'failed' AND d.subscriber = ANY($1) ORDER BY d.id LIMIT $2`, o.names, relay.MostParked)
			if err != nil && !errors.Is(err, events.ErrParked) {
				return wrap("read the parked deliveries", err)
			}
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("outbox: %d deliveries are still pending: %w", pending, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}
