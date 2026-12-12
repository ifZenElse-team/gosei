# AGENTS.md

Instructions for AI coding agents working **on gosei itself**. `CLAUDE.md`
and `GEMINI.md` are symlinks to this file. For an application built with
gosei, read the `AGENTS.md` of that application instead.

## What this is

gosei is a Go framework for modular monoliths: an application is composed of
modules that share one process, one lifecycle and one configuration. The
user-facing documentation is in [`docs/`](docs/README.md); read the page of
the part you are about to change.

## Layout

The repository holds several Go modules, tied together by `go.work`.

| Directory | Go module | Depends on |
|-----------|-----------|-----------|
| `.` (`gosei.go`, `command.go`, `config/`, `logger/`, `events/`, `httpclient/`, `cache/`, `jobs/`, `problem/`, `auth/`, `auth/gateway/`, `auth/servicekey/`, `idempotency/`, `sign/`, `goseitest/`, `archtest/`) | `github.com/ifzenelse-team/gosei` | **standard library only** |
| `web/` (+ `web/webtest`, `web/view`) | `…/gosei/web` | Fiber v3, Huma v2, Prometheus client |
| `rpc/` (+ `rpc/rpctest`) | `…/gosei/rpc` | grpc-go, protobuf, Prometheus client (tests: `web`) |
| `data/` (+ `data/datatest`, `data/outbox`, `data/jobqueue`, `data/idemstore`) | `…/gosei/data` | pgx v5, goose v3 |
| `data/gormdb/` | `…/gosei/data/gormdb` | GORM |
| `cache/redis/` | `…/gosei/cache/redis` | go-redis v9 |
| `events/nats/` | `…/gosei/events/nats` | nats.go (its `jetstream` package) |
| `auth/session/` | `…/gosei/auth/session` | core, web, data; `golang.org/x/crypto` (argon2id) |
| `integration/` | `…/gosei/integration`, tests only, never released | all of the above |
| `cmd/gosei/` | `…/gosei/cmd/gosei` | Cobra, huh, fsnotify |

