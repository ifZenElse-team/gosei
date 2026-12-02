# AGENTS.md

Instructions for AI coding agents working on this project. `CLAUDE.md` and
`GEMINI.md` are symlinks to this file.

`shop` is a modular monolith built with
[gosei](https://github.com/ifzenelse-team/gosei).

## Framework documentation

Read the guide of the framework before guessing how something works. It
ships inside the Go module, so it is on this machine, offline, and matches
the exact version this project uses:

```sh
ls "$(go list -m -f '{{.Dir}}' github.com/ifzenelse-team/gosei)/docs"
```

| File in that directory | Read it when you |
|------------------------|------------------|
| `README.md` | need the overall shape of an application |
| `application.md` | touch `main.go`, the lifecycle of a module, commands, logging |
| `configuration.md` | add or change a setting |
| `http.md` | add a route, an error, pagination, middleware |
| `data.md` | write a query, a migration or a transaction |
| `testing.md` | write a test |
| `frontend.md` | work on a JavaScript frontend (React, Vue, Svelte, Astro), or on how it is served and built |
| `pages.md` | work on server-rendered pages: templates, htmx, the site shell |
| `cli.md` | use the `gosei` command |

The API reference is the Go documentation, also offline:

```sh
go doc github.com/ifzenelse-team/gosei/web            # a package
go doc github.com/ifzenelse-team/gosei/web.Problem    # one identifier
go doc github.com/ifzenelse-team/gosei/data.DB.Tx
gosei <command> --help                                # the CLI
```

The same guide online, for the latest version:
https://github.com/ifzenelse-team/gosei/tree/main/docs

## Commands

```sh
gosei dev                 # run everything; rebuilds and restarts on changes
go test ./...             # tests
go vet ./... && gofmt -l . # must be clean before a commit
gosei routes              # list the API operations
gosei openapi             # print the OpenAPI document
gosei gen module <name>   # add a module
gosei add                 # add what the project was created without: a frontend
gosei migrate status      # migrations of every module and their state
gosei db up               # start the development database (gosei dev does it too)
gosei db psql             # open psql in it
gosei db reset --yes      # delete it with its data and start an empty one
```

`gosei dev` runs the database (started with Docker from `compose.yaml` when it
does not answer), the API on port 8080. It keeps running until interrupted, so start it in the
background or in a separate terminal, and do not start a second one: the
port would be taken.

Database tests need `GOSEI_TEST_DATABASE_URL` and are **skipped** without it
— a green run may have tested nothing. Set it before running tests:

```sh
export GOSEI_TEST_DATABASE_URL='postgres://shop:shop@127.0.0.1:5432/shop?sslmode=disable'
```

The API is at http://127.0.0.1:8080, its documentation at `/docs`.

## Layout

```
main.go          the whole wiring: modules in dependency order
config.go        the Config struct; one section per part of the application
.env.example     every configuration variable, with comments
internal/<name>  a module
  module.go        its name, routes and dependencies
  dto.go           the API contract: request and response types
  handler.go       HTTP handlers, error mapping
  service.go       logic, and the Repository interface it needs
  repository.go    storage behind that interface
  migrations/      SQL migrations of the tables this module owns
  handler_test.go  tests through the HTTP API
```

## Rules

**Modules**

- One module per directory in `internal/`. A module owns its routes, its
  logic and its data.
- A module gets what it needs through its constructor, in `main.go`. No
  globals, no service locator, no `init()` wiring.
- A module never imports the internals of another module and never reads
  another module's tables. When module A needs something from module B, A
  declares a small interface for it, B offers a method that fits, and
  `main.go` passes B to A's constructor.
- Registration order in `main.go` is dependency order: the database first,
  the HTTP server last.
- Add a module with `gosei gen module <name>` rather than by copying a
  directory: it also registers the module in `main.go`.

**Layers inside a module**

- `dto.go` is the API contract: request bodies (`Create…Request`), responses
  (`…Response`), the input and output structs of the operations, and the
  conversions from domain types (`toResponse`). The OpenAPI document is
  generated from it.
- `handler.go` knows HTTP and nothing about storage. It calls the service,
  converts with the functions of `dto.go` and maps errors with `mapErr`.
- `service.go` knows neither HTTP nor SQL. It works with domain types and
  the `Repository` interface it declares.
- `repository.go` does I/O only — no decisions.
- API types live in `dto.go` and are separate from domain types. Never
  return a domain struct from a handler, and never accept one as a body.

**HTTP**

- Register operations in `Routes` with `huma.Get/Post/Put/Patch/Delete` on
  `r.Group("/v1/<module>")`.
- Describe inputs with struct tags (`path`, `query`, `header`, `json`,
  `minLength`, `maximum`, `enum`, …); do not validate by hand what a tag can
  express.
- Return errors with `web.NotFound(code, detail)`, `web.Conflict`,
  `web.BadRequest`, `web.Forbidden`, `web.Unauthorized` or
  `web.Error(status, code, detail)`. `code` is a stable snake_case
  identifier (`order_not_found`); clients branch on it, so never rename one
  that is in use.
- Add every new service error to `mapErr`. An error that is not mapped
  becomes a 500 with its text hidden from the client — correct for
  unexpected failures, wrong for expected ones.
- Lists take `web.PageQuery` and return `web.Page[T]`.

**Data**

- Every query goes through `orm.Conn(ctx)`. It returns the transaction the
  context carries when one is running.
- The schema is changed by SQL migrations only. Never call `AutoMigrate`.
- The storage struct (`row`, with `TableName`) is separate from the domain
  struct; convert in the repository.
- Transactions are opened in the service with
  `orm.Tx(ctx, func(ctx context.Context) error { … })`; use the `ctx` the
  function receives. Repositories never begin or commit.
- To change the schema, add a file to the module's `migrations/`:
  `00002_add_status.sql`, in the goose format (`-- +goose Up` /
  `-- +goose Down`). Never edit a migration that has been applied anywhere.
- Migrations are applied at startup. Keep each one compatible with the
  previous version of the code.

**Configuration**

- A new setting is a field of `Config` (or of a section struct), with
  `default`, `required`, `secret` and `doc` tags, and a line in
  `.env.example`. Nothing reads `os.Getenv` outside `main.go`.
- `App.Name` is `APP__NAME`; sections are joined with a double underscore.
- Never commit `.env`; never put a real secret into `.env.example`.

**Logging**

- Take the logger from the application (`app.Logger()`), pass it through
  constructors, and log with the `…Context` methods so that the request id
  is attached: `log.InfoContext(ctx, "order.created", "order_id", id)`.
- The message is a dotted event name (`order.payment.failed`); details go
  into attributes. Never log secrets or whole request bodies.

**Tests**

- Test a module through its HTTP API with `webtest`: see
  `internal/*/handler_test.go` for the pattern.
- Assert on `errorCode`, not on the error text.
- No mocking libraries. For a unit test of a service, write a small
  in-memory fake of its `Repository` interface.
- A change is not finished until `go vet ./...`, `gofmt -l .` and
  `go test ./...` are clean.

## Recipes

**Add an endpoint**: the request, response, input and output types in
`dto.go`; the handler in `handler.go`; the logic in `service.go`; a method on `Repository` and its
implementation if it needs data; register it in `Routes`; add its errors to
`mapErr`; add a test. Check it with `gosei routes`.

**Let one module use another**: in the consumer, declare an interface with
only the methods it needs and take it in `New`; in `main.go`, pass the
provider module. Do not import the provider's package for its types — pass
plain values or types the consumer declares.

**Add a background task**: implement `Run(ctx context.Context) error` on the
module; it is started after every module's `Start` and must return when
`ctx` is cancelled.

**Add a readiness check**: implement `CheckHealth(ctx) error` on the module;
it appears in `/readyz` under the module name.
