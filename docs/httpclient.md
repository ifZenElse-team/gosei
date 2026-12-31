# Calling other services

Modules of one application call each other through their contracts, never
over HTTP ([Modules and their boundaries](modules.md)). Another *service* —
a notifier, an analytics collector, a payment provider — is called over
HTTP, through the client of package
`github.com/ifzenelse-team/gosei/httpclient` (the core: standard library
only).

An `httpclient.Client` is a standard `*http.Client` whose every call:

- **forwards the IDs of its context**: the request ID as `X-Request-Id` and
  the trace ID as a W3C `traceparent` — the headers the server of an
  application reads (see [HTTP](http.md#what-every-request-gets)). Called
  while serving a request, the call carries the ID of that request; called
  from an event handler, the ID of the request that published the event.
  The logs of both services join on `request_id`;
- **names the application** in `User-Agent`: `shop (gosei)`;
- **is logged**, one record per attempt, in the shape of the access log;
- **has a total timeout**, `10s` by default, on top of the deadline of its
  context;
- **is retried when that is safe**, and only then;
- **follows no redirect**.

[Two services](services.md) is the guide for a system of two gosei
applications: when to call, when to leave the call to a job, keys, contracts
and tests across both.

## Wiring

One client per remote service, constructed in `main.go` from a section of
the configuration, registered with the application and passed to the
modules that call the service:

```go
// config.go
import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Events   outbox.Config
	Notifier httpclient.Config // NOTIFIER__BASE_URL, NOTIFIER__TIMEOUT, NOTIFIER__MAX_ATTEMPTS
}
```

```go
// main.go
db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
app.Use(db)

notifier := httpclient.New("notifier", cfg.Notifier)
app.Use(notifier) // before the modules that call it: it stops after them

bus := outbox.New(db, cfg.Events)
app.Use(orders.New(db, bus), notifications.New(db, notifier))
app.Use(bus)
app.Use(web.New(cfg.Web))
```

```sh
# .env
NOTIFIER__BASE_URL=http://notifier:8080
```

Registered with `app.Use`, the client logs through the application logger,
takes the name of the application for `User-Agent`, refuses to start with
an invalid base URL (the configuration does not load: `NOTIFIER__BASE_URL
(…) is not an absolute http or https URL; …`), and closes its idle
connections when the application stops. It starts no goroutine of its own.
Not registered — in a unit test — it works the same and logs nothing. Its
name, `"notifier"`, is in the name of the module (`httpclient.notifier`)
and in every log record (`client`).

The base URL comes from the configuration only. A request whose URL has no
host goes to the base URL, its path appended to the path of the base URL
(`http://notifier:8080/api` + `/send` → `http://notifier:8080/api/send`);
an absolute URL goes where it says. Never build the URL of a call from the
input of a request.

### Configuration

| Variable (section `Notifier`) | Default | |
|---|---|---|
| `NOTIFIER__BASE_URL` | none | base URL of the service: `http` or `https`, a host, at most a path |
| `NOTIFIER__TIMEOUT` | `10s` | total time of one call: every attempt, the waits between them, reading the answer |
| `NOTIFIER__MAX_ATTEMPTS` | `3` | attempts of a call that is safe to retry; `1` turns retries off |
| `NOTIFIER__KEY` | none | the key of this application at the service (secret), sent in `X-Service-Key` to the base URL only ([Calls between services](auth.md#calls-between-services)) |

The zero value takes these defaults, so a test can pass
`httpclient.Config{BaseURL: …}`.

An empty base URL is "not configured": the client starts, and a request
without a host fails. A service the application cannot do without is
required — ``Notifier httpclient.Config `required:"BASE_URL"` `` — and its
missing base URL is reported with the other problems of the configuration
(the commands, `routes` or `openapi`, still run). The application's words
and example for the variable go on the field of the section
([Configuration](configuration.md#describing-a-setting-of-the-framework)):

```go
Notifier httpclient.Config `required:"BASE_URL" doc.BASE_URL:"the notifier, which e-mails the submissions" example.BASE_URL:"http://notifier:8080"`
```

### An optional service

A service the application can do without — analytics, say — is switched
off by leaving its base URL empty; there is no sentinel value such as
`off` (a value is a URL or nothing). `main.go` then registers no client,
and the module that would call it in the form that does nothing:

```go
// config.go
Tracking httpclient.Config `doc.BASE_URL:"the analytics service; empty: tracking is off" example.BASE_URL:"http://analytics:8080"`
```

```go
// main.go — TRACKING__BASE_URL empty: tracking is off.
trackingModule := tracking.Off(app.Logger())
if cfg.Tracking.BaseURL != "" {
	analytics := httpclient.New("analytics", cfg.Tracking)
	app.Use(analytics)
	trackingModule = tracking.New(analytics, app.Logger())
}
app.Use(orders.New(db, bus), trackingModule)
```

The module's form that does nothing subscribes to no event — so the outbox
keeps nothing for it — and says it is off when the application starts, so
that a deployment that forgot the URL is seen in the log:

```go
// Off returns the module with tracking off: it subscribes to nothing.
func Off(log *slog.Logger) *Module { return &Module{log: log} }

func (m *Module) Start(ctx context.Context) error {
	if m.service == nil {
		m.log.InfoContext(ctx, "tracking.off", "reason", "TRACKING__BASE_URL is empty")
	}
	return nil
}

func (m *Module) Subscribe(s *events.Subscriptions) {
	if m.service == nil {
		return // off: nothing is kept for it
	}
	events.On(s, m.service.onOrderCreated)
}
```

## A module that calls a service

The module takes the client in its constructor; its service declares an
interface with only what it uses, like any other dependency:

```go
// internal/notifications/module.go
func New(db *data.DB, notifier Notifier) *Module {
	return &Module{service: newService(newRepository(db), notifier)}
}
```

```go
// internal/notifications/service.go

// Notifier is the notifier service. *httpclient.Client implements it.
type Notifier interface {
	DoJSON(req *http.Request, out any) error
}

type sendRequest struct {
	To      string `json:"to"`
	Message string `json:"message"`
}

type sendResponse struct {
	ID string `json:"id"`
}

// send asks the notifier to send a message now, from a request.
func (s *service) send(ctx context.Context, to, message string) (string, error) {
	req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/notifications", sendRequest{To: to, Message: message})
	if err != nil {
		return "", err
	}
	var out sendResponse
	if err := s.notifier.DoJSON(req, &out); err != nil {
		return "", fmt.Errorf("send a notification: %w", err)
	}
	return out.ID, nil
}
```

`httpclient.NewJSONRequest(ctx, method, path, body)` encodes the body to
JSON (`nil` sends none); set more headers on the request before sending
it. `client.DoJSON(req, &out)` sends it and decodes a `2xx` answer into
`out` (`nil` discards the body).

**The type says what the module needs.** A field that is neither a pointer
nor tagged `omitempty` (or `omitzero`) must be in the answer, at any depth;
one that is `null` is there. An answer that lacks one is an error that names
the service, the operation and the member, never a zero — the other service
renamed `total`, and no order is placed for 0.00:

```
httpclient: billing: POST http://billing:8080/v1/quotes answered 201 without "total", which *orders.quote needs: …
```

Declare the members the module reads, and tag `omitempty` those the other
service may leave out. A type with an `UnmarshalJSON` of its own is not
looked into.

### Errors of a call

| The call ended with | The error of `DoJSON` | Returned by a handler, the client gets | A job that returns it |
|---|---|---|---|
| a 4xx that is a problem with an `errorCode` | `*httpclient.StatusError` | that status, `errorCode`, detail and field errors (without the values) | is parked at once |
| 429 | `*httpclient.StatusError` | the same; 503 without an `errorCode` | is retried |
| 401, 403 — this service is refused, not its client; 404 `not_found`, 405 — no such route there (yet) | `*httpclient.StatusError` | 502 | is retried |
| 406, 415; a 4xx without an `errorCode` | `*httpclient.StatusError` | 502 | is parked at once |
| 503 | `*httpclient.StatusError` | 503, with the `errorCode` of the answer or `unavailable` | is retried |
| 504, 408 | `*httpclient.StatusError` | 504 | is retried |
| a 3xx, any other 5xx | `*httpclient.StatusError` | 502 | is retried |
| a 2xx that lacks a member or does not decode | `*httpclient.AnswerError` | 502 | is parked at once |
| no connection, or one that broke | the error of the network | 503 | is retried |
| no answer in time | the error of the network | 504 | is retried |
| the caller gave up | `context.Canceled` | 499 | is retried |

So a handler that has nothing to add returns the error as it is. A refusal
is a public answer of the other service, meant for its clients, and is
passed on. The rest says no more than that a service failed; the error with
its cause is in the log of this service (`http.request.failed`). Two codes
are about the `Idempotency-Key` this service made, not its client's:
`idempotency_key_in_use` is 503 and retried, `idempotency_key_reused` 502.

A handler that has something to add asks for the code:

```go
var refused *httpclient.StatusError
if errors.As(err, &refused) && refused.Code() == "recipient_unknown" {
	return errNoSuchRecipient
}
```

`Problem` is the whole of it — detail, field errors named as the other
service names them — when the answer is `application/problem+json`, whatever
its length; `Body` the first 512 bytes of any answer, for a log.

Whether a job or an event handler tries again is what `gosei.IsPermanent`
says of the error ([Permanent failures](jobs.md#permanent-failures)). An
answer with `Retry-After` is never permanent. Where the module knows better
it says so: `gosei.Retryable(err)` for the 404 of what the other service
will know in a moment. Errors of several calls joined into one are
permanent only when every one of them is ([below](#from-an-event-handler)).

`Do`, `Get` and `Post` of the embedded `*http.Client` have none of this:
they return the answer, or the error of `net/http`.

For anything else use the client as the `*http.Client` it is — `Do`,
`Get`, `Post` — and close the body of the answer as usual.

### From an event handler

An event handler that calls a service runs with the context of its
delivery: the call forwards the request ID of the request that published
the event. A handler may run more than once for one event
([Events](events.md#idempotency)), so send an idempotency key: a service
that honours `Idempotency-Key` applies the call once, and the key makes the
`POST` safe to retry. A key names one effect. For a handler that makes one
call, the ID of the delivery is the key; a handler that makes several —
one per recipient, say — gives each its own, the ID of the delivery and
what tells the calls apart (`d.ID + ":" + recipient`): with the same key
the service would take the second call for the first one applied again.

```go
// orderCreated sends the notification of a new order.
func (s *service) orderCreated(ctx context.Context, e orders.Created) error {
	d, _ := events.DeliveryFrom(ctx)
	req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/notifications",
		sendRequest{To: e.Email, Message: "Order " + e.Name + " is placed"})
	if err != nil {
		return err
	}
	req.Header.Set(httpclient.HeaderIdempotencyKey, d.ID)
	return s.notifier.DoJSON(req, nil)
}
```

A call that fails fails the handler, and the outbox delivers the event
again later — or parks it at once when the service refused the call for good
([Errors of a call](#errors-of-a-call)); the retries of the client are the short ones, inside one
delivery.

A handler with a call per recipient makes all of them and returns
`errors.Join(errs...)`. While one of the calls may still succeed — a 500
next to a 422 — the delivery is tried again, and the keys keep the calls
that were applied from being applied twice; it is parked at once only when
every failed call was refused for good.

A service that takes its idempotency key in the body rather than in the
header is just as safe to call again; say so with the context:
`httpclient.Idempotent(ctx)` makes the requests sent with it retryable
whatever their method, as the header does. It reaches the calls of a
third-party SDK too, which take a context and nothing else.

```go
req, err := httpclient.NewJSONRequest(httpclient.Idempotent(ctx), http.MethodPost,
	"/notifications/send", sendRequest{IdempotencyKey: d.ID + ":" + to, To: to})
```

### A third-party SDK

The embedded `*http.Client` goes wherever a library wants one, and keeps
everything above:

```go
analytics := httpclient.New("analytics", cfg.Analytics)
app.Use(analytics)
sdk := analyticssdk.New(analyticssdk.WithHTTPClient(analytics.Client))
```

`analytics.Transport` is the `http.RoundTripper`, for a library that takes
only that.

## What every call gets

**IDs.** `X-Request-Id` is the request ID of the context
(`logger.RequestID(ctx)`). `traceparent` is sent when the trace ID of the
context is a W3C trace ID — 32 lower-case hexadecimal digits — which is
what the server takes from an incoming `traceparent`; every call gets a new
parent ID and the sampled flag. A header the caller sets itself is kept.

**A log record per attempt**, with the IDs of the context at the top
level like every record:

| Record | Level | |
|---|---|---|
| `http.client.completed` | info; error for a 5xx | an answer: `status` |
| `http.client.failed` | error; warn when the caller cancelled | no answer: `error` |
| either | warn | an attempt that is retried: `retry_in_ms` |

Every record has `client`, `method`, `host`, `path` — without the query,
which may carry a token — `latency_ms` and `attempt`. Headers and bodies
are never logged. A 4xx is logged as info, as in the access log: what it
means is for the caller to decide.

**Timeouts.** `TIMEOUT` bounds the whole call, retries and reading the
body included; the deadline of the context, when it is earlier, wins. A
connection is opened within 5 seconds, a TLS handshake within 5 seconds;
up to 16 idle connections per host are kept for 90 seconds.

**Retries.** On by default: up to `MAX_ATTEMPTS` attempts in all, after a
wait that doubles from 100 ms up to 2 s, with jitter. A call is retried
when it is safe:

| The attempt ended with | Retried when |
|---|---|
| no connection (refused, unreachable) | always: nothing was sent |
| a connection that broke | the request is idempotent |
| `502`, `503`, `504`, `429` | the request is idempotent; after `Retry-After` when the answer has one |
| anything else (`2xx`, `4xx`, `500`, a timeout) | never |

A request is idempotent when its method is `GET`, `HEAD`, `OPTIONS`,
`TRACE`, `PUT` or `DELETE`, when it has an `Idempotency-Key` header, or
when its context comes from `httpclient.Idempotent` (the service takes its
key elsewhere, in the body say). A
request with a body is retried only when the body can be sent again
(`GetBody`; `NewJSONRequest` and `http.NewRequest` with a `bytes` or
`strings` reader set it). A retry never waits past the deadline: when the
wait — `Retry-After` included — would end after it, the call returns the
last answer at once. The answer of the last attempt is what the caller
gets: a `503` after three attempts is a `503`, not an error.

**Errors name where the call went.** A call that got no answer fails
with an error that names the URL it went to — the base URL with the path,
without the query — next to the relative URL of the request:
`Post "/notifications": calling http://notifier:8080/notifications: dial
tcp 10.0.0.7:8080: connect: connection refused`. It still unwraps to the
error of the network (`*net.OpError`, `context.DeadlineExceeded`).

**No redirects.** A `3xx` is returned as the answer (`DoJSON` makes it a
`StatusError`). Services do not redirect each other, and following a
redirect to another host would send it the forwarded headers — and any
credentials a caller set; a redirect is a misconfiguration to see, not to
follow.

**Metrics.** With the web module, `/metrics` serves the calls of every
registered client:

| Metric | Type | |
|---|---|---|
| `http_client_requests_total{client,outcome}` | counter | calls by how they ended: `2xx`, `3xx`, `4xx`, `5xx`, `timeout`, `cancelled` (the caller gave up), `unreachable` (no connection, or one that broke) |
| `http_client_request_duration_seconds{client}` | histogram | time until the answer began, retries and the waits between them included |
| `http_client_retries_total{client}` | counter | attempts after the first |

A call is one, however many attempts it took. The counters are of each
instance: `sum` them.

```
sum by (client) (rate(http_client_requests_total{outcome=~"5xx|timeout|unreachable"}[5m])) > 0.1
```

## Testing

`httpclienttest.New(t)` stands up a fake of the service — an `httptest`
server, closed when the test ends — that answers as scripted and records
every request:

```go
func TestNewOrderSendsANotification(t *testing.T) {
	notifier := httpclienttest.New(t)
	notifier.On("POST /notifications", httpclienttest.JSON(http.StatusAccepted, map[string]string{"id": "n-1"}))

	client := httpclient.New("notifier", notifier.Config())
	db := datatest.DB(t, migrations.Files())
	bus := outbox.New(db, outbox.Config{})
	c := webtest.New(t, []gosei.Module{db, client, orders.New(db, bus), notifications.New(db, client), bus})

	res := c.With(web.HeaderRequestID, "test-request-1").
		Post("/v1/orders", map[string]any{"name": "Lamp", "email": "a@example.com"}).
		RequireStatus(http.StatusCreated)

	sent := notifier.Wait(t, 1)[0] // the handler calls in the background
	if sent.Header.Get("X-Request-Id") != "test-request-1" || sent.Header.Get("Idempotency-Key") == "" {
		t.Errorf("headers %v", sent.Header)
	}
	var body struct{ To string }
	sent.JSON(t, &body)
	if body.To != "a@example.com" {
		t.Errorf("sent %s", sent.Body)
	}
}
```

- `On(pattern, responses...)` scripts the answers to the requests matching
  an `http.ServeMux` pattern (`"POST /notifications/{slug}"`), one per
  request, the last one repeated: `On("GET /status",
  httpclienttest.Status(503), httpclienttest.Status(200))` fails once,
  then succeeds. Scripting a pattern again starts it over. A request that
  matches nothing is answered `404` and recorded all the same.
- `OnFunc(pattern, answer)` answers each request with what
  `answer(httpclienttest.Request) httpclienttest.Response` returns, for a
  fake whose answer depends on the request and not on the order of the
  calls — a service that answers `409` to a key it has seen, an answer per
  address. It is called for one request at a time, so it keeps state in
  its closure without a lock; `Request.PathValue("slug")` reads the
  wildcards of the pattern. It runs on the server's goroutine: return an
  answer, never fail the test from it.

  ```go
  seen := map[string]bool{}
  notifier.OnFunc("POST /notifications/send", func(r httpclienttest.Request) httpclienttest.Response {
  	var body struct{ IdempotencyKey string }
  	_ = json.Unmarshal(r.Body, &body)
  	if seen[body.IdempotencyKey] {
  		return httpclienttest.Status(http.StatusConflict)
  	}
  	seen[body.IdempotencyKey] = true
  	return httpclienttest.Status(http.StatusAccepted)
  })
  ```
- A `Response` has `Status`, `Header`, `Body` and `Delay` (to test a
  timeout); `JSON(status, v)`, `Status(status)` and `Problem(status, code,
  detail)` — the refusal of a gosei service — build the usual ones.
- The fake answers what the test makes up. Give it an answer the service
  really gave (`Response{Status: 201, Body: recorded}`) to test the types
  too: `DoJSON` refuses one that lacks a member they need
  ([The contract between them](services.md#the-contract-between-them)).
- `Requests()` returns what was received — `Method`, `Path`, `Query`,
  `Header`, `Body` — and `Wait(t, n)` waits up to 10 seconds for `n`
  requests, for calls made by event handlers.
- `notifier.Config()` is the configuration of a client of the fake. A test
  of a failure that does not want the retries sets `MaxAttempts: 1`.
