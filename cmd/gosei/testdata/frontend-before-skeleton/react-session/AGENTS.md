# AGENTS.md

Instructions for AI coding agents working on this project. `CLAUDE.md` and
`GEMINI.md` are symlinks to this file.

`shop` is a modular monolith built with
[gosei](https://github.com/ifzenelse-team/gosei).

## Stack

The choices the project was created with; `gosei add` keeps this list
current when it adds something.

| Choice | |
|---|---|
| Kind | app — a full application |
| Database | PostgreSQL through pgx (`data`) |
| Authentication | own accounts with sessions (`auth/session`) |
| Frontend | React, flat layout |
| gRPC | no |
| Broker | none |

These are the person's decisions, not yours. When you are asked to add a
part of the stack — a database, a frontend, authentication, gRPC, a broker
— ask which variant they want (`gosei add --help` lists them) instead of
choosing one, then add it with `gosei add`, which updates this table.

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
| `modules.md` | let one module use another, add a table, or wonder where code goes |
| `events.md` | let modules react to what happens in another: events, the outbox, idempotent handlers |
| `broker.md` | announce events to other services, or react to theirs: the broker, the envelope, the inbox |
| `jobs.md` | do work outside a request: background jobs, limits, delays, schedules, the durable queue |
| `configuration.md` | add or change a setting |
| `http.md` | add a route, an error, pagination, middleware |
| `httpclient.md` | call another service over HTTP |
| `grpc.md` | serve gRPC, or call another service over gRPC |
| `cache.md` | cache a query, a computed value or the answer of another service |
| `auth.md` | sign users in, declare who may call an operation or open a page, refer to a user |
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
go vet ./... && test -z "$(gofmt -l .)" # must pass before a commit
gosei routes              # list the API operations
gosei openapi             # print the OpenAPI document
gosei gen module <name>   # add a module
gosei modules             # the modules, what each depends on, its tables
gosei modules --check     # the module boundaries (the architecture test does it too)
gosei gen migration <name> # add the next SQL migration to migrations/
gosei migrate status      # the migrations and their state
gosei db up               # start the development database (gosei dev does it too)
gosei db psql             # open psql in it
gosei db reset --yes      # delete it with its data and start an empty one
gosei users create <email> --role admin  # a user; the password is printed once
gosei users list          # the users (also: disable, enable, set-password, set-roles)
gosei build               # the frontend, then one binary that embeds it
(cd frontend && npm run check)   # type-check the frontend
```

`gosei dev` runs the database (started with Docker from `compose.yaml` when it
does not answer), the API on port 8080 and the frontend dev server on
http://localhost:5173. It keeps running until interrupted, so start it in the
background or in a separate terminal, and do not start a second one: the
port would be taken.

Database tests need `GOSEI_TEST_DATABASE_URL` and are **skipped** without it
— a green run may have tested nothing. Set it before running tests:

```sh
export GOSEI_TEST_DATABASE_URL='postgres://shop:shop@127.0.0.1:5432/shop?sslmode=disable'
```

The API is at http://127.0.0.1:8080, its documentation at `/docs`.
In development open the frontend at http://localhost:5173, not on the API
port: the API port serves pages only from a built frontend.

## Layout

```
main.go          the whole wiring: modules in dependency order
config.go        the Config struct; one section per part of the application
.env.example     every configuration variable, with comments
migrations/      the SQL migrations of the whole project, one numbered sequence
architecture_test.go  the boundaries between the modules (package archtest)
internal/<name>  a module
  module.go        the assembly: New, its name, its routes
  api.go           its contract: what other modules may use
  internal/core/   everything else, closed to other modules by the compiler
    dto.go           the HTTP API: request and response types
    handler.go       HTTP handlers, error mapping
    service.go       logic, and the interfaces it needs (Repository, …)
    repository.go    storage behind that interface
    handler_test.go  tests through the HTTP API
frontend/        the single-page application: React, Vite, TypeScript
  src/api/         the client for the backend; every request goes through it
    schema.d.ts      the types of the API, generated: never edit it
    client.ts        the client, ApiError, describeError, readiness()
    <module>.ts      the calls of a module
  src/App.*        the start page
  vite.config.ts   the dev proxy to the backend and the build output directory
internal/frontend  embeds the built frontend (dist/) into the Go binary
```

## Rules

**Modules**

- One module per directory in `internal/`. A module owns its routes, its
  logic and its data.
- The root package of a module holds only `module.go` (`New`, `Name`,
  `Routes`) and `api.go`, its contract. All other code — handlers, DTOs,
  the service, the repository — goes into `internal/<name>/internal/core/`.
- A module gets what it needs through its constructor, in `main.go`. No
  globals, no service locator, no `init()` wiring.
- **Never import another module's `internal/`** (the compiler refuses it
  anyway). To use module B from module A: declare what A may see in B's
  `api.go` — contract types and methods of B's `Module` that map from the
  service — then in A declare an interface with only the methods it uses,
  take it in A's `New`, and pass B in `main.go`. A's import of B's root
  package is the dependency; Go refuses cycles.
- Modules never call each other over HTTP.
- **Contract or event.** Call another module's contract when you need an
  answer now. When other modules must react to what happened in a module,
  and the module must not know them, publish an event (`events.md`):
  - an event is a value type with a stable `EventName()`
    (`"orders.created"`, a fact in the past tense) in the `api.go` of the
    module that publishes it. It carries IDs and the data subscribers need,
    and only ever gains fields; never change its name;
  - the publisher takes an `events.Publisher` in `New` and publishes in the
    transaction of its change (`db.Tx`, `orm.Tx`), so that the event is stored with
    the change or not at all;
  - a subscriber implements `Subscribe(s *events.Subscriptions)` and
    registers its handlers with `events.On`. It imports the publisher's root
    package, never the other way round;
  - **handlers must be idempotent**: an event may be delivered more than
    once. Store `events.DeliveryFrom(ctx).ID` with the effect, under a
    unique key;
  - a handler's work is its own transaction. **Never publish from inside
    another module's transaction.**
- **Event or job.** An event says what happened, and the subscribers
  decide what to do. Work that must be done outside the request — slow,
  retried, limited, at a time or on a schedule — is a job (`jobs.md`): it
  says what to do, and one handler does it. **Never do slow work in a
  request** (sending mail, calling a slow service, going through many
  rows): enqueue a job and answer.
  - a job is a value type with a stable `JobName()` (`"campaigns.send"`),
    declared by the module that executes it — in its `api.go` when other
    modules enqueue it. It carries IDs and only ever gains fields;
  - that module implements `Jobs(r *jobs.Registry)`: `jobs.On` registers
    the handler, with `jobs.Rate` and `jobs.Concurrency` for the limits of
    what it calls, and `jobs.Every` its schedules;
  - whoever asks takes a `jobs.Enqueuer` in `New` and enqueues in the
    transaction of its change; `jobs.Unique` for work that must not be
    asked for twice, `jobs.Group` to report progress (`jobs.Tracker`);
  - **job handlers must be idempotent** too: a job may run more than
    once. Store `jobs.InfoFrom(ctx).ID` with the effect, under a unique key.
- **Events between services** (`broker.md`), with a broker in `main.go`:
  - an event leaves the application only when `main.go` lists it in
    `outbox.WithBroker`. Its name, its JSON and the envelope are a
    contract with services you do not deploy: it only gains fields; any
    other change is a new event name;
  - to react to another service's event, declare the event in the
    module's `internal/core` (its name and the fields you read) and
    subscribe with `events.OnExternal`, never `events.On`; never import
    the other service's packages;
  - these handlers are idempotent like any other, by
    `events.DeliveryFrom(ctx).ID`.
- Registration order in `main.go` is dependency order: the database first,
  then the modules others depend on, the HTTP server last.
- Add a module with `gosei gen module <name>` rather than by copying a
  directory: it also registers the module in `main.go`.
- A flat module (code next to `module.go`, no `internal/core`) predates
  this layout; to move one, follow "Moving a flat module" in `modules.md`.
- Run `go test ./...`: `architecture_test.go` checks these rules.
  `gosei modules --check` prints what breaks them.

**Layers inside a module**

- `api.go` is the contract with other modules: plain types and methods of
  `Module`, mapped from the service. Expose only what another module uses;
  never a type of `internal/core` (no aliases of them either).
- `internal/core/dto.go` is the HTTP API: request bodies
  (`Create…Request`), responses (`…Response`), the input and output structs
  of the operations, and the conversions from domain types (`toResponse`).
  The OpenAPI document is generated from it.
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
- Invalid input that no tag can express (a format with a business meaning,
  "at least one of", a rule across fields) is
  `web.Invalid(web.FieldError("body.slug", message, value), …)`: 422
  `invalid_argument` with `errors[]`, the same answer as a failed tag.
  Never give invalid input a code of your own; a code of your own is for
  refusing a valid request (`web.Conflict("no_changes", …)`).
- Declare the codes an operation answers with where it is registered:
  `web.ErrorCodes(http.StatusNotFound, core.CodeNotFound)` after the
  function that sets its ID. Keep each code as a constant next to
  `mapErr`. Invalid input and internal errors are declared by the
  framework; a code that is returned but not declared is missing from the
  types of every client.
- Lists take `web.PageQuery` and return `web.Page[T]`.
- A module from `gosei gen module` is a complete resource: list (newest
  first), get, create, update (`PATCH`, partial: an absent member is left as
  it is; one without any member is 409 `no_changes`) and delete (soft, 204).
  Its key is a `uuid.UUID`: a string of format `uuid` in the API, checked
  by the framework (a malformed one is 422 at `path.id`) — no `format` tag
  needed. Keep new operations of a module in that style.
- A slice in a DTO is never `null`: a required list refuses `null`, and a
  nil slice in a response is sent as `[]`. Tag a member `nullable:"true"`
  only when `null` means something.
- A query parameter the operation does not declare is refused (422 at
  `query.<name>`): add a `query` field for every parameter a client may
  send.
- Call other services only through the framework's client
  (`httpclient.md`): one `httpclient.New("<service>", cfg.<Service>)` per
  service in `main.go`, registered with `app.Use` and passed to the
  modules that call it, each of which declares an interface with what it
  uses. Never `http.DefaultClient`, `http.Get` or an `http.Client` of your
  own: they forward no request ID and have no timeout. Test the calls
  against `httpclienttest.New(t)`.
- Cache only through the framework's cache (`cache.md`): one store in
  `main.go`, a `cache.Of[T](store, "<module>", ttl)` view per module built
  in its constructor, `GetOrLoad` to read. Never a map with a mutex of
  your own. The database stays the source of truth: never cache what must
  be exact (a balance, stock, a permission checked for a write), never
  fill the cache inside a transaction, and delete what a write changes
  with `db.AfterCommit` (`orm.AfterCommit` with GORM) — never before the
  commit. Every entry has a time to live. Never cache per-user data under
  a key that lacks the user, and never put a secret in a key or a value.
- **Access** (`auth.md`). Every operation and every page declares who may
  call it, where it is registered, next to its error codes: `web.Public()`,
  `web.SignedIn()` or `web.Role("admin")` (any of the roles). One that
  declares nothing is for signed-in users — never rely on that: declare it.
  The framework checks it before the handler and answers 401
  `unauthenticated` / 403 `forbidden` itself.
- Who is calling comes from the context: `auth.From(ctx)` or
  `auth.Require(ctx)` / `auth.RequireRole(ctx, "admin")` in the service.
  Never read the session cookie or any header to find the user yourself.
- Refer to a user by `auth.Identity.UserID`, a UUID, in a `uuid` column.
  A table may have a foreign key to `gosei_auth_users (id)` (RESTRICT or
  NO ACTION only); never query a `gosei_*` table: get users through the
  accounts module (`userAccounts.User(ctx, id)`), passed to your module.
- Never store, log or return a password, a session ID or a token, and
  never put one into an error or an event.
- Event handlers and jobs run as the system: `auth.From` is empty there.
  Take the user from the event (`logger.UserID(ctx)` is for logs only).
- Tests act as a user without signing in: `webtest.Auth()` among the
  modules, then `c.As(userID, "role")`; check refusals with
  `RequireUnauthenticated()` and `RequireForbidden()`.

**Data**

- Every query goes through `db.Conn(ctx)`. It returns the transaction the
  context carries when one is running, and the pool otherwise.
- Always pass query values as arguments (`$1`, `$2`); never build SQL by
  concatenating input.
- Transactions are opened in the service with
  `db.Tx(ctx, func(ctx context.Context) error { … })`; use the `ctx` the
  function receives. Repositories never begin or commit.
- The migrations of every module are in `migrations/` at the root, one
  sequence for the whole project: `00001_create_orders.sql`,
  `00002_add_status_to_orders.sql`, … in the goose format (`-- +goose Up` /
  `-- +goose Down`). To change the schema, run
  `gosei gen migration <name>`: it creates the next numbered file with an
  empty skeleton and prints its path. `gosei gen module` adds the migration
  of a new module's table the same way.
- **Never edit a migration that has been applied anywhere.** Add a new one.
- **Keys and soft delete.** A table of a generated module has
  `id uuid PRIMARY KEY DEFAULT gen_random_uuid()`, `created_at`,
  `updated_at` and `deleted_at`. A delete sets `deleted_at`; every query
  considers live rows only (`WHERE … deleted_at IS NULL` in every statement). A column
  that must be unique gets a partial unique index,
  `CREATE UNIQUE INDEX … WHERE deleted_at IS NULL`, and the repository
  turns its refusal into an error of the service (409). Lists are ordered
  `created_at DESC, id DESC`. A module generated before (integer keys, no
  `deleted_at`) keeps its kind; do not convert it unless asked.
- **A table belongs to the module it is named after**: `orders` or
  `orders_<anything>`. A migration changes the tables of one module. Name
  every new table so; a table of no module fails the architecture test.
- A module reads and writes only its own tables: no query and no join on
  another module's table. It keeps the ID of another module's row and gets
  its data through that module's contract.
- **A foreign key to another module's table** is allowed only when this
  module depends on that one (imports its root package), and only with
  `ON DELETE RESTRICT` / `NO ACTION` (or no action at all) — never
  `CASCADE`, `SET NULL` or `SET DEFAULT`. Foreign keys inside a module are
  free.
- A transaction stays inside one module. When another module must react to the
  change, publish an event in the transaction (`events.md`).
- Two files with the same number — two branches each added one — stop the
  application at startup. Renumber the newer one to the next free number.
- Migrations are applied at startup. Keep each one compatible with the
  previous version of the code.

**Frontend**

- The frontend talks to the backend only through `frontend/src/api/`, with
  relative paths (`/v1/…`). Never hard-code a host or a port: in development
  the Vite dev server proxies those paths to the backend, in production the
  backend serves the built frontend itself — one origin either way, no CORS.
- A new API path prefix (say `/v2`) must be added to the proxy list in
  `frontend/vite.config.ts`, or requests to it reach the dev server instead
  of the backend.
- Errors of the backend arrive as `ApiError` carrying a `Problem`. Branch on
  `problem.errorCode`, show `describeError(e)`; do not parse the text.
- The types of requests and responses come from the backend:
  `frontend/src/api/schema.d.ts` is generated from the OpenAPI document,
  which is generated from the `dto.go` of the modules
  (`internal/<name>/internal/core/dto.go`). Never write a request
  or response type by hand — derive it from the schema
  (`MethodResponse<typeof client, 'get', '/v1/orders/{id}'>`, or
  `components['schemas'][…]`) — and never edit `schema.d.ts`.
- After changing a `dto.go`, regenerate the types: `gosei dev` does it on
  every rebuild, `gosei gen api` does it by hand. Commit `schema.d.ts` with
  the change. Then run `npm run check` in `frontend/`: what the change broke
  in the frontend shows up there, and a frontend that does not type-check
  is not finished.
- The calls of a module are in `frontend/src/api/<module>.ts`, made with
  `client` and `unwrap` from `client.ts`. `gosei gen module` writes the file
  for a new module.
- CI runs `gosei gen api --check`: it fails when `schema.d.ts` is not what
  the backend produces.
- `internal/frontend/dist` is build output: never edit it and never commit
  it (only its `.gitkeep` is tracked). `frontend/go.mod` exists only to keep
  the Go tools out of `node_modules`; leave it alone.
- Client-side routes work in production without extra setup: a page
  navigation to a path that is not a file gets `index.html`. API paths and
  missing assets still answer 404.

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
  `internal/*/internal/core/handler_test.go` for the pattern.
- Assert on `errorCode`, not on the error text.
- No mocking libraries. For a unit test of a service, write a small
  in-memory fake of its `Repository` interface.
- A change is not finished until `go vet ./...` and `go test ./...` pass
  and `gofmt -l .` lists nothing: it succeeds even when it lists files.
  `gofmt -w .` formats them.

## Recipes

**Add an endpoint**: in `internal/<name>/internal/core/`: the request,
response, input and output types in `dto.go`; the handler, a method of
`Handler`, in `handler.go`; the logic in `service.go`; a method on
`Repository` and its implementation if it needs data. Register it in
`Routes` in `module.go`; add its errors to `mapErr`; add a test. Check it
with `gosei routes`.

**Let module A use module B**: in `internal/b/api.go`, declare what A needs
— a plain type and a method of `Module` that maps from the service (give
`Module` the service in `New`). In A's `internal/core/`, declare an
interface with only that method, keep it in the service and take it in A's
`New`; in `main.go`, create B first and pass it to A. Last, in A's
`module.go`, assert that B satisfies the interface:
`var _ core.B = (*b.Module)(nil)`. It checks the interface where it is
declared, and its import of B's root package is what declares the
dependency — the only import of B when the methods of the interface name no
type of B; without it the architecture test refuses a foreign key from A's
tables to B's. A test of A passes a stub of the interface. See `modules.md`
for the full example.

**Let other modules react to module B**: declare the event in
`internal/b/api.go` (a type and its `EventName`); take an
`events.Publisher` in B's `New` and publish in the transaction of the
change. In `main.go`, create the publisher — `outbox.New(db, cfg.Events)`
with a database, `events.NewBus(cfg.Events)` without — pass it to B, and
register it after the modules and before the HTTP server (`app.Use(bus)`);
add `Events outbox.Config` to `Config`. In each reacting module, implement
`Subscribe` and an idempotent handler, and test it with `eventstest`.
`gosei events status` shows the deliveries. See `events.md`.

**Do work in the background**: declare the job in the module that executes
it and register an idempotent handler in its `Jobs` method; take a
`jobs.Enqueuer` in the `New` of whoever asks and enqueue in the
transaction of the change. In `main.go`, create the queue —
`jobqueue.New(db, cfg.Jobs)` with a database, `jobs.NewRunner(cfg.Jobs)`
without — pass it on, and register it after the modules and before the
HTTP server (`app.Use(queue)`); add `Jobs jobqueue.Config` to `Config`.
Test with `jobstest`. `gosei jobs status` shows the queue. See `jobs.md`.

**Add a background task**: implement `Run(ctx context.Context) error` on the
module; it is started after every module's `Start` and must return when
`ctx` is cancelled.

**Add a readiness check**: implement `CheckHealth(ctx) error` on the module;
it appears in `/readyz` under the module name.

<!-- gosei:generated format=1 kind=app sha256=5ce17b2f5d9b4bbb7078784d3a7b1da8ce2c01938002facfdd6512b81cc74a04 — gosei add regenerates this file while it is unchanged; once edited, it is left alone -->
