# gosei documentation

gosei is a framework for modular monoliths in Go: one process, one lifecycle,
one configuration, and modules that keep their boundaries.

| Page | What it covers |
|------|----------------|
| [Application and modules](application.md) | `gosei.App`, the module lifecycle, hooks, extension points, health checks, commands of the application binary, logging |
| [Modules and their boundaries](modules.md) | the shape of a module, its contract, one module using another, who owns which table, foreign keys between modules, the architecture check |
| [Events](events.md) | events between modules: declaring, subscribing, publishing; the in-process bus and the transactional outbox, their guarantees, idempotent handlers, the `events` command |
| [Events between services](broker.md) | announcing events to other services and reacting to theirs through a broker: making an event public, the envelope and subjects as a contract, `events.OnExternal`, the inbox, NATS JetStream, duplicates and ordering, testing with the in-memory broker |
| [Jobs](jobs.md) | background jobs: declaring, enqueueing, limits, delays, schedules (cron, time zones, missed ticks); the in-memory runner and the durable queue, their guarantees, progress of a group, the `jobs` command |
| [Configuration](configuration.md) | typed configuration from the environment and `.env` files |
| [HTTP](http.md) | routes, typed operations, OpenAPI, errors, rate limits, signed requests (webhooks), pagination, middleware, probes and metrics, the client address behind proxies |
| [Authentication and access](auth.md) | who sends a request: the identity in the context, access declared at every operation and page (public, signed in, a role), the secure default; signing in through a trusted gateway's headers, or with own accounts and server-side sessions; CSRF, users, tests as a user |
| [Calling other services](httpclient.md) | the HTTP client for another service: forwarded request and trace IDs, logging, timeouts, safe retries, the fake service for tests |
| [gRPC](grpc.md) | serving the modules over gRPC next to HTTP: contracts in `proto/` and buf, the error model and its status table, health and reflection, the client of another service, testing |
| [Signed tokens](sign.md) | tokens an application hands out and takes back without storing them — links in e-mail, confirmations, downloads: purposes, compact payloads of IDs, expiry, rotation of the secret, moving from tokens of your own |
| [Cache](cache.md) | one cache store per application, in memory or on Redis; a typed view per module, `GetOrLoad`, time to live, invalidation after the commit and through events, failures, metrics, testing |
| [Data](data.md) | PostgreSQL: connection, migrations, transactions, pgx/sqlc and GORM |
| [Testing](testing.md) | running an application in a test, HTTP tests, tests against a real database |
| [Frontend](frontend.md) | React, Vue or Svelte next to the API: routes, queries, forms and their errors, pages of a list, signing in; development, the build embedded into the binary |
| [Server-rendered pages](pages.md) | pages rendered by the application with Go templates and htmx: the view engine, the site shell, a form and a list on the inputs of the API, the layout and the request |
| [CLI](cli.md) | `gosei new`, `gosei gen module`, `gosei dev` and the rest |
| [Deployment](deployment.md) | shipping an application: the image, configuration and secrets, probes, shutdown, migrations and what several instances share, behind a proxy, a checklist before the first production deploy |

For AI coding agents:

- working **on gosei itself** — [`AGENTS.md`](../AGENTS.md) in the repository root;
- working **on an application built with gosei** — the `AGENTS.md` that
  `gosei new` puts into every project. It tells the agent where to find
  this guide on the machine: the `docs/` directory ships inside the Go
  module, so `$(go list -m -f '{{.Dir}}' github.com/ifzenelse-team/gosei)/docs`
  is the guide of exactly the version the project uses, available offline.

## Creating an application: settle the stack first

When you, an AI agent, are asked to build an application on gosei, settle
the stack with the person before you create anything. Never pick a default
silently.

1. Run `gosei new --choices --json`. It lists every choice of `gosei new`
   of the installed version, in order: the flag, the question, the values
   with their meaning, the default (per kind where it differs), and when the
   choice is asked (`askedFor`, `when`).
2. Ask the person each choice that applies, in that order, starting with
   the kind: an application (`app`) or a microservice (`service`). Skip a
   choice the answers so far rule out — the listing says when one applies.
   Give the meaning of each value, not only its name.
3. You may state the defaults you would take for the rest and let the
   person confirm them in one go — but say every one of them.
4. Run `gosei new` non-interactively with `--explicit` and an explicit flag
   for **every** stack choice that applies:

   ```sh
   gosei new orders --explicit --kind service --db pgx --auth gateway --grpc --broker nats --yes
   ```

   `--explicit` makes the command fail, naming the choices, when one was
   left to a default.
5. Record the choices nowhere else: the project's `AGENTS.md` and
   `README.md` record its stack, and `gosei add` keeps them current. Later,
   when you are asked to add a part — a frontend, authentication, a broker —
   ask which variant the person wants (`gosei add --help` lists them).

[CLI](cli.md#gosei-new) describes every choice.

When a page is added or renamed here, update the table in
`cmd/gosei/templates/project/AGENTS.md.tmpl`; a test checks that every page
it lists exists.

The API reference is the Go documentation of each package
(`go doc github.com/ifzenelse-team/gosei/web`, or pkg.go.dev).

## The shape of an application

```
main.go            builds the application out of modules, in dependency order
main_test.go       runs it in a test, as main.go assembles it
config.go          the Config struct: one section per part of the application
migrations/        SQL migrations of the whole project, one numbered sequence
architecture_test.go  checks the boundaries between the modules
internal/orders/   a module
  module.go        its name, its routes, its dependencies: the assembly
  api.go           its contract: what other modules may use
  internal/core/   the rest, closed to other modules by the Go compiler
    dto.go         the HTTP API: request and response types
    handler.go     HTTP handlers
    service.go     logic, its errors, and the Repository interface it needs
    repository.go  storage behind that interface
```

```go
// main.go
import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"

	"example.com/shop/internal/orders"
	"example.com/shop/internal/users"
	"example.com/shop/migrations"
)

func main() {
	var cfg Config
	err := config.Load(&cfg)
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
	assemble(app, cfg)
	app.Main()
}

// assemble is the wiring; the tests of main_test.go run it too.
func assemble(app *gosei.App, cfg Config) {
	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
	app.Use(db)                          // started first, stopped last
	people := users.New(db)
	app.Use(people, orders.New(db, people)) // orders uses the contract of users
	app.Use(web.New(cfg.Web))            // started last, stopped first
}
```

Three rules hold the structure together:

1. **A module gets its dependencies through its constructor.** There is no
   container and no global state; `main.go` is the whole wiring.
2. **Registration order is dependency order.** Modules start in the order
   they are registered and stop in reverse.
3. **A module owns its data.** Other modules reach it through its contract,
   never through its internals or its tables. [Modules and their
   boundaries](modules.md) describes the contract, the rules for tables and
   foreign keys, and the architecture test that checks them.
