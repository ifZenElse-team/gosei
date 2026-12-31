# Two services

One application of modules is the default of gosei: a call between modules
is a function call, and a transaction covers it ([Modules and their
boundaries](modules.md)). This page is for the system that is two
applications all the same — `orders` and `billing`, each with its own
binary, database and deployment — and says what is between them, with
gosei on both sides.

Everything between two services is an HTTP request to the API of the other:

| You need | Use |
|---|---|
| an answer now | [a call](#asking-another-service) with `httpclient`, from the handler |
| the other service to be told, for certain, later | [a call from a job](#telling-another-service), or from the handler of an event of the outbox |

Events (`events.Publisher`) stay inside an application.

## Asking another service

### The client

One `httpclient.Client` per service, from a section of the configuration
([Calling other services](httpclient.md#wiring)):

```go
// orders/config.go
type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Services servicekey.Config // SERVICES__KEYS: who may call orders
	Jobs     jobqueue.Config
	Billing  httpclient.Config `required:"BASE_URL,KEY"` // BILLING__BASE_URL, BILLING__KEY
}
```

```go
// orders/main.go
billing := httpclient.New("billing", cfg.Billing)
app.Use(billing)
```

The module writes the types of the calls it makes by hand, after the
OpenAPI document of the other service, with the members it reads and no
others:

```go
// orders/internal/orders/billing.go
type quote struct {
	ID    uuid.UUID `json:"id"`
	Total int64     `json:"total"`
	Note  string    `json:"note,omitempty"` // may be left out
}

func (s *service) quote(ctx context.Context, o *order) (q quote, err error) {
	req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/v1/quotes", quoteRequest{Lines: o.Lines})
	if err != nil {
		return q, err
	}
	req.Header.Set(httpclient.HeaderIdempotencyKey, o.ID.String())
	return q, s.billing.DoJSON(req, &q)
}
```

### Who calls: the service key

`billing` knows its callers by a key each: `SERVICES__KEYS=orders:<key>`
there, `BILLING__KEY=<key>` here. The caller is the identity
`service:orders`, and an operation says who may call it with
`web.Role("service:orders")` ([Calls between
services](auth.md#calls-between-services)). When each calls the other, there
are two keys, one per direction.

### Deadlines and retries

`BILLING__TIMEOUT` (10 s) is the time of a whole call, retries and waits
included. Set it below the time your own caller waits. The client retries
what is safe — a request that could not be sent, and an idempotent one
after 429, 502, 503, 504 or a broken connection
([Retries](httpclient.md#what-every-call-gets)). The deadline does not
travel: `billing` works on for a caller that gave up.

### The idempotency key

A `POST` is idempotent when it has an `Idempotency-Key`, and the operation
of the other service is declared `web.Idempotent`
([Idempotency-Key](http.md#idempotency-key)). Make the key of what the
request is for, so that a repeat after a crash has the same one: the ID of
the order, not a random value. Two rules of the other side matter here:

- a key is **per operation**: the ID of the order serves for `/v1/quotes` and
  for `/v1/authorizations`;
- the same key with **another body** is refused, 422
  `idempotency_key_reused`. A body made of an earlier answer — the ID of a
  quote — must be the same again, so the request that gave that answer needs
  a stable key too.

### When it does not answer 2xx

The error of `DoJSON` can be returned as it is — no line of code for the
common case:

| `billing` | The client of `orders` gets |
|---|---|
| refused: a 4xx with an `errorCode` | the same status, `errorCode`, detail and field errors |
| is down, or says 503 | 503 `unavailable`, or its `errorCode` |
| did not answer in time | 504 |
| anything else: a 5xx, a wrong key, no such route, an answer that lacks a member | 502 `internal_error`; the cause is in the log |

To answer something else, ask for the code
([Errors of a call](httpclient.md#errors-of-a-call)):

```go
var refused *httpclient.StatusError
if errors.As(err, &refused) && refused.Code() == "quote_expired" {
	return s.quoteAgain(ctx, o)
}
```

Declare the codes you pass on with `web.ErrorCodes`, so that your OpenAPI
document has them.

A service that needs another one to answer is down when that one is. Ask
only for what the answer needs, and do the rest later.

## Telling another service

What must reach the other service although it is down, or this one crashes,
is **a job that makes the call**, enqueued in the transaction of the change:

```go
// The order is paid: billing captures, once this is committed.
err := s.tx.Tx(ctx, func(ctx context.Context) error {
	if err := s.repo.create(ctx, o); err != nil {
		return err
	}
	return s.queue.Enqueue(ctx, capture{Order: o.ID})
})

func (s *service) capture(ctx context.Context, j capture) error {
	info, _ := jobs.InfoFrom(ctx)
	req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/v1/captures", captureRequest{Order: j.Order})
	if err != nil {
		return err
	}
	req.Header.Set(httpclient.HeaderIdempotencyKey, info.ID)
	return s.billing.DoJSON(req, nil)
}
```

A module that already publishes an event of the change can make the call in
**the handler of that event** instead, with `events.DeliveryFrom(ctx).ID` as
the key. With the outbox the two are equally reliable — stored with the
change, retried, parked, picked up by another instance. Take the event when
modules of this application react to it too; take the job otherwise, and
when the call needs a rate, a time or a way to be cancelled. With the
in-process `events.Bus` or `jobs.Runner` nothing survives a crash.

An answer that comes later — the payment was captured — goes the same way
back: `billing` calls an operation of `orders` from a job of its own.

**At least once.** The call may be made twice: the other service applied it
and the answer was lost. The key — the same for every attempt — makes the
second one a repeat. Outcomes may also arrive in another order than they
happened: let each move the state only from where it makes sense.

**What is retried.** The client retries within one attempt, for seconds;
the job is attempted again with a growing wait (`JOBS__MAX_ATTEMPTS`, 10:
four to nine minutes with the defaults). An answer that refuses the request
for good — most of the 4xx, [Errors of a call](httpclient.md#errors-of-a-call)
lists them — is [permanent](jobs.md#permanent-failures): the job is **parked at once**. When
the other service may know better in a moment, say so:

```go
if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
	return gosei.Retryable(err) // billing learns of the order from another job
}
```

**Parked work** waits for a person: `gosei jobs status` shows it with its
error, `gosei jobs retry` runs it again once the cause is gone. Alert on
`jobs_queued{state="parked"}` ([Metrics](jobs.md#metrics)).

**Work that is no longer wanted** — the expiry of an order that has been
paid — is [cancelled by its key](jobs.md#cancelling-a-job-by-its-key) in the
transaction that makes it pointless.

## One request across both

The client sends the request ID of its context, and a job and an event keep
the one of the request that caused them. So one `X-Request-Id` is in every
record of both services, through a call, a job and the call back; search the
logs for it. The trace ID of a `traceparent` goes the same way.

The calls are in the metrics of the caller by client and outcome
(`http_client_requests_total`,
[Metrics](httpclient.md#what-every-call-gets)).

## The contract between them

The contract is the OpenAPI document of the service that is called. Nothing
checks one service against the other at build time; three things catch a
change:

1. **The provider** commits its document and fails its CI on a change nobody
   meant. A review of the difference sees a member renamed:

   ```sh
   gosei openapi -o openapi.yaml && git diff --exit-code openapi.yaml
   ```

   A response only gains members; a member goes away in a release after the
   last consumer stopped reading it.

2. **The consumer** tests its types against answers the provider really
   gave, not against a fake written from the same understanding as the
   types. Save an answer of each operation — from the provider running with
   `gosei dev`, say — and let the fake give it. `DoJSON` refuses an answer
   that lacks a member the type needs, so the test fails when a new
   recording no longer fits:

   ```go
   //go:embed testdata/billing/quote.json
   var recordedQuote []byte

   billing.On("POST /v1/quotes", httpclienttest.Response{Status: http.StatusCreated, Body: recordedQuote})
   ```

3. **At run time** the same check turns a missing member into a 502 that
   names it in the log, and never into a zero.

And [a test with both binaries](#a-test-with-both) runs the two as they are.

## Development

Each service runs in a terminal of its own with `gosei dev`. `gosei new`
gives every project ports of its own; put the address of the other into
`.env`:

```sh
# orders/.env                              # billing/.env
WEB__PORT=8080                             WEB__PORT=8081
BILLING__BASE_URL=http://127.0.0.1:8081    ORDERS__BASE_URL=http://127.0.0.1:8080
BILLING__KEY=<key of orders>               ORDERS__KEY=<key of billing>
SERVICES__KEYS=billing:<key of billing>    SERVICES__KEYS=orders:<key of orders>
```

To work on one of them alone, leave the other down: its calls fail as they
would in production, and the jobs that call it wait.

## A test with both

A test of each service alone uses a fake of the other
([httpclienttest](httpclient.md#testing)). One test, in a Go module of its
own next to the services, builds and runs both, each with its own database.
Services that call each other must know each other's address before either
starts: `goseitest.FreePort` gives the ports.

```go
// e2e/e2e_test.go
func TestAnOrderIsPaid(t *testing.T) {
	const ordersKey, billingKey = "…", "…" // 32 characters or more
	ordersPort, billingPort := goseitest.FreePort(t), goseitest.FreePort(t)

	billing := goseitest.Start(t, goseitest.Build(t, "../billing"),
		"APP__NAME=billing", "WEB__HOST=127.0.0.1", "WEB__PORT="+billingPort,
		"DATABASE__URL="+datatest.Config(t).URL,
		"GATEWAY__TRUSTED_NETWORKS=127.0.0.1/32", // with --auth gateway, the default of a service
		"SERVICES__KEYS=orders:"+ordersKey,
		"ORDERS__BASE_URL=http://127.0.0.1:"+ordersPort, "ORDERS__KEY="+billingKey)
	orders := goseitest.Start(t, goseitest.Build(t, "../orders"),
		"APP__NAME=orders", "WEB__HOST=127.0.0.1", "WEB__PORT="+ordersPort,
		"DATABASE__URL="+datatest.Config(t).URL,
		"GATEWAY__TRUSTED_NETWORKS=127.0.0.1/32",
		"SERVICES__KEYS=billing:"+billingKey,
		"BILLING__BASE_URL=http://127.0.0.1:"+billingPort, "BILLING__KEY="+ordersKey)
	billing.Address(t, "web.listening", time.Minute) // both answer
	orders.Address(t, "web.listening", time.Minute)

	// POST http://127.0.0.1:<ordersPort>/v1/orders, then follow the order to "paid"
}
```

`billing.Kill()` is a crash, and `goseitest.Start` with the same environment
the restart: what was running is taken back when its lease runs out, at most
30 seconds later ([Jobs](jobs.md#how-the-durable-queue-works)); a short
`JOBS__TIMEOUT` makes that quicker in a test.

## What gosei does not provide

There is no message broker, no gRPC, no service discovery, no circuit
breaker and no tracing. HTTP with jobs carries a few services of one team,
with nothing more to operate than PostgreSQL; one that must tell many others
of the same thing makes a call for each. Addresses are configuration, and
finding instances, balancing between them and encrypting the way there are
the platform's. A service that hangs costs each caller its `TIMEOUT`, every
time. The trace ID is passed on and logged, but no spans are recorded. A
system that needs these — events for consumers the publisher does not know,
dozens of services — takes them from the libraries made for it: a module of
the application can hold any client.