- `cmd/gosei/templates/` — templates of generated projects, modules and
  frontends (`text/template` with `<% %>` delimiters, because `{{ }}` and
  `[[ ]]` collide with Go code). `templates/frontend/common` is shared by
  every JavaScript frontend (the API client, `errors.ts`, styles, logo,
  `go.mod` stub); `templates/frontend/vite` is what the single-page
  applications share: the Vite set-up and the framework-neutral part of
  the skeleton (`src/api/query.ts`, `queryClient.ts`, `paging.ts`,
  `access.ts` and their `*.test.ts`); `react`, `vue`, `svelte` and `astro`
  hold what differs — for the first three the entry point, `routes.ts`,
  the router, the shell, `Pager`, the start page, `NotFoundPage`,
  `SignInPage`. `templates/frontend/module` is the module of the API of one
  module (`src/api/<name>.ts`: its type, queries, mutations) and
  `templates/frontend/module-<framework>` its page (list, form, delete
  button, page), written for the first module and by `gosei gen module`;
  `PageRoute` (`skeleton.go`) is its line of `routes.ts`, which
  `gosei gen module` inserts above `// gosei:pages`. `MODULE` in a file name
  is the module as a title (`OrdersPage`).
  A single-page frontend has two layouts. The flat one is the files above.
  The Feature-Sliced Design one (`--fsd`, `.FSD` in templates) takes the
  same files to the places of its layers (`fsdPath` in `scaffold.go`,
  `fsdModulePath` in `skeleton.go`: `src/api/` → `src/shared/api/`, the
  entry point, the router and `routes.ts` (with Svelte's `routes.test.ts`)
  → `src/app/`, `Shell` →
  `widgets/shell/ui/`, `Pager` → `shared/ui/`, `src/pages/XPage.*` →
  `pages/x/ui/`, the parts of a module's page → its entity and the
  features `<entity>/save`, `<entity>/delete`, grouped by entity), and adds the public APIs of
  the slices from `templates/frontend/fsd/common` and `fsd/module`. The
  layout of a project is never stored: `frontendFSD` reads it from which
  `client.ts` exists. In file names, `SLICE` is the entity slice
  (`order-line`) and `ENTITY` the entity (`OrderLine`).
  A frontend generated before the skeleton has none of it; the CLI tells
  it by the missing `query.ts` (`frontendSkeleton`) and never converts it:
  `gosei gen module` writes there the plain calls of `templates/frontend/calls`
  (which Astro uses too) with `templates/frontend/legacy/entity`, and
  `gosei add auth session` the account block of `templates/frontend/legacy`.
  Never edit `templates/frontend/legacy/` or `calls/` but for such a
  project. Its shape is a state of the project, like `.ModuleContracts`:
  `.NoSkeleton` (read by `inspectProject`; `.Skeleton` is a Vite frontend
  without it), and the live project documents describe such a frontend as
  it is — a refreshed `README.md`/`AGENTS.md` never describes a router the
  project does not have.
  **The framework's files of a frontend** — `frameworkFiles` in
  `cmd/gosei/frontendfiles.go`, the one list: the API client, the query
  layer, errors, paging, access, session, the router with the guards,
  their tests, and `shared/api/index.ts` of the FSD layout — end with the
  marker of the files of shipping in a `//` comment (`stampSource`, put on
  in `renderFrontendFiles`), only in a frontend with the skeleton.
  `refreshDocs` and `gosei docs` keep them like the documents
  (`keptFiles`, `examineFrameworkFile`), rendered from the state
  `inspectProject` reads; a missing one is written. A file the project
  changes by design (`routes.ts`, the shell, the pages, the entry point,
  the styles) never joins the list. To change a framework's file, change
  its template — every project whose file is unchanged gets it with its
  next `gosei docs` — and, when it needs a newer library, the range in the
  `package.json` templates (`librariesBehind` tells the projects; it never
  edits their `package.json`). The files written before the marker, by
  v0.6.0, are recognised by `released-skeleton.sha256`: the hashes of
  every rendering of that release, written by `go test -run
  TestReleasedSkeletonTable -args -released-cli v0.6.0=<binary of that
  release>`. It is frozen like `templates/legacy`: a later release's files
  carry their marker, so it never grows for one; only a file that joins
  `frameworkFiles` adds the renderings of the releases that wrote it
  (run the test with each). `testdata/v0.6.0-svelte-fsd` is a project
  v0.6.0 generated (`gosei new shop --frontend svelte --fsd --db pgx --auth
  session --first-module orders --no-install --no-tidy --git=false --yes`,
  `.env`, `.gitignore` files and the symlinks left out): never regenerate
  it.
  `isJSFrontend` (`.JSFrontend` in templates) gates everything a frontend
  in `frontend/` brings — embedding, `.gitignore`, `npm install`, the dev
  server, `gosei build`; `usesVite` (`.Vite`) what only Vite brings.
  `templates/site` is the shell of a site with server-rendered pages; its
  `.html` files are Go templates of the *generated project* (`{{ }}`), which
  is exactly why the generator uses other delimiters. **The templates of a
  site are one directory at the root of the project, `templates/`, as in
  Symfony** (the owner's decision, 2026-12-13): `templates/templates.go`
  embeds it (`//go:embed *`; Go embeds only below the embedding package,
  as `migrations/migrations.go` does), with `layout.html`, `home.html`,
  `error.html`, `partials/`, the pages of the accounts in `auth/`
  (`sessionPages`) and each module's in `templates/<module>/`, which
  belongs to it as its tables do (`archtest`, rule `foreign-template`).
  `internal/site` keeps the Go code of the shell — the start page,
  `site.Views`, which builds the engine with
  `view.New(cfg, templates.Files(), view.WithStatic(static))` — and
  `static/`, which is served by URL, not named by a template, so it did not
  move. The layout of v0.8.0 and before — the shell's templates in
  `internal/site/templates` with `static/`, each module's in its own
  `templates/` handed over by `Templates()` (`view.TemplateProvider`) — is
  read, never converted, never written for a new site: `rootTemplates`
  (`templates/templates.go` exists, `.RootTemplates`) tells the two
  apart like `projectMigrations` does the migrations; in the earlier one
  `gosei gen module` embeds the page in the module (`generateModule`
  renames the module's `templates/` to `templates/<module>` only in the new
  one), `gosei add auth session` writes next to the shell's templates
  (`sessionPagePath`), and the documents describe what the project has.
  `web/view` tells them apart by where `layout.html` is, and
  `auth/session` finds its pages as `auth/<name>` or `<name>`
  (`Module.template`). Its `layout.html` is
  the same for every project: what differs by the choices (sign-in,
  sign-out) it asks at run time with `user` and `can`, so that
  `gosei add auth session` needs no edit of it. A file named `dot_x`
  is written as `.x`: files starting with a dot are not embedded.
  A project with a database has two layouts of migrations. The current one
  (`.ProjectMigrations`) keeps them in `migrations/` at the root, one
  sequence, embedded by `templates/project/migrations/migrations.go` and
  handed to `data.WithMigrations` in `main.go`. The one of v0.4.0 and
  before (`.OwnMigrations`) has every module carry its own
  `migrations/` and implement `data.Migrator`. The layout is never stored:
  `projectMigrations` (`cmd/gosei/migrations.go`) reads it from `main.go`
  and the directory, and refuses a project that has half of each.
- `cmd/gosei/templates/module` is a module of the current shape: **one
  package**, `internal/<name>` — `module.go` (the assembly), `api.go` (the
  contract, which starts as comments only), `dto.go`, `handler.go`,
  `pages.go`, `service.go`, `repository.go`, `migrations/` in the old
  layout of migrations, and the tests, package `<name>_test`, which build
  the module by its `New`. What only the module uses is unexported —
  `handler`, `service`, `repository` and their constructors, the errors
  (`errNotFound`), the inputs and outputs of the operations (`listInput`),
  `changes`, the domain model — so that the compiler keeps other modules
  out of it; what must be exported for another reason is the bodies of
  `dto.go`, whose type names are the schema names of OpenAPI. The domain
  model is `.Model`: the entity unexported (`order`), or `<entity>Model`
  where that name is taken in the package (`modelName`,
  `takenInAModule`: a keyword or predeclared identifier, an import, a
  declaration or a variable of the templates — a new name in a module
  template goes there too). `Module` and `New` are refused as entities.
  **The boundary is `api.go`**: outside the module's directory only what
  `api.go` declares may be used — and, to assemble it, what `module.go`
  declares — which `archtest` enforces (rule `contract`, below) instead of
  the compiler. The errors of the service carry their answer
  (`problem.NotFound("order_not_found", …)`): the handlers return them as
  they are, `module.go` declares them per operation with `web.Errors`, and
  the tests assert the codes as clients see them, literally — one
  declaration of each code, no `mapErr`. The events a module publishes
  are declared in its `api.go` (they are contract); its subscriptions —
  `Subscribe` and the handlers of others' events — go into `events.go`,
  its jobs into `jobs.go` (unexported when no other module enqueues them;
  `docs/modules.md` shows both). The page of a module (`pages.go`) is
  built on the inputs of its operations — the form on `createInput` with
  `view.Submit`, the list on `listInput` with `web.Bind` — so that it has
  no rule of its own; its test (`pages_test.go`) starts the module with
  `start` of `handler_test.go`. Its template is
  `templates/module/templates/index.html.tmpl`, written to
  `templates/<module>/index.html` of the project (above).
  **Earlier shapes are read, never converted, never written.** gosei
  v0.5.0 to v0.8.0 generated modules with a closed part: `module.go` and
  `api.go` in the root package, everything else in
  `internal/<name>/internal/core` (exported `Handler`, `Service`,
  `NewRepository`, tests in `core_test`), the contract naming the closed
  part's events by an alias (`type Created = core.Created`, which
  `archtest` reads as the module's event). v0.4.0 and before generated
  flat modules without `api.go`. The CLI never stores the shape and reads
  it per module — `moduleFile` in `add.go` finds `dto.go`,
  `repository.go`, `pages.go` in `internal/core/` or at the root, where a
  module of one package and a flat one keep them alike; `closedModules`
  tells whether a project has a closed part, for the documents
  (`.ClosedModules`: they describe the closed part next to the current
  shape while one is left). `gosei gen module` writes the current shape
  next to either.
  `templates/baremodule` is what a module starts as — `gosei gen module`
  and `gosei new --first-module` without `--resource`: `module.go`, an
  empty `api.go`, an empty `service`, no test (`TestTheApplicationStarts`
  starts it). `templates/module` is the resource of `--resource`.
  `templates/pipelinemodule` is the module of `gosei gen module
  --pipeline`: jobs, the table of their items and its migration into the
  project's `migrations/` (`writeModuleMigration` takes the template
  directory), a repository per storage, no routes; its contract
  (`Process`, `Item`, `Submit`, the states, `ErrNotFound`) is in `api.go`.
  Its tests run in `TestPipelineModulePassesItsTests` with every storage.
  `.ModuleContracts` in the project templates is the shape of the
  project's `README.md` and `AGENTS.md`: every new project has it; a
  project of flat modules does not, which `inspectProject` reads from the
  absence of `architecture_test.go` (`TestDocumentsOfFlatModulesAreKept`,
  and the v0.4.0 fixtures). `web` names the schemas of a package after
  the module (`schemaName`): `internal/orders` and
  `internal/orders/internal/core` alike give `Orders…`, so the OpenAPI
  document, and `schema.d.ts.tmpl`, did not change when the closed part
  came nor when it went — a change to the module templates must keep the
  document of a generated project byte for byte (`go run . openapi`
  before and after, and `gosei gen api --check`). The registry of schemas
  is Huma's behind `schemaRegistry` (`web/nullable.go`), which checks the
  types of an operation before Huma builds their schemas, so that a
  member Huma would panic on (`nullable:"true"` on a struct) is an error
  of the start that names it.
  A generated resource is complete — list (newest first, the ID
  breaking ties), get, create, update (`PATCH`, partial, 409 `no_changes`)
  and delete (soft, 204) — with a UUID key the storage generates and
  `deleted_at`. The three repositories of `repository.go.tmpl` (memory,
  pgx, gorm — the last on `gormdb.Model`), one concrete `Repository` type
  each (a project has one storage: no interface), must behave identically: the
  generated tests run against each of them in the end-to-end tests, and
  the in-memory one hands out copies. Modules generated by v0.5.0 and
  before have `int64` keys, no soft delete and lists oldest first; the CLI
  never converts them and generates the new kind next to them.
  `demoModule` gives a frontend added later the API and the page of a
  module of the new kind only (it looks for `ID uuid.UUID` in `dto.go`),
  because they assume it.
- **What a new project carries** is what a developer keeps: no module
  unless `--first-module` names one (the default is none), that one bare
  unless `--resource` (`firstResource`: only a resource reaches the
  frontend's templates as `.FirstModule`), and a start page with the name
  of the application — no logos, no panels of modules, no health card, no
  demo to delete. Comments in generated code only where the code would
  surprise: the guide teaches, not every file. The view engine of a site
  is built in `site.Views` (`templates/site`), which `main.go` and the page
  tests of a module call; `.SiteViews` (read by `siteViews`) keeps
  `view.New(view.Config{}, site.Files())` in the page tests of a site
  generated before it, and `rendersPages` knows a `main.go` by either. `main.go` assembles the
  application in `assemble(app, cfg)`, which `main_test.go` (`run(t)`,
  `TestTheApplicationStarts`) runs on a database of the test; the edits of
  `gosei add` put what starts the assembly at the top of `assemble`
  (`addToAssembly`), or after `gosei.New` in a project generated before it,
  and `gosei add db` gives `run` its database (`testDatabase`). Whether a
  project has it is read (`assembled`: `func assemble` in `main.go` and a
  `main_test.go`), never stored, as `.Assembled` in the templates.
- `archtest/` (core module) is the architecture check of a project: the
  modules and their shapes (`Single`: one package with `api.go`;
  `Closed`: a closed part; `Flat`: neither), their dependencies (imports),
  the uses of their contracts, the tables of the migrations and
  their foreign keys, the tables named in queries, the pages of another
  module's directory of templates named in `Render`/`Fragment`
  (`templateRefs`, string constants only), the order in which
  `main.go` registers the modules (`readRegistrations`: the arguments of
  `Use`) and the order of the migrations (a key to a table created later,
  `foreignKey.before`). It reads SQL with a
  small recogniser (`archtest/sql.go`), not a parser: what it cannot follow
  in a migration is reported as `cannot-tell`, what it cannot follow in a
  query is ignored — a false alarm is worse than a miss. The rule
  `contract` (`archtest/contract.go`) is the boundary between modules
  now that the compiler does not hold it: every Go file outside the
  directory of a module with an `api.go` (other modules, their tests,
  `main.go`, any other package) may use a name of that module's root
  package — package-level, a method, a field, reached by name, through an
  embedded field, or as the method satisfying an interface a value of the
  module is converted to — only when it is declared in its `api.go` or
  `module.go`. It is the one part of `archtest` that reads types: the
  packages of the project from their sources with `go/types`, their
  imports from the export data of `go list -export -deps -test` (run only
  when some file outside a module imports one with an `api.go`), errors
  tolerated, so that what does not resolve is not judged. What it cannot
  see is listed in `docs/modules.md` ("What it does not see"); keep that
  list true when the check changes. Its test projects are txtar-like
  archives in `archtest/testdata`; `contracts.txt` uses the standard
  library only, so that it builds. `archtest/cmd/archtest`
  prints the analysis; `gosei modules` runs it with
  `go run github.com/ifzenelse-team/gosei/archtest/cmd/archtest` in the
  project, because the CLI must not import the core module (below). The
  text it prints and the JSON of `archtest.Project` are therefore read by
  CLIs of other versions: add to them, do not rename or remove (the shape
  `single` was added; `closed` and `flat` keep their meaning). Generated
  projects run the check in `architecture_test.go`.
  `TestTwoModules` (`cmd/gosei`) builds the example of `docs/modules.md`
  from its code blocks (`<!-- file: … -->`, `<!-- excerpt: … -->`) in two
  steps — two modules, then events, a third module and its job after the
  line `<!-- example: events -->` — runs the tests of the generated
  project (those through the outbox and the queue of jobs included) and
  breaks it six ways — a key that cascades, a key against the dependency,
  a query of another module's table, an import of a package of another
  module other than its own, an import cycle, and uses past a contract
  (an HTTP DTO, an exported repository, a method reaching the service);
  keep the guide and the test in step.
- `events/` (core) is the model of events and the in-process bus;
  `data/outbox` is the transactional outbox, which uses the core's
  `events.Collect` and `Subscription.Deliver`, so both publishers dispatch
  alike. The outbox owns its tables through its own migrations
  (`data.Migrator`, `data/outbox/migrations`); never put them into a
  project's `migrations/`. A change to its tables is a new migration
  there, compatible with the relays of the previous version still running.
  gormdb hands its transaction to the outbox with `data.DB.WithTxExecutor`.
  Events cross the process through `events.Broker` (core: the interface,
  `events.Envelope` — the CloudEvents wire format, a contract with services
  in other languages: add attributes, never rename or remove one —,
  `events.MemoryBroker` and `eventstest.RunBrokerTests`, the behaviour
  every broker must have, run by the tests of each; a change of behaviour
  goes there, once). The outbox is the only user of a broker
  (`data/outbox/broker.go`): the relay of public events is a delivery
  `broker:<event>` published by one relay at a time in order, the inbox
  stores received events in the outbox's own tables. `events/nats` is the
  adapter of NATS JetStream; another broker is another module next to it
  (`docs/broker.md`, "Another broker"). The names of the ID attributes of
  the envelope are in `logger`, next to the headers.
  The contract of the public events (`events/contract.go`) is a JSON
  Schema derived from the Go types by a small reflection of the rules of
  `encoding/json` — stdlib only, not Huma's registry, so that the outbox
  writes it without `web`. `events.Contract` is what `events contract`
  of the outbox writes to `events.json`; `events.CompareContracts` the
  rule of a breaking change, which `--write` refuses; `CheckContract`
  the check of a consumer (`eventstest.CheckContract`). The schema of a
  type is the file consumers commit: a change of `schemaOf` changes their
  files, so keep its output stable. The handler of an external event
  requires what its type requires (`absent`), and an undecodable payload
  is `events.ErrUndecodable`, which the relay parks at once.
- **The documents of a project** (`README.md`, `AGENTS.md`) start with its
  stack and end with a marker (`cmd/gosei/stamp.go`): an HTML comment
  `<!-- gosei:generated format=2 kind=… sha256=… -->` whose hash covers the
  text above it but the project's region (the lines between
  `<!-- gosei:project … -->` and `<!-- /gosei:project -->`, which the
  templates end with and `examineDoc` carries over, `carryRegion`), CRLF
  and whitespace at the end forgiven; `format=1`, the whole text, is still
  read, and the files of shipping are written in it. `refreshDocs`
  regenerates a document only while its marker matches; an edited one, or
  one without its marker, is the user's. `gosei docs` puts what it writes
  next to such a file, in `<name>.gosei` (`offerDoc` in `docs.go`), only
  when the file has a marker and what gosei writes differs from the hash
  the marker records (`hasNews`) — or with `--offer` —, and never rewrites
  a side file with the same content. The marker also records the kind
  of the project (`projectKind`), the one choice the code does not show;
  it only grows — a new field goes after `sha256`, a change to what the
  hash covers is a new format. **New text goes into
  `templates/project` directly, behind no flag**: every project whose
  document still matches gets it with its next `gosei add`.
  Documents written before the marker are recognised by
  `templates/legacy/` — a frozen copy of the two templates as they were
  when the marker came, with the flags that reproduce every earlier
  rendering (`.Events`, `.GofmtList` of v0.4.0, `.PreErrorCodes` of
  v0.5.0, `.ModuleContracts` false for flat modules) — rendered from the
  state of the project before the change; on a match they come out in the
  current form with the marker. Never edit `templates/legacy`, and never
  use those flags outside it (`.ModuleContracts`, the shape, stays in the
  live templates).
- `jobs/` (core) is the model of jobs, the cron parser and the in-memory
  runner; `data/jobqueue` is the durable queue, which uses the core's
  `jobs.Collect` and `Kind.Run`, so both run handlers alike. It owns its
  tables like the outbox (`data/jobqueue/migrations`, recorded in
  `gosei_migrations_jobs`); a change to them is a new migration there,
  compatible with the workers of the previous version still running. What
  the outbox and the queue share — the wake-up signal, the `LISTEN` loop —
  is in `data/internal/relay`. The web module serves the statistics of
  the modules implementing `events.Monitored` and `jobs.Monitored` (the
  outbox, the queue) as metrics (`web/queues.go`), read from their tables
  on scrape, labelled by subscriber and kind only, so that the series stay
  bounded. Both read time through a `jobs.Clock`, so that tests of delays, limits and schedules move a `jobstest.Clock`
  instead of sleeping; never call `time.Now` for a due time, a lease or a
  rate window there. `BenchmarkThroughput` (`data/jobqueue`) measures the
  queue; `docs/jobs.md` quotes its numbers — measure again when the
  queue's statements change, and `BenchmarkSteerAGroupOf100000Jobs` when
  those of groups change (it prints the plan of the claim).
  What groups and dynamic schedules do is written once, in
  `jobstest.RunGroupTests` and `RunScheduleTests`, which the tests of the
  runner and of the queue both run — a change of behaviour goes there.
  In the queue, steering a group changes its row in `gosei_jobs_groups`
  only, never the rows of its jobs: the claim honours the state of the
  group and locks the row of the group of every job it takes
  (`FOR SHARE SKIP LOCKED`), so that a pause waits for the claims under
  way; whatever moves jobs of a group to a final state, or seals it, takes
  the advisory lock of the group and asks `endGroups` in a statement of
  its own (`data/jobqueue/groups.go`). Keep both when you touch the claim,
  the record of outcomes or a new way to finish a job.
- `httpclient/` (core) is the client of another service, a gosei module
  embedding an `*http.Client`; `httpclient/httpclienttest` the fake of a
  service for tests. The headers that carry the IDs between services
  (`logger.HeaderRequestID`, `logger.HeaderTraceparent`) are declared in
  `logger`, which both the server of `web` (reading them) and the client
  (writing them) use: never spell them anew in either.
- `problem/` (core) is the one error model: `problem.Details` (status,
  errorCode, detail, field errors) behind the interface `problem.Carrier`,
  the constructors, and the table of the codes derived from a status
  (`problem.CodeFor`, which `web` uses). `*web.Problem` implements the
  interface (`web/problemdetails.go`); web's constructors build on
  `problem.New` and return a `*Problem`, which applications inspect. The
  HTTP server answers any `problem.Carrier` with its status — `problemFor`
  for plain routes, the `huma.NewError` hook for operations, `ErrorCode` —
  and the gRPC server of `rpc` reads nothing else, so `rpc` does not
  import `web`.
- `rpc/` is the gRPC server (a module, `ServiceProvider`), its
  interceptors in the order of web's middleware, the status table
  (`CodeFor`, `StatusOf`), the health service, and the client
  (`NewClient`); `rpc/rpctest` runs a server in a test and fakes a remote
  service. It takes the metric registry of the HTTP server through the
  optional interface `MetricsRegisterer` (`Registerer()`), found with
  `gosei.Find` in `Start`. Its tests use `web` (the `/metrics`, the chain
  of an HTTP request into a gRPC call), so `web` is in its `go.mod`.
  The client (`NewClient`) wraps every unary call in one interceptor:
  the IDs and the key in the metadata, one deadline for every attempt
  (`ClientConfig.Timeout`), the retries of the methods of `Retry` on
  `UNAVAILABLE` only, a log record per attempt, the metrics
  (`clientmetrics.go`, registered like the server's), and its error
  wrapped in `callError` — a gRPC status and a `problem.Carrier`
  (`CallProblem`, the table of what a remote answer is to the caller's
  client). `WithDialOptions` go after the client's own options.
  In the CLI, `templates/grpc` (buf.yaml, buf.gen.yaml) is what a project
  with gRPC gets, `templates/grpcmodule` what `gosei gen module --grpc`
  adds to a module, rendered at the root of the project; the shared
  project templates carry the server behind `.GRPC`.
- `cache/` (core) is the cache: the `Store` interface, the typed view
  `cache.Of[T]` with `GetOrLoad`, the counting view `cache.CounterOf`
  (`Store.Increment`, which the rate limits of `web` count with), the
  `Monitor` (statistics, logging, skipping a failed store) and the
  in-memory store; `cache/cachetest` the
  clock, the failing store and `RunStoreTests`, the behaviour every store
  must have, which the tests of both stores run — a change of behaviour
  goes there, once. `cache/redis` is the store on Redis. The web module
  serves the statistics of every module implementing `cache.Monitored` as
  metrics (`web/cache.go`), the way it finds readiness checks; the core
  has no Prometheus dependency.
- `idempotency/` (core) is the store behind `web.Idempotent`: the
  interface `Store` (`Once`), the in-memory store and
  `idempotencytest.RunStoreTests`, the behaviour of every store (a change
  of behaviour goes there, once). `web/idempotency.go` finds a store
  among the modules (`gosei.Find`), as rate limits find the cache, and
  runs the handler of the operation inside `Once` through the `around`
  hook of the Huma adapter (`huma_fiber.go`); `data/idemstore` is the
  store on PostgreSQL, which owns `gosei_idempotency` through its own
  migrations and runs the handler in a transaction of `data.DB.Tx` (or
  the `Tx` of `WithTx`, GORM's), writing through `TxExecutor` so that
  both kinds of transaction work.
- `integration/` is a Go module of tests that run several modules of the
  repository together (web, data, the cache stores, two services through
  NATS). It is in
  `go.work` and `MODULES`, not in `DIRS` of the release script: it is
  never released.
- `auth/` (core) is the identity of a request and `auth.Authenticator`;
  `web/access.go` enforces the access of operations and plain routes
  (`web.Public`, `SignedIn`, `Role`), documents it in OpenAPI and refuses
  cross-site requests where a cookie authenticates; `auth/gateway` (core)
  and `auth/session` (its own Go module) are the two ways of signing in.
  `docs/auth.md` is their guide.
  `web.Allowed` (`web/views.go`, `can` and `nav` of the templates) answers
  from the rules recorded where routes are registered — `recordRoute` in
  `guardedRouter.handlers` and in `operationGuard`: a new way to register
  a route records its rule there too. It decides what a page shows, never
  what a route lets through. Every route a module registers goes
  through `guardedRouter` (`web.Router.Fiber()`), every operation through
  `operationGuard` in the Huma adapter, before its input is read. This is
  security-sensitive code; the rules a change must keep, each with its
  test (`web/access_test.go`, `web/gateway_test.go`,
  `auth/gateway/gateway_test.go`, `auth/session/*_test.go`):
  - an operation or route that declares no access requires a signed-in
    user as soon as the application has an authenticator, and nothing
    changes without one (`TestAccessOfOperations`,
    `TestWithoutAuthenticatorsNothingChanges`);
  - access is checked before the input is validated
    (`TestAccessIsCheckedBeforeTheInput`); the probes never reach the
    authenticators; the frontend, `/static` and the docs are public;
  - an authenticator's refusal or failure is never anonymity; two users in
    one request are refused (`TestAuthenticatorsInOrder`);
  - the gateway does not start without trusted networks or a secret (its
    `Start` refuses; its commands run), and refuses identity headers from
    anywhere else; with a role map, a user has only the roles the map
    gives (`TestRoleMap`);
  - only the SHA-256 of a session ID or a token is stored; no password,
    hash, session ID or token reaches a response, a log record, an error or
    an event (`TestNoSecretLeaves`); sign-in answers alike, with the same
    work, for an unknown user, a wrong password and a disabled user;
  - the session cookie is `Secure` with the `__Host-` prefix except with
    `AUTH__LOCAL_HTTP` on a plain-HTTP request to localhost
    (`TestCookieAttributes`); unsafe cross-site requests are refused where
    a cookie authenticates, not where a header does;
  - a lockout never exceeds `AUTH__MAX_LOCKOUT` (`TestTheWaitGrowsAndEnds`);
    the sign-in has a rate limit by address before the password check
    (`TestSignInIsRateLimited`);
  - the account flows (`auth/session/flows.go`) are off unless the
    configuration switches them on, and a flow that is off has no route,
    page or line in OpenAPI (`TestTheFlowsAreOffByDefault`); one that sends
    links does not start without `AUTH__BASE_URL` and a sender or
    `AUTH__LOG_LINKS` (`TestAFlowThatSendsLinksNeedsAnAddressAndASender`),
    and a link starts with `AUTH__BASE_URL`, never with the `Host` of a
    request;
  - the token of a link is single-use, expiring, stored only as SHA-256,
    bound to its purpose, and dies when the password changes, the user is
    disabled or another link of its purpose is sent (`TestPasswordReset`,
    `TestInvitation`, `TestSignUpAndVerification`); the purposes `auth.*`
    are refused by `IssueToken`/`RedeemToken`
    (`TestTheFlowsOwnTheirTokenPurposes`); an account of the sign-up
    signs in only once its address is verified, and a second sign-up
    never changes its password (`TestSignUpAndVerification`); an
    invitation grants any role when the administrator invites, as
    creating a user does, and only the roles the inviter has when another
    user is signed in in the context of `Invite`
    (`TestTheAdministratorInvitesWithAnyRole`);
  - the role that administers users (`AUTH__ADMIN_ROLE`) is never taken
    from its last enabled holder, nor is that user disabled — API,
    `gosei users` and the methods alike, decided under a lock of the rows
    of the administrators (`TestTheLastAdministratorStays`,
    `TestTwoAdministratorsCannotDemoteEachOtherAtOnce`);
  - the public operations of the flows answer alike, with the same work,
    for a new, a pending, an existing and a disabled address
    (`TestThePublicFlowsAnswerAlikeWithTheSameWork`) and have rate limits
    by address before the work (`TestTheNewPublicEndpointsAreRateLimited`);
    a link goes to the sender and nowhere else — to the log only with
    `AUTH__LOG_LINKS` (`TestNoSecretOfTheFlowsLeaves`,
    `TestLinksAreLoggedOnlyWithLogLinks`); a page opened by a link is sent
    with `Referrer-Policy: no-referrer` and redirects only to fixed paths
    of the site (`TestThePagesOfTheFlows`);
  - the gRPC server (`rpc/auth.go`) resolves the identity with the same
    authenticators and the same rules, enforces the access declared per
    method (`Registrar.With`, `rpc.Method`) with the same default, and never
    checks health or reflection (`rpc/auth_test.go`); `auth.Error` is a
    `problem.Carrier`, so both transports answer it from one place.
  - the client address (`web/clientip.go`) comes from forwarding headers
    only with `WEB__TRUST_PROXY`, only from a peer in
    `WEB__TRUSTED_PROXIES` when that is set, read from the right of
    `X-Forwarded-For`, and never from what is not an address
    (`TestTheClientAddressCannotBeSpoofed`); a rate limit by IP cannot be
    escaped with those headers
    (`TestARateLimitByIPCannotBeEscapedWithForwardingHeaders`);
  - a rate limit (`web/ratelimit.go`) is checked before the access, the
    signature and the input (`TestTheLimitIsCheckedBeforeTheInputAndTheAccess`)
    and a failing store fails open to the memory of the instance, never to
    no limit and never to a 500 (`TestAFailingStoreDoesNotTakeTheAPIDown`);
    `web.OnRefusal` of a plain route only answers a refusal of its guard
    (the page of a form again); the handlers of the route never run after
    it (`TestARefusedFormIsAPage`);
  - an answer kept for `web.Idempotent` (`web/idempotency.go`) is keyed
    by the operation, the caller (user ID, or client address when
    anonymous) and the key, hashed, so that no caller gets the answer of
    another (`TestAKeyBelongsToItsCaller`); it is checked after the
    access, never instead of it; only a 2xx answer is kept, and with
    `idemstore` it commits with the effect or not at all
    (`TestTheAnswerIsRecordedWithTheEffect`,
    `TestAnIdempotentOperationOnPostgreSQL`); no cookie is kept;
  - `auth/servicekey`: a service key is compared in constant time against
    every key, an unknown one is refused and never anonymous, no key
    reaches a log record, an error or a response, a malformed one is
    refused without being quoted, and the authenticator does not start
    without a key (`TestNoKeyLeaves`, `TestItDoesNotStartWithoutAKey`,
    `TestAServiceCallsWithItsKey`); `httpclient` sends its key to the
    host of its base URL only (`TestTheKeyGoesToItsServiceOnly`);
  - the gRPC client retries only the methods declared with `rpc.Retry`,
    on `UNAVAILABLE` only, never past the deadline
    (`TestClientRetriesOnlyTheMethodsDeclaredSafe`); the problem of the
    error of a call never carries the other service's message of a
    failure or what grpc-go says of the connection
    (`TestAHandlerReturnsTheErrorOfACall`);
  - a `web.Signed` operation (`web/signature.go`) is checked before its
    body is decoded (`TestABadSignatureIsRefusedBeforeTheBody`), its time
    window holds (`TestAReplayOutsideTheToleranceIsRefused`), MACs are
    compared with `hmac.Equal`, and the server does not start while an
    `HMAC` has no secret (`TestAWebhookWithoutASecretDoesNotStart`).
  `sign/` (core) is the signed tokens of an application; its rules —
  purpose-bound, constant-time, `ErrExpired` only for a valid token, the
  secret never in an error, a token of `Compact` never verifying as one of
  `Of` or `Issue` nor the other way round, the tokens of earlier code still
  verifying (`TestTokensOfEarlierReleasesVerify`: never change its tokens)
  — are in `sign/sign_test.go`. `auth/session`
  keeps its own tokens: they are random and stored (single use,
  revocable), which `sign` is not.
  `auth/authtest` (core) is the authenticator of tests behind
  `webtest.Auth` and `rpctest.Auth`.
  The session module owns `gosei_auth_*` through its own migrations
  (`data.BaseMigrator`: applied before the project's, so a project table may
  refer to `gosei_auth_users (id)`); a change to them is a new migration
  there, compatible with the instances of the previous version still
  running (`TestAUserOfThePreviousVersionSignsIn`). The templates of the
  pages of `session.WithPages` are the site's, `templates/auth/<name>.html`
  (`sessionPages` in `cmd/gosei/scaffold.go`, which `gosei add auth
  session` writes too, to `internal/site/templates/<name>.html` in a site
  of the earlier layout); a page the module adds needs its template there, and the account page is
  served only where the site has it, so that a site of an earlier version
  still starts. `archtest` allows exactly that reference (rule
  `framework-table`). In the templates, everything authentication adds is
  behind `.HasAuth`, `.AuthGateway` or `.AuthSession`, so a project
  without it renders as before; `projectAuth` reads the way of signing in
  from `main.go`, it is never stored. The `schema.d.ts.tmpl` of a project
  with own accounts spells out the operations of `/v1/auth` (the defines
  `authPaths`, `authOperations`), placed before or after the first module
  by the order of their paths: a change to an operation or a type of
  `auth/session` changes that template (the end-to-end test with
  `auth=session` fails on any difference).
- `cmd/gosei/templates/ship/docker` — the image of a project
  (`cmd/gosei/ship.go`, `docs/deployment.md`): the `Dockerfile` and
  `.dockerignore` every project gets. A file named `dot_x` is written as
  `.x` (`outputName`). They are generated files with the marker of the
  documents in a `#` comment (`stampComment`): `refreshDocs` and
  `gosei docs` regenerate each while it is unchanged, `gosei docs --check`
  fails on one behind. Whether a project has them is read from its files,
  never stored. The images they name are pinned in `ship.go` (see "Pinned
  versions" below). They are the same for both kinds, so `kindTemplates`
  still has nothing to render. gosei generates no pipeline of a CI and no
  manifests of a deployment — they are the work of whoever operates the
  service — and does not take them back: the ones v0.6.0 wrote
  (`.github/workflows/ci.yml`, `.gitlab-ci.yml`, `deploy/k8s/`) are the
  project's own files, which the CLI never reads, refreshes or reports
  (`TestPipelinesOfAnEarlierGoseiAreTheProjects`).
- `cmd/gosei/testdata/v0.4.0-pgx` and `v0.4.0-gorm` are projects generated
  by gosei v0.4.0. Never regenerate them with the current CLI: they are the
  proof that projects of the old layout keep working.
- `web/view` renders every template with the request: `c.Render` of a
  handler goes to `RenderRequest` (`web.RequestViews`) through the
  server's context (`serverCtx.Render`, and `Status`, which returns it so
  that `c.Status(…).Render(…)` does too). The functions of the request are
  bound to a copy of the templates of a page (`instance`), kept in a pool
  for the next request: `html/template` fixes its functions at parse time
  and cannot clone a template it has executed, so `page.parsed` is never
  executed. `web.Bind` (`web/bind.go`) reads inputs for pages with schemas
  of a registry of its own, so a type only pages read stays out of the
  OpenAPI document.
- `docs/` — the guide. `examples/` — runnable examples of the core.

## Commands

```sh
make gate       # the gate: fmt-check, test, lint (below)
make db         # start PostgreSQL for the data tests (Docker)
make redis      # start Redis for the tests of the cache store (Docker)
make nats       # start NATS with JetStream for the tests of the broker (Docker)
make test       # go test -race in every module
make lint       # golangci-lint in every module
make fmt        # gofmt -w
make fmt-check  # fail when a Go file is not gofmt-ed, naming it
```

`make test` sets `GOSEI_TEST_DATABASE_URL` to the server `make db` starts.
The end-to-end test of gRPC (`TestNewProjectWithGRPCPassesItsTests`) also
needs `buf` on the `PATH` and skips without it:
`go install github.com/bufbuild/buf/cmd/buf@v1.76.0`. The protoc plugins
are not installed: generated projects run them as tools of their own
`go.mod`. `grpcurl` (`go install
github.com/fullstorydev/grpcurl/cmd/grpcurl@latest`) is for trying a
server by hand.
The end-to-end test of the image (`TestTheImagesOfTheTwoKinds`) needs
Docker, `npm` and `buf`, and skips without them. It builds the image of an
app and of a service from their generated Dockerfiles, against this tree
served as a module proxy at a version made of the hash of the tree
(`frameworkVersion`, `v0.999.0-test-<hash>`: the BuildKit cache of
modules outlives a build, so a version that did not change with the
content would bring back an earlier tree), and runs them against PostgreSQL
in a container on the default bridge (no `docker compose`: it cannot
create networks everywhere); its images and containers are named
`gosei-deploy-*` and removed. It pulls the base images of Docker Hub from
`GOSEI_TEST_DOCKERHUB_MIRROR` — `mirror.gcr.io` by default, `docker.io`
for Docker Hub itself. BuildKit keeps its cache of modules and npm
packages between runs (`docker builder prune` frees it).
Without a reachable server the database tests **skip**, they do not fail —
when you touch `data/`, `data/gormdb/` or the templates, make sure they
actually ran (`go test -v` shows `SKIP`). Likewise `make test` sets
`GOSEI_TEST_REDIS_ADDRESS` to the server `make redis` starts
(`gosei-test-redis`, `127.0.0.1:56379`); without a server answering there
the Redis tests of `cache/redis` and `integration/` skip — when you touch
`cache/`, make sure they ran. And `GOSEI_TEST_NATS_URL` to the server
`make nats` starts (`gosei-test-nats`, `nats://127.0.0.1:54222`, with
`-js`); without it the NATS tests of `events/nats` and `integration/`
skip — when you touch `events/`, `data/outbox` or `events/nats`, make sure
they ran.

To work in one module: `cd web && go test ./...`.

## The gate

Before every commit:

```sh
make gate
```

It checks the formatting, then runs the tests, then the linter, and stops
at the first failure. Do not run `gofmt -l .` instead: it succeeds while
it lists unformatted files. Do not commit on a red gate, and do not
weaken a test to make it pass: a failing test is either a bug in the code or
a wrong expectation, and you must know which before changing either.

## CI

`.github/workflows/ci.yml` runs on every pull request, every push to
`main`, nightly and by hand:

- **gate** (Linux): `make gate` — all of it, the end-to-end tests of
  `cmd/gosei` and the image included — with PostgreSQL, Redis and NATS
  started from `compose.yaml` as `make db`/`redis`/`nats` do, Node.js for
  the frontends, `buf` for gRPC, Docker for the image;
- **macos**: `make test-short` and `make fmt-check` — the core, the CLI's
  own tests and every module's unit tests; the servers' tests skip there;
- **govulncheck**: every module (`make modules`); it fails on a
  vulnerability the code reaches.

Nothing publishes and no secret is used. A pull request runs what the
nightly run runs; the nightly run is there for what changes without a
commit (npm, the base images, the vulnerability database). Windows is not
run (issue #7). The first real run of a change to the workflow is on
GitHub: validate it here with `actionlint` (with `shellcheck` on the
`PATH`) and by running the commands of its jobs in their order.

**Pinned versions.** In the repository's workflow the actions are pinned
by major version, the tools by exact version (`GOLANGCI_LINT_VERSION`,
`BUF_VERSION`, `NODE_VERSION`, `GO_VERSION` as `1.27.x`); to move an
action, take the latest release of its repository (`gh api
repos/actions/checkout/releases/latest`). The generated projects get the
images of their Dockerfile, pinned in `ship.go`; to move one, take the
current tag of the image (Docker Hub, `gcr.io/distroless`), change it
everywhere it is named (`grep -rn` for the old one), and run
`TestNewWritesTheFilesOfShipping` and `TestTheImagesOfTheTwoKinds`.
`bufVersion` (`grpc.go`) is the one buf of the CLI and the CI.
Every module of the repository says `go 1.27.0`: the language its code
needs, which every dependent's `go` line must reach — never raise it for
a security fix of the standard library, which would force the toolchain
of every user (`GOTOOLCHAIN=local` on an older patch fails). The patch
release applications must be built with is the `toolchain` line of a
generated `go.mod` (`goToolchain` in `ship.go`); move it, and say so under
"Upgrading", when the changelog asks for a newer one.

## Workflow

1. Every change belongs to a GitHub issue. If there is none, create one.
2. Branch from the latest `main`: `<issue>-<short-slug>`, e.g. `1-data`.
3. One pull request per issue, with `Closes #<issue>` in the description.
4. The owner merges. Do not merge your own pull request unless told to.
5. Stage files explicitly; never commit `.env`, binaries or editor files.

Everything in the repository — code, comments, documentation, commit
messages, issues — is in English.

## Rules of the codebase

**Dependencies**

- The core module must not gain a dependency outside the standard library.
  Anything that needs one goes into its own Go module, like `web`.
- A new third-party dependency in any module needs a reason in the pull
  request.
- Modules of the repository require each other at the last released
  version and carry `replace` directives pointing into the repository, so
  that inside it they always build against each other's current code. Keep
  both. A `replace` in a dependency is ignored by whoever depends on it, so
  users are not affected. The CLI module depends on no other gosei module
  and must stay without `replace`: `go install …@version` refuses a module
  that has one. What the CLI needs of the framework it runs in the project,
  at the project's version of it (`go run . <command>`, or
  `go run github.com/ifzenelse-team/gosei/archtest/cmd/archtest` for
  `gosei modules`) — never a copy of the framework's code in the CLI.

**API design**

- A module is a value with `Name()`; behaviour comes from small optional
  interfaces (`Starter`, `RouteProvider`, `Migrator`, …). Add a capability
  as a new optional interface, not as a method on an existing one.
- A capability that modules of other layers must offer lives in the core
  (`gosei.HealthChecker`), so that offering it does not require importing a
  heavy module.
- No global state, no `init()` side effects, no `slog.SetDefault`. The one
  exception is documented in `web/problem.go`.
- Errors say what to do: name the variable, the file, the module.
  An error must never contain a secret (see the tests named
  `…DoNotLeakThePassword`).
- The zero value of a `Config` should be usable in tests.
- **Where a section checks its settings** (`docs/configuration.md`, "Where
  a setting is checked"): its `Validate` checks the shape of what is given
  — a value that is set is well-formed — and reports each problem with
  `config.Invalid(field, message)`: never a hard-coded prefix
  (`NOTIFIER__`, `CACHE__`), which is the application's choice, and never
  an example in the message — an example is an `example` tag, which the
  application can replace (`example.KEY`). An empty value is not a problem
  of the shape. Whether the settings are enough to serve (a database
  configured, a gateway trusted) is checked in `Start`, or in the command
  that uses them — never in `Init`, which every command runs. A module that
  also takes a `Config` built in code (a test) runs the same `Validate` in
  its constructor or `Init` and prefixes the module (`cache/redis: …`).
- gosei dictates its conventions: errors are RFC 9457 problems, operations
  are declared through Huma under a version prefix, configuration names
  are the framework's. It does not grow options, documentation or
  generated text for keeping another application's contract; an
  application ported to gosei follows them, and its clients change.

**Tests**

- Test behaviour through the public API of the package (`package x_test`).
- No mocking libraries and no test-only branches in production code.
  Database code is tested against a real PostgreSQL (`datatest`), HTTP code
  against a real server (`webtest`).
- A test of concurrent or timing behaviour must pass repeatedly:
  `go test -race -count=20 -run TestName`.
- Any change to `cmd/gosei/templates/` must keep the end-to-end tests green
  (`TestNewProject…` in `cmd/gosei`): they generate a project and run its
  own `go vet` and `go test`. The frontend one installs npm packages,
  type-checks and builds each framework with and without a database and a
  first module — the combinations differ in what is imported, and an unused
  import is a type error.
- The frontend templates follow what `npm create vite@latest` generates for
  the framework, and `npm create astro@latest -- --template minimal` for
  Astro (configs, versions; `astro check` adds `@astrojs/check` and
  `typescript`). When updating them, generate a fresh reference and
  compare; do not edit versions from memory. One deliberate difference:
  React stays on TypeScript 6 like the others, for `openapi-typescript`
  (below).
- `gosei dev` finds the address of a frontend dev server in its banner
  (`localURL` in `dev.go`): Vite prints `Local:   http://…`, Astro
  `┃ Local    http://…`. A new dev server needs its real banner added to
  `TestAnnouncementHoldsTheBannerUntilTheAddress`. Astro detaches its dev
  server when it detects an AI agent; `gosei dev` starts it with
  `ASTRO_DEV_BACKGROUND=0`, so when you run `astro dev` by hand as an agent,
  expect it to go to the background (`astro dev stop` ends it).
- `gosei dev` learns the addresses of the API and the database from the log
  of the application (`cmd/gosei/applog.go`), not from `.env`: the records
  `web.listening` (`address`, `docs`) and `db.connected` (`host`, `port`,
  `database`), in the JSON or text format of `logger`. CLIs of other
  versions read them: add attributes, do not rename those.
- The API types of a JavaScript frontend (`cmd/gosei/api.go`):
  `frontend/src/api/schema.d.ts` is generated by `openapi-typescript` from
  the OpenAPI document. A new project ships it from the template
  `templates/frontend/common/src/api/schema.d.ts.tmpl`, which spells out
  the generator's output for the first module (or for none) — so it
  depends on the module template (`dto.go`, the operation IDs and
  summaries in `module.go`), on the schema names of `web` (`withPackage`
  mirrors `schemaName`), on what `web` always puts into the document
  (`Problem`) and on the exact version of `openapi-typescript`.
  `TestFrontendTemplatesTypeCheckAndBuild` guards it: it runs
  `gosei gen api --check` on fresh projects, which fails on any byte of
  difference. When one of those changes, regenerate a project, compare
  its `schema.d.ts` with the template's output and update the template.
- **A change meant for the Feature-Sliced Design layout leaves the flat
  layout byte for byte as it is**: everything `.FSD` adds to a shared
  template is inside `<% if .FSD %>`.
  When you touch a shared frontend template, generate the flat projects
  before and after (every framework, with and without a first module, and
  `gosei gen module` in them) and compare the trees.
- A Feature-Sliced Design frontend must pass its own linter, Steiger
  (`npm run lint:fsd`; `steiger` and `@feature-sliced/steiger-plugin` in the
  three `package.json` templates). `TestFrontendTemplatesTypeCheckAndBuild`
  runs it on fresh projects, after `gosei gen module`, and checks that an
  import breaking the layer rule fails it. `steiger.config.ts` turns off
  `fsd/insignificant-slice` only, with the reason; do not turn off another
  rule to make a template pass — put the code where the methodology says.
  Steiger needs Node.js 22.18 or later.
- `openapi-typescript` is pinned to an exact version in the four
  `package.json` templates, because the template above is its output. To
  upgrade it: change the version in all four, run the end-to-end test,
  and fix the template where `--check` reports a difference. It needs the
  JavaScript compiler API of TypeScript 5 or 6 (TypeScript 7 has none):
  the `overrides` entry gives it the project's TypeScript, which is why
  every frontend template stays on TypeScript 6 until it supports 7.
- `web.WithFrontend` serves both shapes of a build: a single-page
  application (no `404.html`: unknown page navigations get `index.html`) and
  a multi-page site (`<path>/index.html` per page, `404.html` with status
  404). Keep both covered in `web/frontend_test.go`.
- A page of a frontend template is judged in a browser, not only by the
  type checker: run `gosei dev` in a generated project and look. The same
  goes for the server-rendered pages: check the form with JavaScript and
  without it. A change to the skeleton (routes, guards, the query layer,
  the page of a module) is driven end to end in a real browser, with
  Playwright from a directory outside the repository, for React, Vue and
  Svelte with Feature-Sliced Design and own accounts on PostgreSQL: sign in
  through the form from a guarded deep link, a field error from the
  backend, paging with the URL, edit, delete, a reload on a deep link, a
  session ended on the server, sign-out; once against the binary of
  `gosei build`. `docs/frontend.md` ("Testing") has the shape of such a
  script. Playwright is not a dependency of the templates nor of the
  repository's tests: it brings a browser of its own.
- The libraries of the skeleton — the router of each framework
  (`react-router`, `vue-router`, `sv-router`), TanStack Query
  (`@tanstack/react-query`, `vue-query`, `svelte-query`) and `vitest` — are
  in the `package.json` templates with a caret range, like the other
  dependencies. To update one: take the version `npm view <package>
  version` gives, change it in the template, run
  `TestFrontendTemplatesTypeCheckAndBuild` and the browser check above; a
  new major version is a change of the templates to read its migration
  guide for. sv-router is before 1.0: a caret range stays within the minor
  version, and it recognises a page loaded on demand by the form `() =>
  import(…)` of the function, which `routes.ts` and `PageRoute` keep.
- A page with `shell: false` in `routes.ts` is drawn outside the shell:
  React and Vue route it outside the shell's route; in Svelte
  `App.svelte` asks `withShell()`, which tells the page by the address of
  the browser (`isAt` in `routes.ts`), because sv-router sets its location
  only after the first render.
- The logic of the skeleton (`errors.ts`, `paging.ts`, `query.ts`,
  `access.ts`, and the Svelte `routes.ts`) has Vitest tests in the
  templates, which
  `TestFrontendTemplatesTypeCheckAndBuild` runs with `npm test` in every
  single-page case; a change of a rule there changes its test.
- **The old layout of migrations renders byte for byte what v0.4.0
  wrote.** Everything the current layout changes in a shared template is
  behind `.ProjectMigrations` / `.OwnMigrations`.
  `TestProjectsWhoseModulesCarryTheirMigrations` regenerates the `README.md`
  and `AGENTS.md` of the fixtures, and `TestReleasedProjectStillWorks`
  builds them and runs their tests on the current framework.
- Run the generated project's tests with every kind of storage. The
  in-memory one catches what a database hides: it was the in-memory
  repository that showed a form value changing after its request.

**Documentation — part of the change, not a follow-up**

A feature is not done until:

- `CHANGELOG.md` has a line for it under `[Unreleased]`;
- every exported identifier has a doc comment that says what it guarantees;
- the page in `docs/` describes it, with an example;
- if it changes how applications are written, the guide says so; the
  project `AGENTS.md` template (`cmd/gosei/templates/project/AGENTS.md.tmpl`)
  holds only what the guide cannot: the stack, the layout of the project,
  the commands to run before a commit, the rules a check enforces, and its
  table of guide pages, which lists every page of `docs/` (agents working on
  an application read the guide from the Go module cache, see
  `docs/README.md`). It stays well under 200 lines; a rule is added there
  only when a check enforces it;
- if it changes how gosei is developed, this file says so;
- `README.md` still tells the truth (roadmap, quick start).

Documentation states what the code does now. No plans, no history, no
"recently added".

## Releasing

All modules are released together, under one version, from one commit of
`main`. Only the owner decides to release; tags cannot be taken back — the
Go module proxy keeps a published version forever.

1. On a branch: `scripts/release.sh prepare vX.Y.Z` sets every requirement
   of one gosei module on another to that version. Move the entries of
   `[Unreleased]` in `CHANGELOG.md` under the new version. Run `make gate`.
   Open a pull request.
2. After it is merged, on an up-to-date `main`:
   `scripts/release.sh tag vX.Y.Z` creates and pushes one tag per module —
   `vX.Y.Z`, `web/vX.Y.Z`, `rpc/vX.Y.Z`, `data/vX.Y.Z`, `data/gormdb/vX.Y.Z`,
   `cache/redis/vX.Y.Z`, `events/nats/vX.Y.Z`, `auth/session/vX.Y.Z`, `cmd/gosei/vX.Y.Z`. It refuses to run off
   `main`, on a dirty tree, or when a module still requires another at a
   different version. After pushing, it asks the module proxy for every module at the new version
   and waits until each is served: a version the proxy has never been asked
   for does not exist for the first user.
3. Verify from a clean directory, without `GOSEI_LOCAL` and outside the
   workspace: `go install github.com/ifzenelse-team/gosei/cmd/gosei@vX.Y.Z`,
   then `gosei new shop --db pgx --yes` must build and pass its tests.
4. Create the GitHub release from the changelog entry.

Every user-visible change adds a line to `[Unreleased]` in `CHANGELOG.md`
in the same pull request.

## How to add things

**A new part of the framework** (say, `auth`): decide whether it needs
third-party dependencies. If so, create a directory with its own `go.mod`
(copy the `replace` block from `data/go.mod`), add it to `go.work`, to
`MODULES` in the `Makefile` and to `DIRS` in `scripts/release.sh`. Write `docs/<part>.md` and link it from
`docs/README.md` and the README.

**A new option for generated projects**: the choices of `gosei new` are
data — `newChoices` in `cmd/gosei/choices.go`, one `choice` per question
in the order of the wizard: its flag, question, values with their
meaning, default (per kind with `byKind`), the kinds that ask it and the
condition on earlier answers, whether it is part of the stack. The same
definitions register the flags and their help, drive the styled wizard and
the plain prompts, decide which choices apply (`asked`) for the defaulted
note and `--explicit`, and are printed by `gosei new --choices [--json]`.
So a new option is: the field in `newOptions` and `templateData`, a
`choice` in `newChoices`, a check of impossible combinations in
`createProject` (and not offering them in the wizard: a value's `when`),
the template changes, and tests for the flag path, the wizard path and the
end-to-end build. `TestChoicesListEveryStepAndFlag` fails on a question or
a flag of `new` outside `newChoices`. The JSON of `--choices` is read by
agents: add fields, never rename or remove one. A choice itself, or a
value of one, may go when gosei stops offering it — an owner's decision,
said under "Upgrading" in the changelog. A stack choice also goes into the
"Stack" section of the project `README.md` and `AGENTS.md`.
Describe it in `docs/cli.md`.
The kind of project (`--kind app|service`) is a preset over the same
templates: it changes what is asked and suggested, never what a flag
means. Files only one kind gets would go into `templates/kind/<kind>/`,
which `writeProject` renders when it exists (`kindTemplates`); there is
none yet.

**A change to what `gosei add` wires in**: the edits of a project's Go
files live in `cmd/gosei/edit.go`. Each one looks for one specific place and
returns an error when it is not there; the caller then prints the lines to
add by hand. Keep it that way — never guess, never rewrite a file, and
change several files together or not at all. A file the generator wrote
(`README.md`, `AGENTS.md`) is regenerated only while its marker matches
its text (see "The documents of a project" above).

**A new command of the application binary**: implement
`gosei.CommandProvider` in the module that owns it; add a pass-through in
`cmd/gosei/main.go` if it deserves a `gosei <command>` shortcut.

**The registry of projects** (`cmd/gosei/registry.go`) is what the CLI
remembers between runs. It is a cache of what the projects themselves say:
a command must never fail because it is missing or unreadable, and tests
must never write to the real one — `TestMain` points `GOSEI_HOME` at a
temporary directory, and a test that looks at the registry gives its `env`
a `home` of its own.

**Anything that deletes** — `gosei remove`, `gosei db reset`, the cleanup
of a leftover database — states what it is about to delete, asks, requires
`--yes` without a terminal, and has a test showing that a "no" changes
nothing and that somebody else's files at the same path survive. On a
database gosei did not start, `gosei db reset` has the application state
it (`migrate reset` lists the schemas and their tables and drops nothing
without `--yes`) and asks itself. **A command of the application binary
that destroys data refuses outside development** — the binary runs in
production with production credentials, and `--yes` is passed by habit:
`migrate reset` and `redo` run only with `DATABASE__DEVELOPMENT=true`
(set by the `.env` of a new project, never by the image) and `APP__ENV`
`local`, checked before anything is read; no flag overrides it. Such a
command drops only what is the application's: `reset` empties the
schemas of its `search_path`, never the other schemas of the database.
(`APP__ENV` alone is not the guard: its default is `local`.)

**Migrations in development** (`data/migrate.go`): an empty migration —
the skeleton of `gosei gen migration` — is never applied (`upToEmpty`);
the checksums record the text of each file applied, and a rollback runs
that text (`asApplied`), so that `migrate down` and `redo` undo what the
database has. `db.migration.changed` names the command to run.

## Pitfalls

- Fiber reuses the buffers of a request. The server runs it with
  `Immutable: true`, so strings taken from a request are safe to keep; do
  not turn that off, and do not hold `[]byte` values or the `fiber.Ctx`
  itself past the handler.

- The server runs Fiber with a context of its own (`serverCtx`,
  `web/stream.go`): a stream set through `c.SendStream`/`SendStreamWriter`
  is followed, so that the access log and the metrics record it when it
  ends. Set a streamed body through `c`, never on fasthttp's response.
- The loops of the outbox and the queue never claim with the context
  their stop cancels: a claim cancelled after the database committed it
  holds its rows for a lease. What a loop claims is in `relay.Held` until
  its outcome is recorded; at the deadline `Stop` cuts the handlers
  (`relay.Run` abandons one that does not return) and releases what is
  held on a context of its own, after the deadline — never by racing it.
  Test a stop with a context the test ends, not with a short timeout.
  The claims of an instance (and its wait for the next due row) leave
  alone what it holds (`relay.Held.IDs`): it never takes back a row whose
  handler runs or whose outcome is still on its way, however long past
  the lease. A late outcome must change nothing: it is written only if the
  row is still the attempt claimed, the end of a group is asked only for
  rows the recorder's transaction wrote, and the outcome is logged
  (`jobs.done`, `events.delivered`, …) only once written —
  `jobs.superseded`/`events.superseded` otherwise. A test that moves a
  `jobstest.Clock` waits first until every attempt is recorded, never
  past a lease by luck: `jobqueue.HoldOutcomes`/`outbox.HoldOutcomes`
  (in `export_test.go`) hold the recorder to test that moment.
- `go test ./...` in the root covers only the core module. Use `make test`.
- A command (`openapi`, `migrate`, …) runs after `Init` and **without**
  `Start`: do not rely on a started resource there.
- A module must not touch the database in its constructor or `Init`; the
  pool exists from `Start` on.
- Template files are not compiled: a syntax error in one surfaces only when
  a project is generated. Run the `cmd/gosei` tests after editing them.
- In templates, write `<%- … %>` / `<% … -%>` to trim the newline of a line
  that holds only a directive; check the generated file is `gofmt`-clean
  (the end-to-end test does).
- Everything the CLI prints for a person goes through `ui` (`cmd/gosei/ui.go`):
  `intro`, `answered`, `step`, `skipped`, `note`, `outro`. Do not print
  status lines with `fmt` directly, and do not let a tool (`go`, `git`)
  write to the terminal: capture its output and show it on failure.
- The wizard has two modes: styled questions and plain prompts
  (`ACCESSIBLE=1`). Tests drive the plain one and check the plain-text
  output of non-interactive runs; when you change the steps, also walk
  through the styled one by hand in a real terminal — its look is not
  covered by tests.
