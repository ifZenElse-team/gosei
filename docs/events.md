# Events

A module calls another through its contract when it needs an answer now:
`orders` asks `users` for the buyer before it places an order. When the
work goes the other way — something happened in a module, and other modules
react to it — the module publishes an **event**: `orders` publishes
`orders.Created`, and `notifications` records a notification. The publisher
does not know who reacts, and a reaction that fails does not undo what
happened.

Package `github.com/ifzenelse-team/gosei/events` (the core) holds the model
and an in-process bus; package `github.com/ifzenelse-team/gosei/data/outbox`
holds the transactional outbox on PostgreSQL. [Modules and their
boundaries](modules.md#reacting-to-another-module-events) builds a complete
example with three modules. Events stay inside the application: another
service is told by a call to its API, from a job or from the handler of an
event ([Two services](services.md#telling-another-service)).

## Contract, event or job?

| | Call the contract | Publish an event |
|---|---|---|
| You need | an answer, now | others to react, later |
| The caller knows | the module it calls | nobody: the subscribers know the publisher |
| A failure | fails the caller | is retried for the subscriber alone |
| Transactions | the callee runs in the caller's request | every handler runs in its own transaction |
| Dependency | caller → callee | subscriber → publisher |

When the work is not a reaction of others but something that must be
done — slow, limited, at a time, on a schedule — enqueue a
[job](jobs.md) instead. The two compose: a handler that has slow work to
do enqueues a job in its transaction, and a job publishes events in its
own; [Jobs](jobs.md#event-or-job) compares them.

## Declaring an event

An event is a Go value type with a stable name. It is a message for other
modules to read, so it is part of the contract of the module that
publishes it, and declared in its `api.go` — the one part of a module
other modules may use:

```go
// internal/orders/api.go
import "github.com/google/uuid"

// Created is published when an order is placed, in the transaction that
// stores it.
type Created struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// EventName implements events.Event. The name is stored with the event:
// never change it.
func (Created) EventName() string { return "orders.created" }
```

- **A fact in the past tense**: `orders.created`, `payments.refunded` — not
  a command (`send_email`).
- **The name is what counts**, not the Go type: it is stored with the
  event and matched against the subscriptions. Rename the type freely;
  never rename the event. A name is lower-case words separated by dots,
  the module first.
- **It carries IDs and the data a subscriber needs**, so that most
  subscribers do not have to call back. It is encoded to JSON: plain fields,
  no channels, no functions.
- **It only ever gains fields.** A stored event is decoded by the code of a
  later version, and a field that disappears or changes its meaning breaks
  the subscribers that rely on it. A new field is simply zero in older
  events. To change an event in another way, publish a new one.

## Subscribing

A module that reacts implements `events.Subscriber` and registers a typed
handler for each event with `events.On`:

```go
// Subscribe implements events.Subscriber.
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.On(s, m.service.orderCreated) // func(ctx context.Context, e orders.Created) error
}
```

The handler names the event type of the publisher, so the subscriber
imports the package of the publisher: the dependency subscriber →
publisher is in the code, the compiler refuses a cycle, and `gosei modules`
shows it. The publisher never names its subscribers.

- A subscription is named `<module>:<event>` — `notifications:orders.created`.
  The name is stored with every delivery; it changes when the module or the
  event is renamed.
- A module subscribes to an event at most once. A second `On` for the same
  event, an `On` with a pointer type, or two modules with the same name
  fail the start of the application with an error that says which.
- An event without subscribers is not an error, but it is delivered to
  nobody — not to a subscriber added later either. The publisher logs the
  first one of each name at WARN (`events.unheard`), and the outbox counts
  them for `events status`, so that publishing into nothing does not go
  unnoticed. `gosei modules` shows, from the sources, who publishes and who
  subscribes to every event of the contracts, and names an event nobody
  receives:

  ```
  $ gosei modules
  notifications  (one package, its contract in api.go)
    depends on  orders
    tables      notifications
    subscribes  orders.created (from orders)
    jobs        notifications.notify

  orders  (one package, its contract in api.go)
    depends on  —
    tables      orders
    publishes   orders.cancelled → no subscriber; orders.created → notifications
  ```

  It reads the conventions of this page: an event declared in the
  `api.go` of a module is published by it; a module with `Subscribe`
  subscribes to the
  events its functions take as a handler does (`func(ctx, E) error`).

## Publishing

A module takes an `events.Publisher` in its constructor, like any other
dependency, and publishes:

```go
err := publisher.Publish(ctx, orders.Created{ID: order.ID, Name: order.Name})
```

`Publish` returns once the event is handed over — queued or stored — not
when it is handled. It checks every event first: an invalid name or a value
that does not encode to JSON is an error, and nothing of the call is
published.

The service of a module publishes the events of its contract itself: they
are declared in its own package, in `api.go`.

```go
// internal/orders/service.go
return s.events.Publish(ctx, Created{ID: item.ID, Name: item.Name})
```

## Two publishers

`main.go` chooses the implementation; a module cannot tell which it has.

| | `events.Bus` (core) | `outbox.Outbox` (data) |
|---|---|---|
| Needs | nothing | PostgreSQL |
| Stored | in memory | in `gosei_outbox_events`, in the transaction of the publisher |
| Rolled back with the publisher's transaction | **no**: queued at once | yes |
| Delivery | at most once: lost when the process dies, not retried | **at least once**: retried, survives a crash |
| A failing handler | logged (`events.failed`) | retried with backoff, then parked as failed |
| Several instances | each delivers what it published | the instances share the deliveries |
| Order | none | per subscriber, roughly the order of publication |
| For | applications without a database, tests | everything that must not be lost |

The bus is a convenience; the outbox is what keeps the promise that an
event is delivered when, and only when, the change of the publisher is
committed.

## Wiring

With the outbox:

```go
// main.go
import (
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/outbox"
)

db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
app.Use(db)

bus := outbox.New(db, cfg.Events)
usersModule := users.New(db)
app.Use(
	usersModule,
	orders.New(db, usersModule, bus),
	notifications.New(db),
	// gosei:modules — `gosei gen module` adds new modules above this line
)

// The relay of events goes after the modules whose handlers it runs, so
// that it stops before them.
app.Use(bus)

app.Use(web.New(cfg.Web, web.WithVersion("0.1.0")))
```

and a section in `config.go`:

```go
type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Events   outbox.Config // EVENTS__WORKERS, EVENTS__MAX_ATTEMPTS, …
}
```

With the bus, `bus := events.NewBus(cfg.Events)` and
`Events events.BusConfig`; the rest is the same.

The publisher is registered after the modules and before the HTTP server.
On shutdown the server stops first, so no request publishes any more; then
the outbox stops taking work and lets the work in hand finish — the
handlers that are running — up to `APP__SHUTDOWN_TIMEOUT`. At the
deadline what still runs is cut — a handler that ignores its cancelled
context is abandoned, not waited for — and the deliveries the instance
holds are released: due again at once, the attempt not counted
(`events.released` in the log), and the relays of the other instances are
woken to take them — not after the lease, up to 30 seconds, which is what a
process that dies leaves. The release runs after the deadline, on
its own clock (at most 3 s), and before the database closes
([Shutdown](deployment.md#shutdown)). Then the modules stop. The outbox is registered
after the database too: its tables are created by its own migrations
(`data.Migrator`) when the database starts, recorded in
`gosei_migrations_outbox`, not in the project's `migrations/`.

### Configuration

| Variable (section `Events`) | Default | |
|---|---|---|
| **Outbox** | | |
| `EVENTS__WORKERS` | `4` | deliveries handled at once by one instance |
| `EVENTS__TIMEOUT` | `30s` | time given to one handler; its context is cancelled after it. An instance that dies loses its deliveries after 30 s, or twice this time if that is shorter |
| `EVENTS__MAX_ATTEMPTS` | `10` | attempts before a delivery is parked as failed |
| `EVENTS__MIN_BACKOFF` | `1s` | wait before the first retry; doubles with every attempt |
| `EVENTS__MAX_BACKOFF` | `10m` | the longest wait between two attempts |
| `EVENTS__POLL_INTERVAL` | `10s` | how often the relay looks for work when nothing wakes it |
| `EVENTS__RETENTION` | `168h` | delivered events are deleted after this time |
| **Bus** | | |
| `EVENTS__WORKERS` | `8` | handlers running at once |
| `EVENTS__QUEUE` | `1024` | deliveries waiting for a worker; `Publish` waits when it is full |
| `EVENTS__TIMEOUT` | `30s` | time given to one handler |

The zero value of both configurations takes these defaults, so a test can
pass `outbox.Config{}`.

## Transactions

**Publish in the transaction of the change.** With the outbox, `Publish`
writes into the transaction the context carries — of `db.Tx`, or of
`orm.Tx` in a GORM project — so the event is committed or rolled back with
the change:

```go
func (s *service) create(ctx context.Context, name string) (*order, error) {
	item := &order{Name: name}
	err := s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.create(ctx, item); err != nil {
			return err
		}
		return s.events.OrderCreated(ctx, item)
	})
	…
}
```

Without a transaction in the context, `Publish` stores the event in a
transaction of its own. That is right for an event that follows no change
of the database; after a change made outside a transaction, a crash between
the two loses the event.

**A handler's work is its own transaction.** The handler runs later, with
a context that carries no transaction; it opens its own (`db.Tx`) if it
needs one. This is what replaces a transaction across modules: `orders`
commits the order and the event; `notifications` commits the notification,
separately, and is retried until it does.

**Never publish from inside another module's transaction.** A module
publishes its own facts, in its own transaction. A handler that publishes
an event of its own module does so in its own transaction.

## Handlers

The context of a handler is not the context of the publisher — that may be
the context of a request that has ended. It carries:

- the request, trace and user IDs of the publisher, so that the log
  records of the handler (`log.InfoContext(ctx, …)`) can be traced to the
  request that published the event. The handler runs as the system: its
  context has **no identity** (`auth.From` is empty) even when a signed-in
  user published the event; the user ID is for the logs. A handler that
  must know who caused the event takes it from the event (see
  [Authentication](auth.md#the-model)). Nothing else of the request
  reaches a handler: what it needs of the request is carried in the
  event ([below](#what-a-handler-needs-of-the-request));
- the delivery: `events.DeliveryFrom(ctx)` returns the event ID, the event
  name, the subscription name, the attempt (1, 2, …) and when the event was
  published;
- a deadline: `EVENTS__TIMEOUT`.

A handler that returns an error, or panics, has failed. The bus logs it;
the outbox retries it.

A handler that knows that trying again cannot help returns
`gosei.Permanent(err)`: the outbox parks the delivery at once, after
whatever attempt, with the error. A payload that does not decode is such a
failure, and so is an answer of another service that refuses the call for
good. A handler that joins several failures (`errors.Join`) fails
permanently only when every one of them is permanent.
[Jobs](jobs.md#permanent-failures) has the whole of it; it is the same for
both.

### What a handler needs of the request

The outbox stores the event and the request, trace and user IDs — nothing
else of the request. When a subscriber needs more of it — the analytics
IDs of the browser a submission came from, say — the publisher hands it
on in the event, in three steps:

1. **the operation declares the headers** as `header` fields of its input,
   so that they are validated and in the OpenAPI document;
2. **the handler reads them** and passes them to the service, like any
   other input;
3. **the service puts them into the event** it publishes.

```go
// internal/submissions/dto.go
type createInput struct {
	ClientID  string `header:"X-Analytics-Client-Id" maxLength:"256" doc:"The analytics client ID of the browser. Optional."`
	SessionID string `header:"X-Analytics-Session-Id" maxLength:"256" doc:"The analytics session ID of the browser. Optional."`
	Body      CreateRequest
}

// internal/submissions/handler.go
sub, err := h.service.create(ctx, in.Body.toParams(), Attribution{ClientID: in.ClientID, SessionID: in.SessionID})

// internal/submissions/api.go
type Created struct {
	ID          uuid.UUID   `json:"id"`
	FormID      uuid.UUID   `json:"formId"`
	Attribution Attribution `json:"attribution"` // the browser session it was made in
}

// Attribution is the browser session of a request; an empty member was not sent.
type Attribution struct {
	ClientID  string `json:"clientId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}
```

- **Only what the subscribers need**, named in the event: the event says
  what its subscribers get, and a reader of the contract sees it. There is no
  ambient request data to reach for in a handler.
- **Never a secret**: no `Authorization` header, cookie, token or
  password. The event is stored in the outbox until the retention removes
  it.
- **Who caused it** is the identity's, not a header's: put the user's ID
  from `auth.From(ctx)` into the event (see
  [Authentication](auth.md#the-model)).
- **A field added later is zero in older events**, like any new field of
  an event; the subscriber treats an empty value as "not sent".

[HTTP](http.md#what-an-event-handler-needs-of-the-request) points here
from the side of the operation.

### Idempotency

With the outbox a handler runs **at least once**: after a crash, a lost
connection or a handler that outlived its timeout, an event it has already
handled is delivered again. Handlers must be idempotent — handling an event
twice must have the effect of handling it once.

The event ID, the same in every delivery of an event, is the key. Store it
with the effect, under a unique constraint, in the same statement or
transaction:

```sql
-- migrations/00005_add_event_to_notifications.sql
ALTER TABLE notifications ADD COLUMN event_id uuid UNIQUE;
```

```go
func (s *service) orderCreated(ctx context.Context, e orders.Created) error {
	d, _ := events.DeliveryFrom(ctx)
	return s.repo.createOnce(ctx, d.ID, fmt.Sprintf("order %s placed: %s", e.ID, e.Name))
}

func (r *repository) CreateOnce(ctx context.Context, eventID, name string) error {
	_, err := r.db.Conn(ctx).Exec(ctx,
		"INSERT INTO notifications (name, event_id) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING",
		name, eventID)
	return err
}
```

When the effect is not a row of your own — an e-mail, a call to another
system — record the event ID in a table of the module (`notifications_handled`)
in the transaction that decides to act, and pass it to the other system as
an idempotency key when it accepts one.

### Calling another service

A handler calls another service through [the framework's
client](httpclient.md), like a request does; [Two
services](services.md#telling-another-service) says when to do it here and
when in a job. The context of the handler
carries the request and trace IDs of the publisher, and the call forwards
them, so the logs of the other service join the request that published the
event. Send an idempotency key: the other service applies a delivery that
comes twice once, and the key lets the client retry the `POST` when the
service is briefly unavailable. A key names one effect: the event ID for a
handler that makes one call, the event ID and what tells the calls apart
(`d.ID + ":" + recipient`) for one that makes several — with one key for
all, the service would take the second call for the first one again. A
service that takes its key in the body is called with
`httpclient.Idempotent(ctx)` ([Retries](httpclient.md#what-every-call-gets)).

```go
func (s *service) orderCreated(ctx context.Context, e orders.Created) error {
	d, _ := events.DeliveryFrom(ctx)
	req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/notifications",
		map[string]any{"order": e.ID, "text": "Order " + e.Name + " is placed"})
	if err != nil {
		return err
	}
	req.Header.Set(httpclient.HeaderIdempotencyKey, d.ID)
	return s.notifier.DoJSON(req, nil) // an error fails the delivery: retried, or parked when refused for good
}
```

The client retries within the delivery, for a few seconds at most
(`<SERVICE>__TIMEOUT`); the outbox retries the delivery itself, for as long
as `EVENTS__MAX_ATTEMPTS` allows. Keep the timeout of the client below
`EVENTS__TIMEOUT`.

## How the outbox delivers

`Publish` writes one row into `gosei_outbox_events` and one row per
subscriber into `gosei_outbox_deliveries`, in the transaction of the
publisher, and sends a PostgreSQL notification that is delivered when the
transaction commits.

The relay of every instance listens for that notification (`LISTEN`) and
looks for work every `EVENTS__POLL_INTERVAL` besides, or earlier when a
retry falls due. Its workers claim one due delivery at a time with
`FOR UPDATE SKIP LOCKED`: relays of several instances never take the same
delivery and never wait for each other. The claim counts the attempt and
leases the delivery for 30 seconds — twice `EVENTS__TIMEOUT` if that is
shorter —; the handler runs outside any transaction of the relay; the
outcome is recorded afterwards. While a handler runs its instance renews the
lease every 10 seconds, up to twice `EVENTS__TIMEOUT` after the claim. **If
the instance dies in between**, nothing is recorded, the lease runs out, and
another relay delivers the event again, at most 30 seconds after the death.
An instance that could not renew a lease in time — the database was out of
reach — and finds the delivery taken cancels its handler. An instance never takes back a
delivery it holds — its handler running, or its outcome on the way to a
slow database —, only another one does, after the lease; the late
outcome of the first then changes nothing and is logged as
`events.superseded`, not as delivered.

Delivery is tracked **per subscriber**: each has its own row, state,
attempts and error. A failing subscriber does not hold back or re-run the
others. A failed attempt is retried after `EVENTS__MIN_BACKOFF`, doubling
up to `EVENTS__MAX_BACKOFF`; after `EVENTS__MAX_ATTEMPTS`, or at once when
the failure is permanent, the delivery is
**parked** as failed with its last error, and stays so until
`events retry`. An attempt that never finished — the instance died — counts
too, so an event that crashes the process every time is parked like any
other failure.

The deliveries of an event are written when it is published, for the
subscribers of the publishing instance. A subscriber added later gets only
the events published after an instance with it published them. **What a
module published before its first subscriber is deployed is never
delivered to it**: when a subscriber comes after the publisher — the usual
order of work —, say so at its rollout (a submission made before the
notifications ship is never notified), and backfill from the publisher's
own data if it matters; during a
rolling deployment, events published by an instance of the old version do
not reach a subscriber that only the new version has. A delivery whose
subscriber is not in the application — removed, or only in another
version — is left alone: no relay of this application claims it, and
`events status` lists it.

An event no subscriber of the instance takes is not
stored: only its name and time go into `gosei_outbox_unheard`, in the
transaction of the publisher, for `events status`.

Delivered rows are deleted after `EVENTS__RETENTION`, together with the
events left without deliveries and the record of events published to
nobody. Failed deliveries are kept until they are
retried and delivered.

### What is not guaranteed

- **Exactly once.** At least once, with the outbox; at most once, with the
  bus.
- **A global order.** Per subscriber, deliveries are claimed in the order
  of publication, but up to `EVENTS__WORKERS` handlers of one instance, and
  those of other instances, run at the same time; and a retry comes after
  the events published since the first attempt. A handler that needs an
  order must check it — say, by a version number in the event.
- **Delivery to subscribers added after publication**, see above.
- **Delivery with the bus.** What is queued when the process stops after
  the shutdown deadline, or dies, is lost.

## Failures and the `events` command

The outbox logs every step, with the event name, the event ID, the
subscriber and the attempt, never the payload:

| Record | Level | |
|---|---|---|
| `events.published` | debug | an event was stored, with the number of subscribers — when its transaction commits |
| `events.unheard` | warn | an event was published that no module subscribes to; once per event name and instance, when its transaction commits |
| `events.delivered` | info | a handler succeeded, with its duration |
| `events.retry` | warn | a handler failed and will be retried, with the error and the wait |
| `events.parked` | error | a handler failed for the last time, or for good (`permanent=true`); the delivery waits for `events retry` |
| `events.superseded` | warn | the outcome of a delivery came after another instance took it back (or after it was changed by hand) and was not recorded; with the `outcome` it would have been |
| `events.released` | info | the instance stopped before a claimed delivery's handler finished: the delivery is due again at once, the attempt not counted, with the `reason` |
| `events.relay.failed` | warn | the relay could not reach the database; it tries again |

An event whose transaction rolls back was never published: it is neither
logged nor counted.

The bus logs `events.published`, `events.unheard`, `events.delivered` and
`events.failed`.

The application binary has the `events` command, and `gosei events` runs it
in the project:

```
$ gosei events status
SUBSCRIBER                    PENDING  RETRYING  FAILED  DELIVERED
notifications:orders.created  0        0         1       1

Published while no module subscribed to them, so delivered to nobody (within EVENTS__RETENTION, 168h0m0s):
EVENT             PUBLISHED  LAST
orders.cancelled  12         2026-12-09 10:41:07
A subscriber added later gets only the events published after it is deployed.

Deliveries with errors, newest first:
EVENT ID                              EVENT           SUBSCRIBER                    STATE   ATTEMPTS  NEXT ATTEMPT  LAST ERROR
7700cddf-a1cb-439b-82fc-23ee6f94d65e  orders.created  notifications:orders.created  failed  3         -             the mail server is down

$ gosei events retry notifications
re-queued 1 failed delivery of notifications
```

- `PENDING` has not failed yet — it waits for its first attempt, or is
  in it —, `RETRYING` has failed at least once and will be tried again
  (its next attempt is listed), `FAILED` is
  parked, `DELIVERED` is delivered and not yet deleted by the retention.
  `LAST ERROR` is the first line of the error, cut at 80 characters;
  `gosei events status --wide` shows it whole, and the log
  (`events.retry`, `events.parked`) has all of it. One that starts with
  `permanent:` was parked without another attempt.
- `gosei events retry` puts every failed delivery back in the queue, from
  attempt 1, and wakes the relays. `gosei events retry notifications`
  limits it to the subscriptions of one module,
  `gosei events retry notifications:orders.created` to one subscription.
  Fix the cause first.
- An event published while no module subscribed to it is counted by name,
  with the time of the last one — rolled-back publications are not counted.
  Subscribe to it, or stop publishing it.
- `gosei events discard <event ID>` deletes the failed deliveries of one
  event for good — a delivery that can never succeed, such as an event
  whose payload the handler refuses —, `gosei events discard notifications`
  those of one module, `… notifications:orders.created` of one
  subscription. It lists what it is about to delete and asks; without a
  terminal it deletes nothing unless given `--yes`. Only failed deliveries
  are deleted: those pending or retrying are left alone, but for those
  of a subscriber the application no longer has (below). A discarded
  delivery is never delivered; its event goes with the retention.
- A delivery to a subscriber the application no longer has is listed as
  `(not subscribed in this application)`. If the subscription was removed
  for good, delete its deliveries — pending ones included, which nothing
  in the application delivers — with
  `gosei events discard audit:orders.created` (or `… discard audit`, the
  module), which lists them and asks like any discard.

The command, like `migrate`, connects to the database itself; it works
while the application runs.

There is no health check of the outbox: parked deliveries do not make an
instance unable to serve, and taking it out of the load balancer would not
deliver them. Alert on its metrics instead.

### Metrics

With the web module, `/metrics` serves the state of the outbox, read from
its tables when it is scraped, by subscriber — the
subscriptions of the code, so the series are few:

| Metric | Type | |
|---|---|---|
| `events_deliveries{subscriber,state}` | gauge | deliveries `pending` (no attempt failed yet: waiting for the first, or in it), `retrying` (a failed attempt recorded: waiting for the next, or in it), `parked` (failed, waiting for `events retry` or `events discard`) |
| `events_deliveries_oldest_seconds{subscriber}` | gauge | age of the event of the oldest delivery pending or retrying; 0 for none |
| `events_outcomes_total{subscriber,outcome}` | counter | outcomes this instance recorded: `delivered`, `retried`, `parked` |

The gauges are read from the database, so every instance serves the same
value: aggregate them with `max`, not `sum`. The counters are of each
instance: `sum` them. For example:

```
max by (subscriber) (events_deliveries{state="parked"}) > 0       # a delivery is parked
max by (subscriber) (events_deliveries_oldest_seconds) > 300      # a subscriber is 5 minutes behind
```

A store that cannot be read is left out of that scrape, with a
`web.metrics.failed` warning in the log.

## Testing

**A publisher**: give it an `eventstest.Recorder` and assert what it
published:

```go
rec := &eventstest.Recorder{}
c := webtest.New(t, []gosei.Module{db, orders.New(db, users.New(db), rec)})
c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated)

created := eventstest.Published[orders.Created](rec)
if len(created) != 1 || created[0].Name != "Lamp" { … }
```

The recorder checks every event as a real publisher does — a valid name,
an encoding to JSON — and delivers nothing.

**A subscriber**: run its handler synchronously, as a publisher would,
with `eventstest.Deliver`; to show it is idempotent, deliver one message
twice with `eventstest.DeliverMessage`:

```go
msg, _ := events.NewMessage(orders.Created{ID: uuid.New(), Name: "Lamp"})
for attempt := 1; attempt <= 2; attempt++ {
	if err := eventstest.DeliverMessage(ctx, notifications.New(db), msg, attempt); err != nil {
		t.Fatal(err)
	}
}
// one notification, not two
```

**Both, through the outbox**: run the application with the real outbox and
wait until it has delivered everything with `Wait` — no sleeping:

```go
db := datatest.DB(t, migrations.Files())
bus := outbox.New(db, outbox.Config{})
people := users.New(db)
c := webtest.New(t, []gosei.Module{db, people, orders.New(db, people, bus), notifications.New(db), bus})

c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated)
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
if err := bus.Wait(ctx); err != nil {
	t.Fatal(err)
}
// assert what notifications did
```

`Wait` returns when no delivery to a subscriber of the application is
pending. When one is parked it returns `events.ErrParked`, naming the
delivery and its error, so that a handler that failed fails the test; a
test of a failure expects it with `errors.Is`
([Work that failed](testing.md#work-that-failed)). It also sets
`outbox.Config{MaxAttempts: 2, MinBackoff: time.Millisecond}` so that it
does not wait for the real backoff.

**Nothing on a rollback**: that an event published in a transaction that
rolls back is never delivered is proven with the module as `main.go`
assembles it. `datatest.FailNextCommit` makes the database refuse the
commit of the next transaction that writes to a table — after the module
stored its row and published its event:

```go
datatest.FailNextCommit(t, db, "orders")
c.Post("/v1/orders", map[string]any{"name": "Chair"}).RequireStatus(http.StatusInternalServerError)
c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated)
if err := bus.Wait(ctx); err != nil {
	t.Fatal(err)
}
// notifications saw the lamp only
```

[Modules and their boundaries](modules.md#reacting-to-another-module-events)
has the whole test.
