# Events between services

[Events](events.md) let the modules of one application react to each
other. An application that lives among other services also **announces**
some of its events to them — `orders.created`, published by the orders
service, consumed by billing — and **reacts** to theirs. Those events cross
the process through a message broker; the modules do not change.

Package `github.com/ifzenelse-team/gosei/events` (the core) holds the
broker interface, the envelope and an in-memory broker;
`github.com/ifzenelse-team/gosei/data/outbox` relays to and receives from a
broker; the Go module `github.com/ifzenelse-team/gosei/events/nats` is the
adapter of NATS JetStream.

## In the process, in the outbox, through a broker

| | `events.Bus` | `outbox.Outbox` | `outbox.Outbox` with a broker |
|---|---|---|---|
| Who reacts | modules of this process | modules of this application, any instance | the same, and other services |
| Survives a crash | no | yes | yes, on both sides |
| Needs | nothing | PostgreSQL | PostgreSQL and a broker (NATS JetStream) |
| Right for | tests, applications without a database | a modular monolith | a service among other services |

A module does not know which one it has. Whether an event stays in the
application or also leaves it is decided in `main.go`; whether a module
reacts to an event of its own application or of another service is
decided by the module (`events.On` or `events.OnExternal`).

## Created with a broker

`gosei new --kind service --db pgx --broker nats` creates a service with
the broker and the outbox wired, and `gosei add broker nats` wires them
into an existing project with a database (see [CLI](cli.md#gosei-new)).
Either way `main.go` gets:

```go
// main.go
import (
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events/nats"
)

broker := nats.New(cfg.Broker)
app.Use(broker)

box := outbox.New(db, cfg.Events, outbox.WithBroker(broker))

app.Use(
	hello.New(db),
	// gosei:modules — `gosei gen module` adds new modules above this line
)
app.Use(box)
```

`config.go` the sections `Events outbox.Config` and `Broker nats.Config`,
and `.env` the settings `BROKER__PREFIX=events` and
`BROKER__NATS__URLS=nats://127.0.0.1:4222`. No event is public yet: list
the ones other services may consume in `WithBroker`, as below, and pass
`box` to the modules that publish. `gosei dev` does not start NATS; for
local development run one with JetStream —
`docker run --rm -p 127.0.0.1:4222:4222 nats:2 -js` — or let the
application run without it: it relays the events once the broker answers.

## Making an event public

An event leaves the application only when `main.go` lists it. Every
other event stays inside, whatever its name:

```go
broker := nats.New(cfg.Broker)
app.Use(db, broker) // the broker before the outbox: started before, stopped after

box := outbox.New(db, cfg.Events, outbox.WithBroker(broker,
	orders.Created{}, // orders.created is part of the API of this service
	orders.Cancelled{},
))
app.Use(orders.New(db, box), notifications.New(db))
app.Use(box)
app.Use(web.New(cfg.Web))
```

```go
type Config struct {
	App    gosei.Config
	Web    web.Config
	Database data.Config
	Events outbox.Config
	Broker nats.Config // BROKER__PREFIX, BROKER__NATS__URLS, …
}
```

Why in `main.go` and not on the type: a module declares facts; which of
them form the API of the service is a decision about the service, taken in
one place that a reviewer reads. An internal event cannot leak by a method
somebody adds to it, and `events status` lists the public ones.

A public event is a contract with consumers you do not deploy:

- it is declared in the contract of the publishing module, like any event;
- **it only gains fields.** A field is never removed, renamed or given
  another meaning; a consumer ignores what it does not read. A change of
  another kind is a **new event name** (`orders.created.v2` is a name like
  any other), published next to the old one until no consumer needs it;
- its JSON is what consumers read: give the fields `json` tags.

`Publish` does not change: it stores the event in the transaction of the
publisher, with one delivery per local subscriber **and one to the
broker**. After the commit, the relay publishes it.

## The contract of the public events

A public event is read by code that does not share its Go type: the
consumer declares a type of its own. A field renamed on one side and not
on the other compiles, passes the tests of both services and breaks at
run time. So the contract is a file: the publisher writes the JSON
Schema of the data of its public events, derived from their Go types, and
commits it; the consumer keeps a copy and checks the types it decodes
into against it in its tests.

```sh
gosei events contract           # print it
gosei events contract --write   # write events.json; refuses a change that breaks a consumer
gosei events contract --check   # fail when events.json is behind the code (before a commit)
```

```json
{
  "source": "billing",
  "events": {
    "payments.captured": {
      "type": "object",
      "properties": {
        "orderId": {"type": "string", "format": "uuid"},
        "amountCents": {"type": "integer"},
        "note": {"type": "string"}
      },
      "required": ["amountCents", "orderId"]
    }
  }
}
```

The schema follows `encoding/json`: a member per exported field, named by
its `json` tag, required unless the field is tagged `omitempty` or
`omitzero`; a `time.Time` is a `date-time` string, a `uuid.UUID` a `uuid`
string, a type with its own `MarshalJSON` anything.

The consumer keeps the file — copied, a Git submodule, an artifact of the
publisher's build: how it travels is the team's choice — and checks in one
line that every field its handlers read is sent, with a type that decodes,
and that a field it requires is always sent:

```go
// internal/orders/contract_test.go
func TestTheEventsOfBillingAreReadAsItPublishesThem(t *testing.T) {
	eventstest.CheckContract(t, "../../contracts/billing.events.json",
		orders.PaymentCaptured{}, orders.PaymentFailed{})
}
```

```
events: what this service reads of the events of billing is not in their contract:
  payments.captured (orders.PaymentCaptured): "orderId" is read and not sent: renamed or removed by the publisher
```

**What changes a contract, and how.**

| Change on the publisher | |
|---|---|
| a field added, required or not | compatible: a consumer does not read it until it declares it |
| a field removed or renamed | breaking |
| the type of a field changed (a string to a number, a UUID to any string) | breaking |
| a required field made optional (`omitempty`, `omitzero`) | breaking for a consumer that requires it |
| an event no longer published | the event is retired: `--write` allows it; its consumers' check fails until they drop it |

`--write` refuses a breaking change and `--check` names it. There is one
way to make one: **a new event name** — `payments.captured.v2` is a name
like any other —, published next to the old one, both listed in
`WithBroker`, until no consumer reads the old one; then the old one is
retired. A consumer requires a field it cannot do without (a value type
without `omitempty`) and marks the others optional (a pointer, or
`omitempty`): a field the publisher added later is optional to a consumer
that may still receive events published before it.

## The envelope and the subject: a contract

On the broker an event is a [CloudEvents](https://cloudevents.io) 1.0
event in the **structured JSON format**, the same on every broker — a
consumer in any language reads one JSON document, and CloudEvents SDKs
read it as it is:

```json
{
  "specversion": "1.0",
  "id": "7700cddf-a1cb-439b-82fc-23ee6f94d65e",
  "source": "orders",
  "type": "orders.created",
  "time": "2026-12-09T10:00:00.123456Z",
  "datacontenttype": "application/json",
  "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
  "requestid": "4f1c3a3e9b2d4c7a",
  "data": {"id": "0193a7c4-…", "name": "Lamp"}
}
```

| Attribute | |
|---|---|
| `specversion` | `1.0` |
| `id` | the event ID, a UUID: the same in every copy of the event — the key of de-duplication on both sides |
| `source` | the application that published it (`APP__NAME`) |
| `type` | the event name |
| `time` | when it was published (RFC 3339, UTC) |
| `datacontenttype` | `application/json` |
| `traceparent` | the W3C trace context of the request that published it — the CloudEvents distributed tracing extension, the same name as the HTTP header and the gRPC metadata; absent without a W3C trace ID |
| `requestid` | the request ID (`X-Request-Id` in HTTP); a CloudEvents attribute name cannot contain a dash. Absent outside a request |
| `data` | the event, as JSON |

Attributes are only ever added. The user ID of the publisher is not sent:
another service has users of its own. The names of the two ID attributes
are declared in `logger` (`logger.AttributeRequestID`,
`logger.AttributeTraceparent`) next to the HTTP headers.

**The subject** of an event is `<prefix>.<event name>`:
`events.orders.created`. The prefix is `BROKER__PREFIX` (`events`); set
one per environment when environments share a broker
(`staging.events`). On NATS the message also carries the headers
`Nats-Msg-Id` (the event ID) and `Content-Type:
application/cloudevents+json`.

A consumer written in another language subscribes to the subject,
decodes the JSON, skips an `id` it has already handled, and reads `data`.
In Python with `nats-py`:

```python
js = nc.jetstream()
sub = await js.pull_subscribe("events.orders.created", durable="reports__orders_created")
for msg in await sub.fetch(10):
    event = json.loads(msg.data)
    if not already_handled(event["id"]):
        handle(event["type"], event["data"])
    await msg.ack()
```

A producer in another language that publishes to a gosei service follows
the same rules: a UUID `id`, its own name as `source`, the event name as
`type` and as the end of the subject, `Nats-Msg-Id` set to the `id`.

## Reacting to another service's event

A module cannot import the Go package of another service. It declares the
event itself — the stable name and the fields it reads — and subscribes
with `events.OnExternal`:

```go
// internal/billing/events.go

// OrderCreated is published by the orders service. It is exported for the
// tests of billing; not being in api.go, it is no part of its contract.
type OrderCreated struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// EventName is the name orders publishes it under.
func (OrderCreated) EventName() string { return "orders.created" }
```

```go
// internal/billing/events.go
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.OnExternal(s, m.service.orderCreated) // func(ctx context.Context, e OrderCreated) error
}
```

The handler is like any other: it runs in a context of its own with the
request and trace IDs of the publisher's request, `events.DeliveryFrom(ctx)`
gives the event ID, the attempt, and `Source` — the service that published
it. It must be idempotent.

Why a call of its own: an event of another service never comes from a
module of this application, and a mistake in the wiring must fail at the
start, not deliver nothing:

- `OnExternal` with the bus, or with an outbox without a broker, fails the
  start, naming the module and the event;
- one module subscribing to `orders.created` with `On` and another with
  `OnExternal` fails the start: an event comes from one place;
- an event listed in `WithBroker` and subscribed to with `OnExternal` fails
  the start: an event has one publisher;
- a module publishing an event of the same name does not reach the
  `OnExternal` handlers.

## The inbox

For every event a module subscribes to with `OnExternal`, the outbox
consumes its subject as the consumer group named after the application
(`APP__NAME`): every service gets every event, the instances of one
service share them. A message is:

1. decoded and checked;
2. **stored** in the database of the application — the event row in
   `gosei_outbox_events`, with `source`, and one delivery for every module
   subscribed to it — unless an event with its ID is stored already;
3. **acknowledged** to the broker, only now;
4. delivered to the modules by the same relay as the events of the
   application: retries with backoff, parking after `EVENTS__MAX_ATTEMPTS`,
   `events status|retry`, `Wait`.

So a handler gets the guarantees of a local one: the event is not lost
when the process dies between receiving and handling it (it is stored, or
not acknowledged and delivered again); a failing handler is retried and
then parked without holding back the other modules or the next messages; a
copy of a message is stored once. The inbox uses the outbox's tables
rather than tables of its own because what follows the receipt is exactly
the outbox's job: one mechanism, one command, one `Wait`.

A message the application cannot take — not a CloudEvents envelope, an
`id` that is not a UUID, an event that came on the subject of another,
JSON the database refuses — is **kept** in `gosei_outbox_rejected` with the
reason, logged (`events.rejected`) and acknowledged, so it does not block
the messages after it. `events status` lists them; nothing retries them —
they will not get better — so look at them and delete them.

### A broken contract at run time

The handler of an event of another service gets only what its type
requires. A payload without a required field — a value type without
`omitempty`, at any depth — or that does not decode into the type is not
handed to the handler as a zero value: the delivery fails with
`events.ErrUndecodable` and is **parked at the first attempt**, since no
retry changes a stored payload. `events status` shows it with the event,
the field and the publisher:

```
events: payments.captured from billing carries no "orderId", which orders.PaymentCaptured requires: the publisher renamed or removed it; …
```

Deploy a consumer that reads what the publisher sends (or a publisher
that sends what it promised), then `gosei events retry orders`. The
check above is there so that it does not come to this.

## NATS JetStream

```go
import "github.com/ifzenelse-team/gosei/events/nats"

broker := nats.New(cfg.Broker) // a module named "broker"
app.Use(db, broker)
```

### Configuration

| Variable (section `Broker`) | Default | |
|---|---|---|
| `BROKER__PREFIX` | `events` | first part of every subject; generic: another broker's adapter reads it too |
| `BROKER__NATS__URLS` | `nats://localhost:4222` | servers, comma separated; a user or password in them is refused |
| `BROKER__NATS__USER`, `BROKER__NATS__PASSWORD` | | user and password (secret) |
| `BROKER__NATS__TOKEN` | | token (secret), instead |
| `BROKER__NATS__CREDS_FILE` | | a `.creds` file (JWT and NKey seed), instead |
| `BROKER__NATS__TLS` | `false` | TLS, checking the server's certificate |
| `BROKER__NATS__CA_FILE`, `BROKER__NATS__CERT_FILE`, `BROKER__NATS__KEY_FILE` | | CA of the servers; client certificate and key |
| `BROKER__NATS__PROVISIONED` | `false` | an operator creates the stream and consumers; check instead of creating |
| `BROKER__NATS__STREAM` | the prefix in upper case, dots as `_` (`EVENTS`) | name of the stream |
| `BROKER__NATS__REPLICAS` | `1` | replicas of the stream it creates; 3 in a production cluster |
| `BROKER__NATS__MAX_AGE` | `168h` | how long the stream it creates keeps an event |
| `BROKER__NATS__DUPLICATE_WINDOW` | `1h` | window in which the stream drops an event published again |
| `BROKER__NATS__ACK_WAIT` | `30s` | a received message not acknowledged by then is delivered again |
| `BROKER__NATS__TIMEOUT` | `5s` | connecting, and one request to the server |

Moving to another broker keeps `BROKER__PREFIX` and replaces the
`BROKER__NATS__` variables with the ones of its adapter.

### The stream and the consumers

The events of all the applications of an environment live in **one
stream** capturing `<prefix>.>`. When it does not exist the module creates
it with:

| Setting | Value |
|---|---|
| name | `BROKER__NATS__STREAM` (`EVENTS`) |
| subjects | `<prefix>.>` |
| retention | limits, `MaxAge` = `BROKER__NATS__MAX_AGE` (7 days) |
| storage | file |
| replicas | `BROKER__NATS__REPLICAS` (1) |
| duplicate window | `BROKER__NATS__DUPLICATE_WINDOW` (1 hour) — publications with the same `Nats-Msg-Id` within it are stored once |
| discard | old |

An existing stream is used as it is, as long as it captures `<prefix>.>`:
every service of the environment shares it, and an operator may have tuned
it — the module never changes its settings. A stream of the name that
captures other subjects fails the start.

Every application consumes each external event through a **durable pull
consumer** `<application>__<event>` (dots of the event name as `_`:
`billing__orders_created`), which the module creates or updates:

| Setting | Value |
|---|---|
| durable name | `<application>__<event>` |
| filter subject | `<prefix>.<event>` |
| deliver policy | new: a consumer created now gets the events published from now on |
| ack policy | explicit, confirmed by the server |
| ack wait | `BROKER__NATS__ACK_WAIT` (30 s) |
| max deliver | unlimited: the inbox stores every message it can read and fails only while its database is down |
| max ack pending | 1000 |

A failure to store is answered with a negative acknowledgement and the
message comes again after `EVENTS__MIN_BACKOFF`. When the application
stops, the message being stored is stored and acknowledged, and the ones
pulled with it and not yet stored are handed back at once — another
instance gets them without waiting for the ack wait; only a message the
server sent in the instant of the stop, or one held by a process that died,
waits for it. A consumer per event, not
one per application with several filter subjects, so that instances of two
versions never rewrite each other's filters during a rolling deployment.

With `BROKER__NATS__PROVISIONED=true` the module creates nothing: it
checks that the stream exists when it starts (a missing one fails the
start) and that each consumer exists when it is needed (a missing one is
logged and checked again). Create them with the settings above, e.g.:

```sh
nats stream add EVENTS --subjects 'events.>' --retention limits --max-age 168h \
  --storage file --replicas 3 --dupe-window 1h --discard old --defaults
nats consumer add EVENTS billing__orders_created --filter events.orders.created \
  --deliver new --ack explicit --wait 30s --max-deliver=-1 --max-pending 1000 --pull --defaults
```

The account of the application needs to publish to `<prefix>.>`, to
use the JetStream API of the stream and its consumers
(`$JS.API.STREAM.INFO.<stream>`, `$JS.API.CONSUMER.*.<stream>.*`, and
`$JS.API.STREAM.CREATE.<stream>` without `PROVISIONED`) and to receive on
its inbox (`_INBOX.>`).

A consumer that no version of the application uses any more — its
subscription was removed — stays on the server: remove it with
`nats consumer rm EVENTS <name>` once no running instance has the
subscription.

## When the broker is down

- **The application starts and is ready.** The broker module does not fail
  the start when no server answers, and it is not a readiness check:
  taking every instance out of the load balancer because the broker is
  away would turn a delayed announcement into an outage. Requests are
  served; `Publish` stores in the database as always.
- **Outgoing events wait in the outbox, in order.** The relay tries again
  after `EVENTS__MIN_BACKOFF`, doubling up to `EVENTS__POLL_INTERVAL`; the
  first event that failed stays at the head, so the order of publication
  is kept. Nothing is buffered in the client: a publication while
  disconnected fails at once.
- **Incoming events wait in the broker**, kept for the consumer group,
  until the connection is back.
- **It is logged once each way**, not per attempt: `broker.unavailable`
  (at the start) or `broker.disconnected`, then `broker.connected` from the
  NATS module; `events.broker.unavailable` and `events.broker.available`
  (with the failures and how long it lasted) from the outbox.
  `events status` shows what waits: the deliveries `broker:<event>`
  pending, and the last error of the head.

## Duplicates and ordering

**At least once, end to end.** Copies are possible on both sides, and are
absorbed by the event ID:

- *Publishing*: a relay that dies after the broker stored a batch and
  before it recorded it, or whose acknowledgement is lost, publishes it
  again. The stream drops a message with a `Nats-Msg-Id` it has seen within
  its duplicate window (1 hour). A copy published later than that — the
  database was unreachable for longer — reaches the consumers, whose inbox
  drops it.
- *Receiving*: a message whose acknowledgement is lost, or whose consumer
  died after storing it, is delivered again. The inbox stores an event ID
  once, **as long as the event row exists**: until its deliveries are
  delivered and `EVENTS__RETENTION` (7 days) has passed. Keep the
  retention at least as long as the stream keeps events
  (`BROKER__NATS__MAX_AGE`), and a redelivery can never outlive the
  de-duplication.
- *Handling*: as with any event, a handler may run twice for one event
  (the process died during it) — handlers are idempotent, with
  `DeliveryFrom(ctx).ID`.

**Ordering.** The relay publishes the events of one application in the
order they were stored — one relay at a time across instances, stopping at
the first failure. An event stored by a transaction that commits after a
later one was relayed comes after it. A consumer receives one subject in
the stream's order and stores the messages in that order; handlers then
run concurrently and a retry comes after the events since, as with local
events. There is no order across event names and none across services. A
handler that needs an order checks it (a version in the event).

**Rolling deployments.** Instances of two versions share the consumer
group and the outbox:

- an event made public by the new version is relayed by new instances;
  an old instance does not relay a delivery it does not know (it does not
  claim `broker:<event>` names that are not in its list) — the new ones do;
- a new `OnExternal` subscription creates its consumer when the first new
  instance starts, and receives what is published from then on; old
  instances never consume that subject;
- a removed subscription stops being consumed; its consumer stays on the
  server until removed;
- an event received by an old instance gets deliveries for the modules of
  the old version only — as with local events, a subscriber that only the
  new version has misses the events stored by old instances.

## Operations

`gosei events status` shows the broker next to the deliveries:

```
$ gosei events status
SUBSCRIBER                PENDING  RETRYING  FAILED  DELIVERED
billing:payments.failed   0        0         0       12
broker:orders.created     0        0         0       240

Broker (source and consumer group "orders"):
DIRECTION  EVENT            SUBJECT                 RECEIVED
out        orders.created   events.orders.created   -
in         payments.failed  events.payments.failed  12
```

- `broker:<event>` is the relay of a public event: `PENDING` and
  `RETRYING` wait for the broker, `FAILED` was rejected for good (larger
  than the server accepts), `DELIVERED` is on the broker.
- `RECEIVED` counts the events of another service stored and not yet
  removed by the retention; their handling is in the line of each module.
- Then the messages that could not be taken, with their reason, and the
  failed deliveries as for local events.

`gosei events retry broker` re-queues the events the broker rejected;
`gosei events retry billing` the failed deliveries of a module, external
events included.

Logs, never with the payload:

| Record | Level | |
|---|---|---|
| `events.relayed` | info | an event is on the broker, with its subject |
| `events.received` | info | an event of another service is stored, with its source and the number of subscribers |
| `events.duplicate` | debug | a copy of a stored event (or of a kept message) was dropped |
| `events.rejected` | warn | a message the application cannot take was kept |
| `events.broker.unavailable`, `events.broker.available` | warn, info | the broker stopped and started answering the outbox |
| `broker.connected`, `broker.disconnected`, `broker.unavailable` | info, warn | the NATS connection |
| `broker.stream.created` | info | the module created the stream |

What matters — events waiting, events parked — is in the database: in
`events status` and in the metrics of the outbox
(`events_deliveries{subscriber="broker:orders.created"}`, and the
subscribers of the events received; see [Events](events.md#metrics)).
There are no metrics of the connection to the broker.

## Testing

`events.MemoryBroker` is a broker in memory, with the semantics of the
real one (groups, redelivery, de-duplication by ID). A test of a service
that announces events asserts what went out:

```go
broker := events.NewMemoryBroker(events.BrokerConfig{})
db := datatest.DB(t, migrations.Files())
box := outbox.New(db, outbox.Config{}, outbox.WithBroker(broker, orders.Created{}))
c := webtest.New(t, []gosei.Module{db, orders.New(db, box), box})

c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated)
if err := box.Wait(ctx); err != nil { … } // relayed
msgs := broker.Published()
env, _ := events.DecodeEnvelope(msgs[0].Data) // env.Type == "orders.created", msgs[0].Subject == "events.orders.created"
```

A test of a service that reacts plays the other service: `Announce`
publishes the event in its envelope, as that service named, `Wait` of the
broker returns once the inbox has stored it, and `Wait` of the outbox
once the handlers ran — no polling:

```go
if err := broker.Announce(ctx, "orders", billing.OrderCreated{ID: id, Name: "Lamp"}); err != nil { … }
if err := broker.Wait(ctx); err != nil { … } // received and stored by the inbox
if err := box.Wait(ctx); err != nil { … }    // handled
```

The types the handlers decode the events into are checked against the
contract of the publisher with one line, `eventstest.CheckContract` (see
[The contract of the public events](#the-contract-of-the-public-events)).

The handler alone is tested like any handler, with
`eventstest.Deliver(ctx, billing.New(db), billing.OrderCreated{…})`.
Two applications in one test share one `MemoryBroker`, each with its own
database and outbox. `broker.SetDown(err)` makes the broker unavailable
until `SetDown(nil)`, to test what the application does meanwhile.

The tests of gosei run the same against a real NATS server: `make nats`
starts one, `GOSEI_TEST_NATS_URL` names it.

## Another broker

An adapter for Kafka, RabbitMQ or Redis Streams is a Go module next to
`events/nats` with a module (`Name() == "broker"`) implementing
`events.Broker`:

- `Subject(event)` — `BrokerConfig.Subject`: the same names everywhere
  (a Kafka topic or a RabbitMQ routing key `events.orders.created`);
- `Publish` — return only once the broker has stored the message;
  use `m.ID` for the broker's de-duplication where it has one (Kafka's
  idempotent producer covers retries of one producer session only; the
  inbox de-duplicates the rest); wrap a message refused for good in
  `events.ErrBrokerRejected`;
- `Declare` and `Consume` — a durable group per (group, subject): a Kafka
  consumer group `<group>__<event>` on the topic, committing the offset
  after the handler returned nil and seeking back after an error; a
  RabbitMQ durable queue bound to the routing key, acked or nacked with a
  delayed requeue; a Redis Streams consumer group with `XACK`, `XAUTOCLAIM`
  for what a dead member left;
- when the context of `Consume` ends, finish the message in hand — the
  handler's context has the values of `Consume`'s and is not cancelled with
  it — and hand back at once what was received and not handled (a
  negative acknowledgement without delay, a requeue, a seek back), so that
  a stopping instance does not hold messages until the acknowledgement
  timeout;
- its configuration embeds `events.BrokerConfig`, its own variables under
  `BROKER__<NAME>__`; secrets marked; no credentials in errors;
- it does not fail the start when the broker is down, and logs the changes
  of the connection once.

`eventstest.RunBrokerTests` is the behaviour every broker must have —
publish and consume, a failed handler retried after the delay, a message
not acknowledged going to another member, a duplicate ID dropped, a group
resuming after a restart, every group getting every message, members of a
group sharing them, a stopping member finishing the message in hand and
handing back the others. Run it against the new adapter, as `events/nats` does.

## What is not guaranteed

- **Exactly once.** At least once, with copies absorbed by the event ID
  within the windows above.
- **A global order**, or an order across services or event names.
- **Events published before a consumer group existed.** A service that
  subscribes for the first time gets what is published from then on.
- **Request-reply** over the broker, jobs over the broker, a schema
  registry: an event is a fact, its schema is its Go type on one side and
  its declaration on the other.
