# Testing

Tests run the application for real — modules go through their lifecycle, the
server listens on a port, the database is PostgreSQL — and stay fast enough
to run on every save.

| Package | Gives a test |
|---------|--------------|
| `gosei/goseitest` | an application that lives as long as the test |
| `gosei/web/webtest` | the same, with an HTTP server and a client |
| `gosei/data/datatest` | an empty PostgreSQL database of its own |
| `gosei/events/eventstest` | a publisher that records events; a subscriber's handler run synchronously; the behaviour every broker must have |
| `gosei/events` (`MemoryBroker`) | a broker in memory: what an application announced to other services, a message of another service handed to it |
| `gosei/httpclient/httpclienttest` | a fake of another service that answers as scripted and records what it was sent |

## A module through HTTP

```go
// internal/orders/handler_test.go
package orders_test

import (
	"net/http"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web/webtest"

	"example.com/shop/internal/orders"
)

func TestCreateOrder(t *testing.T) {
	c := webtest.New(t, []gosei.Module{orders.New()})

	var created orders.OrderResponse
	c.Post("/v1/orders", map[string]any{"name": "first"}).
		RequireStatus(http.StatusCreated).
		JSON(&created)

	c.Delete("/v1/orders/" + created.ID.String()).RequireStatus(http.StatusNoContent)
	p := c.Get("/v1/orders/" + created.ID.String()).RequireStatus(http.StatusNotFound).Problem()
	if p.Code != "order_not_found" {
		t.Fatalf("errorCode = %q", p.Code)
	}
}
```

