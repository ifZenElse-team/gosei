# gosei documentation

gosei is a framework for modular monoliths in Go: one process, one lifecycle,
one configuration, and modules that keep their boundaries.

| Page | What it covers |
|------|----------------|
| [Application and modules](application.md) | `gosei.App`, the module lifecycle, hooks, extension points, health checks, commands of the application binary, logging |
| [Configuration](configuration.md) | typed configuration from the environment and `.env` files |
| [HTTP](http.md) | routes, typed operations, OpenAPI, errors, pagination, middleware, probes and metrics |
| [Data](data.md) | PostgreSQL: connection, migrations, transactions, pgx/sqlc and GORM |
| [Testing](testing.md) | running an application in a test, HTTP tests, tests against a real database |
| [Frontend](frontend.md) | React, Vue or Svelte next to the API: development, the build embedded into the binary |
| [Server-rendered pages](pages.md) | pages rendered by the application with Go templates and htmx: the view engine, the site shell, forms |
| [CLI](cli.md) | `gosei new`, `gosei gen module`, `gosei dev` and the rest |

For AI coding agents:

- working **on gosei itself** — [`AGENTS.md`](../AGENTS.md) in the repository root;
- working **on an application built with gosei** — the `AGENTS.md` that
  `gosei new` puts into every project. It tells the agent where to find
  this guide on the machine: the `docs/` directory ships inside the Go
  module, so `$(go list -m -f '{{.Dir}}' github.com/ifzenelse-team/gosei)/docs`
  is the guide of exactly the version the project uses, available offline.

When a page is added or renamed here, update the table in
`cmd/gosei/templates/project/AGENTS.md.tmpl`; a test checks that every page
it lists exists.

The API reference is the Go documentation of each package
(`go doc github.com/ifzenelse-team/gosei/web`, or pkg.go.dev).

## The shape of an application

```
main.go            builds the application out of modules, in dependency order
config.go          the Config struct: one section per part of the application
migrations/        SQL migrations of the whole project, one numbered sequence
internal/orders/   a module
  module.go        its name, its routes, its dependencies
  dto.go           the API contract: request and response types
  handler.go       HTTP handlers, error mapping
  service.go       logic, and the Repository interface it needs
  repository.go    storage behind that interface
```

```go
func main() {
	var cfg Config
	if err := config.Load(&cfg); err != nil { … }

	app := gosei.New(cfg.App)

	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
	app.Use(db)                          // started first, stopped last
	app.Use(orders.New(db), users.New(db))
	app.Use(web.New(cfg.Web))            // started last, stopped first

	app.Main()
}
```

Three rules hold the structure together:

1. **A module gets its dependencies through its constructor.** There is no
   container and no global state; `main.go` is the whole wiring.
2. **Registration order is dependency order.** Modules start in the order
   they are registered and stop in reverse.
3. **A module owns its data.** Other modules reach it through the interface
   it was built to offer, never through its tables.
