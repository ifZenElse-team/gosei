<img src="docs/assets/logo.svg" alt="" width="72" align="right">

# gosei

A full-stack Go framework for modular monoliths.

**gosei** (合成) is Japanese for *composition*: an application is composed of
modules that share one process, one lifecycle and one configuration, and keep
their boundaries.

> Status: early development. The core, the HTTP layer, the data layer and the
> CLI are usable; the API may change before v1.0.

**Documentation: [docs/](docs/README.md)** · for AI agents:
[AGENTS.md](AGENTS.md) (working on gosei) and the `AGENTS.md` generated into
every project (working on an application).

## Quick start

```sh
go install github.com/ifzenelse-team/gosei/cmd/gosei@latest

gosei new
```

`gosei new` (or `gosei init`) walks through the setup step by step. First
what is built — an application or a microservice: the same architecture,
the kind decides what is asked next — then the directory, the Go module
path, the database (none, PostgreSQL with pgx, or PostgreSQL with GORM),
authentication, for an application the frontend (none; React, Vue or
Svelte; an Astro site; or pages rendered by the application with Go
templates and htmx) and for React, Vue and Svelte its layout (flat, or
[Feature-Sliced Design](https://feature-sliced.design) checked by its
linter Steiger), gRPC, for a service with a database a broker of events
(NATS), a first module if you name one, the HTTP port, a git repository.
Every project gets a Dockerfile, and nothing to delete before its first
feature.
Flags set the suggested answers; `--yes` skips the questions;
`gosei new --choices` lists them all. An AI agent asked to create an
application settles the stack with the person first:
[docs/README.md](docs/README.md#creating-an-application-settle-the-stack-first).

```sh
gosei new shop --module example.com/acme/shop --db pgx --frontend react --first-module orders --resource --yes
cd shop
gosei dev      # starts PostgreSQL, the API and the frontend dev server
```

The API is at http://127.0.0.1:8080, its documentation at `/docs`. Then:

```sh
gosei gen module invoices --resource # internal/invoices, one package: its contract (api.go), routes, handlers, service, repository, tests; its migration in migrations/
gosei modules --check     # the modules, their dependencies and tables; the check of their boundaries
gosei gen migration add_status_to_orders   # the next SQL migration in migrations/
gosei add                 # add a database, a frontend, authentication, gRPC or a broker to a project created without one
go test ./...
gosei routes              # list the API operations
gosei openapi -o api.yaml # write the OpenAPI document
gosei migrate status      # list the database migrations
gosei build --image       # the image: one static binary on distroless, non-root, read-only root filesystem
```

`gosei dev` rebuilds and restarts the application when a `.go` or `.env`
file changes. A build that fails leaves the previous process running. In a
project with a JavaScript frontend it also regenerates the TypeScript types
of the API from the OpenAPI document after every build, so a change of a
request or response type in Go shows up in the frontend's type check;
`gosei gen api --check` tells CI whether the committed types are current.
`gosei completion <shell>` prints the shell completion script.

## Packages

| Module | Import path | Depends on |
|--------|-------------|------------|
| core   | `github.com/ifzenelse-team/gosei` (+ `/config`, `/logger`, `/events`, `/httpclient`, `/cache`, `/jobs`, `/problem`, `/auth`, `/auth/gateway`, `/sign`, `/goseitest`, `/archtest`) | standard library only |
| web    | `github.com/ifzenelse-team/gosei/web` (+ `/web/webtest`) | Fiber v3, Huma v2, Prometheus client |
| rpc    | `github.com/ifzenelse-team/gosei/rpc` (+ `/rpc/rpctest`) | grpc-go, protobuf, Prometheus client |
| data   | `github.com/ifzenelse-team/gosei/data` (+ `/data/datatest`, `/data/outbox`, `/data/jobqueue`) | pgx v5, goose v3 |
| gormdb | `github.com/ifzenelse-team/gosei/data/gormdb` | GORM |
| redis  | `github.com/ifzenelse-team/gosei/cache/redis` | go-redis v9 |
| nats   | `github.com/ifzenelse-team/gosei/events/nats` | nats.go (JetStream) |
| session | `github.com/ifzenelse-team/gosei/auth/session` | core, web, data; `golang.org/x/crypto` (argon2id) |
| CLI    | `github.com/ifzenelse-team/gosei/cmd/gosei` | Cobra, huh, fsnotify |

Every module requires Go 1.27 or newer; build applications with Go
1.27.5 or newer, which a generated project's `toolchain go1.27.5` asks
for. The CLI only generates and runs code; applications never import it.

## A minimal application

```go
package main

import (
	"context"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
)

type Config struct {
	App gosei.Config // APP__NAME, APP__ENV, APP__LOG_LEVEL, APP__LOG_FORMAT, APP__SHUTDOWN_TIMEOUT
}

type greeter struct{ app *gosei.App }

func (g *greeter) Name() string { return "greeter" }

func (g *greeter) Start(ctx context.Context) error {
	g.app.Logger().InfoContext(ctx, "greeter.hello")
	return nil
}

func main() {
	var cfg Config
	err := config.Load(&cfg) // a configuration that does not load stops serving
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
	app.Use(&greeter{app: app})
	app.Main() // runs until SIGINT/SIGTERM, then shuts down gracefully
}
```

```sh
APP__NAME=hello APP__LOG_FORMAT=text go run .
```

A fuller example lives in [examples/hello](examples/hello).

## Modules and lifecycle

A module is any value with a `Name()`. What it takes part in depends on the
optional interfaces it implements:

| Interface     | Method       | Phase                                                      |
|---------------|--------------|------------------------------------------------------------|
| `Initializer` | `Init(app)`  | wiring: find other modules, register hooks                 |
| `Starter`     | `Start(ctx)` | acquire resources; must return                             |
| `Runner`      | `Run(ctx)`   | long-running work: a server, a consumer, a worker          |
| `Stopper`     | `Stop(ctx)`  | release resources; the context carries the shutdown deadline |

`Init` and `Start` run in registration order. Runners then run concurrently
until the context is cancelled or one of them fails. `Stop` runs in reverse
order, after the runners have returned — register the database first and it is
closed last. A failed `Start` stops only what was already started. A panic in
any phase becomes an error and does not skip the shutdown of other modules.

Dependencies between modules are plain Go: build modules in `main` and pass
what they need to their constructors. For open-ended extension points use
`gosei.Find[T](app)`, which returns every module implementing `T`.

## Module boundaries

A generated module is one package, `internal/<name>`: `module.go` (the
assembly), `api.go` — its **contract** — and the rest, unexported where
nothing else needs it. Other modules use only what `api.go` declares; the
architecture test reports any other use of the package, with the file,
the line and the fix. A module that needs another imports that module's
package and takes its contract in the constructor; the imports are the
dependency graph, and Go refuses cycles.

A table belongs to the module it is named after (`orders`, `orders_lines`);
a module queries only its own tables; a foreign key to another module's
table needs that dependency and never cascades. Every generated project has
an `architecture_test.go` that checks all of it from the sources —
`archtest.Verify(t, ".")` — and `gosei modules --check` prints the same.
See [docs/modules.md](docs/modules.md).

Hooks that do not deserve a module: `app.OnStart`, `app.OnStop`, `app.Go`.

## Events

When something happens in a module and others react to it, the module
publishes an **event** — a value type with a stable name in its `api.go` —
and does not know who reacts. A module that reacts implements
`events.Subscriber` and registers typed handlers:

```go
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.On(s, m.service.OrderCreated) // func(ctx context.Context, e orders.Created) error
}
```

`main.go` chooses the publisher: `events.NewBus` delivers in the process,
at most once; `outbox.New(db, cfg.Events)` stores the event in the
transaction of the publisher and delivers it at least once — per
subscriber, with retries and backoff, safe with several instances — so
handlers are idempotent. `go run . events status | retry` shows and
re-queues failed deliveries. See [docs/events.md](docs/events.md).

Events also cross to other services through a broker — NATS JetStream
first, behind an interface. `main.go` lists the events that leave; a module
reacting to another service's event declares it and subscribes with
`events.OnExternal`:

```go
broker := nats.New(cfg.Broker) // BROKER__PREFIX, BROKER__NATS__URLS, …
app.Use(db, broker)
box := outbox.New(db, cfg.Events, outbox.WithBroker(broker, orders.Created{}))
```

The outbox relays public events at least once, in a CloudEvents JSON
envelope, and stores received ones before its modules handle them, with
the same retries and de-duplication by event ID. The contract of the public
events is a file the publisher writes from their Go types
(`gosei events contract --write`) and its consumers check their types
against in a test, so a renamed field fails a build, not an inbox.
`gosei new --kind service --db pgx --broker nats` (or `gosei add broker
nats`) wires the broker and the outbox. See [docs/broker.md](docs/broker.md).

## Calling other services

Another service is called through `httpclient`, one client per service,
built in `main.go` from its configuration section and passed to the
modules that call it:

```go
notifier := httpclient.New("notifier", cfg.Notifier) // NOTIFIER__BASE_URL, NOTIFIER__TIMEOUT, …
app.Use(notifier, notifications.New(db, notifier))
```

It is a standard `*http.Client` that forwards `X-Request-Id` and the W3C
`traceparent` from the context — of a request or of an event handler —
logs every call, has a total timeout, retries only what is safe and
follows no redirect. `httpclienttest` is a fake of the service for tests.
An operation declared `web.Idempotent` applies a request with an
`Idempotency-Key` once, its answer kept with its effect (`data/idemstore`),
and a service calls another as itself with a key (`auth/servicekey`). See
[docs/httpclient.md](docs/httpclient.md), [docs/http.md](docs/http.md#idempotency-key)
and [docs/auth.md](docs/auth.md#calls-between-services).

## gRPC

An application can serve its modules over gRPC next to the HTTP API
(`gosei new --grpc`, `gosei add grpc`), on a port of its own:

```go
app.Use(rpc.New(cfg.GRPC)) // GRPC__PORT, GRPC__REFLECTION, …

// a module: its generated service over the same service layer as HTTP
func (m *Module) Services(r *rpc.Registrar) {
	ordersv1.RegisterOrderServiceServer(r, &grpcHandler{service: m.handler.service})
}
```

The server has the guarantees of the HTTP one — request and trace IDs,
an access log, metrics on `/metrics`, recovery — and one error model:
`web.NotFound("order_not_found", …)` is `NOT_FOUND` with the errorCode in a
`google.rpc.ErrorInfo`. The health service follows the readiness checks;
reflection is a setting. Contracts live in `proto/` and are generated with
buf (`gosei gen proto`); `rpc.NewClient` calls another service with the IDs
forwarded, one deadline, retries of the methods declared safe, metrics, and
errors a handler returns as they are; `rpctest` runs a server or fakes one
in tests. See
[docs/grpc.md](docs/grpc.md).

## Cache

One store per application, chosen in `main.go` — in memory, or Redis when
the instances must share it — and a typed view per module, with its own
namespace and a time to live:

```go
store := cache.NewMemory(cfg.Cache) // or redis.New(cfg.Cache): CACHE__ADDRESS, …
app.Use(db, store, segments.New(db, store))

// in the module
sizes := cache.Of[int](store, "segments", 10*time.Minute)
n, err := sizes.GetOrLoad(ctx, id, func(ctx context.Context) (int, error) {
	return repo.CountMembers(ctx, id)
})
```

`GetOrLoad` shares one load among concurrent callers of a key and falls
back to the source when the store fails; the module deletes what it
changed with `db.AfterCommit`. Hits, misses and loads per namespace are
in `/metrics`; `cachetest` has a clock for the time to live. See
[docs/cache.md](docs/cache.md).

## Jobs

Work that must be done outside a request and must not be lost — send a
campaign, build a report — is a **job**: a value type with a stable name,
declared by the module that executes it, which registers a typed handler
with its limits and its schedules:

```go
func (m *Module) Jobs(r *jobs.Registry) {
	jobs.On(r, m.service.Send, jobs.Rate(100, time.Second), jobs.Concurrency(8))
	jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", Weekly{})
}
```

Whoever asks for the work calls `queue.Enqueue(ctx, campaigns.Send{…},
jobs.Group("campaign-42"))`, with a delay, a time or a uniqueness key if
needed. `main.go` chooses the queue: `jobs.NewRunner` runs jobs in memory;
`jobqueue.New(db, cfg.Jobs)` stores each job in the transaction of whoever
enqueues it and runs it at least once — with retries, limits across
instances, every tick of a schedule once — so handlers are idempotent.
`go run . jobs status | retry | cancel` shows and manages the queue. See
[docs/jobs.md](docs/jobs.md).

## Authentication and access

Every operation and page declares who may call it, where it is
registered; the framework establishes who the caller is and checks it
before the handler:

```go
huma.Delete(api, "/{id}", m.handler.Delete, func(op *huma.Operation) { … }, web.Role("admin"))
r.Fiber().Get("/orders", web.SignedIn(), m.handler.Page)

id, err := auth.Require(ctx) // in a service: who is calling
```

Refusals are problems (401 `unauthenticated`, 403 `forbidden`) declared in
the OpenAPI document with the security of each operation. An operation
that declares nothing requires a signed-in user as soon as the application
signs anybody in. Users sign in through the headers of a trusted gateway
(`gateway.New`) or with own accounts — e-mail and password, server-side
sessions in a cookie, CSRF protection, a limit on failed sign-ins,
invitations, sign-up with a verified address and password reset, each
switched on by a setting, with the links mailed by the application
(`session.New`, `gosei users create … --role admin`). Tests act as a user
with `webtest.Auth()` and `c.As(id, roles…)`. The gRPC server takes the
identity from the same authenticators and checks the access each method
declares (`r.With(rpc.SignedIn(), rpc.Method("Get", rpc.Public()))`). See
[docs/auth.md](docs/auth.md).

## Configuration

`config.Load` fills a typed struct from the environment. Variable names follow
the field path: sections are joined with `__`, segments are upper snake case.

```go
type Config struct {
	HTTP struct {
		Port        int           `default:"8080"`
		ReadTimeout time.Duration `default:"10s"`
	}
	Database struct {
		Host     string `required:"true" doc:"PostgreSQL host"`
		Password string `secret:"true"`
	}
}
// HTTP__PORT, HTTP__READ_TIMEOUT, DATABASE__HOST, DATABASE__PASSWORD
```

- Sources: the process environment, then `.env.local`, then `.env`.
  Files are never written into the process environment.
- Types: strings, bools, numbers, `time.Duration`, anything implementing
  `encoding.TextUnmarshaler`, comma-separated slices, nested structs.
- Every problem is reported at once: missing required variables, values that
  do not parse, and errors from `Validate() error` on any section.
- `config.Describe` lists the variables of a struct; `gosei env --write`
  writes `.env.example` from them and `gosei env --check` keeps it in step
  in CI.

## Logging

`logger.New` returns a `*slog.Logger` that

- attaches `request_id`, `trace_id` and `user_id` from the context to every
  record, always at the top level, even after `WithGroup`;
- masks values under sensitive keys (`authorization`, `password`, `token`, …),
  including inside groups.

The logger is passed explicitly; the framework never touches `slog.Default`.

## HTTP

`web.Server` is a module. Add it to the application and every module that
implements `web.RouteProvider` gets its routes served:

```go
func (m *Module) Routes(r *web.Router) {
	api := r.Group("/v1/orders")
	huma.Get(api, "/{id}", m.get)
	huma.Post(api, "", m.create)
}

func (m *Module) get(ctx context.Context, in *getInput) (*orderOutput, error) {
	order, err := m.service.Get(ctx, in.ID)
	if errors.Is(err, ErrNotFound) {
		return nil, web.NotFound("order_not_found", "no such order")
	}
	return &orderOutput{Body: toResponse(order)}, err
}
```

- **Typed operations.** Requests are validated against, and responses are
  serialized from, the structs the OpenAPI 3.1 document is generated from.
  The document cannot drift from the code. Operations are tagged with the
  module name; same-named types of different modules get distinct schemas.
- **One error shape.** Every error — from a handler, from validation, an
  unknown route, a panic — is an RFC 9457 problem with a machine-readable
  `errorCode` and the `requestId`. Causes of 5xx errors go to the log, never
  to the client.
- **Pagination.** `web.PageQuery` and `web.Page[T]`: `page`, `pageSize`,
  `{items, total, page, pageSize}`.
- **Rate limits and webhooks.** `web.RateLimit(10, time.Minute,
  web.ByIP())` next to the access of an operation: counted in the cache
  store (shared by the instances with Redis), 429 with `Retry-After`.
  `web.Signed(web.HMAC{Secret: …})` checks the signature of a webhook
  before its body is decoded. Links in e-mail carry tokens of `sign`,
  bound to a purpose, without storage.
- **Built in.** Request id, access log, panic recovery, Prometheus metrics
  at `/metrics`, `/healthz`, and `/readyz` fed by modules implementing
  `gosei.HealthChecker`.
- **Commands.** The application binary answers `openapi` and `routes`
  without starting: `go run . openapi`. Modules add their own commands by
  implementing `gosei.CommandProvider`.
- **Tests.** `webtest.New(t, modules)` runs the application on a free port
  and returns a client; see the generated
  `internal/<name>/handler_test.go`.

## Data

`data.DB` is the PostgreSQL module: a pgx pool, migrations, transactions.

```go
db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
app.Use(db)                 // first: started before, closed after its users
app.Use(orders.New(db))
```

- **Migrations in one directory.** The project keeps its SQL migrations in
  `migrations/` (`00001_create_orders.sql`, goose format), one numbered
  sequence for all its modules. They are applied at startup under a
  database lock — several instances starting at once are safe; two files
  with the same number stop the startup with what to rename. A reusable
  module can ship its own (`data.Migrator`).
- **Transactions in the context.** `db.Tx(ctx, fn)` runs a function in a
  transaction; `db.Conn(ctx)` returns that transaction, or the pool, to
  whoever asks. A repository does not care whether it is called inside one.
- **pgx, sqlc or GORM.** Write queries with pgx, generate them with sqlc
  (`db.Conn(ctx)` is sqlc's `DBTX`), or use GORM through `gormdb` — a
  separate Go module on the same pool, so applications that do not use GORM
  do not depend on it.
- **Tests on a real database.** `datatest.DB(t, migrations.Files())` gives
  every test its own empty PostgreSQL database with the project's
  migrations.
- **Commands.** `go run . migrate status | up | down [module]`.

See [docs/data.md](docs/data.md).

## Roadmap

- [x] Core: application, modules, lifecycle
- [x] `config`, `logger`
- [x] `web`: HTTP on Fiber v3 with typed operations, OpenAPI 3.1 and RFC 9457 errors
- [x] `gosei` CLI: project and module scaffolding, dev mode
- [x] `data`: PostgreSQL with a choice of GORM or sqlc/pgx, migrations, transactions
- [x] Module boundaries: a contract and a closed part per module, an architecture check
- [x] Events between modules: an in-process bus and a transactional outbox
- [x] Calls to other services: an HTTP client that forwards the request and trace IDs
- [x] gRPC next to the HTTP API: a server for the services of modules, a client, buf generation
- [x] Cache: in memory or on Redis, a typed view per module, load-through
- [x] Background jobs: delays, limits, schedules, an in-memory runner and a durable queue
- [x] `auth`: identity, access declared at the operation, gateway headers, own accounts with sessions
- [x] Rate limits, signed requests (webhooks) and signed tokens (links in e-mail)
- [x] Events between services: a broker interface, NATS JetStream, an inbox
- [ ] OpenID Connect sign-in
- [x] Deployment: a Dockerfile in every project; draining on shutdown
- [x] Frontend templates: React, Vue, Svelte, Astro, embedded into the binary
- [x] Server-rendered pages: Go templates and htmx
- [x] JavaScript frontends: API types and a typed client generated from OpenAPI
- [x] JavaScript frontends: Feature-Sliced Design as an option
- [x] JavaScript frontends: the skeleton of an application — routes, a query layer over the typed client, field errors, pages of a list, guards of signed-in pages, a page per module
- [x] `gosei new`: an application or a microservice; the stack recorded in the project; every choice listed for agents

## Deployment

Every project has a `Dockerfile`: a static binary — the frontend, the
migrations, the time zones embedded — on distroless, as a user without
privileges, with a read-only root filesystem. `gosei build --image` builds
it. `/healthz` and `/readyz` are the probes; on SIGTERM the server drains
(`/readyz` answers 503 for `WEB__DRAIN_DELAY`), finishes the requests in
flight and exits with 0. Pipelines and manifests of a deployment are the
work of whoever operates the service; gosei writes none. See
[docs/deployment.md](docs/deployment.md).

## Development

The repository holds several Go modules, tied together by `go.work`.

```sh
make db     # PostgreSQL for the data tests (Docker)
make redis  # Redis for the tests of the cache store (Docker)
make nats   # NATS with JetStream for the tests of the broker (Docker)
make test   # go test -race in every module
make lint   # golangci-lint in every module
make gate   # formatting, tests and lint: run before every commit
```

CI runs the gate on every pull request and push to `main`
(`.github/workflows/ci.yml`; see [AGENTS.md](AGENTS.md#ci)).

Contributors — human or AI — start with [AGENTS.md](AGENTS.md).

## License

[MIT](LICENSE)