The test of a generated module lives next to its handlers, in the package
`orders_test`: it builds the module with `New`, as `main.go` does, and
decodes the answers into the API types of `dto.go`. They are the module's
own: a test of another module that used them would fail the architecture
test. A test of the logic alone, which needs what is unexported — the
service with a stub of what it takes — is in the package itself,
`package orders` ([Modules](modules.md#using-another-module)).

The generated tests cover every operation — `TestCreateGetAndList` (the
list newest first, page by page), `TestUpdate` (a partial update, 409
`no_changes`, invalid input, 404), `TestDeleteIsSoft` (a deleted item is not
found, not listed, not changed, and its name can be created again) and
`TestErrors` (404, a malformed UUID at `path.id`, an unknown query
parameter, a name of spaces only — a rule of the service, refused at
`body.name` with the code of the rule, `blank`) — and pass with every storage: in memory, and against
PostgreSQL with pgx and with GORM. Keep them passing when you change the
module; they are the description of its API.

`webtest.New(t, modules, options...)` builds an application from the given
modules plus a server on a free local port, starts it, and stops it when the
test ends. A failure to start or an error on shutdown fails the test.

The client:

- `Get`, `Delete`, `Post`, `Put`, `Patch`, `Do(method, path, body)`. A body
  is sent as JSON; a `string` or `[]byte` body is sent as it is.
- `PostForm(path, url.Values)` — a `POST` of a form, as a browser sends it
  (`application/x-www-form-urlencoded`) to a page
  ([A form](pages.md#a-form)).
- `Upload(path, values, files…)` — a `POST` with a `multipart/form-data`
  body: the values, then each `webtest.File{Field, Name, ContentType,
  Content}` as a part ([Uploads](http.md#uploads)).
- A query is part of the path, escaped as a client sends it:
  `c.Get("/v1/issues?" + url.Values{"q": {"first or second"}}.Encode())`.
  A query with a space that is not escaped fails the test, saying so:
  Go would send it as it is, and the server cannot read such a request.
- `c.With(header, value)` — a client that adds a header to every request.
- `c.SignedWith(hook)` — a client that signs every request with a
  `web.HMAC`, for a `web.Signed` operation ([Signed
  requests](http.md#signed-requests-webhooks)).
- `c.URL(path)`, `c.Header()`, `c.Server`, `c.App` — for what the helpers
  do not cover. `c.Header()` is a copy of the headers the client sends
  with every request — those of `With`, and the user of `As` —: a request
  the test sends itself acts as the same user with it (below). The client
  has an `http.Client` of its own (for its cookies) on
  `http.DefaultTransport`; a request of your own through
  `http.DefaultClient` — concurrent ones, say — shares that transport,
  whose idle connections are closed before the application stops, so the
  shutdown at the end of the test does not wait for them. A client with a
  `Transport` of its own calls `CloseIdleConnections` on it at the end of
  the test (`t.Cleanup`), or the shutdown may wait seconds for a
  connection it opened and never used.

The response: `Status`, `Header`, `Body`, and

- `RequireStatus(code)` — fails the test with the response body in the
  message; returns the response for chaining. When the response is an
  unexpected 5xx, the message also holds what the application logged for
  that request — the error behind the 500, which the body hides;
- `JSON(&v)` — decodes the body;
- `Problem()` — decodes an error response into `web.Problem`;
- `RequireProblem(status, code)` — fails the test unless the response has
  the status, the media type `application/problem+json` and the
  `errorCode`; returns the problem, for its `errors[]`:

```go
c.Get("/v1/orders/" + uuid.NewString()).RequireProblem(http.StatusNotFound, "order_not_found")
p := c.Post("/v1/orders", map[string]any{"name": " "}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
```

Assert on `errorCode`, not on `detail`: the code is the contract, the text
is for people.

### The log of the application

The application of `webtest.New`, `rpctest.New` and `goseitest.New` keeps
its log in memory, every level, in the text format, sensitive attributes
masked. A passing test prints none of it. A failing test prints all of it
after the application stopped, through `t.Log`, so the cause of the
failure is in the output without wiring a logger:

```
--- FAIL: TestCreateOrder (0.04s)
    handler_test.go:31: POST /v1/orders: status 500, want 201; body: {"errorCode":"internal_error",…}
        the application logged for this request:
        	time=… level=ERROR msg=http.request.failed method=POST path=/v1/orders status=500 causes="[insert orders: ERROR: insert or update on table \"orders\" violates foreign key constraint …]" request_id=…
    goseitest.go:…: the log of the application:
        time=… level=INFO msg=app.starting …
```

`goseitest.Logs(c.App, requestID)` returns the records — of one request,
or all of them with `""` — for a test that looks at the log itself. An
application the test assembled with a logger of its own (`webtest.Run`)
keeps its log where that logger writes.

## A module through gRPC

A module that serves gRPC is tested the same way, through
`rpctest.New(t, modules, options...)`: an application from the modules plus
a gRPC server on a free local port, and a connection to it for the
generated client.

```go
// internal/orders/grpc_test.go
func TestGRPCErrors(t *testing.T) {
	c := rpctest.New(t, []gosei.Module{orders.New()})
	client := ordersv1.NewOrderServiceClient(c.Conn)

	_, err := client.Get(t.Context(), &ordersv1.GetRequest{Id: 42})
	if d, _ := rpc.Problem(err); status.Code(err) != codes.NotFound || d.Code != "order_not_found" {
		t.Fatalf("%v (%+v)", err, d)
	}
}
```

`c.Conn`, `c.Server`, `c.App`; `rpc.Problem(err)` reads the errorCode and
the field violations out of the status. A module generated with `--grpc`
has this test, against the same storage as its HTTP tests. One
application over both transports: `rpctest.New` with its web server among
the modules, and `webtest.Connect(t, g.App, server)` for the HTTP client.
See [gRPC](grpc.md#testing).

## As a user

In an application that signs users in, a test acts as a user without
signing in: `webtest.Auth()` among the modules, then `As`:

```go
c := webtest.New(t, []gosei.Module{webtest.Auth(), orders.New()})
c.Get("/v1/orders").RequireUnauthenticated()                  // 401 unauthenticated
c.As(userID).Delete("/v1/orders/" + id).RequireForbidden()     // 403 forbidden
c.As(userID, "admin").Delete("/v1/orders/" + id).RequireStatus(http.StatusNoContent)
```

`As` returns a copy of the client whose requests come from the user;
`Anonymous` drops it. A request the test sends itself — with its own
`http.Client`, a streaming read, a WebSocket dial — acts as the user with
the headers of such a client:

```go
req, _ := http.NewRequest(http.MethodGet, c.URL("/v1/orders/stream"), nil)
req.Header = c.As(userID, access.Admin).Header()
res, err := http.DefaultClient.Do(req)
``` The client keeps cookies like a browser —
`NewBrowser` is another browser, `WithoutRedirects` shows a redirect as it
is — for the tests that sign in for real. `webtest.Run` runs an application
the test assembled itself (with a logger of its own, say). See
[Authentication](auth.md#testing).
`webtest.NewBehindProxy` runs the server as a deployment behind a proxy
configures it, with the test as the proxy: the rightmost address of the
`X-Forwarded-For` a request carries is its client's, which is what rate
limits by address count ([HTTP](http.md#rate-limits)).

## With a database

```go
import "example.com/shop/migrations"

func client(t *testing.T) *webtest.Client {
	db := datatest.DB(t, migrations.Files())
	return webtest.New(t, []gosei.Module{db, orders.New(db)})
}
```

`datatest.DB(t, migrations.Files())` creates an empty database for this
one test, drops it when the test ends, and returns the database module with
the project's migrations. They are applied when the application starts, as
in production — all of them, so a module's test runs on the schema of the
whole project. Tests are isolated from each other and can run in parallel.

For a repository without HTTP, `datatest.NewWithMigrations(t,
migrations.Files())` returns a started `*data.DB` with the project's
migrations applied.

With GORM:

```go
db := datatest.DB(t, migrations.Files())
orm := gormdb.New(db)
c := webtest.New(t, []gosei.Module{db, orm, orders.New(orm)})
```

A reusable module that ships its own migrations (`data.Migrator`) is
tested with the database configuration alone — its migrations come with
it: `db := data.New(datatest.Config(t))`, or `datatest.New(t, module)` for
a started database with the migrations of the given modules applied.
`datatest.Config(t)` is the configuration of a fresh, empty database,
for anything else.

### The test server

Database tests need a PostgreSQL server to create databases on, named by
`GOSEI_TEST_DATABASE_URL`; the user must be allowed to create databases:

```sh
export GOSEI_TEST_DATABASE_URL='postgres://shop:shop@127.0.0.1:5432/shop?sslmode=disable'
go test ./...
```

A project created with a database has a `compose.yaml` that starts such a
server: `docker compose up -d`.

**Without the variable these tests are skipped**, so `go test ./...` passes
on a machine without a database. In CI, set the variable and check that
nothing was skipped — a green run with every database test skipped proves
nothing.

The database of a test is dropped when the test ends. A drop that fails —
on a busy server `DROP DATABASE` waits for a checkpoint, which can take
tens of seconds — does not fail the test, which passed: it is logged, and
the database is left. So are the databases of a run that was killed. A
later test drops them: only databases `datatest` created
(`gosei_test_<time>_<random>`), more than an hour old, and with nobody
connected to them; nothing else on the server is touched.

### A transaction that fails at its commit

To prove that what a module writes in a transaction — the row, the event
it publishes, the job it enqueues — is rolled back together, make the
commit fail after the module's code ran, with the module assembled as in
`main.go`:

```go
datatest.FailNextCommit(t, db, "orders")
c.Post("/v1/orders", map[string]any{"name": "Chair"}).RequireStatus(http.StatusInternalServerError)
// nothing of the chair is stored, delivered or run
```

The database refuses the commit of the next transaction that writes to the
table — of `db.Tx` or of `orm.Tx` alike — so the code under test is not
changed and the request answers 500. Only that one commit fails; later
requests pass, so a test can go on to show what a committed one does. Call
it after the application started (`webtest.New`).

## The whole application

A test of one module builds that module with its `New`, as above. A test
across modules — an order that becomes a notification, a page that shows
what another module holds — runs the application as `main.go` assembles
it. A generated project has the function for it: `main.go` assembles the
application in `assemble(app, cfg)`, which `main` runs, and `main_test.go`
at the root runs it in a test:

```go
// main_test.go
func run(t *testing.T) *webtest.Client {
	t.Helper()
	var cfg Config
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(name string) (string, bool) {
		value, ok := testSettings[name]
		return value, ok
	}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = datatest.Config(t)
	app := goseitest.New()
	assemble(app, cfg)
	return webtest.Run(t, app, gosei.Find[*web.Server](app)[0])
}
```

Every module, in its order, with its real dependencies — the outbox, the
queue, the sessions —, the defaults of every setting but those of
`testSettings` (the servers on free local ports), and a database of the
test. A test of the package `main` calls it:

```go
func TestAPlacedOrderIsNotified(t *testing.T) {
	c := run(t)
	c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated)
	// …
}
```

The wiring is `main.go`'s, never a copy: a module added to `assemble` is in
the test at once. A test that must replace a dependency — a fake of
another service, a recorder of the jobs instead of the queue — builds the
modules it needs itself, as [Events](events.md) and [Jobs](jobs.md) show.
With authentication `run` also registers `webtest.Auth()`, so that
`c.As(userID, roles…)` acts as a user. `TestTheApplicationStarts`, the
first test of a new project, runs it and asks `/readyz`.

## Several services

`run` assembles one application: its `main.go` is in the package of the
test. Another service is another Go module whose modules sit under its
`internal/`, which no other module can import — so a test across services
runs them as they run in production, each its own binary with its own
database. `goseitest.Build` builds the main package of a directory,
`goseitest.Start` runs the binary with the environment the test gives it
and kills it when the test ends (printing its output when the test
fails), and `Address` reads where a server on a port the system picked
(`WEB__PORT=0`, `GRPC__PORT=0`) listens:

```go
// e2e/e2e_test.go, a Go module of its own next to the services
func TestAnOrderIsPaid(t *testing.T) {
	key := "…" // the key of orders at billing, 32 characters or more
	broker := []string{"BROKER__NATS__URLS=" + os.Getenv("GOSEI_TEST_NATS_URL"), "BROKER__PREFIX=" + run, "BROKER__NATS__STREAM=" + strings.ToUpper(run)}

	billing := goseitest.Start(t, goseitest.Build(t, "../billing"), append(broker,
		"APP__NAME=billing", "WEB__PORT=0", "GRPC__PORT=0", "DATABASE__URL="+datatest.Config(t).URL, "SERVICES__KEYS=orders:"+key)...)
	orders := goseitest.Start(t, goseitest.Build(t, "../orders"), append(broker,
		"APP__NAME=orders", "WEB__PORT=0", "DATABASE__URL="+datatest.Config(t).URL,
		"BILLING__TARGET="+billing.Address(t, "grpc.listening", time.Minute), "BILLING__INSECURE=true", "BILLING__KEY="+key)...)
	api := "http://" + orders.Address(t, "web.listening", time.Minute)
	// POST api+"/v1/orders", then follow the order to "paid"
}
```

`Kill` stops a service with SIGKILL, and `Start` of the same binary on the
same ports brings it back: what a crash does to the other services is a
test. The binaries read the `.env` files of the directory the test runs
in, not of their own. A prefix and a stream of NATS per run keep runs on
a shared server apart. `integration/binaries_test.go` in the repository
of gosei is a working example.

Running the services of a system together for development is not the
framework's: each service runs with `gosei dev` in a terminal of its own,
on ports of its own (`WEB__PORT`, `GRPC__PORT` in its `.env`, and a
`--db-port` of its own at `gosei new`, or one PostgreSQL with a database
per service); the target of a client is the port of the other
(`BILLING__TARGET=127.0.0.1:9091`). A port taken by the other service
fails the start with the variable to change.

## Pages

Server-rendered pages are tested the same way, with the view engine among
the modules; the body is HTML. The test builds the engine with
`site.Views(view.Config{})`, the function `main.go` builds it with, so that
the functions the layout calls are there in the test too. See
[Server-rendered pages](pages.md#testing).

## Without HTTP

```go
app := goseitest.New()          // named "test", its log kept for a failing test
app.Use(worker)
goseitest.Run(t, app)           // returns when every module has started
```

### An instance killed

What happens when an instance dies in the middle of its work — a job
taken back by the queue, a delivery of the outbox sent again — needs a
process to kill. `goseitest.Child` runs a test of the same test binary in
a process of its own and hands it back to be killed; in that process
`goseitest.IsChild(t)` is true, in an ordinary run false:

```go
func TestACrashMidSendSendsAgain(t *testing.T) {
	if goseitest.IsChild(t) {
		runTheInstanceToKill(os.Getenv("CRASH_DATABASE_URL")) // blocks in a handler
		return
	}
	cfg := datatest.Config(t) // the database of the test, which the child uses too
	child := goseitest.Child(t, t.Name(), "CRASH_DATABASE_URL="+cfg.URL)
	child.WaitFor(t, "sending", 60*time.Second) // a line the child prints
	child.Kill()                                // SIGKILL: no shutdown, no deferred call

	// A second instance, in this process, finishes the work.
	db := data.New(cfg)
	queue := jobqueue.New(db, jobqueue.Config{})
	app := goseitest.New()
	app.Use(db, delivery.New(db), queue)
	goseitest.Run(t, app)
	// … queue.Wait, then check what was sent and goseitest.Logs(app, "")
}
```

The child gets the environment of the test with the variables given; what
it prints is in `child.Output()`, printed when the test fails. It is
killed when the test ends if it still runs. The seam is outside the code:
the child blocks or sleeps in its own handler (or a trigger of the test
makes a statement slow), and no line of the application knows of the
test. Two instances that need not die are two applications in one test,
each with its own `data.New(cfg)`.

## Unit tests

The service of a module depends on a `Repository` interface it declares
itself. Test its logic with a hand-written in-memory fake of that interface;
no framework is involved and no mocking library is needed. What it needs
from another module is an interface of its own too, and a test passes a
stub of it — see [Modules and their boundaries](modules.md#using-another-module).

## Events

- **A publisher**: pass an `eventstest.Recorder` as its `events.Publisher`
  and assert with `eventstest.Published[orders.Created](rec)`. The recorder
  refuses what a real publisher refuses and delivers nothing.
- **A subscriber**: `eventstest.Deliver(ctx, module, event)` runs the
  handler the module registered, synchronously, through JSON, with a
  `Delivery` in the context; `eventstest.DeliverMessage` delivers one
  message again, to show the handler is idempotent.
- **Both through the outbox**: register `outbox.New(db, outbox.Config{})`
  with the modules, act, then `bus.Wait(ctx)` returns once every delivery
  is done — no sleeping. A test of failures sets `MaxAttempts` and
  `MinBackoff` low.
- **Nothing on a rollback**: `datatest.FailNextCommit(t, db, "orders")`
  makes the transaction of the next request fail at its commit, after the
  event was published in it; after `bus.Wait(ctx)` nothing of it was
  delivered ([above](#a-transaction-that-fails-at-its-commit)).

- **Through a broker**: give the outbox `outbox.WithBroker(broker, …)` with
  `broker := events.NewMemoryBroker(events.BrokerConfig{})`. After `Wait`,
  `broker.Published()` holds what was announced (decode it with
  `events.DecodeEnvelope`); an event of another service is
  `broker.Announce(ctx, "billing", orders.PaymentCaptured{…})`, received
  once `broker.Wait(ctx)` returns and handled once `box.Wait(ctx)` does.
  Two applications in one test share one `MemoryBroker`;
  `broker.SetDown(err)` takes it away. A handler of `events.OnExternal`
  alone is tested with `eventstest.Deliver`, like any handler, and its
  type against the publisher's contract with `eventstest.CheckContract`
  ([The contract of the public events](broker.md#the-contract-of-the-public-events)).

[Events](events.md#testing) has the examples, [Modules and their
boundaries](modules.md#reacting-to-another-module-events) a test of an
order that becomes a notification only when its transaction commits,
[Events between services](broker.md#testing) the tests of a service that
announces and of one that reacts.

## Calls to other services

A module that calls another service through `httpclient` is tested
against a fake of it, a real HTTP server on a free local port:

```go
notifier := httpclienttest.New(t)
notifier.On("POST /notifications", httpclienttest.JSON(http.StatusAccepted, map[string]string{"id": "n-1"}))
client := httpclient.New("notifier", notifier.Config())
c := webtest.New(t, []gosei.Module{client, notifications.New(client)})

c.With(web.HeaderRequestID, "test-request-1").
	Post("/v1/messages", map[string]any{"to": "a@example.com"}).
	RequireStatus(http.StatusCreated)

sent := notifier.Requests()[0] // Method, Path, Query, Header, Body
if sent.Header.Get("X-Request-Id") != "test-request-1" { … }
```

- `On(pattern, responses...)` scripts the answers to an `http.ServeMux`
  pattern, in order, the last one repeated — `Status(503)` then `JSON(200, v)`
  tests a retry; a `Response` with a `Delay` tests a timeout.
- A call made in the background — by an event handler — is awaited with
  `notifier.Wait(t, n)`, not by sleeping.
- A request no pattern matches is answered `404` and recorded, so a test
  sees a call to the wrong path.

[Calling other services](httpclient.md#testing) has a test of a call made
from an event handler.

A service called over gRPC through `rpc.NewClient` is faked by
`rpctest.NewFake(t)`: `On(fullMethod, rpctest.Reply(msg))` or
`rpctest.Fail(err)` scripts the answers, `Calls()` and `Wait(t, n)` return
what was received — the method, the metadata with `x-request-id`, the
request to `Decode`. See [gRPC](grpc.md#testing).
## A cache

The in-memory store is the store of tests. `cachetest.New()` returns one
on a clock the test moves, so a test of a time to live does not sleep:

```go
db := datatest.DB(t, migrations.Files())
store, clock := cachetest.New()
c := webtest.New(t, []gosei.Module{db, store, segments.New(db, store)})

c.Get("/v1/segments/s-1/size").RequireStatus(http.StatusOK)
c.Get("/v1/segments/s-1/size").RequireStatus(http.StatusOK)
stats := cache.Of[int](store, "segments", time.Minute).Stats() // views of a namespace share its counters
if stats.Loads != 1 || stats.Hits != 1 { … }

clock.Advance(11 * time.Minute) // past the time to live
```

- Assert on `Stats()` — hits, misses, loads — not on timing.
- `cachetest.Failing(nil)` is a store that always fails: a module built on
  it must still answer, from the source.
- `cachetest.RunStoreTests(t, open)` checks a `cache.Store`
  implementation; both stores of the framework pass it.

[Cache](cache.md#testing) has the whole test.

## Jobs

- **A module that enqueues**: pass a `jobstest.Recorder` as its
  `jobs.Enqueuer` and assert with `jobstest.Enqueued[campaigns.Send](rec)`,
  or `rec.Calls()` for the options (`Unique`, `Group`, `At`, `After`);
  `EnqueueMany` records every item as a call of its own.
- **A handler**: `jobstest.Run(ctx, module, job)` runs the handler the
  module registered, synchronously, through JSON, with a `jobs.Info` in
  the context; `jobstest.RunWith` runs one job again with the same
  `Info`, to show the handler is idempotent.
- **Groups and dynamic schedules**: the `jobstest.Recorder` is also a
  `jobs.Groups` and a `jobs.Scheduler`: `rec.GroupState(kind, key)` says
  whether a group was paused, cancelled or sealed, `rec.Schedules()` lists
  the schedules it was given. `jobstest.RunGroupDone(ctx, module,
  jobs.GroupDone{…})` runs the handler of the end of a group, as
  `jobstest.Run` runs a job's.
- **Delays, schedules and rate limits**: give `jobs.NewRunner`
  (`jobs.WithClock`) or `jobqueue.New` (`jobqueue.WithClock`) a
  `jobstest.Clock`, move it with `Set` or `Advance`, then `Wait` — no
  sleeping. A rate limit counts claims at the time of that clock, so while
  it stands still exactly the allowed number of jobs runs; handler start
  times on the system clock bunch slightly (see
  [Jobs](jobs.md#handling-jobs)).
- **Through the queue**: register `jobqueue.New(db, jobqueue.Config{})`
  with the modules, act, then `queue.Wait(ctx)` returns once every job
  that is due is done or parked.

[Jobs](jobs.md#testing) has the examples.

## The architecture test

A generated project has `architecture_test.go` at its root:

```go
func TestArchitecture(t *testing.T) {
	archtest.Verify(t, ".")
}
```

It reads the sources — no database — and fails on what breaks the
boundaries between the modules: a table of no module, a foreign key
between modules against the dependency or with `CASCADE`, an import past a
contract, a query on another module's table — and the order: a module
registered in `main.go` before one it depends on, a foreign key to a table
a later migration creates. [Modules and their
boundaries](modules.md#the-architecture-check) lists what it checks and
what it cannot see.

## Conventions

- Test a module through its API first: that is what its users rely on.
- One application per test (or per subtest that needs a clean state).
- A test never depends on data left by another test.
- Tests live next to the code, in the `<package>_test` package, and use the
  module only through what it exports.
