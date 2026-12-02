# gosei

A full-stack Go framework for modular monoliths.

**gosei** (合成) is Japanese for *composition*: an application is composed of
modules that share one process, one lifecycle and one configuration, and keep
their boundaries.

> Status: early development. The core, the HTTP layer and the CLI are usable;
> the API may change before v1.0.

## Quick start

```sh
go install github.com/ifzenelse-team/gosei/cmd/gosei@latest

gosei new
```

`gosei new` (or `gosei init`) walks through the setup step by step: the
directory, the Go module path, an example module, the HTTP port, a git
repository. Flags set the suggested answers; `--yes` skips the questions:

```sh
gosei new shop --module example.com/acme/shop --first-module orders --yes
cd shop
gosei dev
```

The API is at http://127.0.0.1:8080, its documentation at `/docs`. Then:

```sh
gosei gen module orders   # internal/orders: routes, handlers, service, tests
go test ./...
gosei routes              # list the API operations
gosei openapi -o api.yaml # write the OpenAPI document
```

`gosei dev` rebuilds and restarts the application when a `.go` or `.env`
file changes. A build that fails leaves the previous process running.
`gosei completion <shell>` prints the shell completion script.

## Packages

| Module | Import path | Needs | Depends on |
|--------|-------------|-------|------------|
| core   | `github.com/ifzenelse-team/gosei` (+ `/config`, `/logger`) | Go 1.25 | standard library only |
| web    | `github.com/ifzenelse-team/gosei/web` (+ `/web/webtest`) | Go 1.26 | Fiber v3, Huma v2, Prometheus client |
| CLI    | `github.com/ifzenelse-team/gosei/cmd/gosei` | Go 1.26 | Cobra, huh, fsnotify |

The CLI only generates and runs code; applications never import it.

## A minimal application

```go
package main

import (
	"context"
	"fmt"
	"os"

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
	if err := config.Load(&cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	app := gosei.New(cfg.App)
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

Hooks that do not deserve a module: `app.OnStart`, `app.OnStop`, `app.Go`.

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
- `config.Describe` lists the variables of a struct — the source for
  generated `.env.example` files and documentation.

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
- **Built in.** Request id, access log, panic recovery, Prometheus metrics
  at `/metrics`, `/healthz`, and `/readyz` fed by modules implementing
  `gosei.HealthChecker`.
- **Commands.** The application binary answers `openapi` and `routes`
  without starting: `go run . openapi`. Modules add their own commands by
  implementing `gosei.CommandProvider`.
- **Tests.** `webtest.New(t, modules)` runs the application on a free port
  and returns a client; see the generated `handler_test.go`.

## Roadmap

- [x] Core: application, modules, lifecycle
- [x] `config`, `logger`
- [x] `web`: HTTP on Fiber v3 with typed operations, OpenAPI 3.1 and RFC 9457 errors
- [x] `gosei` CLI: project and module scaffolding, dev mode
- [ ] `data`: PostgreSQL with a choice of GORM or sqlc/pgx, migrations, transactions
- [ ] `auth`, event bus, outbox, background jobs
- [ ] Deployment: Dockerfile, CI and Helm scaffolding
- [ ] Frontend integrations and Go templates

## Development

The repository holds several Go modules, tied together by `go.work`.

```sh
make test   # go test -race in every module
make lint   # golangci-lint in every module
```

## License

[MIT](LICENSE)
