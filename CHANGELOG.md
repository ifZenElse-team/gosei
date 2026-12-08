# Changelog

All modules of the repository are released together, under one version.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
versions follow [Semantic Versioning](https://semver.org/). Before v1.0 a
minor version may change the API.

## [Unreleased]

### Added

- gRPC next to the HTTP API, in the new module
  `github.com/ifzenelse-team/gosei/rpc` (package `rpc`): `rpc.New(cfg)`
  serves the services of modules implementing `rpc.ServiceProvider` on a
  port of its own (`GRPC__PORT`, message size limits, keep-alive
  enforcement), with the interceptors of the HTTP server in its order —
  request and trace IDs from `x-request-id`/`traceparent`, the access log
  `grpc.request.completed`, metrics on the `/metrics` of the web server,
  recovery — and graceful stop within the shutdown timeout. Errors of
  `web` (and of `problem`) are answered by a fixed table (`rpc.CodeFor`)
  with the errorCode in a `google.rpc.ErrorInfo`, field errors in a
  `BadRequest` and the request ID in a `RequestInfo`; unknown errors are
  `INTERNAL` without their text. The standard health service follows the
  `gosei.HealthChecker`s; reflection behind `GRPC__REFLECTION`; the
  command `grpc-methods`. `rpc.NewClient(name, cfg)` calls another
  service: TLS unless `INSECURE`, the IDs forwarded, a default deadline,
  a record per call, no retries; `rpc.Problem(err)` turns its status back
  into the error model. `rpctest.New` runs an application with the server
  in a test; `rpctest.NewFake` is a scripted fake of a remote service.
- Package `problem` in the core: the error model as a transport reads it
  (`problem.Details`, `problem.Carrier`), which `*web.Problem` implements,
  and constructors for a service without the web module.
  `logger.ValidRequestID`.
- `gosei new --grpc` (a step of the wizard, default no; `--grpc-port`),
  `gosei add grpc`, `gosei gen module <name> --grpc` (a `.proto` of the
  module's operations in `proto/<name>/v1` and a handler over the same
  service), `gosei gen proto [--check]` (buf, with the plugins as tools
  of the project's `go.mod`), `gosei grpc-methods`; `gosei dev` names the
  gRPC address in its banner. The `AGENTS.md` of a project lists
  `grpc.md`, and has the rules for gRPC in a project that serves it.

- `web.Invalid(fieldErrors…)` and `web.FieldError(location, message,
  value)`: invalid input found in code — a rule the tags cannot express —
  answered exactly like a failed tag: 422 `invalid_argument`, detail
  `validation failed` and `errors[]` with each location, message and value,
  from an operation and from a plain route. `web.CodeInvalidArgument` is
  its code.
- `web.ErrorCodes(status, codes…)`: an operation declares, where it is
  registered, the problems it answers with at a status. The OpenAPI
  document gets a response per status whose `Problem` has `errorCode`
  restricted to the declared codes, which `openapi-typescript` turns into a
  union. Every operation also documents what the framework answers: 422
  `invalid_argument` (with parameters or a body) and 500 `internal_error`;
  `default` stays. It panics on a status that is not 4xx/5xx, on a code
  that is not lower snake_case and on 422 with a code other than
  `invalid_argument`.
- Generated modules keep their error code as a constant
  (`core.CodeNotFound`) and declare it on the get operation; the
  `schema.d.ts` of a new project has the responses 404, 422 and 500. The
  `AGENTS.md` of a project says how to report invalid input and declare
  codes; `gosei add` brings the one of a v0.5.0 project up to date.
- Package `httpclient` (core): the client of another service.
  `httpclient.New(name, cfg)` is a gosei module embedding a standard
  `*http.Client` whose calls forward `X-Request-Id` and a W3C `traceparent`
  from the context — of a request or of an event handler —, name the
  application in `User-Agent`, are logged per attempt
  (`http.client.completed`, `http.client.failed`: method, host, path
  without the query, status, latency, attempt), have a total timeout
  (`TIMEOUT`, `10s`), are retried only when safe (`MAX_ATTEMPTS`, `3`:
  idempotent methods or an `Idempotency-Key` on a broken connection, 502,
  503, 504 and 429 with `Retry-After`, never past the deadline; any method
  when no connection could be opened) and follow no redirect.
  `NewJSONRequest` and `DoJSON` send and decode JSON, a non-2xx answer
  being a `*httpclient.StatusError`. `httpclienttest.New(t)` is a fake of
  the service for tests: scripted answers, recorded requests, `Wait` for
  calls made in the background. The `AGENTS.md` of a project says to call
  other services through it only; guide page `docs/httpclient.md`.
- `logger.HeaderRequestID` and `logger.HeaderTraceparent`, the headers
  that carry the IDs between services (`web.HeaderRequestID` is
  `logger.HeaderRequestID`), and `logger.Traceparent`,
  `logger.TraceIDFromTraceparent`, `logger.ValidTraceID` for W3C trace
  context.
- The server takes the trace ID of a valid W3C `traceparent` of a request
  into its context (`trace_id` in its log records).

### Changed

- `gosei dev` names the addresses of the API and the database the
  application logged (`web.listening`, `db.connected`) instead of reading
  `WEB__*` and `DATABASE__*` from `.env`: the block names where the
  application really listens. The log of the application is held back
  until it listens, and follows the block.
- `gosei new --git` commits the generated project as `Initial commit`, under
  the `user.name` and `user.email` git is configured with. Without them
  there is no commit and a note says how to make it.
- The web middleware runs in the order request id, access log, metrics,
  recovery; the access log answers an error a handler returns itself.

### Fixed

- Module names have one rule: lower-case letters and digits, starting with
  a letter, no underscores — an underscore would make the owner of a table
  ambiguous (`order_lines`: module `order_lines`, or a table of `order`?).
  `archtest` reports a module named otherwise (rule `module-name`), the
  message of `gosei gen module` says why, and `docs/modules.md` no longer
  explains ownership with a module name the CLI refuses.
- `gosei gen module` with an entity of several words wrote a camelCase
  error code (`--entity FormType` → `formType_not_found`); codes are lower
  snake_case: `form_type_not_found`. Comments and messages of the module
  write the entity as words (`no such form type`).
- `web.Page`: the schema of `items` in the OpenAPI document allowed
  `null` (a generated type was `T[] | null`); it is an array, and a page
  without items is sent as `"items": []` also when it was built without
  `NewPage`. The `schema.d.ts` of a new project and the calls of a
  generated module follow.
- `web`: a missing required member — also one `dependentRequired` asks
  for — is reported in `errors[]` at its own location (`body.slug`)
  without a value, like a wrong value of the same member; it was at the
  object that lacks it (`body`), with the object as the value.
- `web`: a `*web.Problem` returned from a plain route kept only its status,
  code and detail; its `errors[]` reach the client now.

- `web`: a path parameter reaches an operation percent-decoded (`a%20b` is
  `"a b"`), as with Huma's other adapters; it was handed over as sent.
  Routes are still matched before decoding, so `%2F` cannot reach another
  route, and a malformed escape is answered with 400 `bad_request`.
- The access log reported `bytes=0` for every response written by the error
  handler — a problem, an error page, the 500 of a panic. It reports the
  size of the body the client gets.
- The access log no longer reads a streamed body to learn its size, which
  held the stream back until it ended; it reports its `Content-Length`, or
  `-1`.
- A panic in a handler was not counted in `http_requests_total` and
  `http_request_duration_seconds`; it is counted as the 500 it is answered
  with.
- `config.Load` reported the problem of a section embedded in another one —
  `data.Config` with settings next to it — twice: its `Validate` ran once
  for the section and again, promoted, for the struct embedding it.
- The docs of `web.WithMiddleware` and of the probes: the middleware does
  not run for `GET`/`HEAD` of `/healthz`, `/readyz`, `/metrics`, but does
  for other methods on those paths.
- `docs/data.md` said every migration runs in a transaction; one marked
  `-- +goose NO TRANSACTION` does not (`CREATE INDEX CONCURRENTLY`), and
  the page says what that means when it fails.


## [v0.5.0] — 2026-12-03

### Added

- `data.WithMigrations(fsys)`: the migrations of the project, one numbered
  sequence for all its modules, recorded in `gosei_migrations` and applied
  at startup before those of `data.Migrator` modules, under the same
  advisory lock. `data.New` takes options. Two migration files with the
  same number stop the startup and `migrate status`, naming both files and
  the number to give the newer one. `migrate down` without a module rolls
  back the project's last migration.
- `datatest.DB(t, migrations)` (a database module for webtest) and
  `datatest.NewWithMigrations(t, migrations, modules...)` (a started
  database): a test database with the project's migrations applied.
- `gosei gen migration <name>` creates the next numbered migration in
  `migrations/` with an empty goose skeleton and prints its path.
- Module boundaries. `archtest` (core module, standard library only)
  checks the boundaries between the modules of a project from its sources:
  every table belongs to the module it is named after (`orders`,
  `orders_<anything>`, the longest module name wins); a foreign key from
  one module's table to another's is allowed only when the first module
  depends on the second (imports its root package) and only with
  `RESTRICT` / `NO ACTION`; no module imports anything of another but its
  root package; no module's queries (Go string constants, sqlc `.sql`
  files, GORM `TableName`) name another module's table. Migrations are read
  in order, up parts only, following drops and renames; what the check
  cannot read is reported as `cannot-tell`. `archtest:allow <reason>` on
  the line accepts a finding. `archtest.Verify(t, dir)` for a test,
  `archtest.Describe(dir)` for the data.
- `gosei modules` lists the modules of a project — shape, dependencies,
  tables — and `gosei modules --check` lists the violations of their
  boundaries and fails on any; `--json` prints the description. It runs the
  `archtest` of the gosei version the project requires.
- The guide page "Modules and their boundaries" (`docs/modules.md`): the
  shape of a module, its contract, one module using another, the rules
  for tables and foreign keys and why, the architecture check, and how to
  move a flat module.
- Events between modules (package `events`, core, standard library only).
  An event is a value type with a stable `EventName()` in the contract of
  the module that publishes it; a module that reacts implements
  `events.Subscriber` and registers typed handlers with `events.On`; a
  handler finds the event ID, the attempt and the subscription in
  `events.DeliveryFrom(ctx)`. A module subscribing twice to one event, or
  to a pointer type, fails the start. `events.Bus` is the in-process
  publisher: asynchronous, at most once, bounded concurrency, `Stop` waits
  for the handlers up to the shutdown deadline.
- `outbox.New(db, cfg)` (package `data/outbox`): the transactional outbox.
  `Publish` writes the event and one delivery per subscriber in the
  transaction the context carries — of `db.Tx` or of gormdb's `Tx` — or in
  one of its own; a relay delivers at least once, claiming deliveries with
  `FOR UPDATE SKIP LOCKED` and a lease, woken by `LISTEN/NOTIFY`; a failing
  subscriber is retried with exponential backoff and parked as failed after
  `EVENTS__MAX_ATTEMPTS`, without affecting the others; delivered rows are
  deleted after `EVENTS__RETENTION`. Its tables (`gosei_outbox_events`,
  `gosei_outbox_deliveries`) ship with it as `data.Migrator` migrations.
  The `events` command of the application binary — `events status`,
  `events retry [subscriber|module]` — and `gosei events` in the CLI.
  `Outbox.Wait` lets a test wait until everything is delivered.
- `events/eventstest`: `Recorder`, a publisher that records what it is
  given, `Published[E]`, and `Deliver`/`DeliverMessage`, which run a
  subscriber's handler synchronously.
- `data.DB.TxExecutor` and `WithTxExecutor`: the transaction a context
  carries, for code writing on behalf of its caller (the outbox); gormdb's
  `Tx` provides one. `data.DB.Connected` runs a function with the pool
  open, for commands.
- Generated projects: `AGENTS.md` and `README.md` describe when to call a
  contract and when to publish an event, and the rules for events;
  projects generated before keep their documents. The guide has a page on
  events, and "Modules and their boundaries" a three-module example in
  which `orders` publishes `orders.Created` and `notifications` reacts.

### Changed

- A generated module has a contract and a closed part:
  `internal/<name>/module.go` (`New`, `Name`, `Routes`) and `api.go` (the
  contract with other modules, empty until one needs it) in the root
  package; `dto.go`, `handler.go`, `service.go`, `repository.go`,
  `pages.go` and the tests in `internal/<name>/internal/core`, which the Go
  compiler closes to every other module. The templates of the pages stay
  in `internal/<name>/templates/`. `gosei new` and `gosei gen module`
  generate this shape (also in a project with flat modules, which keep
  working as they are), and every new project has `architecture_test.go`.
  `gosei add` finds the files of a module in either shape; the README.md
  and AGENTS.md of a project generated before keep describing flat modules
  when they are regenerated.
- `web` names the OpenAPI schemas of a package in the closed part of a
  module (`…/internal/orders/internal/core`) after the module (`orders`),
  so the schemas keep their names when a module is moved to the new shape.
- Generated projects keep their migrations in one directory, `migrations/`
  at the root, embedded by `migrations/migrations.go` and handed to the
  database in `main.go`: `gosei new` and `gosei add db` write it,
  `gosei gen module` adds the migration of a new module's table as the next
  number. Generated modules no longer implement `data.Migrator`; their
  tests use `datatest.DB(t, migrations.Files())`. `data.Migrator` stays,
  for reusable modules that ship their own tables. Projects generated by
  v0.4.0 and before keep working unchanged, and `gosei gen module` keeps
  generating modules with their own migrations there; "Moving to one
  migrations directory" in `docs/data.md` describes how to move one,
  including the bookkeeping of databases that already ran the migrations.

### Fixed

- A page or a plain route that returned `web.NotFound(…)` and the like, or
  an error carrying a status the way Huma's do, was answered with its
  status but recorded as 500 — at ERROR level in the access log and with
  `status="500"` in `http_requests_total`. The response, the access log
  and the metrics now take the status from one place, so a 4xx is logged
  as info. A handler error wrapping `context.Canceled` is answered, logged
  and counted as 499 (`client_closed_request`); the response said 500.
- The `AGENTS.md` of a generated project gave `go vet ./... && gofmt -l .`
  as the check before a commit, which succeeds while `gofmt -l` lists
  unformatted files. It is now `go vet ./... && test -z "$(gofmt -l .)"`.
  `gosei add` brings the `AGENTS.md` of an existing project, still as
  generated, up to it.

## [v0.4.0] — 2026-12-02

### Added

- The JavaScript frontends take the types of the API from the backend.
  `frontend/src/api/schema.d.ts` is generated with openapi-typescript from
  the OpenAPI document and committed; the calls are made with openapi-fetch,
  typed by it. `gosei gen api` regenerates the file, writing it only when it
  changes; `gosei gen api --check` fails when it is out of date, for CI.
  `gosei dev` regenerates it after every build of the application,
  `gosei gen module` and `gosei add frontend` after they change the project.
  A new project starts with the file the generator would write.
- Feature-Sliced Design as a layout of the React, Vue and Svelte frontends:
  `gosei new --fsd` (and a question in the wizard), `gosei add frontend
  react --fsd` (and a question in interactive `gosei add`). The start page
  is split into the layers `app`, `pages`, `features`, `entities` and
  `shared`, each slice with a public API, `index.ts`, and imports between
  layers through the `@/` alias of `src/`. The project carries Steiger, the
  linter of the methodology: `npm run lint:fsd`. In such a frontend the API
  client and the generated types are in `src/shared/api/`, where
  `gosei gen api` and `gosei dev` find them, and `gosei gen module` writes
  the calls of a module as an entity slice, `src/entities/<entity>/`. The
  generated `README.md` and `AGENTS.md` describe the layout the project
  has. The flat layout stays the default and is unchanged.
- The OpenAPI document always describes the error body: the reusable
  response `#/components/responses/Problem` refers to the `Problem` schema,
  also when no operation is registered.

- Server-rendered pages. `web/view` is a view engine on `html/template`:
  templates are owned by modules, rendered inside the layout of the
  application, or one block at a time for htmx (`"orders/index#list"`);
  static files are served with content-versioned URLs; a browser sees an
  error as a page. `web.WithViews` gives the engine to the server.
- `gosei new --frontend templates` (and a choice in the wizard): a site
  module with the layout, the start page and htmx, and pages for the first
  module. `gosei gen module` generates pages in such a project;
  `gosei add frontend templates` adds them to an existing one.
- `gosei dev` restarts the application when a template, a static file or a
  migration is saved, and the page in the browser reloads itself.
- Astro as a frontend: `gosei new --frontend astro` (and a choice in the
  wizard), `gosei add frontend astro`. A static site with a page per route
  in `frontend/`, developed with `astro dev` behind `gosei dev` and embedded
  into the binary by `gosei build`.
- `web.WithFrontend` serves a multi-page static build: `/about` and
  `/about/` get `about/index.html`, and a page navigation to a path that is
  not a page gets the build's `404.html` with status 404. A build without
  `404.html` is served as a single-page application, as before. Files under
  `_astro/` are cached like those under `assets/`.

### Changed

- The hand-written `frontend/src/api.ts` of the JavaScript frontends is
  replaced by `frontend/src/api/`: the generated `schema.d.ts`, `client.ts`
  (the client, `ApiError`, `describeError`, `readiness()`) and a file of
  calls per module.
- Modules generated by `gosei gen module` give their operations IDs and
  summaries of their own (`orders-list`, `orders-get`, `orders-create`)
  instead of the ones Huma derives from the path.
- The React frontend uses TypeScript 6, as the others do: openapi-typescript
  needs the JavaScript compiler API, which TypeScript 7 does not have.

### Fixed

- A value taken from a request — a form field, a path or query parameter,
  also in a typed operation — could change after the handler returned,
  because it pointed into a buffer Fiber reuses for the next request. The
  server now runs Fiber in its immutable mode.
- A plain handler that returned `web.NotFound(…)` and the like was answered
  with status 500; the status and the code of the problem are now used.

## [v0.3.0] — 2026-12-02

### Added

- `gosei add`: a frontend or a database for a project created without one.
  Without arguments it looks at the project and offers what it lacks;
  `gosei add frontend react|vue|svelte` and `gosei add db pgx|gorm` add one
  thing directly. Existing code is extended, never rewritten.

- `gosei dev` says where everything is once it is up — the frontend, the
  API and its documentation, the database — and what to do next, before the
  log takes over. The address of the frontend is read from its dev server.
- A browser opening the API address of a project whose frontend is not
  built yet gets a page saying so and where the frontend is, instead of a
  bare 404.

- `gosei list`: the projects created on this machine. `gosei remove`: delete
  a project and its development database, after a confirmation.

### Fixed

- A new project could inherit the development database of a deleted project
  with the same name: Docker Compose named both after the directory. Every
  project now has a Compose project name of its own, and `gosei new` offers
  to delete a database an earlier project of the same name left behind.
- Generated projects no longer depend on the deprecated `fiber/v2`: the
  Fiber v3 adapter of Huma lives in `gosei/web`, so the package that bundles
  the adapters of both versions is not imported.
- The start page of a generated frontend says where the items of the demo
  are stored according to the module it calls, not to the project.

## [v0.2.0] — 2026-12-02

### Added

- Frontend templates: `gosei new --frontend react|vue|svelte` (and a step in
  the wizard) adds a Vite + TypeScript application in `frontend/`. Its start
  page shows the gosei logo next to the framework's, the state of the API
  and of the database, and calls the API of the first module.
- `web.WithFrontend`: the HTTP server serves a built single-page application
  embedded into the binary, with a fallback to `index.html` for client-side
  routes.
- `gosei dev` starts the database of the project (`docker compose up
  --detach --wait`) when it does not answer, and runs the dev server of the
  frontend next to the application.
- `gosei db up | down | reset | psql | status`.
- `gosei build`: the frontend, then one binary that embeds it.
- A draft logo, `docs/assets/logo.svg`.

### Fixed

- `gosei new` could fail with "module … found, but does not contain
  package" in the first minutes after a release. The framework modules are
  now required by name instead of through `go get`.

## [v0.1.1] — 2026-12-02

### Changed

- `gosei new`: the interactive mode is one continuous flow. Answers stay on
  screen, the suggested module path follows the directory, the database port
  is asked only with a database, the last step offers to change the answers,
  and the creation of the project reports its steps instead of printing the
  output of `go mod tidy`. Non-interactive runs report the same steps as
  plain text.

### Fixed

- `gosei new` requires the framework modules at the version of the CLI
  instead of leaving the choice to the module proxy, whose idea of "latest"
  lags behind a release.

## [v0.1.0] — 2026-12-02

The first release.

### Added

- **Core** (`github.com/ifzenelse-team/gosei`, standard library only)
  - `gosei.App` and modules with the `Init` / `Start` / `Run` / `Stop`
    lifecycle, hooks, `Find` for extension points, panics turned into errors.
  - `gosei.HealthChecker` and commands of the application binary
    (`gosei.CommandProvider`, `App.Execute`).
  - `config`: typed configuration from the environment and `.env` files.
  - `logger`: `slog` with correlation fields from the context and masking of
    secrets.
  - `goseitest`: an application for the duration of a test.
- **web** (`…/gosei/web`): HTTP on Fiber v3 and Huma v2 — typed operations,
  OpenAPI 3.1, RFC 9457 errors with `errorCode` and `requestId`, pagination,
  request id, access log, recovery, Prometheus metrics, probes, the
  `openapi` and `routes` commands, `webtest`.
- **data** (`…/gosei/data`): PostgreSQL on pgx v5 — connection pool,
  per-module goose migrations applied at startup under an advisory lock,
  transactions carried in the context, a sqlc-compatible `Conn`, the
  `migrate` command, `datatest`.
- **gormdb** (`…/gosei/data/gormdb`): GORM on the same pool.
- **CLI** (`…/gosei/cmd/gosei`): `gosei new` with a step-by-step wizard,
  `gosei gen module`, `gosei dev`, `gosei routes`, `gosei openapi`,
  `gosei migrate`.
- The guide in `docs/` and `AGENTS.md` for AI agents, in the repository and
  in every generated project.

[Unreleased]: https://github.com/ifZenElse-team/gosei/compare/v0.5.0...HEAD
[v0.5.0]: https://github.com/ifZenElse-team/gosei/compare/v0.4.0...v0.5.0
[v0.4.0]: https://github.com/ifZenElse-team/gosei/compare/v0.3.0...v0.4.0
[v0.3.0]: https://github.com/ifZenElse-team/gosei/compare/v0.2.0...v0.3.0
[v0.2.0]: https://github.com/ifZenElse-team/gosei/compare/v0.1.1...v0.2.0
[v0.1.1]: https://github.com/ifZenElse-team/gosei/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/ifZenElse-team/gosei/releases/tag/v0.1.0
