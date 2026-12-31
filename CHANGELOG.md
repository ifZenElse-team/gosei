# Changelog

All modules of the repository are released together, under one version.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
versions follow [Semantic Versioning](https://semver.org/). Before v1.0 a
minor version may change the API.

## [Unreleased]

### Upgrading from v0.10.0

- **Joined errors** (`errors.Join`, `fmt.Errorf` with several `%w`) are
  permanent only when every one of them is; before, the first that said
  anything decided. A job or a delivery that returns a refusal joined with a
  failure that may pass is now tried again, instead of parked. An error that
  says nothing counts as one that may pass: where a sentinel is joined for
  its name (`fmt.Errorf("%w: %w", errNotSent, err)`) and the work is to be
  parked at once, mark the whole with `gosei.Permanent`.
- **`Wait` of the outbox, the queue and the in-memory runner returns an
  error when something is parked**: `events.ErrParked`, `jobs.ErrParked`,
  naming the deliveries or the jobs with their errors. It returned nil. A
  test that starts to fail with it has a handler that fails: read the error.
  A test that parks work on purpose expects it at every `Wait` after that:
  `if err := queue.Wait(ctx); !errors.Is(err, jobs.ErrParked) { … }`.

### Changed

- `Wait` of the outbox, the queue and the runner says what is parked
  (above): a delivery or a job that failed left a test green ([Work that
  failed](docs/testing.md#work-that-failed)) (#159).

- `gosei pin` prints the steps that follow it: beside the build and the
  tests, `gosei docs`, `gosei env --write` and, with a frontend, its
  dependencies and `gosei gen api` (#159).

### Fixed

- `gosei.IsPermanent` of joined errors: a handler with one call per recipient
  was parked at its first attempt when a 422 came before a 500, and the 500
  was never tried again ([Permanent
  failures](docs/jobs.md#permanent-failures)) (#159).
- **`gosei remove` deleted the database of another checkout.** A git worktree
  or a second clone has the Compose name of the original, and so its
  database; `gosei list` offered `gosei remove` for a deleted one, which ran
  `docker compose down --volumes` on the volume the original uses. While
  another recorded project with that name is there, the database is now
  kept, whichever of them is removed, and both commands say whose it is.
  `gosei dev` and `gosei db reset` say when a project shares its database
  ([Copies of a project](docs/cli.md#copies-of-a-project)) (#159).

## [v0.10.0] — 2027-01-01

### Upgrading from v0.9.0

After `gosei pin v0.10.0`, in every project, in this order:

1. Make it compile, and go through the items below that name a part the
   project uses.
2. `gosei docs`: `AGENTS.md` and `README.md` have new text, and
   `gosei docs --check` fails until they do.
3. `gosei env --write`: `.env.example` takes over the new descriptions, and
   `gosei env --check` fails until it does. A description the application
   gives itself, in a tag `doc.KEY` of the section, stays as it is: a
   `doc.TIMEOUT` of the jobs or the events that repeats the old text
   (`retried after twice this time if the instance dies`) is wrong now;
   correct or delete the tag first.
4. With a JavaScript frontend: `npm install` in `frontend/` — `gosei gen api`
   runs what it installs, also with `--check` —, then
   `gosei gen api --check`. It differs where an operation is idempotent (a
   new code, below) or you changed the API; `gosei gen api` writes the types.
5. `gosei modules --check` and `go test ./...`.

**Only with the outbox** (`data/outbox`):

- **Every application with the outbox: a rolling update is possible again**,
  from v0.9.0 and from v0.8.0. The migration `00005_source_back` of the
  outbox, applied at the start, gives back what v0.9.0 dropped and v0.8.0
  reads. An instance of v0.8.0 on a database v0.9.0 has migrated delivers
  again from then on, what waited included. From v0.8.0 straight to this
  version, its relay may log `events.relay.failed` once, between two
  migrations, and goes on. **An application of v0.8.0 with a broker** (NATS)
  is still stopped first: nothing here publishes to a broker or receives
  from one.
- **To roll back** to v0.9.0 or v0.8.0, start the old version; the outbox
  needs no command. Do not run `<app> migrate down outbox` first, as the
  notes of v0.9.0 say: with this version it takes the column away again.
  A later release drops the column and the table for good, and says so
  here: move every instance of v0.8.0 before it.

**Only with jobs or event handlers** (`data/jobqueue`, `data/outbox`; the
second item also with the in-memory runner of `jobs`):

- **A job or a delivery whose instance died runs again after at most 30
  seconds**, not after twice its timeout. A handler that leaves a mark of
  work under way (`sending`, with the time) and does not go on while the mark
  is fresh now meets the mark of its own attempt that died. If it then
  returns nil or `gosei.Permanent`, the work is never done. Tell your own
  mark by the ID of the job or the delivery, which is the same on every
  attempt, or return an ordinary error, which is tried again, until the mark
  is older than the timeout.
- **Any error type with a method `Permanent() bool`** — of yours, of a
  library — now decides: a job or a delivery that returns such an error, or
  one that wraps it, is parked at its first attempt when the method returns
  true. Look for the method in your errors; where it means something else,
  return `gosei.Retryable(err)`. In this version the first of several joined
  errors that says anything decides for all of them; the release after it
  asks that every one is permanent.
- Instances of v0.9.0 and of this version share the tables of the jobs and
  the events during a rolling deployment. `gosei env --write` takes over the new
  descriptions of `JOBS__TIMEOUT` and `EVENTS__TIMEOUT`.

**Only with calls to other services** (`httpclient`):

- **The types given to `httpclient`'s `DoJSON`**: tag `omitempty` (or make a
  pointer) every field the other service may leave out. A call whose answer
  lacks another one now fails — after the other service applied it. The
  tests with `httpclienttest` show most of them; check the types against the
  document of the service. A fake that answers less than the type needs is
  completed.
- **A handler that returned the error of a call** answered 500; it answers
  the refusal of the other service, 502, 503 or 504. Where that refusal is
  not for your client, return an error of your own.
- **Jobs and event handlers that return the error of a call** are parked at
  their first attempt when the other service refuses the request for good
  (most of the 4xx). Where it may accept it later — it learns of the order
  from another job — return `gosei.Retryable(err)`.

**Only with `web.Idempotent`** and `data/idemstore`:

- **`web.Idempotent` with `data/idemstore`** no longer runs the handler in
  a transaction (below). Remove the option `idemstore.WithTx(orm.Tx)`: the
  store sees the transactions of GORM by itself. A handler that relied on
  its writes being rolled back by an answer that is not a 2xx refuses
  before it commits, or inside its `db.Tx`; its effect belongs into one
  `db.Tx`. A client may get a new code, 409 `idempotency_answer_lost`; the
  document of idempotent operations has it. The migration of the store
  runs at the start; a repeat that reaches an instance of v0.9.0 while a
  new one runs the first request is answered 500 during a rolling
  deployment, never applied twice.

**Only with migrations edited after they were applied:**

- **Applied migrations that were edited** — the references to
  `gosei_auth_users`, as the notes of v0.9.0 say — are logged as
  `db.migration.changed` at every start. `gosei migrate accept <version>`
  shows the difference, and with `--yes` records the file as it is; run it
  against each database that had applied the old text (`<app> migrate accept
  <version> --yes` in a deployment).

**Only with a frontend of the Feature-Sliced Design layout** (`--fsd`) and npm:

- **`frontend/package-lock.json` may hold packages nothing depends on**
  (`"extraneous": true`), which `gosei new` left there; the next
  `npm install` removes them. To have that change by itself, run
  `npm install --package-lock-only` in `frontend/` and commit the file.

**Only with server-rendered pages, uploads, `PATCH`, or tests that compare
messages:**

- **`web.Bind` refuses an input with parameters an operation ignores**: an
  embedded struct of an unexported type with `query` or `path` fields, a
  pointer to an embedded struct, a named struct field, an unexported field.
  The page answers 500 and the log names the field; export the type or
  embed it.
- **The messages of failed tags have other words** (`must be at least 10
  characters long`, not `expected length >= 10`); tests and clients that
  compare them change, or better compare the location.
- **An upload part whose `contentType` list has `text/plain` or
  `application/octet-stream`** refuses the files of types not in the list.
- A nullable member made required so that it can be cleared by a `PATCH`
  can become a `web.Optional`, which clients may leave out.

### Added

- `web.Optional[T]`: a member of a partial update that tells absent from
  `null`, in JSON and in a form
  ([A partial update](docs/http.md#a-partial-update)) (#153).
- `webtest.NewWithConfig`: a test application with settings of the server,
  such as a larger body limit; a body over the limit says so instead of
  "broken pipe" (#153).
- `problem.Error`, the name `web.Error` has (#153).
- `gosei dev` and `gosei db` tell a database that refuses the project from
  one that does not answer: a PostgreSQL of another project on the same
  port is named — its container, its project — with the two ways out,
  before anything is built; the project's own database created with other
  settings is recognised too (#150).
- **`gosei migrate accept <version> [module]`** shows how the file of an
  applied migration differs from the text that was applied and, with
  `--yes`, records it as it is now, so that a reviewed change is no longer
  reported (`db.migration.changed`) at every start. It changes no schema
  (#152).
- `gosei version` prints what `gosei --version` does (#152).
- `httpclient`: a `StatusError` has the problem the other service answered
  (`Problem`, `Code()`), whatever its length, and the error of `DoJSON` is one
  a handler can return as it is: a refusal is passed on, a service that is
  down is 503, one too slow 504, the rest 502 (#153).
- `gosei.Permanent(err)`: a job or a delivery of the outbox that fails with it
  is parked at once. The errors of `httpclient` say it of an answer that
  refuses the request for good; `gosei.Retryable(err)` takes it back (#153).
- `Cancel(ctx, kind, key)` (`jobs.Canceler`) of the queue and the runner
  cancels a waiting job by its `jobs.Unique` key, in the caller's
  transaction, and frees the key (#153).
- Metrics of the calls to other services: `http_client_requests_total`,
  `http_client_request_duration_seconds`, `http_client_retries_total` (#153).
- `goseitest.FreePort`, for services that call each other;
  `httpclienttest.Problem`, the refusal of a gosei service (#153).
- The guide "Two services", `docs/services.md` (#153).

### Changed

- **`DoJSON` fails when the answer lacks a member the type needs** — a field
  neither a pointer nor `omitempty` — instead of leaving it at zero:
  `*httpclient.AnswerError` names the service, the operation and the member
  (#153).
- A job or a delivery whose instance died is taken back at most 30 seconds
  later, not after twice its timeout (2 minutes for a job, 1 for a delivery,
  by default): instances renew the leases of what they run (#153).
- `gosei new` and `gosei add db` no longer give every project the ports
  8080 and 5432: a new project gets the first ports from there up that no
  other project of the machine has and nothing listens on. `--port` and
  `--db-port` win as before; existing projects keep their ports (#150).
- The closing block of `gosei new` names the address of the database (#150).
- The errors of failed tags are worded for the person who typed the value,
  the same from the API and in a form (#153).
- `/readyz` tells a pool without a free connection from a database that
  does not answer (#153).
- **A project of an earlier layout is reported** (#152). The architecture
  check has the rule `closed-part`: a Go package below
  `internal/<name>/internal/` is a violation, and `gosei modules` no longer
  describes such a module as one package (`closed` in `--json`). `gosei gen
  module`, `gosei add` and `gosei docs` refuse a project whose modules have
  `internal/core`, whose site has its templates in `internal/site/templates`
  or whose modules return theirs from `Templates()`, instead of writing the
  present layout next to it; `gosei pin` and `gosei dev` say it. `gosei gen
  api`, and the types `gosei dev` keeps, refuse schemas named `Core…` after
  a closed part.
- **web/view** does not start when a module returns its templates from
  `Templates()` and has no directory in `templates/`: each of its pages was
  a 500. The error for the shell in `internal/site/templates` says where
  its templates belong (#152).
- **`gosei env --check .env`** reports every variable named `SECTION__KEY`
  that no field reads, also when the configuration has no such section: a
  setting left behind by a rename (`AUTH__…`) passed (#152).

### Fixed

- The relay of v0.8.0 delivers beside a newer version, and after a rollback
  to it: the outbox has the column `gosei_outbox_events.source` and the
  table `gosei_outbox_rejected` again, which v0.9.0 dropped while v0.8.0
  still read them. Nothing of this version uses either.
- The error page of a new site links "Back to the page" only to a path a
  `GET` answers; after a form posted to a path of its own it led to a 405.
  A project of an earlier version replaces, in `templates/error.html`,
  `(ne path "/")` by `(ne path "/") (can path)`.
- `gosei new` and `gosei dev` name `templates/` as the place of the pages,
  not `internal/*/templates`.
- A failed job is retried when its backoff is over, not up to
  `JOBS__POLL_INTERVAL` later (#153).
- The cause of a 5xx is in the log when an operation returns an error that
  carries a problem (#153).
- A job or a delivery whose error holds bytes PostgreSQL refuses in a text is
  recorded (#153).
- `docs/events.md` no longer speaks of public events (#153).

- An operation declared `web.Idempotent` held a database connection while
  its handler waited for another service, so that a service that hangs took
  the whole application down, reads and readiness included. `idemstore`
  claims the key, runs the handler without a connection, marks the claim in
  the transaction of what the handler writes, and records the answer after
  it ([Idempotency-Key](docs/http.md#idempotency-key)) (#153).
- A request of htmx refused because the session ended gets `HX-Redirect`
  to the sign-in page whatever its `Accept` says; after signing in, a
  person comes back to a page: the one that held the form or ran htmx, not
  the path of a `POST` (405) or of a fragment (#153).
- The list of media types of an upload part is enforced when it contains
  `text/plain` or `application/octet-stream`; every file passed (#153).
- `web.Bind` reads `Body` and `RawBody` of an embedded struct, as an
  operation does (#153).
- The guide's list keeps its order when a filter changes (#153).
- A `docker compose up` that fails ends with the cause Docker named and the
  next step — Docker not running, the port taken and by whom, the image not
  pulled, no address range left for a network, the container unhealthy or
  stopped — instead of "is Docker running, is the port free?" (#150).
- The CLI reads a quoted value of `.env` followed by a comment, or with
  escapes, as the application does (#150).
- `gosei pin` that fails because the version dropped a package or a module
  the project imports names the files and lines of the imports (#152).
- The `package-lock.json` of a new frontend with Feature-Sliced Design held
  packages nothing depends on (`extraneous`), which the next `npm install`
  removed (#152).
- `gosei dev --help` names the place of `schema.d.ts` in both layouts of a
  frontend (#152).

## [v0.9.0] — 2026-12-26

### Upgrading from v0.8.0

gosei supports one layout of a project, the one `gosei new` writes. **Move
a project of an earlier layout first, while it is on v0.8.0, and pin
after**: pinned first, it builds, and passes its tests and
`gosei modules --check`, but the schemas of its API are renamed `Core…`,
and `gosei gen api` would write those names into the frontend. (A project
may also stay at v0.8.0.) The steps, in this order:

1. On v0.8.0, move the project to the one layout — the items on modules,
   templates and migrations below — until its tests pass and
   `gosei gen api --check` (with a frontend) finds nothing changed.
2. Delete what v0.9.0 does not have, tests included: `gosei pin` ends with
   `go mod tidy`, which fails, and takes the pin back, while any file
   imports a removed package (`auth/session/sessiontest`, `rpc`,
   `rpc/rpctest`, `events/nats`). The code may not compile until the pin.
3. `gosei pin v0.9.0`, then make it compile.
4. `gosei docs`: `AGENTS.md`, `README.md`, the files of shipping and the
   framework's files of the frontend.
5. `gosei env --write`: `.env.example` gains `WEB__ALLOWED_ORIGINS` and
   what else is new. It keeps values by name: a renamed setting
   (`AUTH__…` is `SESSION__…`) comes back commented out with its default.
   Carry its value over by hand, there, in every `.env` and in the
   deployments — the old name is ignored without a word.
6. `gosei gen api --check` in a project with a frontend: only what you
   changed may differ. Then `gosei modules --check` and `go test ./...`.
7. Deploy it as the next item says.

- **Every application with the outbox: stop all instances of v0.8.0 before
  the first of v0.9.0 starts** — no rolling update. At its start v0.9.0
  applies the migration `00004_drop_broker` of the outbox, which drops the
  column `gosei_outbox_events.source` (and the table
  `gosei_outbox_rejected`); the relay of v0.8.0 reads that column, with or
  without a broker. An instance of v0.8.0 that runs on, or is started again,
  delivers no event: it answers requests, `/readyz` is 200, publishing works
  — only the warning `events.relay.failed` (`column e.source does not
  exist`) and `events_deliveries_oldest_seconds` tell. Nothing is lost:
  v0.9.0 delivers what waits. **To roll back**, stop v0.9.0 and give the
  column back with its binary, `<app> migrate down outbox` (`gosei migrate
  down outbox` in the project), before v0.8.0 starts. (v0.10.0
  gives the column back: neither is needed with it.)
- **A module with a closed part** (`internal/<name>/internal/core`) becomes
  one package. While it builds, rename (`gopls rename`) the names both
  packages declare; `git mv internal/<name>/internal/core/*.go
  internal/<name>/` and remove the empty directories it leaves; change
  `package core` to `package <name>` and
  `core_test` to `<name>_test`; drop the import of the closed part and the
  qualifier `core.` (in the tests, `<name>.`), then run `gofmt -w` on it; in
  `api.go`, put the declarations themselves where it had aliases (`type
  Created = core.Created`). The OpenAPI document stays the same once the
  module is one package; until then its schemas are named `Core…`.
  It compiles now, and is not done: everything the closed part exported is
  within reach of the other modules, held back by the architecture test
  only. **Unexport what only the module uses** — the service, the
  repository, the handler, their constructors and methods, the errors
  (`ErrNotFound` → `errNotFound`), the domain model, the inputs and outputs
  of the operations — so that the compiler keeps it in; the bodies of
  `dto.go` stay exported, their names are the schema names. An unexported
  name can collide: with a parameter or a variable (`changes Changes` —
  gosei writes `ch changes`), a method or a function (`toChanges`), an
  import (`Events` → `events`) or a keyword. Leave `Test…` functions alone,
  and compare the number of tests before and after: a test that was renamed
  no longer runs, and `go test` says `ok`. Last, the comments that name
  `core` or `internal/core`.
- **The templates of a site** go to `templates/` at the root:
  `internal/site/templates/{layout,home,error}.html` and `partials/` to
  `templates/`, those of a
  module to `templates/<module>/`. Delete the `Templates()` of the modules
  with their `//go:embed`, take `templates/templates.go` and
  `internal/site/site.go` from a new project (`gosei new` in a scratch
  directory), which build the engine with
  `view.New(cfg, templates.Files(), view.WithStatic(static))`. Without the
  move the site does not start.
- **Migrations carried by the modules** (projects of v0.4.0 and before) go
  to one `migrations/`: the guide of v0.8.0, "Moving to one migrations
  directory" in `docs/data.md`, has the steps and the SQL that carries the
  history over. `data.Migrator` stays, for reusable modules.
- **A React, Vue or Svelte frontend without `query.ts`** (v0.5.0 and
  before) is the project's own: gosei writes nothing into it.
- **A document or a framework's file without its marker** (v0.6.0 and
  before) is the project's own; `gosei docs --offer` writes the current
  one next to it.
- **`architecture_test.go` checks the contracts** (the rule `contract`,
  below) for every module with an `api.go`: code outside it that uses a
  name declared in another file of the module than `api.go` or `module.go`
  fails, with the file, the line and the fix.
- **An application with own accounts** (`auth/session`, `AUTH__…`) stays at
  v0.8.0, or moves by hand: take `internal/users` from a new project
  (`gosei new --auth session` in a scratch directory), add to its table and
  its code what your users sign in with, copy them from `gosei_auth_users`
  in a migration with their IDs (and their password hashes, argon2id in the
  usual `$argon2id$…` text, which your code can verify), wire `session.New(db, cfg.Session)` as the
  new `main.go` does, and rename `AUTH__IDLE_TIMEOUT`, `AUTH__LIFETIME`,
  `AUTH__RENEW_INTERVAL` and `AUTH__LOCAL_HTTP` to `SESSION__…`. Everybody
  signs in again. The tables `gosei_auth_*` and `gosei_migrations_auth` are
  no longer used: drop them once nothing refers to them.
- **An application that serves or calls gRPC, or exchanges events through
  NATS** (#146) stays at v0.8.0, or drops them by hand: the calls go over
  HTTP (`httpclient`, `auth/servicekey`). Delete `rpc.New`, `nats.New` and
  their sections of `Config` (`GRPC__…`, `BROKER__…`), `proto/`,
  `buf.yaml`, `buf.gen.yaml`, `events.json`, the `Services` method and
  `grpc.go` of the modules, and the `tool` lines of `go.mod`; write
  `outbox.New(db, cfg.Events)`, without options.
- **Migrations that refer to `gosei_auth_users`** — the foreign key the
  guide of v0.8.0 showed. v0.9.0 does not create that table, so such a
  migration, applied long ago, fails on an empty database: in every test and
  every new installation. A new migration does not help, the old one never
  gets that far. This is the one case to edit an applied migration:
  1. in the old migration delete the reference and keep the column
     (`owner_id uuid NOT NULL REFERENCES gosei_auth_users (id)` becomes
     `owner_id uuid NOT NULL`);
  2. add a migration that drops the key where it exists, with nothing in its
     Down: `ALTER TABLE orders DROP CONSTRAINT IF EXISTS
     orders_owner_id_fkey;`. A key to the new table `users` goes into a
     migration after the one that creates and fills it, when the module
     depends on `users`;
  3. guard whatever else reads the old tables, the copy of the accounts
     first: `DO $$ BEGIN IF to_regclass('gosei_auth_users') IS NOT NULL THEN
     INSERT INTO users … SELECT … FROM gosei_auth_users; END IF; END $$;`,
     between `-- +goose StatementBegin` and `-- +goose StatementEnd`;
  4. run the tests (an empty database) and start it on a copy of a database
     of v0.8.0. Each database that had applied the old text then logs
     `db.migration.changed` at every start. That is expected; the release
     after v0.9.0 has `gosei migrate accept <version>`, which records the
     reviewed file and ends it.
- **Files of the project no command updates.** `main_test.go`: delete
  `GRPC__HOST` and `GRPC__PORT` from `testSettings`. The start page of a
  frontend (`HomePage`; `index.astro` in an Astro site) links to `/docs`,
  where a new project links to `${apiURL}/docs` (`apiURL` of the API
  client): the old link is wrong once `VITE_API_URL` is set.
- **The frontend of an application that had own accounts**: `signIn`
  (`session.ts`) and `signInMutation` (`access.ts`) are gone from the
  framework's files. How people sign in is an operation of your
  `internal/users`; declare its mutation in a file of your own, with
  `mutationOptions('post', '/v1/auth/sign-in')` of `query.ts` — or whatever
  its path is; below `/v1/auth`, `meQuery` refetches after it by itself.

### Added

- **web**: `RequestOf(ctx)` gives code below a handler the HTTP request its
  context belongs to: `Header`, `Cookie`, `RemoteAddr`, `TLS` and
  `SetCookie`, from an operation and a plain route alike. An answer with an
  error sets no cookie (#142).
- **A frontend on a host of its own** (#144), on another host of the API's
  domain: `WEB__ALLOWED_ORIGINS` names the origins whose pages may call the
  API with the session cookie (CORS, and the check of cross-site requests);
  `VITE_API_URL` (`PUBLIC_API_URL` in an Astro site) builds the address of
  the API into the frontend, whose `client.ts` exports it as `apiURL`. See
  [Frontend](docs/frontend.md#on-a-host-of-its-own). Run
  `gosei env --write` and `gosei docs` in a project to get both.

### Removed

- **gRPC** (#146): the module `rpc` with `rpctest`, and in the CLI
  `--grpc`, `--grpc-port`, `gosei add grpc`, `gosei gen proto` and
  `gosei grpc-methods`.
- **Events between services** (#146): the module `events/nats`; in
  `events`, `Broker`, `MemoryBroker`, `Envelope`, `OnExternal` and the
  contract of public events; `eventstest.RunBrokerTests` and
  `CheckContract`; `outbox.Option` with `WithBroker`, `Delivery.Source` and
  the command `events contract`; in the CLI `--broker` and
  `gosei add broker`. Events between the modules of an application — the
  bus, the outbox — are as before, and so is Redis.
- **The support of earlier layouts.** The CLI no longer reads, describes
  or extends modules with a closed part, modules that carry their
  migrations, a `main.go` without `func assemble`, templates in
  `internal/site/templates`, frontends without the query layer, and
  documents without their marker.
- **web/view**: `TemplateProvider`, and the layout with `static/` next to
  the shell's templates.
- **archtest**: the shape `Closed` (`closed` in `gosei modules --json`) and
  events named by an alias in `api.go`.
- **web**: schemas of `internal/<name>/internal/<package>` are named after
  the package, like those of any other.
- **The accounts of `auth/session`** (#142): users with an e-mail address
  and a password, `/v1/auth/users` and the other operations, the account
  flows (invitations, sign-up, password reset), `session.WithPages`,
  `WithSender`, `WithPublisher`, the single-use tokens, `sessiontest`, the
  settings `AUTH__…`, and the command `gosei users`. The users are the
  application's (see Changed).
- **data**: `BaseMigrator`; **archtest**: the foreign key to
  `gosei_auth_users`, which was allowed.

### Changed

- **`auth/session` keeps sessions, and the users are the application's**
  (#142). `session.New(db, cfg.Session)` is the cookie, the row in
  PostgreSQL (`gosei_sessions`), the idle timeout, the lifetime and
  revocation: `Start(ctx, userID)` and `End(ctx)` from an operation or the
  handler of a page, `EndAll`, `EndOthers`, `List`, `EndOne`. Who the user
  of a session is comes from the module of the application that implements
  `session.Users`, asked at every request. `gosei new --auth session` and
  `gosei add auth session` generate it, `internal/users`: the table
  `users`, roles, `GET /v1/auth/me`, `POST /v1/auth/sign-out`, a sign-in
  page without a form, and tests. How people sign in is left to be written
  there ([Authentication](docs/auth.md#signing-people-in)). The settings
  are `SESSION__…`. The generated tests of modules act as a fixed user
  (`webtest.Auth`) with own users too.
- **The templates of a site are one directory, `templates/` at the root
  of the project.** A new site (`--frontend templates`,
  `gosei add frontend templates`) has `templates/templates.go` (it embeds
  the directory), `layout.html`, `home.html`, `error.html`, and the page of each module in
  `templates/<module>/` (`orders/index`); `internal/site` keeps the start
  page, `site.Views` and `static/`, and a module no longer embeds its
  templates nor implements `Templates()`. `view.New` takes the directory of
  the templates and the new option `view.WithStatic`. The new
  rule `foreign-template` of the architecture check reports a module rendering a page of another module's directory
  (`c.Render("orders/index")` outside `orders`), named by a string
  constant. `gosei gen module partials` is refused in a site.
- **A module is one package** (#136). `gosei gen module`, `gosei new
  --first-module`, `--resource` (with its pages and every storage),
  and `--pipeline` write `internal/<name>` alone: `module.go`
  (the assembly), `api.go` (the contract), `dto.go`, `handler.go`,
  `pages.go`, `service.go`, `repository.go`, `templates/` and
  the tests, package `<name>_test`, which build the module by `New`. There
  is no `internal/<name>/internal/core` any more, no `core.` qualifier and
  no alias in `api.go`: an event a module publishes is declared in its
  `api.go`. What only the module uses is unexported — the service, the
  repository, the handlers, the errors (`errNotFound`), the inputs of the
  operations, the domain model (`order`, or `<entity>Model` where that
  name is taken in the package) — so the compiler keeps it in; the bodies
  of `dto.go` stay exported because their names are the schema names of
  the OpenAPI document, which, like `schema.d.ts`, does not change by a
  byte. `--entity Module` and `--entity New` are refused.
- **The boundary between modules is checked by the architecture test.**
  The new rule `contract` of `archtest` (run by `architecture_test.go`
  and `gosei modules --check`) holds every file outside a module with an
  `api.go` — other modules and their tests, `main.go`, any other package —
  to what its `api.go` declares, and to what its `module.go` declares to
  assemble it (`New`, `Module`): a name of its package used by name,
  through an alias of the import, as a method or a field of one of its
  values, through an embedded field, or as the method that satisfies an
  interface a value of the module is converted to
  (`var _ Users = (*users.Module)(nil)`). It reads the code with
  `go/types` and the export data of `go list`. `gosei modules` shows the
  new shape as "one package, its contract in api.go" (`single` in
  `--json`); an import of a module without `api.go` is still a note.
- The guide (`docs/modules.md` and the pages that showed a closed part)
  describes modules of one package; "A module without a contract" says how
  a module without `api.go` gets one.

### Fixed

- **web** builds with Fiber v3.8.0, which it now requires. Fiber added
  `Name` to the interface of a route chain; `web` v0.8.0 does not compile
  against it, so a project whose dependencies resolve to Fiber v3.8.0 — a
  new one with server-rendered pages, or any after `go get -u` — failed
  with `guardedRegister does not implement fiber.Register`. A route of
  `RouteChain` can be named, and the routes chained after the name keep
  their access checks and rate limits.

## [v0.8.0] — 2026-12-12

### Upgrading from v0.7.0

- **After moving a project to this version, run, in this order:**
  `gosei pin v0.8.0` — every gosei module of the project at this
  version (before `gosei gen module`, below); `gosei docs` — the
  documents and the files of shipping (below); `gosei env --write` —
  `.env.example` gains the settings of this version, and
  `gosei env --check` fails until it has them: `DATABASE__DEVELOPMENT`
  with a database; `AUTH__SIGN_UP`, `AUTH__PASSWORD_RESET`,
  `AUTH__BASE_URL` and `AUTH__LOG_LINKS` with own accounts;
  `<CLIENT>__KEY` (the service keys) for every section of an
  `httpclient` and of an `rpc.Client`, and `<CLIENT>__MAX_ATTEMPTS` for
  an `rpc.Client`. `env --write` lists them commented out with their
  defaults; for development set `DATABASE__DEVELOPMENT=true` (and, with
  own accounts, `AUTH__LOG_LINKS=true`) in `.env.example` and `.env`, as a
  new project has them — `env --write` keeps a value once it is set. Add
  `toolchain go1.27.5` to `go.mod` (`go get toolchain@go1.27.5`), as a new
  project has it (see Fixed). Then check: `gosei env --check`,
  `gosei docs --check`, and `go test ./...` — `architecture_test.go` now
  checks the order of the registrations and of the migrations (below).
- **Move the project to this version before `gosei gen module`**
  (`gosei pin <version>`): a module it writes declares its errors with
  `web.Errors` and hands its `templates/` over as embedded, neither of
  which v0.7.0 has. The modules the project has keep working as they are:
  `web.ErrorCodes`, `web.FieldCodes`, `mapErr` and `Templates()` with
  `fs.Sub` are unchanged.
- **Run `gosei docs`**: an `AGENTS.md` and a `README.md` still as gosei
  wrote them come out in the new, short form (see Changed); one you edited
  gets the new text next to it, in `AGENTS.md.gosei`. The old `AGENTS.md`
  said that every form needs a token against cross-site request forgery
  once a cookie signs users in; it does not — the framework refuses an
  unsafe request another site sends ([Authentication](docs/auth.md#cross-site-requests-csrf)).
  A project that added such tokens may keep or drop them.
- **`architecture_test.go` checks the order**: a module registered in
  `main.go` before one it depends on (`registration-order`), and a foreign
  key of a migration to a table a later migration creates
  (`migration-order`). A project that has either fails its tests after
  moving to this version; the message says how to fix it, and
  `archtest:allow <reason>` on the line accepts it.
- **`gosei db reset` and `gosei migrate redo` on a database gosei did not
  start need `DATABASE__DEVELOPMENT=true`** in the `.env` of the developer
  (never in a deployment); without it they refuse and say so.
  `gosei db reset` empties such a database through the application
  (`migrate reset`) after listing what it drops and asking; `gosei db
  down` and `psql` refuse it — manage it with its own tools, as the
  message says.
- The first start records, in a new table `gosei_migration_checksums`,
  the checksums of the migrations applied so far — the files as they are
  then count as the ones applied — and the text of each file applied (its
  column `content`, recorded from now on and for every applied file still
  unchanged), so that `migrate down` and `redo` roll a migration back as
  it was applied. Instances of v0.7.0 still running keep working with it.
- A migration that v0.7.0's `gosei dev` applied while it was empty and was
  filled in afterwards stays recorded as applied, and its text was not
  recorded: `gosei db reset` (which now also empties a database gosei did
  not start) applies everything again.
- **Times read from the database are UTC.** A page that formats a time
  read from PostgreSQL with `Format` shows it in UTC now, not in the zone
  of the server's machine: convert it to the user's zone there
  ([Times are UTC](docs/data.md#times-are-utc)).
- **`gosei gen module <name>` writes a bare module**, and so does
  `gosei new --first-module <name>`: `module.go`, an empty `api.go` and an
  empty service. The full resource (list, get, create, update, delete with
  storage, pages and tests) is `--resource`: a script or an agent that
  generated a resource with `gosei gen module orders` passes
  `gosei gen module orders --resource` (and `--resource` with
  `--first-module`). `--entity`, `--db`, `--grpc` and `--no-page` need
  `--resource`; `--bare` is still taken.
- `gosei new` without `--first-module` creates no module (it was `hello`):
  a script that relied on `internal/hello` passes `--first-module hello`.
- A project of v0.7.0 keeps its `main.go`: `gosei gen module` and
  `gosei add` edit it as before, and its documents describe it as it is.
  To get `main_test.go` and the assembly in a function, move the body of
  `main` after `app := gosei.New(…)` into `func assemble(app *gosei.App,
  cfg Config)`, call it before `app.Main()`, and copy `main_test.go` from
  a project generated with the same choices.
- **Page tests and the functions of the layout.** A site of v0.7.0 builds
  its view engine in `main.go` (`view.New(cfg.View, site.Files(), …)`)
  and each generated page test builds its own, without the functions the
  layout may call. To give both the same engine, add to
  `internal/site/site.go`

  ```go
  func Views(cfg view.Config) *view.Engine {
  	return view.New(cfg, files /* , view.WithFuncs(…) */)
  }
  ```

  and call `site.Views(cfg.View)` in `main.go` and
  `site.Views(view.Config{})` in the `pages` function of every
  `pages_test.go`. `gosei gen module --resource` writes the tests of a new
  module with `site.Views` once the site has it, and with `view.New` until
  then.
- To have htmx swap a refused form (409, 422) as the generated pages do,
  add to the `<head>` of `internal/site/templates/layout.html` the
  `<meta name="htmx-config">` of a new site
  ([The layout and the request](docs/pages.md#the-layout-and-the-request));
  the layout of a new site also shows who is signed in and the sign-out
  form, which the start page no longer does. The pages of a module of
  v0.7.0 keep working as they are; `view.Submit` and `web.Bind` are there
  to move them to ([A form](docs/pages.md#a-form)).
- **Server-rendered pages: the navigation follows the access of the
  routes.** `{{range nav}}` lists only the links whose route lets the user
  of the request in: a link to a page for a role is no longer shown to the
  others, with no change to the project. A page that should be in the
  navigation of everybody declares `web.Public()`.
- The templates of a site are rendered with the request, so a template
  function of `view.WithFuncs` whose first parameter is a `fiber.Ctx` is
  now given the request (it was called with the first argument of the
  template). A function of the project named `user`, `can`, `path` or
  `link` keeps its meaning, in place of the engine's.
- **Own accounts refuse to take the admin role from the last
  administrator, or to disable them** (409 `last_admin`, see Fixed): a
  script or a test that demoted every administrator gives the role to
  another user first. A frontend's `schema.d.ts` gains the 409 of
  `PATCH /v1/auth/users/{id}` with its next `gosei gen api`.
- **Own accounts: nothing changes until a flow is switched on.** The
  accounts migrate their tables when the application starts: a column
  `name` and a column `pending` on `gosei_auth_users`, a table
  `gosei_auth_invitations`. Instances of v0.7.0 still running keep
  working (they insert users with no name, not pending); switch
  `AUTH__SIGN_UP=open` on only once every instance runs this version.
  `AUTH__SIGN_UP` defaults to `closed` and `AUTH__PASSWORD_RESET` to
  `false`: no new public operation or page until the configuration asks for
  it. To use one: set `AUTH__BASE_URL`, give `session.New` the option
  `session.WithSender` (or `AUTH__LOG_LINKS=true` in development), and, in
  a site, copy the templates of its pages from a new project
  (`internal/site/templates/sign-up.html`, `verify.html`,
  `invitation.html`, `forgot-password.html`, `reset-password.html`) — the
  application does not start with a flow on and its templates missing.
  The account page (`/account`) is served once the site has
  `account.html`; to show it and the display name, the layout of a new
  site links `{{or .Name .Email .UserID}}` to it.
- `session.User` has `name` and `pending` in JSON, and `UserCreated` has
  `name` and `source`: a client that refuses unknown members, and a
  frontend's `schema.d.ts` (`gosei gen api`), take them. The sign-in may
  answer 403 `email_not_verified` (only with the open sign-up). The `users
  list` command has a column `NAME`. `IssueToken` and `RedeemToken` refuse
  the purposes starting with `auth.`, now the module's own.
- **An empty field of a `*bool` binds as `null`** (it was `false`), like
  every member that may be null but a plain string (see Fixed).
- **A caller of another gosei service over gRPC gets its problems with
  their own status** (see Fixed): a test or a handler that expected
  `422` for a `400` with field errors, `404` for a `410`, `409` for a
  `412`, `429` for a `413`, or `502` for a `402` of the other service
  expects that status. Both services take this version for it: the status
  travels in the `ErrorInfo` of the server.
- **A handler that returns the error of a gRPC call as it is** now
  answers the problem of that error (`rpc.CallProblem`) instead of 500:
  the other service's refusals with their status and errorCode, 503 and
  504 when it is down or late, 502 `internal_error` for its failures. A
  test that expected 500 there expects 502; a `mapErr` of the codes of
  the other service can go ([Errors of the other service](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/grpc.md#errors-of-the-other-service)).
- **`<CLIENT>__TIMEOUT` of an `rpc.Client` is the one deadline of a unary
  call**, every attempt included, also when the caller's context has a
  later one (it applied only to a context without a deadline). A timeout
  of the application's own around the calls can go.
- **The handler of an event of another service (`events.OnExternal`)
  requires every field of its type that is neither a pointer nor tagged
  `omitempty`**: a payload without one is parked at the first attempt,
  with an error naming the field and the publisher, instead of reaching
  the handler as a zero value. Mark a field the publisher may leave out as
  optional. A payload that does not decode is parked at once too, not
  retried ([A broken contract at run time](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/broker.md#a-broken-contract-at-run-time)).
- **A broker adapter of the application's own** (an `events.Broker` other
  than `events/nats`) follows the stop that `eventstest.RunBrokerTests`
  now checks: when the context of `Consume` ends, the handler of the
  message in hand gets a context that is not cancelled with it, and the
  messages received and not handled are handed back at once
  ([Another broker](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/broker.md#another-broker)).
- A service with public events writes their contract once,
  `gosei events contract --write`, and commits `events.json`; its
  consumers take a copy and check against it
  ([The contract of the public events](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/broker.md#the-contract-of-the-public-events)).
- A table of `Idempotency-Key`s of the application's own, or IDs derived
  from the key, can give way to `web.Idempotent` and `data/idemstore`
  ([Idempotency-Key](docs/http.md#idempotency-key)); methods made
  `rpc.Public()` for want of an identity between services, to
  `servicekey` ([Calls between services](docs/auth.md#calls-between-services)).
- The record `http.request.completed` of a streamed response comes when
  the stream ends, with its whole duration: a dashboard of `latency_ms`
  or `http_request_duration_seconds` sees downloads and event streams as
  long as they are.
- A shutdown that cuts deliveries or jobs takes up to 3 s each for the
  outbox and the queue past `APP__SHUTDOWN_TIMEOUT`, to release them: give
  the orchestrator the timeout plus 10 s
  ([Shutdown](docs/deployment.md#shutdown)).

### Added

- **`problem.At(rule, location, value)`** returns a rule declared once —
  `problem.Invalid(problem.FieldError("body.fields[].key", …).WithCode(…))` —
  at the place found at run time, `body.fields[2].key`: the declared
  status and codes, so `web.Errors(rule)` declares it, and
  `errors.Is(err, rule)` holds. A hand-written `problem.Carrier` with a
  placeholder location is no longer needed
  ([HTTP](docs/http.md#declaring-the-codes-of-an-operation)).
- `jobs run <schedule>` (`gosei jobs run`): one run of a schedule of the
  code or a dynamic one, enqueued now as its tick would be — the tick's
  uniqueness holds, the next tick does not move — to try a scheduled job
  without editing its cron expression ([Jobs](docs/jobs.md#the-jobs-command)).
- `gosei routes` (`routes` of the application) also lists the plain
  routes — pages, downloads — with their access and rate limits, with no
  operation (`-`) and `(route)` for tags: they are not in the OpenAPI
  document. The columns are those of earlier versions.
- **`gosei migrate redo`** (`migrate redo` of the application): the last
  migration rolled back and applied again, for a migration edited on a
  development database. The rollback runs the `Down` of the file as it was
  applied — gosei now records the text of every migration it applies —,
  so an edited `Down` that names a table the old `Up` never made does not
  stop it; `migrate down` rolls back the same way. `db.migration.changed`
  says which command to run: `gosei migrate redo` for the last migration,
  `gosei db reset` for an earlier one ([Data](docs/data.md#a-migration-changed-after-it-was-applied)).
- **`migrate reset`** of the application lists the schemas it uses (its
  `search_path`) with their tables, and the other schemas it leaves alone,
  and with `--yes` empties them and applies every migration again.
  `gosei db reset` runs it for a database gosei did not start, after
  showing the list and asking — it refused such a database
  ([gosei db](docs/cli.md#gosei-db)).
- `DATABASE__DEVELOPMENT` marks a development database: `migrate reset`
  and `migrate redo` refuse to run without it, or with an `APP__ENV` other
  than `local`, whatever the flags. The `.env` of a new project, and
  `gosei add db`, set it.
- `gosei new --resource`, a choice of the wizard after the first module:
  bare or a resource.
- The architecture check reports `registration-order` — a module
  registered in `main.go` before one it depends on — and `migration-order`
  — a foreign key to a table a later migration creates —, each with its
  fix ([The architecture check](docs/modules.md#the-architecture-check)).

- `webtest.Connect(t, app, server)`: a client for the web server of an
  application the test already runs — with `rpctest.New`, to test both
  transports of one application. Running an application twice
  (`webtest.Run` on the application of `rpctest.New`) fails the test
  with that way, instead of panicking with "goseitest.started registered
  after Run" ([gRPC](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/grpc.md#testing)).
- **`web.Bind` and `view.Submit` bind the files of an upload**: an input
  with `RawBody huma.MultipartFormFiles[T]` is read from a multipart form
  as its operation reads it — files, media types, values, errors at
  `body.<part>` —, so one handler serves the page and the API
  ([The input of an operation on a page](docs/http.md#the-input-of-an-operation-on-a-page)).
- A body over `WEB__BODY_LIMIT` is answered with the limit in its detail
  ("at most 4 MiB"), on the error page a form gets as for a program: the
  server refuses it before any handler, the page of the form included
  ([Uploads](docs/http.md#uploads)).
- `view.Form.Errors(name)`: every message of a refused field, in order —
  the lines of an imported file each with its error; `Error` is the first
  ([Server-rendered pages](docs/pages.md)).
- `rpctest.Fake.SetDown` takes the fake of a remote service away and
  brings it back at the same address: a test of what a module does while
  the service it calls is down, and after it returns.
- **Metrics of the outbox and of the queue of jobs**, served by the web
  module at `/metrics`, read from their tables when it is scraped:
  `events_deliveries{subscriber,state}` (pending, retrying — a failed
  attempt recorded —, parked),
  `events_deliveries_oldest_seconds{subscriber}`,
  `events_outcomes_total{subscriber,outcome}`, `jobs_queued{kind,state}`
  (pending, running, retrying, parked), `jobs_late_seconds{kind}`,
  `jobs_outcomes_total{kind,outcome}` — a parked event or job can be
  alerted on. The inbox of a broker is counted by the subscribers of the
  events received. A module of the application's own offers the same
  through `events.Monitored` and `jobs.Monitored`; the core has no
  Prometheus dependency ([Events](docs/events.md#metrics), [Jobs](docs/jobs.md#metrics)).
- **`events discard <event ID|subscriber|module>`** deletes failed (parked)
  deliveries for good — one that can never succeed was removed with SQL
  only. It lists what it is about to delete and asks; without a terminal
  it needs `--yes`. Pending and retrying deliveries are left alone, but
  for those of a subscriber the application no longer has, which
  `events status` now points to it instead of a `DELETE` by hand.
  A parked job is dropped with `jobs cancel <id>`, which the guide now says.
- `events status --wide` and `jobs status --wide` show every error whole;
  without it the error is still cut at 80 characters, and the command says
  how to see it all.
- `gosei.Confirm` asks a question of a command on the standard input, and
  returns `gosei.ErrNotConfirmed` without a terminal; `gosei.WithStdin`
  gives a test the answers ([Commands](docs/application.md#commands)).
- **The account flows of own accounts** (`auth/session`): how people get
  an account is a setting, `AUTH__SIGN_UP` — `closed` (administrators
  create them; the default), `invitation` (administrators also invite an
  address with roles — any role, as when they create a user:
  `POST /v1/auth/invitations`, `gosei users invite`;
  the person sets a password and is signed in), `open` (anybody also signs
  up, and the account signs in once the address is verified by a link) —
  and `AUTH__PASSWORD_RESET` adds the reset of a forgotten password by a
  link, which ends every other session. A flow that is off has no route,
  page or line in the OpenAPI document. The links are single-use,
  expiring, stored as SHA-256, and die when the password changes, the
  user is disabled or another is sent; the public operations answer alike
  for every address, with the same work, and are rate-limited by address.
  Mail stays the application's: the links are handed to one function,
  `session.WithSender`, in the transaction that issues them (enqueue a
  job there), and `AUTH__LOG_LINKS` writes them to the log in development.
  `ChangePassword(c, current, new)` changes one's password from a page;
  every user has a display name (`User.Name`, `DisplayName()`, `PATCH
  /v1/auth/me`, `gosei users set-name`), which the identity carries to the
  layout's `user`. With `session.WithPages()` a site gets the account page
  and the pages of the flows that are on, on `view.Submit`; a new site has
  their templates. `gosei users` gains `invite`, `invitations`,
  `uninvite`, `reset-link` (printing the links) and `set-name`
  ([How people get an account](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/auth.md#how-people-get-an-account)).
- **Other modules look users up without loading everybody**:
  `UsersByID(ctx, ids)` returns the users of a page's IDs in one query,
  `FindUsers(ctx, text, limit)` the choices of a picker
  ([Referring to a user from a module](docs/auth.md#referring-to-a-user-from-a-module)).

- **A form of a page is the input of an operation.** `web.Bind(c, &in)`
  reads a form (urlencoded, multipart or JSON), the query and the path into
  the input type of an operation and validates it with the same schema:
  the same 422, locations and messages as the API, each rule written once.
  `view.Submit` is the whole of a form: bind, call the service,
  Post/Redirect/Get on success, the form again with what was typed and
  why on a refusal (422, 409 — of the tags or of the service), with and
  without htmx; `view.Form` (`.Value`, `.Values`, `.Has`, `.Error`,
  `.Message`) is the form in the template, `view.FormOf` fills it to edit
  an item ([A form](docs/pages.md#a-form)).
- **A list is declared once**, as the input of its operation: its page
  binds the same `ListInput` with `web.Bind`; `{{link "page" 2}}` is the
  URL of the request with a parameter changed and the others kept;
  `web.Page` has `Pages`, `Prev` and `Next` for the pager. The guide shows
  the storage side — optional conditions with `pgx.NamedArgs`, the orders a
  list offers as a map, an index per order, full-text search — without a
  query builder ([A list](docs/pages.md#a-list)).
- **The layout knows the request.** Every template is rendered with it:
  `{{user}}`, `{{can "POST /orders/42/delete"}}` (what the access declared
  on the route says of this user), `{{nav}}` (only the links the user may
  follow), `{{path}}`, `{{link …}}`; a function of `view.WithFuncs` whose
  first parameter is a `fiber.Ctx` is given the request — where a project
  hangs its language and time zone ([The layout and the
  request](docs/pages.md#the-layout-and-the-request)). In Go,
  `web.Allowed(c, method, path)` answers what `can` does.
- `webtest`: `PostForm(path, url.Values)` posts a form as a browser does.
- `web.Errors(core.ErrNotFound, core.ErrNoChanges)` declares the errors an
  operation answers with by the errors themselves — their status, code and
  the codes of their field errors, as `web.ErrorCodes` and
  `web.FieldCodes` would ([HTTP](docs/http.md#declaring-the-codes-of-an-operation)).
- The view engine reads a module's `Templates()` that is its embedded
  `templates/` directory as it is: `func (m *Module) Templates() fs.FS {
  return templates }`.
- `archtest` (and `gosei modules`) reads an event declared in the closed
  part of a module and named in its contract by a type alias,
  `type Created = core.Created`, as an event the module publishes.
- A new project has `main_test.go`: `run(t)` runs the application as
  `main.go` assembles it — `main.go` now does it in `assemble(app, cfg)` —
  on a database of the test, the way a test across modules starts
  ([Testing](docs/testing.md#the-whole-application));
  `TestTheApplicationStarts` is its first test. `gosei add db` gives it
  its database.
- `web.Attachment(c, name)` makes a response a download with the headers
  of a safe one (`Content-Disposition: attachment`, `nosniff`, a sandbox
  CSP), and the guide has a section on [streaming
  responses](docs/http.md#streaming-responses): exports, downloads,
  server-sent events.
- **The errorCodes derived from a status are constants**:
  `web.CodeUnauthenticated`, `web.CodeForbidden`, `web.CodeNotFound` and
  the others, the same in `problem` ([Errors](docs/http.md#errors)); only
  `CodeInvalidArgument` had one.
- The guide shows the import paths in the first example of every page
  (and in the wiring of the outbox and the queue), and how to write a
  link with a query in a server-rendered page without `template.URL`
  ([A list](docs/pages.md#a-list)).

- **The contract of the public events.** `gosei events contract`
  prints the JSON Schema of the data of every event listed in
  `outbox.WithBroker`, derived from the Go types (`events.Contract`);
  `--write` writes `events.json` and refuses a change that breaks a
  consumer — a field removed, renamed, retyped or made optional
  (`events.CompareContracts`) —, `--check` fails when the file is behind
  the code. A consumer keeps a copy of the publisher's file and checks
  the types of its `OnExternal` handlers against it in one line of a test,
  `eventstest.CheckContract`, so a renamed field fails its build, not its
  inbox ([The contract of the public events](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/broker.md#the-contract-of-the-public-events)).
- `events.ErrUndecodable`: a payload that does not decode into the type
  of its handler, or lacks a field it requires, is parked at the first
  attempt with the event, the field and the publisher in its error.
- `MemoryBroker.Announce` publishes events as another service does, and
  `MemoryBroker.Wait` returns once what was published is taken — the
  inbox stored it —, so a test of a consumer needs no polling
  ([Testing](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/broker.md#testing)).
- **Options of the gRPC client.** `rpc.NewClient(name, cfg, opts…)`:
  `rpc.Retry(methods…)` retries a call of a method declared safe answered
  `UNAVAILABLE`, up to `<CLIENT>__MAX_ATTEMPTS` (3), with the backoff of
  `httpclient`, never past the deadline, each attempt logged;
  `rpc.WithDialOptions` passes interceptors, a load-balancing policy or
  credentials to grpc-go. The client counts its calls in
  `grpc_client_requests_total` and `grpc_client_request_duration_seconds`
  ([Calling another service](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/grpc.md#calling-another-service)).
- The error of a unary call of an `rpc.Client` is a problem: returned as
  it is by an HTTP handler, it answers the other service's refusal with
  its status and errorCode, 503/504 when it is down or late, 502 for its
  failures — never its internals (`rpc.CallProblem`).
- **`web.Idempotent(ttl)`**: an operation applies a request with an
  `Idempotency-Key` once per caller; a repeat gets the first answer
  (`Idempotency-Replayed: true`), another request with the key 422
  `idempotency_key_reused`, a repeat while the first runs 409
  `idempotency_key_in_use`. `data/idemstore` keeps the answers in
  PostgreSQL in the transaction of the operation's own writes, so an
  answer is kept exactly when the effect is; without it each instance
  keeps them in memory. `web.IdempotencyKey(ctx)` gives the handler the
  key of its effect for the services it calls
  ([Idempotency-Key](docs/http.md#idempotency-key)).
- **`auth/servicekey`: the identity of another service.** A service lists
  the services that may call it with a key each (`SERVICES__KEYS`); a
  caller sends its key with `KEY` of its `rpc.ClientConfig` or
  `httpclient.Config` (to the base URL only). The call has the identity
  `service:<name>` with the roles `service` and `service:<name>`, so a
  method declares `rpc.Role("service:orders")`. Keys are compared in
  constant time and never logged ([Calls between services](docs/auth.md#calls-between-services)).
- `goseitest.Build` and `goseitest.Start` build and run another service
  as a binary in a test, `Process.Address` reads where it listens: an
  end-to-end test of services in several Go modules
  ([Several services](docs/testing.md#several-services)).
- A taken port fails the start with the variable to set (`WEB__PORT`,
  `GRPC__PORT`).


### Changed

- **A migration without statements is never applied.** The skeleton of
  `gosei gen migration` was applied by `gosei dev` seconds after it was
  written, and once filled in could never be applied. The application now
  skips an empty migration with a warning (`db.migration.empty`) while it
  is the last one, and refuses to start while migrations after it wait;
  `migrate status` shows it as `pending, no statements yet`.
- **A module starts bare**, at `gosei new --first-module` and at
  `gosei gen module`: `module.go`, an empty `api.go`, an empty service,
  and no test of its own — `TestTheApplicationStarts` starts it. The
  resource is `--resource`.
- `--no-page` leaves the pages of a resource out in a project with
  server-rendered pages too (it wrote them there).
- The gRPC question of `gosei new` asks whether the service *serves*
  gRPC, and says that a service that only calls another's answers no.
- A site builds its view engine in `site.Views(cfg)`, which `main.go` and
  the page tests of the modules call: a function the layout uses no longer
  breaks every page test ("function … not defined").
- The start page of a site is a heading and two links: no card of the
  health of the application and its database.
- A generated module is shorter: comments only where the code would
  surprise (the guide explains the rest), and a concrete `Repository`
  type instead of an interface with one implementation (in a pipeline
  module too).

- **The page of a generated module is built on the inputs of its API**:
  the form binds `CreateInput` (`view.Submit`), the list binds `ListInput`
  and pages through all of it, newest first, with a pager that keeps its
  query; a refused form is 422 with or without htmx. The layout of a site
  lists the navigation the user may follow, who is signed in and the
  sign-out form; the start page no longer carries the user. The module's
  template is shorter (1,217 lines, from 1,276).
- **A new project carries nothing to delete.** No module unless
  `--first-module` names one (the default was `hello`); the start page —
  of the site and of the React, Vue, Svelte and Astro frontends — says
  whether the application and its database answer — who is signed in is
  in the layout of a site, and on the start page of the frontends: no logos, no "Try it" panels of a module, no status
  refreshed every five seconds. The page of a generated module is its
  form and its list, without the text of a demo, and its tests assert what
  it does, not its markup.
- **A generated module declares each error once.** The errors of its
  service carry their answer (`problem.NotFound("order_not_found", …)`),
  the handlers return them as they are, and `module.go` declares them per
  operation with `web.Errors`: no `mapErr`, no constants of codes in
  `handler.go`. The OpenAPI document, and so `schema.d.ts`, is the same.
- **A module's events and jobs are declared where its service publishes
  and enqueues them**, in `internal/core`, and named in `api.go` by an
  alias: no adapter between the service and the contract. The pipeline of
  `gosei gen module --pipeline` declares its job so; the guide's example
  ([Modules](docs/modules.md#reacting-to-another-module-events)) publishes
  `orders.Created` from the service.
- **The `AGENTS.md` of a project is short** — 110 to 140 lines instead of
  430 to 710: the stack, the layout of the project, the commands to run
  before a commit, the rules its checks enforce, and the pages of the guide
  with what each is for. What the guide says is no longer copied there.
  `README.md` is shorter too.
- The error page of a new site (`internal/site/templates/error.html`)
  lists the field errors of a refused input (`.Errors`); a project of
  v0.7.0 adds the block of [Server-rendered pages](docs/pages.md#errors)
  to its own. The comment on `New` of a generated module says how it takes
  the logger of the application (`Init`, "The logger of a module").
- `.env.example` of a new project sets only what local development
  changes; a variable whose default fits (`APP__ENV`, `WEB__TRUST_PROXY`,
  `DATABASE__SSLMODE`, `DATABASE__MIGRATE`, `BROKER__PREFIX`, …) is listed
  commented out with its default, as `gosei env --write` lists every
  variable.
- `migrate status` (`gosei migrate status`) says that the times it prints
  are UTC, as `jobs status` does.

### Fixed

- **Own accounts keep an administrator.** An administrator could remove
  their own admin role, the last one included, and leave the application
  with nobody to administer it. The role of `AUTH__ADMIN_ROLE` is no longer
  taken from its last enabled holder, nor is that user disabled: 409
  `last_admin` (`PATCH /v1/auth/users/{id}`), an error of `gosei users`,
  `session.ErrLastAdmin` of `SetRoles` and `SetDisabled`
  ([Authentication](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/auth.md#users-and-the-first-administrator)).
- **A request the server cannot read is a 400 that quotes nothing.** A
  space in a query that was not escaped got fasthttp's own text as the
  detail — "unsupported http version …" with the bytes of the request,
  its headers and their secrets (`Authorization`, `Cookie`) included —, in
  the answer and in the access log. It now says what is malformed and how
  a query is escaped. `webtest` fails a test whose query has a space
  that is not escaped, saying to build it with `url.Values`
  ([Testing](docs/testing.md#a-module-through-http)).
- **An empty field of a member that may be `null` binds as `null`**
  (`web.Bind`, `view.Submit`): a `<select>` of an assignee with "nobody", a
  number or a date cleared. It was absent, so a form could not set a
  required nullable member — the way an update says "set to none" — and an
  application changed its API type to a string to suit the form. A plain
  string still binds `""`; an empty field of a `*bool` is `null` (it was
  `false`) ([What a form binds to](docs/pages.md#what-a-form-binds-to)).
- **A client of gRPC whose `TARGET` is not an address does not start**,
  saying so: a list such as `ipv4:a,b` (grpc-go has no `ipv4:` scheme and
  takes no list) was accepted, and every call then failed with "too many
  colons in address". The guide shows how to call several instances
  without DNS: a resolver of `resolver/manual` given with
  `rpc.WithDialOptions` ([Options of grpc-go](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/grpc.md#options-of-grpc-go)).
- **A problem of another gosei service comes back through gRPC with its
  status and errorCode.** A gRPC code is the class of several statuses, and
  `rpc.Problem` answered the class: `400 unknown_sku` with field errors came
  back as `422 unknown_sku` — against the rule that 422 has one code,
  `invalid_argument`, and the 400 the operation declares —, 410 as 404, 412
  as 409, 413 as 429, 402 as a 502 of the caller. The server now carries the
  HTTP status in the metadata of the `ErrorInfo` (`httpStatus`), which
  `rpc.Problem` and `rpc.CallProblem` read; from another server,
  `INVALID_ARGUMENT` with field violations is 422 only without a reason
  other than `invalid_argument`, 400 otherwise ([Errors of the other service](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/grpc.md#errors-of-the-other-service)).
- **An `rpc.Client` reaches the other service as soon as it is back.** It
  left grpc-go's backoff of reconnection at its default, which grows to two
  minutes: after an outage of 70 s a caller answered 503 for 43 s more with
  the other service healthy. The backoff now grows to 5 s at most, and a
  call that finds the connection failed has it made again at once (at most
  every 100 ms) ([The connection](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/grpc.md#the-connection)).
- `Wait` of the outbox and of the queue of jobs also waits for the outcomes
  this instance is still recording, so that what a test reads after it —
  the log, the metrics — has them.
- `golang.org/x/net` v0.64.0 in `web`, `rpc` and `auth/session`
  (GO-2026-7052). The same report and GO-2026-7038 are also in the standard
  library before Go 1.27.5: build applications with Go 1.27.5 or later.
  The `go.mod` of a new project says `toolchain go1.27.5`, so that an
  older Go 1.27 switches to it ([CLI](docs/cli.md#gosei-new)).

- **A stopping instance hands its events and jobs over at once.** An
  event received from the broker while the application stopped failed
  with `outbox: store an event received from the broker: context
  canceled` and came again only after the ack wait (30 s); a delivery or a
  job whose handler was cut at the deadline waited for its lease (twice
  the timeout, a minute by default), with an empty last error in `events
  status`. Now the work in hand finishes; at the deadline what still runs
  is cut (a handler that ignores its cancelled context is abandoned) and
  what the instance holds is released — due at once, the attempt not
  counted (`events.released`, `jobs.released`) — after the deadline, on
  its own clock of at most 3 s, before the database closes; the other
  instances are woken. The NATS consumer hands back the messages it pulled
  and did not store ([Shutdown](docs/deployment.md#shutdown)).
- **A job or a delivery is never taken back by the instance that holds
  it** (#124). When the outcome of an attempt waited for the database past
  the lease — a stalled database, a long batch of the recorder —, the
  next claim of the same instance took the row back and ran it again,
  although the instance knew it held it: a job done ran twice. Now the
  claims of an instance leave alone what it holds; another instance takes
  it back after the lease, as at least once wants, and the late outcome
  of the first changes nothing — it no longer ends the group of the job a
  second time (`OnGroupDone` ran twice), and it is logged as
  `jobs.superseded` / `events.superseded`. `jobs.done`, `jobs.retry` and
  `jobs.parked` are logged once the outcome is written, and
  `events.delivered` is no longer logged for an outcome the database did
  not take ([Jobs](docs/jobs.md#how-the-durable-queue-works)). The suites
  of `jobstest` move the clock only once every attempt is recorded.
- The error page of a site receives the field errors of a refused form
  (`.Errors`), which [Server-rendered pages](docs/pages.md#errors) now
  documents with the lines that show them; the `error.html` of a project
  shows `.Detail` only — add them there.
- **A request ID of fewer than 8 characters is kept** (`X-Request-Id:
  saga-1`), by the HTTP and the gRPC server and in a received event: the
  shape is 1–128 ASCII letters, digits, `-` and `_`. One that is not a
  request ID is still replaced, and the first replacement of an instance is
  logged (`http.request_id.replaced`, with the reason and without the
  value) instead of passing unnoticed.
- The guide says how a module gets the logger — in `Init`, from
  `app.Logger()`, the way that works in tests too — and that
  `slog.Default()` is not it ([The logger of a
  module](docs/modules.md#the-logger-of-a-module)).
- **A streamed response is logged when it ends.** The access log wrote
  the record of `c.SendStream`/`c.SendStreamWriter` (and of an SSE of
  Huma) when the handler returned — `latency_ms=6 bytes=-1` for a 5 s
  download — and the metrics counted it then. Now the record comes when
  the stream ends, with its whole duration, the bytes sent, `streamed=true`
  and `stream_error` when it was cut short; the request stays in
  `http_requests_in_flight` until then. `WEB__WRITE_TIMEOUT` bounds a
  write of such a stream that stalls, not the whole download, which it
  used to cut after 30 s.
- **Times read from the database are in UTC**, so an API answers
  `2026-12-10T17:22:30Z` rather than the zone of the server's machine
  (`2026-12-11T01:22:30+08:00`): the database module reads `timestamptz`
  in UTC through pgx and `database/sql` (GORM), and GORM's clock is UTC
  ([Times are UTC](docs/data.md#times-are-utc)). The instants are the
  same; what changes is how they print — a page that formats a time with
  `Format` now shows it in UTC: convert it to the user's zone there.
- **An applied migration whose file changed is reported**: gosei records
  the SHA-256 of every applied migration (`gosei_migration_checksums`);
  at the start a changed file is logged (`db.migration.changed`) and
  `migrate status` shows `file changed since` with what to do. It said
  `applied` as if nothing had changed ([Data](docs/data.md#a-migration-changed-after-it-was-applied)).
- **`gosei dev` reports an application that ends on its own** — a panic,
  `os.Exit`, a kill — with how it ended, and says that the next save
  starts it again (also a save that changes nothing); it stayed silent
  ([CLI](docs/cli.md#gosei-dev)).
- `gosei dev` rebuilds once per save when the events of the save arrive
  late: a burst whose files have the content of the last rebuild is
  dropped; a directory created with files in it (a package copied in) is
  a change. Its test no longer depends on the speed of the machine (#113).
- **`gosei db reset`, `down` and `psql` leave a database of one's own
  alone**: when the database of `.env` answers and Docker has no container
  of the project's `compose.yaml`, they say that gosei did not start it and
  what to run instead, before doing anything; `gosei db up` has nothing to
  start. `gosei db reset` ran `docker compose` and failed on an unrelated
  error of Docker ([CLI](docs/cli.md#gosei-db)).
- `gosei modules` says "contract in api.go" only for a module that has an
  `api.go` ("contract in the root package" otherwise), and lists the
  packages of `internal/` that are not modules, which the check does not
  look into; the JSON has them as `packages`. The guide said
  `internal/access` was the only such package; `internal/frontend` is one
  too, and a project may have its own ([Modules](docs/modules.md)).
- The guide says that `/metrics`, `/healthz` and `/readyz` answer without
  authentication on the application's port, and that the proxy in front
  must not route them from the internet: `/metrics` tells the volume of
  the business ([Deployment](docs/deployment.md#probes)).
- **An idle instance stops without an error whatever the deadline.** With
  the deadline of the shutdown already over (`APP__SHUTDOWN_TIMEOUT=1ms`),
  the outbox and the queue of jobs reported handlers "cut and 0
  released" and the application ended with that error, with nothing in
  hand; they report a cut only when work was in hand.
- **`events status` counts a delivery in hand as pending, not retrying.**
  The claim counts the attempt, so a delivery on its first attempt,
  delivered a moment later, was listed as retrying — and among the
  deliveries with errors, with none. A delivery is retrying once a failed
  attempt is recorded; `events_deliveries{state="retrying"}` counts the
  same ([Events](docs/events.md#metrics)).

## [v0.7.0] — 2026-12-10

### Upgrading from v0.6.0

- **`cache.Store` has `Increment`** (an atomic count with an expiry set at
  creation). A store of the application's own implements it and runs
  `cachetest.RunStoreTests`, which tests it; the in-memory and the Redis
  store have it.
- **The client address behind a proxy is read from the right of
  `X-Forwarded-For`**, and `X-Real-Ip` only without it. It was the
  leftmost entry, and `X-Real-Ip` first — both of which a client writes
  when its proxy appends to the header, so a client chose its own address
  in the access log and the limits of sign-in. Behind several proxies in a
  row (a CDN, then a load balancer), set `WEB__TRUSTED_PROXIES` to their
  networks, or the address is that of the proxy before the last one. Run
  `gosei env --write`: `.env.example` gains `WEB__TRUSTED_PROXIES`.
- `gosei routes` has a column `LIMIT`.
- **Run `gosei docs` once in a project with a React, Vue or Svelte
  frontend generated by v0.6.0**: its framework's files (the API client,
  the query layer, errors, paging, the guards, the router, their tests)
  get the marker that keeps them current from then on. The files v0.6.0
  wrote are recognised by their text; one the project changed is left
  alone — `gosei docs --offer` writes what gosei writes now next to it, in
  `<name>.gosei` — move
  the project's change into a file of its own ([The framework's
  files](docs/frontend.md#the-frameworks-files)) and copy the `.gosei`
  over it to make it gosei's again. Add `gosei docs --check` to CI if it
  is not there.
- **Pipelines and manifests are the project's own files**: a project
  generated by v0.6.0 with `--ci` or `--deploy` keeps its
  `.github/workflows/ci.yml` or `.gitlab-ci.yml` and `deploy/k8s/`, but
  gosei no longer reads, refreshes, checks or reports them — `gosei docs`
  leaves them as they are and `gosei docs --check` passes over them; the
  marker line at their end is a comment that can stay or go. Maintain them
  as any other file of the project. `gosei docs` rewrites an unchanged
  `README.md` and `AGENTS.md` without them. A script that runs `gosei new`
  with `--ci` or `--deploy`, or `gosei add ci|deploy`, fails: drop those.
  An agent that reads `gosei new --choices --json` finds the choices `ci`
  and `deploy` gone — a choice may go when gosei stops offering it; the
  fields of the listing are unchanged.

### Changed

- **`gosei docs` offers `<name>.gosei` only when it has something new**
  ([CLI](docs/cli.md#gosei-docs)). For a file edited under its marker, the
  side file is written while what gosei writes differs from what the
  marker records it wrote; copying its marker line into the file settles
  the offer. A file without a marker — a README of the project's own, or
  one whose marker the project removed — gets none unless `gosei docs
  --offer`. The side file is never rewritten with the same content, so
  `gosei docs` run twice leaves the tree as it was; `gosei docs --check`
  says per edited file whether gosei has something new for it. It stays
  out of `.gitignore`: it shows that there is something to read.

- **The features of a module are grouped by its entity** in a
  Feature-Sliced Design frontend: `gosei gen module orders` writes
  `features/order/save` and `features/order/delete` (a group, a folder
  without segments) instead of `features/save-order` and
  `features/delete-order`. Steiger's `fsd/excessive-slicing` refuses more
  than 20 ungrouped slices in a layer, which two features per module
  reached at ten modules. The features an earlier gosei wrote stay where
  they are and keep working; to move one, `git mv
  src/features/save-order src/features/order/save` and change its imports
  (`@/features/order/save`).
- `gosei env --check` names every difference of `.env.example` in one
  run, each with its variable: a refused value, a variable missing or read
  by no field, a description or a default that changed, a line `--write`
  writes otherwise, a variable out of its place or written twice
  ([Configuration](docs/configuration.md#envexample)). It named the
  unknown variables first and, once they were gone, said "out of date"
  without naming the missing ones.
- **The sign-in of own accounts has a rate limit**: 20 requests a minute
  per client address, by the API and by the form of the pages, before the
  password is checked and apart from the failures it counted already
  ([Authentication](https://github.com/ifZenElse-team/gosei/blob/v0.8.0/docs/auth.md#failed-sign-ins)). One address could keep
  the hashing of passwords busy with sign-ins that succeed. `gosei routes`
  shows it in `LIMIT`; the OpenAPI document gives the 429 of `auth-sign-in`
  `Retry-After` and `rate_limited`, so the `schema.d.ts` of a project with
  own accounts changes with `gosei gen api`.

### Added

- The framework's files of a single-page frontend keep `Retry-After`:
  `ApiError.retryAfter` (seconds, from the header — seconds or a date —,
  `retryAfterSeconds`), `formErrors(…).retryAfter`, and `userMessage` of
  a 429 `rate_limited` says how long to wait ("Too many requests. Try
  again in 45 seconds."), so the sign-in page over its limit says it
  without reading the detail; `waitInWords` words a wait for a page of
  its own ([Frontend](docs/frontend.md)). `gosei docs` brings them to a
  project whose files are unchanged.
- `web.OnRefusal(render)` among the handlers of a plain route: how the
  route answers a request its guard refuses — over a rate limit, without
  the access, a bad signature — in place of the error page; a form shows
  itself again with a message ([Pages](docs/pages.md#errors)).
- `webtest.NewBehindProxy`: the server of a test configured as a
  deployment behind a proxy (`WEB__TRUST_PROXY`, the loopback network in
  `WEB__TRUSTED_PROXIES`), the test being the proxy — the rightmost
  address of `X-Forwarded-For` is the client's, so a test of a rate limit
  by address no longer assembles the application by hand
  ([Testing](docs/testing.md#as-a-user), [HTTP](docs/http.md#rate-limits)).
- Rate limits declared on an operation or a plain route, next to its
  access ([HTTP](docs/http.md#rate-limits)): `web.RateLimit(n, per,
  web.ByIP() | web.ByUser() | web.ByHeader(name))`, several per operation,
  on a `Group` of routes too. A fixed window aligned on the epoch — at most
  `n` requests of a client in each window — counted in the cache store of
  the application (shared by the instances with Redis; per instance in
  memory, said once at start, `web.ratelimit.local`), failing open to the
  memory of the instance while the store fails; checked before the access,
  a signature and the input; 429 `rate_limited` with `Retry-After`; in the
  OpenAPI document (the 429 response, `x-gosei-rate-limits`) and in
  `gosei routes`. `web.WithClock` gives the server the clock of a test.
- Signed requests — webhooks — declared as the access of an operation or a
  route ([HTTP](docs/http.md#signed-requests-webhooks)):
  `web.Signed(web.HMAC{Secret: …})` checks `Webhook-Signature:
  t=<unix>,v1=<hex HMAC-SHA256 of "t.body">` within a tolerance (5 minutes),
  with previous secrets and several `v1`, before the body is decoded or
  validated (401 `invalid_signature`); `web.VerifierFunc` takes the scheme
  of a provider. The handler has both `Body` and `RawBody`. The server does
  not start while a signed `HMAC` has no secret. `HMAC.Sign` computes the
  header; `webtest.Client.SignedWith` signs the requests of a test.
- Package `sign` (core) ([Signed tokens](docs/sign.md)): tokens without
  storage for links in e-mail, confirmations and downloads —
  `signer.Issue(purpose, payload, sign.ExpiresIn(d))`, `signer.Verify`,
  the typed `sign.Of[T]`; bound to their purpose, 128-bit HMAC-SHA256
  compared in constant time, base64url, rotation through
  `SIGN__PREVIOUS_SECRETS`, `ErrExpired` only for a valid token. The
  `Signer` is a module that refuses to start without `SIGN__SECRET`.
- `sign.Compact[T](signer, purpose)`: the typed view of a value of fixed
  size — `uuid.UUID`s, `uint16`s — laid out in bytes, a
  `sign.CompactToken[T]` whose `Issue` returns the token alone (every
  value of the type encodes; an application on `main` that kept the view
  in a `sign.Token[T]` field names `sign.CompactToken[T]` and drops the
  error of `Issue`); two UUIDs are a token
  of 66 characters, where their JSON through `sign.Of` is 139. A token of
  `Compact` never verifies as one of `Of` or `signer.Issue`, nor the other
  way round; tokens of `Of` and `Issue` are unchanged. The guide has a
  recipe for verifying the tokens of an application's earlier format
  ([Signed tokens](docs/sign.md#moving-from-tokens-of-your-own)).
- `cache.CounterOf(store, namespace)`: a counting view of the cache store,
  `Increment(ctx, key, window)`, with the failures of the store counted,
  logged and skipped like those of `cache.Of`.
- `WEB__TRUSTED_PROXIES`: with `WEB__TRUST_PROXY`, the networks of the
  proxies; forwarding headers from another peer are ignored, and trusted
  hops are skipped in `X-Forwarded-For`
  ([HTTP](docs/http.md#client-address)).
- The project `AGENTS.md` asks for a rate limit on public endpoints that
  change something, `web.Signed` for webhooks and `sign` for links in
  e-mail, and lists `sign.md`.


- The guide and the project `AGENTS.md` say how a response tells an absent
  list from an empty one: `omitzero` (a nil slice left out, an empty one
  sent as `[]`, and a request decoded alike), where `omitempty` leaves out
  both ([HTTP](docs/http.md#lists)). `web` already honoured both tags; a
  test now holds it.
- `goseitest.Child(t, name, env...)` runs a test of the same test binary
  in a process of its own, to be killed (`Kill`, SIGKILL) in the middle of
  its work; `WaitFor` waits for a line it writes, `Output` returns what it
  wrote, `goseitest.IsChild(t)` tells the child. Standard library only
  ([Testing](docs/testing.md#an-instance-killed)).
- The durable queue logs `jobs.reclaimed` (warn) when it takes back a job
  whose lease ran out — the instance that ran it died, or its handler
  outlived the lease — with the kind, the job ID, the new attempt and
  `lease_ended` ([Jobs](docs/jobs.md#logs)). Before, the next attempt's
  `jobs.done … attempt=2` was all an operator saw.
- **The project's own section in `README.md` and `AGENTS.md`**: both end
  with a region, between `<!-- gosei:project … -->` and
  `<!-- /gosei:project -->`, that the marker does not cover. What the
  project writes there leaves the document as gosei wrote it, and `gosei
  docs` and `gosei add` carry it over when they rewrite the rest; written
  anywhere else, the document is the project's, as before. The marker of
  the documents is `format=2` (the hash leaves the region out); documents
  of `format=1` are still recognised and are rewritten with an empty
  region. A document edited by hand gets the region in `<name>.gosei`:
  move the project's section into it and copy it over to make the
  document gosei's again ([CLI](docs/cli.md#gosei-new)).
- **The framework's files of a frontend are kept current.** In a React,
  Vue or Svelte frontend with the skeleton, the files that are the
  framework's logic — `client.ts`, `query.ts`, `queryClient.ts`,
  `errors.ts`, `paging.ts`, `access.ts`, `session.ts`, their tests, the
  router, and `shared/api/index.ts` of Feature-Sliced Design — end with
  the marker of the files of shipping in a `//` comment. `gosei docs` and
  `gosei add` refresh each one while it is unchanged and write a missing
  one; an edited one is the project's and gets `<name>.gosei` next to it
  when what gosei writes for it changes;
  `gosei docs --check` fails on one behind. The versions of the libraries
  they are written for are compared with `package.json`, which is only
  read: an older one is reported with the `npm install` that takes it.
  The routes, the shell, the pages and the rest stay the project's and
  are never refreshed ([The framework's
  files](docs/frontend.md#the-frameworks-files)).
### Fixed

- A call of `httpclient` ended by the deadline of its context is a timeout
  again (`net.Error`, `Timeout()`): the error that names where the call went
  hid it whenever the deadline fired before the client's own timer.

- An operation whose `RawBody` is tagged with a JSON content type is
  refused when it is registered, with the way out: Huma validated every
  JSON body against the schema of `RawBody`, a binary string, and answered
  422 to every request.
- An application stopped right after it started no longer waits for the
  whole shutdown timeout: the HTTP server accepted for ever when the stop
  came before it took its socket.
- A client address forged in `X-Forwarded-For` or `X-Real-Ip` behind a
  proxy (see Upgrading).
- A form a browser posts and the server refuses before its handler (a
  rate limit, a cross-site request, a body too large) shows the site's
  error page instead of a JSON problem: the page was shown for `GET`
  only. The sign-in form of own accounts over its rate limit is the
  sign-in page again, saying how long to wait (`SignInPage.RetryAfter`).
- `nullable:"true"` on a member whose type is a struct no longer makes
  the application panic at start-up in Huma: the server does not start,
  with an error naming the member, the type declaring it and the way that
  works — the struct says it may be `null` with the field
  ``_ struct{} `nullable:"true"` `` (`docs/http.md`, "An object that may be
  null"), which the document shows as `type: [object, "null"]`.

### Removed

- **gosei no longer generates pipelines of a CI or manifests of a
  deployment**: they are the work of whoever operates the service, not of
  the framework ([Deployment](docs/deployment.md)). Gone are `gosei new
  --ci` and `--deploy` (the two questions of the wizard, and their entries
  in `gosei new --choices [--json]`), `gosei add ci` and `gosei add
  deploy`, the templates of the GitHub workflow, the GitLab pipeline and
  the Kubernetes manifests, and their refresh and check in `gosei docs`.
  The flags and the commands answer with an error that says so. The
  `Dockerfile`, `.dockerignore`, `gosei add docker` and `gosei build
  --image` stay.

## [v0.6.0] — 2026-12-09

### Upgrading from v0.5.0

Everything an application written on v0.5.0 must check or change, by
where it shows. Read it whole before moving: the first list changes what
clients of the API see.

**Moving the project.** Until the release, build on a commit of `main`:
`gosei pin <commit>` requires every gosei module the project requires at
that commit and tidies — it also drops the `replace`s and placeholder
versions of a project created with `--local` ([CLI](docs/cli.md#gosei-pin),
"An unreleased framework") — a pseudo-version per module, no `replace`, so
the project builds anywhere.
A `replace` to a directory only works where that directory exists. Then
run `gosei docs`: it refreshes the `README.md` and `AGENTS.md` of the
project while they are still what gosei wrote (see the marker, below), and
for one edited by hand writes the new text next to it (`AGENTS.md.gosei`)
to take the new rules from. These notes are cumulative for the release:
they list everything since v0.5.0, not since a commit of `main`, so a
project that follows `main` reads the whole section at every move and
skips what it has already done.

**What clients of the HTTP API see** — tell their owners, regenerate the
clients (`gosei gen api`):

- **Lists in requests refuse `null`.** A required slice member (no
  `omitempty`) that a client sends as `null` is 422 at the member; it was
  accepted as an empty list. Tag it `nullable:"true"` where `null` must
  stay accepted. An optional member (`omitempty`) that is `null` is absent,
  as before.
- **Lists in the document are not nullable.** `[array, null]` became
  `array` everywhere: a generated TypeScript type is `T[]` instead of
  `T[] | null`. A nil slice in a response is sent as `[]`, also inside
  items; a member that must be sent as `null` says `nullable:"true"`.
- **Unknown query parameters are refused** with 422 `invalid_argument` at
  `query.<name>`, with the value sent. A client that sends a parameter the
  operation does not declare (a cache buster, an obsolete `limit`) fails
  until the operation declares it or the client stops sending it.
- **Path parameters are percent-decoded.** `GET /v1/files/a%20b` gives the
  handler `"a b"`; it got `"a%20b"`. An application that unescaped a path
  parameter itself now decodes twice: drop its `url.PathUnescape`. A
  malformed escape is 400 `bad_request`.
- **Invalid input has one code, `invalid_argument`.** v0.5.0's guide let
  an application answer invalid input with a code of its own
  (`web.Error(422, "invalid_slug", …)`); `web.ErrorCodes` now panics on 422
  with any other code, and the guide makes a refusal of a valid request a
  409. Move each such answer, and tell the clients:
  - input that breaks a rule → `web.Invalid(web.FieldError("body.slug",
    message, value).WithCode("invalid_slug"))`, and declare the rule with
    `web.FieldCodes(http.StatusUnprocessableEntity, "invalid_slug")`: the
    client branches on `errors[].code` at the location, where it branched
    on `errorCode`;
  - a valid request refused because of the state of things (`no_changes`,
    `already_paid`) → `web.Conflict(code, detail)`, declared with
    `web.ErrorCodes(http.StatusConflict, code)`.
- **`errors[]` may come with any status below 500**, each entry with an
  optional `code`; a refusal about one member of a list names it there
  (`web.Conflict(code, detail, web.FieldError(…))`) instead of in
  `detail`. A client that read a location out of `detail` reads
  `errors[].location`.
- **Every 401 has the errorCode `unauthenticated`.** A 401 without a code
  of its own (`web.Unauthorized("", …)`, `huma.Error401Unauthorized`, a
  `fiber.ErrUnauthorized`) was reported as `unauthorized`. A client that
  branched on `unauthorized` branches on `unauthenticated`.
- **Schema names** of types that started with their package name only
  letter by letter get the prefix: `forms.FormSummaryResponse` is
  `FormsFormSummaryResponse`, and its page `PageFormsFormSummaryResponse`.
  Names that start with the package name as a word (`FormsListResponse`,
  `HelloResponse`) do not change.
- **`uuid.UUID` is `format: uuid`** in the document: a malformed UUID in a
  body is 422 at the member instead of at `body`. A `format:"uuid"` tag
  added as a workaround is no longer needed (it does no harm).
- **The errors of an upload are at `body.<part>`**: a missing or refused
  file was at the bare name of its part (`file`), a value at
  `form.<name>`.
- **`GET /v1/auth/me` is public and answers `{"user": …}`** — or `{}`
  when nobody is signed in, with 200 instead of 401 `unauthenticated`.
  A page that asks who is signed in no longer logs a failed request for
  every visitor. A client that read the user from the body reads
  `body.user`, and one that took the 401 for "nobody" takes the missing
  `user`: in a generated frontend, `me()` in `src/api/session.ts`
  (`src/shared/api/`) becomes
  `const { user } = await unwrap(client.GET('/v1/auth/me')); return user ?? null`
  — `gosei gen api` makes the old one a type error. Every other operation
  of a signed-in user still answers 401.

**Authentication** changes nothing until it is added. An application
without an authenticator behaves as before: undeclared operations are
public. Once a way of signing in is registered (`gateway.New`,
`session.New`, or `gosei add auth`):

- every operation and plain route that declares no access **requires a
  signed-in user** — declare `web.Public()` on those that must stay open;
- a gRPC method whose service is registered without `Registrar.With`
  requires a signed-in caller too;
- tests of the declared operations add `webtest.Auth()` and act with
  `c.As(…)`; where a table refers to `gosei_auth_users (id)`, they act as a
  real user, `sessiontest.User(t, c.App)` — a made-up ID breaks the key
  (and the 500 now shows why, below).

**Go code that no longer compiles**, or compiles and means something else:

- `web.Problem` no longer embeds `huma.ErrorModel`: it has the same
  members itself, and `errors[]` is `[]*web.ErrorDetail`. Code that
  declared `[]*huma.ErrorDetail` to collect the arguments of `web.Invalid`
  declares `[]*web.ErrorDetail`; `p.ErrorModel.Detail` is `p.Detail`.
- `jobs.Info.ID` is a string, a UUID, like the ID of an event:
  `jobs.Info{ID: jobs.NewID()}` in `jobstest.RunWith`, and a `uuid` or
  `text` column where a handler stores the job ID.
- A hand-written `jobs.Enqueuer` (a fake in a test) implements
  `EnqueueMany`; a hand-written `cache.Store` implements `GetMany`.
- **A project already on a commit of `main` with jobs** (they came after
  v0.5.0): a group is a kind and a key. `jobs.Group(key)` is
  `jobs.Group(kind, key)` — `jobs.Group("campaigns.mailing", id.String())`
  where it was `jobs.Group("campaign:" + id)`; `Tracker.Progress(ctx,
  group)` is `Progress(ctx, kind, key)`; `jobs.Info.Group` and
  `jobstest.Call.Options.Group` are a `jobs.GroupID` (`.String()` gives
  `"campaigns.mailing:42"`). A hand-written `jobs.Tracker` takes the kind
  and the key. Rows enqueued before keep their old key, which has no kind:
  their jobs run, their progress is read under the old string only by
  `jobs status`. Then delete what the application built for what groups
  now do: a state row read by every job to pause (`PauseGroup` in the
  transaction of the change), a counter of finished jobs and its event
  (`SealGroup` and `jobs.OnGroupDone`), a chain of `jobs.At` for a
  schedule a user chooses (`jobs.Scheduler`) — see [Jobs](docs/jobs.md#groups).
- A frontend that copied the skeleton and reads `meta.invalidates` as a
  string: it is a list of modules now (`mutationOptions(…, { invalidates:
  [...] })`).
- The constructors `web.Error`, `web.BadRequest`, … and `problem.New`, …
  take field errors after the detail: a function value of their old type
  (`func(code, detail string) error`) needs a wrapper.
- `web.Router.Fiber()` returns a router that guards its routes; an
  `Access` value is refused by `Use` (declare it on a route or a `Group`).
- `webtest.Client` keeps cookies like a browser and uses its own HTTP
  client instead of `http.DefaultClient`.

**`main.go` and the configuration** — nothing breaks without these, but
the commands keep failing on a missing setting and there is no `env`
command:

- load the configuration through the application:
  `err := config.Load(&cfg)` and
  `app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))` instead of
  exiting on the error of `config.Load`; drop the `fmt`/`os` imports if
  nothing else uses them. A setting that is not set then stops serving,
  not `gosei routes`, `openapi` or `gen api`;
- run `gosei env --write` once: `.env.example` is rewritten from `Config`
  (local values kept, hand-written comments replaced by the `doc` tags —
  move an explanation of a framework section's variable into a `doc.KEY`
  tag of the section field), and add `gosei env --check` to CI; it now
  fails on a value the configuration refuses, which `--write` used to
  keep. `gosei env --check .env` says what the local `.env` lacks or
  misspells;
- a section wrapped only to require a key of a framework section
  (`NotifierConfig` embedding `httpclient.Config` with a `Validate`)
  becomes ``Notifier httpclient.Config `required:"BASE_URL"` ``.
- **`httpclient.Config` refuses, when the configuration loads, a base URL
  that is not an absolute `http` or `https` URL** — also a sentinel of the
  application such as `TRACKING__BASE_URL=off`, which nothing refused
  before. The one way to switch an optional service off is an empty base
  URL: drop the sentinel (and a section wrapped only to carry it, with a
  `Validate` that required the URL unless off), and in `main.go` register
  the client and the module that uses it only when the base URL is set
  ([HTTP client](docs/httpclient.md#an-optional-service), "An optional
  service"). An empty `TARGET` of `rpc.ClientConfig` is likewise "not
  configured": the client starts and its calls fail, where `Init` refused
  it — mark it ``required:"TARGET"`` where the service is needed.
- What a module needs only to serve is checked when it starts, not in
  `Init` and not when the configuration loads: the gateway's trust
  (`GATEWAY__TRUSTED_NETWORKS` or `GATEWAY__SECRET`), the settings of the
  database (`DATABASE__URL`, or `HOST`, `USER` and `NAME`; also checked by
  `migrate`), the name of an application with a broker (`APP__NAME`) — so
  `routes`, `openapi` and `gosei gen api` run without them. Serving
  without them still fails, at the start.
- The `Validate` of an application's section now runs also when required
  variables are missing, and its problems are reported with them. One
  that refused an empty value ("the URL is required unless …") therefore
  refuses the commands too, which ran while only required variables were
  missing: say "required" with the `required` tag and keep `Validate` for
  the shape of what is given
  ([Configuration](docs/configuration.md#where-a-setting-is-checked)).
- The problems of the framework's sections name the variable of the
  application's section (`ORDERS__CA_FILE`, `CACHE__ADDRESS` of whatever
  the section is called) and give the example of the variable; they
  hard-coded `DATABASE__`, `CACHE__`, `BROKER__`, `AUTH__` and the example
  `http://notifier:8080`. A test that compared the text of such an error
  compares the new one.

**At run time**:

- A failure to start or to run is printed on the standard error (`error:
  start db: …`), besides the log record, which now exists for `Init`
  (`app.init.failed`) and for a configuration that does not load
  (`app.config.failed`) too, and names the module of `app.run.failed`
  (`module`, with the error of the module alone in `err`). An alert that
  matched the whole `err` of `app.run.failed` (`run <module>: …`) matches
  the record's `module` and `err`.
- The outbox and the durable queue of jobs bring new migrations of their
  own (`gosei_outbox_unheard`; the `uid` of a job, `gosei_jobs_groups`
  with the state of a group, dynamic schedules in
  `gosei_jobs_schedules`), applied at startup like their others and
  compatible with instances of an earlier version still running — except
  that such a worker deletes finished jobs without counting them in the
  progress of their group, and ignores a pause of a group.
- An event published while no module subscribes to it, and not public, is
  logged `events.unheard` at WARN once per instance and event: subscribe
  to it, make it public, or stop publishing it.
- `jobs status` shows a job by its UUID, and `jobs retry` / `jobs cancel`
  take it.
- gormdb logs expected refusals at DEBUG: a unique, foreign key or check
  violation is no longer an ERROR record; an alert that counted them must
  look at the answers (409) instead.
- A call of `httpclient` that got no answer names the URL it went to:
  a test that compares the exact text of such an error sees
  `calling <url>:` added.

**Modules with GORM generated before v0.6.0** answered a create on Linux
with times the next read did not repeat (`createdAt` `…693181294`, then
`…693181`): GORM took them from the clock, with nanoseconds there, and
PostgreSQL keeps microseconds. With v0.6.0 `gormdb` takes GORM's clock at
microseconds, so the times GORM sets are the stored ones without a change
of code — but a time the application sets (a `ConsentAt: time.Now()` in
the service) is still answered as it was given. Fix each repository by
hand as the generated one does now:

- `Create`: `r.orm.Conn(ctx).Clauses(clause.Returning{}).Create(&rw)`
  (import `gorm.io/gorm/clause`): PostgreSQL returns the stored row and
  GORM scans it into `rw`.
- `Update`: `Model(&rw).Clauses(clause.Returning{}).Where("id = ?",
  id).Updates(set)` with `var rw row`, then `rw.toDomain()` — one
  statement instead of `Updates` and `Get`; `RowsAffected == 0` is still
  not found. A repository that reads the row back after `Updates` is
  already right.
- In the tests, compare the answer of every write with a fresh read on
  every time of the item, not only `createdAt` and `updatedAt`. A Mac does
  not show this (its clock has microseconds); CI on Linux does.

**Tests**:

- `RequireProblem` fails on an error answered as plain JSON
  (`application/json`) rather than `application/problem+json`: a plain
  route that wrote its error with `c.JSON` returns the error instead
  (`return web.NotFound(…)`), and the server answers it as a problem.
- A test that sent its own request as a user by finding the authenticator
  among `c.App.Modules()` and setting `authtest.Header` uses
  `c.As(id, roles…).Header()`.
- A failing test prints the log of the application, and an unexpected
  5xx shows what was logged for its request (`goseitest.New`, and so
  `webtest` and `rpctest`). A passing test prints nothing.
- A test that copied a module's adapter of events to prove a rollback uses
  `datatest.FailNextCommit(t, db, table)` with the module as `main.go`
  assembles it.
- Test databases are named `gosei_test_<unix time>_<random>` and swept
  when left behind; the leftovers of earlier versions
  (`gosei_test_<16 hex>`) are not: drop them by hand once.

**The CLI and the generated files**:

- A project with authentication names its roles in `internal/access`
  (`docs/auth.md`, "The model"). A project made before has none: write
  `internal/access/access.go` with a constant per role (`const Admin =
  "admin"`) and replace the role literals of the modules
  (`web.Role("admin")` → `web.Role(access.Admin)`); a service behind a
  gateway that wrote the gateway's names (`web.Role("system_user",
  "passport.admin")`) declares its own role and maps the gateway's in the
  deployment: `GATEWAY__ROLE_MAP=system_user:admin,passport.admin:admin`.
  Run `gosei env --write` to get the new variable into `.env.example`.
- `web.Config` has `DrainDelay` (`WEB__DRAIN_DELAY`): `gosei env --check`
  fails until `gosei env --write` adds it to `.env.example`.
- `gosei routes`, the `routes` command and `gosei grpc-methods` print an
  `ACCESS` column (the last one: a script that reads the earlier columns
  by position still reads them).
- `gosei new` asks the kind of project first. A script that feeds the
  wizard its answers line by line (`ACCESSIBLE=1`) answers one question
  more at the start (an empty line keeps `app`), and one after gRPC when it
  answers yes (its port). Scripts with flags and `--yes`, or without a
  terminal, create the same project as before, apart from the stack and
  the marker in `README.md` and `AGENTS.md`; they now print which stack
  choices were left to defaults.
- **`README.md` and `AGENTS.md` of a project end with a marker.** A
  document still as v0.5.0 (or v0.4.0) wrote it is recognised as before
  and rewritten in the current form, with its marker, by the next
  `gosei add`; from then on the marker recognises it. Do not remove the
  marker from a document you want `gosei add` to keep current; remove it
  — or edit the text — to keep the document as yours.
- **Generated modules have UUID keys and soft delete**, and a rule of the
  service answered with `web.Invalid`. Modules generated by v0.5.0 keep
  working unchanged and are never converted; `gosei gen module` writes the
  new kind next to them. A frontend added later (`gosei add frontend`)
  calls a module of the new kind only.
- **A React, Vue or Svelte frontend generated before is not converted.**
  The CLI tells it by the missing `query.ts` next to its client:
  `gosei gen module` keeps writing the plain calls of a module there
  (`latestOrders`, `createOrder`) and no page, and says so;
  `gosei add auth session` keeps writing the account block; its README.md
  and AGENTS.md keep describing it. "Adopting the skeleton" in
  `docs/frontend.md` lists what to copy from a new project to get the
  router, the query layer and the pages of modules. The calls template
  is the same as before; an Astro site keeps it too.
- `gosei new --local` points only the modules the project uses at the
  checkout.
- **Every new project gets a `Dockerfile` and `.dockerignore`**, whatever
  the flags: `gosei new` with the flags of before creates the same project
  plus those two files, a "Ship" section in `README.md`, the guide page
  `deployment.md` and `gosei build --image` in `AGENTS.md`. The wizard asks
  two questions more after the HTTP port — CI and deployment, both `none`
  by default: a script that feeds it its answers (`ACCESSIBLE=1`) answers
  two lines more before git. They are no stack choices: `--explicit` does
  not require them. A project made before gets the files with
  `gosei add docker` (and `gosei add ci …`, `gosei add deploy k8s`).
- `gosei build` builds with `-tags timetzdata`: the binary carries the zone
  database, about 450 kB more.
- `gosei docs` and `gosei add` also regenerate the `Dockerfile`, the
  pipeline and the manifests while they are unchanged, and `gosei docs
  --check` fails when one is behind.

### Added

- Deployment ([docs/deployment.md](docs/deployment.md)): every project
  gets a `Dockerfile` — a Node stage for a JavaScript frontend (`npm ci`,
  the build into `internal/frontend/dist`), a Go stage with the modules in
  a cached layer and a static binary carrying the time zones, and
  `gcr.io/distroless/static-debian13:nonroot` as user 65532, which writes
  nothing, so the root filesystem may be read-only; `HEALTHCHECK` runs the
  binary's `health` command; the images, `GOPROXY` and `GOPRIVATE` are
  build arguments. `gosei build --image [tag] [--build-arg …]` builds it
  and refuses a `replace` to a directory or a frontend without its lock
  file. `gosei new --ci none|github|gitlab` writes the pipeline that runs
  what a change must pass — formatting, vet, the tests with PostgreSQL
  (Redis, NATS when used), `gosei env/docs --check`, `gen proto`/`gen api
  --check`, the frontend's checks — with the gosei of the framework
  version `go.mod` requires, then builds the image, pushed only when
  `PUSH_IMAGE` is `true`. `--deploy none|k8s` writes plain manifests for
  `kubectl apply -k` in `deploy/k8s`: the Deployment with its probes and
  the securityContext of the image, the Service, a ConfigMap made from
  `.env.example`, a template of the Secret with the keys marked secret.
  `gosei add docker`, `gosei add ci github|gitlab` and `gosei add deploy
  k8s` add them to an existing project.
- `web` drains on shutdown: from the request to stop, `/readyz` answers
  503 (`"reason": "shutting down"`) while requests are still served, each
  response closing its connection, for `WEB__DRAIN_DELAY` (`0s` by
  default; `5s` behind a load balancer); then the server stops accepting
  and waits for the requests in flight for the rest of
  `APP__SHUTDOWN_TIMEOUT`. A delay not shorter than the shutdown timeout
  refuses to start.
- The `health` command of the application binary (`web`): asks the running
  server of the same configuration for `/healthz` (`--ready`: `/readyz`)
  and fails unless it answers 200 — the `HEALTHCHECK` of an image without
  a shell or `curl`.
- **Groups of jobs are steered while they run.** `jobs.Groups` —
  `PauseGroup`, `ResumeGroup`, `CancelGroup`, `SealGroup` (each
  `(ctx, kind, key)`) — implemented by the in-memory runner and the
  durable queue, in the transaction of the caller with the queue. They act
  on waiting jobs and never on a running one: a running job of a paused
  group that fails waits for its retry with the others, of a cancelled
  group it is cancelled instead of retried; jobs enqueued into a paused
  group wait, into a cancelled one are stored cancelled. Each changes the
  row of the group only (measured on 100 000 jobs: 5 – 30 ms); once a
  pause is committed no job of the group is claimed. `jobs.Counts` gains
  `Paused` and `Final()`; the totals stay right through a pause, a resume,
  a cancellation and the retention. `jobs pause|resume|cancel --group
  <kind>:<key>`, and `jobs status` lists the groups that have not ended,
  with their state and whether they are sealed. The claim and the record
  of outcomes lock the row of the group (`FOR SHARE`): `BenchmarkThroughput`,
  whose 50 000 trivial jobs are all in one group, runs about a third
  slower ([Jobs](docs/jobs.md#throughput)).
- **The end of a group**: `jobs.OnGroupDone(r, kind, handler)` registers
  the job that runs when a group of the kind is sealed and every job of it
  is final, with the final counts (`jobs.GroupDone`). It is enqueued in
  the transaction that made the group done and runs at least once; once
  per time the group becomes done (a `jobs retry` or a late job opens it
  again). `jobstest.RunGroupDone` runs it in a test.
- **Schedules that are data**: `jobs.Scheduler` — `Schedule(ctx, name,
  spec, zone, job)`, `Unschedule`, `Scheduled` — with the guarantees of
  `jobs.Every` (one enqueue per tick across instances, the latest missed
  tick once, the rules of the clocks), in the transaction of the caller
  with the queue, named in the namespace of the module of the job
  (`newsletters.issue-<id>`), listed by `jobs status` as dynamic.
- `jobstest.Recorder` is a `jobs.Groups` and a `jobs.Scheduler` too
  (`GroupState`, `Schedules`); `jobstest.RunGroupTests` and
  `RunScheduleTests` are the behaviour every implementation has.
- `web.InvalidAll(errs)` and `problem.InvalidAll(fields)` report the field
  errors of a slice as `Invalid` does, and return nil for an empty one,
  like `errors.Join`.
- `gosei gen module <name> --pipeline`: a module that is work in the
  background, with no CRUD — one typed job (`<name>.process`) with an
  idempotent handler, the table of its items and its migration, a
  repository on the project's storage, `Submit`/`Item` in `api.go`, and
  tests through the queue's `Wait` and `jobstest`. It is registered with
  the `queue` of `main.go`; without one, the command prints the lines to
  add.
- `gosei pin <version|commit|branch>`: requires every gosei module of the
  project at one release or commit, drops the `replace`s and placeholder
  versions of `--local`, and tidies. It changes nothing on an unknown
  reference, offline, or on a `replace` it did not write.
- Frontend skeleton: `postQueryOptions` — the query of a POST operation
  that changes nothing (a preview, a lookup by a token), typed by
  `schema.d.ts`, with the body in its key.
- Frontend skeleton: `mutationOptions(method, path, { invalidates: [...] })`
  refetches the queries of other modules too; `meta.invalidates` is a
  list, and `belongsTo` takes one module or several.
- Frontend skeleton: `shell: false` in `routes.ts` draws a page without
  the shell (a public page opened from a mail); its `access` still
  applies.
- Frontend skeleton: `mayDo(user, access)` in `access.ts` — whether the
  user may use a button that needs the access.
- Frontend skeleton: `style.css` styles `textarea` and `select` like
  inputs and marks the classes the components use.
- docs: `docs/frontend.md` "Recipes" — a page outside the shell, the
  classes of the skeleton, a 409 of one field, refreshing another module,
  a POST that only reads, buttons for some roles, long texts, a form in
  steps, a live preview with debounce; `docs/modules.md` "A state change
  across two modules" (the idempotent contract call first, then the own
  transaction; one transaction when the caller owns the group of jobs);
  `docs/events.md` "What a handler needs of the request" (declared as a
  header of the operation, carried in the event); `docs/data.md`: GORM
  sets `UpdatedAt` only on the struct given to `Model` — answer an update
  with the row read back, as the generated repository does;
  `docs/cache.md`: `GetOrLoadMany` caches a value the load returns, zero
  included, and a key it leaves out only with `WithNotFound`; `docs/jobs.md`:
  `jobs.Rate` counts claims, so handler start times bunch slightly, and a
  test counts them with a `jobstest.Clock`.

- `gosei docs [--check]`: refreshes `README.md` and `AGENTS.md` of a
  project to what this gosei writes, while their marker says they are
  gosei's, and reports per file — up to date, updated, or edited by hand
  and left alone with the current text in `<name>.gosei` to compare.
  `--check` fails when one gosei wrote is behind, for CI. `gosei dev` says
  once when a document is behind. The marker now names `gosei docs` too.
- `data.DB.WithAfterCommit`: hands `data.DB.AfterCommit` to the owner of
  a transaction that is not one of `Tx`; gormdb calls it, so that
  `db.AfterCommit` inside `orm.Tx` waits for the GORM commit.
- `webtest.Client.Header()`: a copy of the headers the client sends — those
  of `With` and the user of `As` —, so that a request the test sends
  itself (its own `http.Client`, a stream, a WebSocket dial) acts as the
  same user.
- A generated project with authentication names the roles of the
  application in one place, `internal/access` (`const Admin = "admin"`): a
  package of constants that modules import — `web.Role(access.Admin)` —,
  not a module. `gosei new --auth …` writes it, and `gosei add auth`
  when the project has none; the module template, `AGENTS.md` and
  `docs/auth.md` refer to it, and `docs/modules.md` says why it is the one
  package of `internal/` that is not a module.
- `gosei env --check .env` (the `env` command of the application): checks
  a local configuration against the `Config` struct — a variable of a
  section that no field reads (a misspelt name), a required one not set, a
  value the configuration refuses, a value `.env.example` sets that the
  file does not.
- `auth/gateway`: `GATEWAY__ROLE_MAP` (`gateway.Config.RoleMap`) maps the
  roles a gateway sends to the application's
  (`system_user:admin,passport.admin:admin`), so that modules declare
  access in the application's words; with a map, a gateway role not in it
  is dropped. `gateway.Config` has a `Validate`: the networks, the length
  of the secret, distinct headers and the pairs of the map, each naming
  its variable, when the configuration loads.
- `config`: the tag `example:"value"` on a variable, and `doc.KEY` and
  `example.KEY` on a section field — the application's description and
  example of a variable of a framework section
  (``Tracking httpclient.Config `doc.BASE_URL:"the analytics service; empty: tracking is off"` ``).
  `config.Var.Example`; `gosei env`, `.env.example` and the problems of
  the variable show it (`e.g. http://analytics:8080`).
- `sessiontest.User(t, app, roles…)` (in `auth/session`): a real user of
  the accounts of the application under test, for a test that acts as a
  user where a table refers to `gosei_auth_users (id)`. The generated
  module tests of a project with own accounts register the accounts and
  act as such a user (HTTP, pages and gRPC).
- `goseitest` keeps the log of the application in memory: a failing test
  prints it through `t.Log`, `webtest`'s `RequireStatus` and
  `RequireProblem` add the records of the request to the failure of an
  unexpected 5xx, and `goseitest.Logs(app, requestID)` returns them.
- Field errors carry the stable code of their rule: `problem.Field.Code`,
  `web.ErrorDetail.Code`, set with `WithCode`; `web.FieldCodes(status,
  codes…)` declares them per operation in the OpenAPI document (an enum on
  `errors[].code`); the gRPC server sends them as the `reason` of the field
  violations and `rpc.Problem` reads them back.
- `web.Error` and its friends, and `problem.New` and its friends, take
  field errors: a refusal of any status names the members it is about in
  `errors[]`.
- The generated module refuses a name of spaces only — a rule of its
  service, answered with `web.Invalid` at `body.name` and the code
  `core.RuleBlank`, declared with `web.FieldCodes` — and stores a name
  without the spaces around it; its tests cover it on both transports.
- The generated client: `formErrors` keeps per field the code of the rule
  the backend gives (`errors.rules`), and `FieldCode<method, path>` is the
  union of the rules an operation declares; a refusal that names members in
  `errors[]` gives its detail and its members to their fields.
- Uploads: `docs/http.md` "Uploads" (`huma.MultipartFormFiles`, the
  limits, errors at `body.<part>`) and `webtest.Client.Upload(path,
  values, files…)`.
- `gosei gen module <name> --bare`: a module without storage and routes,
  for one that reacts to events, executes jobs or calls another service.
- `datatest.FailNextCommit(t, db, table)`: the database refuses the commit
  of the next transaction that writes to the table, after the code under
  test ran, so a test proves with the module as `main.go` assembles it
  that its row, event and job are rolled back together (`data.DB.Tx` and
  `gormdb.DB.Tx`).
- `gosei modules` lists, per module, the events it publishes with who
  receives each (the subscribing modules, the broker, or no subscriber),
  the events it subscribes to with their publisher, and the kinds of jobs
  it executes — read from the sources by the conventions of
  `docs/events.md`; an event of a contract nobody receives is a note of
  `--check`. `archtest.Project` gains `Events`, `archtest.Module` gains
  `Publishes`, `Subscribes`, `External`, `Jobs`.
- An event published while no module subscribes to it, and not public, is
  logged at WARN once per event name (`events.unheard`) by the bus and the
  outbox; the outbox records it in `gosei_outbox_unheard` (a new migration
  of its own, in the transaction of the publisher), and `events status`
  lists those events with their count and last time.
- `httpclient.Idempotent(ctx)`: the requests sent with the context are
  safe to retry whatever their method, for a service that takes its
  idempotency key in the body (and for the calls of a third-party SDK).
- `httpclienttest.Server.OnFunc(pattern, answer)`: a fake answers each
  request with a function of it, not in the order of the calls;
  `Request.PathValue` reads the wildcards of the pattern.
- `required:"KEY,…"` on a section field of the configuration makes those
  variables of a framework section required: ``Notifier httpclient.Config
  `required:"BASE_URL"` ``.
- `config.Invalid(field, message)`: a `Validate` reports a problem of a
  field, and `config.Load` names its variable (`NOTIFIER__BASE_URL is not
  …`). `httpclient.Config` validates its base URL so, at load time.
- `config.RequiredError`, `config.Missing(err)`, `config.ReadDotenv`.
- `gosei.WithConfig(&cfg, err)`: the application refuses to serve with a
  configuration that does not load (`gosei.ConfigError`, printed with
  every problem). The commands of the modules still run when the only
  problems are required variables that are not set, after a warning
  `config.incomplete`.
- The built-in command `env` of the application binary, and
  `gosei env [--write|--check]`: the configuration variables,
  `.env.example` written from the `Config` struct keeping its values, and
  the check for CI (#8).
- `cache.Cache[T].GetOrLoadMany(ctx, keys, load)`: the values of a page of
  keys with one read of the store and one call of `load` for the keys
  that missed; loads are shared per key with `GetOrLoad` and other
  batches. `cache.Store` gains `GetMany` (one `MGET` on Redis);
  `cachetest.RunStoreTests` covers it.
- `jobs.Enqueuer.EnqueueMany(ctx, []jobs.Item)`: many jobs, each with
  options of its own, all or none, in one statement of the durable queue
  in the transaction of the context; the runner and `jobstest.Recorder`
  implement it. `BenchmarkEnqueueMany`.
- The progress of a group (`jobs.Tracker.Progress`) counts the finished
  jobs the retention deleted: the durable queue keeps their counts per
  group in `gosei_jobs_groups` (a new migration of the queue), the runner
  for the life of the process.
- Guide: development data as a module of the application
  (`docs/application.md`), filtering one module's rows by a relation
  another owns (`docs/modules.md`), building a project on an unreleased
  commit (`docs/cli.md`).

- `gosei new` asks first what is being built: an application
  (`--kind app`, the default) or a microservice (`--kind service`) — the
  same architecture, a preset over which questions follow and what they
  suggest. A service is asked no frontend, its authentication defaults to
  the gateway headers, and with a database it is asked for a broker; an
  application keeps the defaults of before. Every flag stays valid with
  either kind.
- `gosei new --broker nats` (and `gosei add broker nats`): NATS JetStream
  wired with the outbox — `nats.New(cfg.Broker)` before
  `outbox.New(db, cfg.Events, outbox.WithBroker(broker))`, `app.Use(box)`
  after the modules, the `Events` and `Broker` sections in `config.go`, the
  `BROKER__…` settings in `.env`, the `events/nats` dependency. It needs a
  database and is refused without one.
- `gosei new --choices` lists every choice of the wizard in order — flag,
  question, values and their meaning, default per kind, when it is asked —
  as text, and as JSON with `--json` (fields are only ever added). The
  wizard, the flags, their help and the checks are generated from the same
  definitions.
- `gosei new --explicit` fails, naming them, when a stack choice that
  applies is not given as a flag. Without a terminal or with `--yes`,
  `gosei new` lists the stack choices it defaulted.
- The generated `README.md` and `AGENTS.md` start with the stack the project
  was created with — kind, database, authentication, frontend and layout,
  gRPC, broker; `gosei add` keeps it current. The project `AGENTS.md` tells
  an agent to ask which variant to add instead of choosing one, and
  `docs/README.md` tells an agent to settle the stack with the person
  before `gosei new`.
- The wizard asks the gRPC port when gRPC is chosen (`--grpc-port`).
- `gosei list` shows which projects are microservices.

- **The skeleton of an application in the React, Vue and Svelte
  frontends**, in both layouts. A new frontend has a router whose pages are
  listed in one file, `src/routes.ts` (`src/app/routes.ts`), loaded on
  demand, inside a shell with the navigation, and a page for any other
  path — React Router 8, Vue Router 5, sv-router 0.20 for Svelte. Every call
  of the API goes through TanStack Query (`@tanstack/react-query` 5,
  `vue-query` 5, `svelte-query` 6): `src/api/query.ts` turns an operation
  into the options of a query (`queryOptions('/v1/orders', { params })`) or
  a mutation (`mutationOptions('patch', '/v1/orders/{id}')`), typed by
  `schema.d.ts`, with the path and the parameters as the key, and every
  query of a module refetches after a mutation of it — the same
  TypeScript in the three frameworks, nothing generated besides
  `schema.d.ts`. `src/api/errors.ts` (in Astro sites too):
  `formErrors(error, fields)` maps `errors[].location` to the fields of a
  form (`body.email` → `email`, nested and indexed members to the closest
  field of the form) and says the rest once; `userMessage`, `errorCode` and
  the type `ErrorCode<method, path>` of the codes an operation declares.
  `src/api/paging.ts` and a `Pager` keep the page of a list in the URL. With
  own accounts: `meQuery`, the sign-in page with `?next=` (kept to paths of
  the application, `safeNext`), `access` of a page in `routes.ts`
  (`{ signedIn: true }`, `{ roles: [...] }`) checked by the router before
  the page opens, and a 401 `unauthenticated` from any call ends the
  session in the browser and goes to sign-in, once. The first module of a
  new project is a page — a list with pages, a form that adds and renames,
  a button that deletes, the backend's field errors under the field — and
  the start page keeps the state of the backend. Vitest runs the tests of
  the skeleton's logic: `npm test`. See `docs/frontend.md`.
- `gosei gen module` writes the page of a new module in such a frontend —
  the list, the form, the delete button, the page — and its route and
  entry in the navigation above the line `// gosei:pages` of `routes.ts`;
  `--no-page` leaves it out. In the Feature-Sliced Design layout the page
  is the slices `entities/<entity>` (api and ui), `features/save-<entity>`,
  `features/delete-<entity>` and `pages/<module>`.

- Events between services. `events.Broker` (core) is the interface of a
  message broker — publish at least once with the event ID for
  de-duplication, durable consumer groups declared and consumed with an
  explicit outcome — and `events.Envelope` the wire format, a CloudEvents
  1.0 event in the structured JSON format (`id`, `source`, `type`, `time`,
  `traceparent`, `requestid`, `data`) on the subject
  `<BROKER__PREFIX>.<event name>`. `logger.AttributeRequestID` and
  `logger.AttributeTraceparent` name the IDs in it.
- `outbox.WithBroker(broker, public...)`: the outbox relays the events
  `main.go` lists to the broker — stored in the transaction of the
  publisher, published by one relay at a time in order, waiting in the
  table while the broker is down, parked when it rejects one — and stores
  the events of other services that modules subscribe to with
  `events.OnExternal` before acknowledging them (an inbox, de-duplicated by
  event ID, delivered with the usual retries and parking). Messages it
  cannot take are kept in `gosei_outbox_rejected`. `events status` shows
  the broker; `events retry broker` re-queues rejected events. A new
  migration of the outbox adds `gosei_outbox_events.source` and
  `gosei_outbox_rejected`. `outbox.New` takes options.
- `events.OnExternal` subscribes a module to an event of another service,
  declared by the module itself; `Delivery.Source` names the publisher.
  The bus, or an outbox without a broker, refuses it at the start, and so
  does one event subscribed to both with `On` and `OnExternal`.
- The NATS JetStream broker, in the new module
  `github.com/ifzenelse-team/gosei/events/nats` (package `nats`,
  `nats.New(cfg.Broker)`): `BROKER__NATS__URLS` and credentials (user and
  password, token, creds file, TLS), one stream per prefix created when
  missing (limits, 7 days, duplicate window of 1 hour), a durable pull
  consumer per application and event created or updated, or checked with
  `BROKER__NATS__PROVISIONED`; it starts without a server, reconnects, and
  logs the changes of the connection once.
- `events.MemoryBroker` for tests and several applications in one process
  (`Published`, `SetDown`); `eventstest.RunBrokerTests`, the behaviour every
  broker must have.
- `docs/broker.md`; the `AGENTS.md` of a project lists it and has the rules
  for public events and events of other services.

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
- Package `problem` in the core: the one error model of both transports —
  `problem.Details`, `problem.Carrier` (which `*web.Problem` implements),
  the constructors (`problem.NotFound`, `problem.Invalid`, …) and the table
  of the codes derived from a status (`problem.CodeFor`). The HTTP server
  answers an error of package `problem` like the error of `web` with the
  same status — from an operation and from a plain route, in the
  response, the access log, the metrics and `web.ErrorCode` — instead of
  as a 500. The constructors of `web` are unchanged for applications.
  `logger.ValidRequestID`.
- `gosei new --grpc` (a step of the wizard, default no; `--grpc-port`),
  `gosei add grpc`, `gosei gen module <name> --grpc` (a `.proto` of the
  module's operations in `proto/<name>/v1` and a handler over the same
  service), `gosei gen proto [--check]` (buf, with the plugins as tools
  of the project's `go.mod`), `gosei grpc-methods`; `gosei dev` names the
  gRPC address in its banner. The `AGENTS.md` of a project lists
  `grpc.md`, and has the rules for gRPC in a project that serves it.

- Background jobs (`jobs`, core): a job is a value type with a stable
  `JobName()`, declared by the module that executes it; the module
  implements `jobs.Worker` and registers a typed handler with `jobs.On`
  and the settings of the kind — `jobs.MaxAttempts`, `jobs.Timeout`,
  `jobs.Concurrency`, `jobs.Rate(n, per)` — and its schedules with
  `jobs.Every(r, name, cron, zone, job)`. Modules enqueue through
  `jobs.Enqueuer` with `jobs.After`, `jobs.At`, `jobs.Unique` and
  `jobs.Group`, and read the progress of a group through `jobs.Tracker`;
  a handler finds its job ID and attempt in `jobs.InfoFrom(ctx)`.
  `jobs.ParseCron` reads five-field cron expressions and the named
  shortcuts, matched on the wall clock of a time zone, with defined
  behaviour when the clocks change. `jobs.NewRunner` runs jobs in memory
  with delays, retries, limits and schedules in the process.
- `jobs/jobstest`: a `Recorder` of enqueued jobs, `Run`/`RunWith` to run a
  handler synchronously, and a `Clock` that moves only when told, for
  tests of delays and schedules without sleeping.
- The durable queue of jobs (`data/jobqueue`): `jobqueue.New(db, cfg.Jobs)`
  stores a job in the transaction the context carries (pgx or GORM) and
  runs it at least once — batch claiming with `FOR UPDATE SKIP LOCKED` and
  a lease, `LISTEN/NOTIFY` wake-ups, retries with backoff and jitter,
  parking after the last attempt, concurrency and rate limits that hold
  across instances, every tick of a schedule enqueued once across
  instances and the latest missed tick run once, retention of finished
  jobs, `Wait` for tests. Its tables (`gosei_jobs`, `gosei_jobs_limits`,
  `gosei_jobs_schedules`) come with its own migrations.
- The `jobs` command of the application binary (`jobs status`,
  `jobs retry [kind|id]`, `jobs cancel <id>`) and `gosei jobs`, which runs
  it in the project.
- `docs/jobs.md`; the `AGENTS.md` of a project says when to use a job and
  when an event, and that job handlers are idempotent.
- Authentication and access (`docs/auth.md`, #4). The core package
  `auth` carries the identity of a request (`auth.From`, `Require`,
  `RequireRole`; the user ID of the logs comes from it) and the interface
  of a way of signing in, `auth.Authenticator`, transport-neutral and
  resolved in registration order (`auth.Resolve`), refusing two users in
  one request. `web.Public()`, `web.SignedIn()`, `web.Role(…)` declare the
  access of an operation (next to `web.ErrorCodes`) or of a plain route or
  group; it is checked before the input is validated; refusals are 401
  `unauthenticated` and 403 `forbidden`, declared in the OpenAPI document
  with the `security` of the operation and the schemes of the
  authenticators. Unsafe cross-site requests are refused (403
  `cross_site_request`) where a cookie signs in. `web.WithSignInPage`
  sends a browser refused a page to the sign-in page; `web.LocalPath`
  keeps redirects on the site; `web.ClientIP` is the address of the client.
- gRPC and authentication: the `rpc` server establishes the identity of
  a call with the same authenticators (from its metadata and peer) and
  enforces the access declared per method — `Registrar.With(rpc.SignedIn(),
  rpc.Method("Get", rpc.Public()))`, `rpc.Role(…)` — with the secure
  default of HTTP; refusals are `UNAUTHENTICATED`/`PERMISSION_DENIED` with
  the reasons `unauthenticated`/`forbidden`; health and reflection are
  never checked. `auth.Error` is a `problem.Carrier`, answered alike by
  both transports. `rpctest.Auth()`, `Client.As(ctx, …)` and
  `Client.ConnAs(…)` call as a user; `auth/authtest` is the authenticator
  of tests both share. The gRPC services generated in a project with
  authentication declare their access and are tested as a user.
- `auth/gateway`: the identity from the headers of a trusted gateway
  (`X-User-ID`, `X-User-Roles`), accepted only from
  `GATEWAY__TRUSTED_NETWORKS` and/or with `GATEWAY__SECRET` — without
  either the application does not start; a malformed header is a 401.
- `auth/session`, a Go module of its own: own accounts with argon2id
  passwords and server-side sessions in a `__Host-` cookie (idle and
  absolute lifetimes, rotation at sign-in, revocation at once), a limit on
  failed sign-ins shared by instances, the operations under `/v1/auth`
  (sign-in, sign-out, me, password, sessions, users for the admin role),
  the `users` command (`gosei users`), server-rendered sign-in pages
  (`session.WithPages`), single-use tokens and events for flows the
  application builds.
- `data.BaseMigrator`: a module whose migrations run before the
  project's, so that a project table may refer to its tables.
- `archtest` allows a foreign key from a project table to
  `gosei_auth_users (id)` and reports any other reference to a `gosei_*`
  table, and any query naming one (rule `framework-table`).
- `webtest`: `Auth()` and `Client.As(userID, roles…)` act as a user
  without signing in; `Anonymous`, `NewBrowser`, `WithoutRedirects`,
  `Cookies`; `RequireProblem`, `RequireUnauthenticated`,
  `RequireForbidden`; `Run` for an application the test assembled;
  `With("Host", …)` sets the host.
- `gosei new --auth none|gateway|session` and a wizard step
  "Authentication" (own accounts only with a database); `gosei add auth
  gateway|session`. A project with authentication declares access on the
  operations and pages of its generated modules, tests them as a user, has
  the account block on the start page of its frontend (or the sign-in page
  of its site) and describes its authentication in `README.md` and
  `AGENTS.md`.

- `gosei gen module` and the first module of `gosei new` generate UUID
  keys and soft delete, with every storage and with pages: the table has
  `id uuid PRIMARY KEY DEFAULT gen_random_uuid()`, `created_at`,
  `updated_at`, `deleted_at` and a partial index of the live rows newest
  first; every query considers live rows only. The module is a complete
  resource: list (newest first, the ID breaking ties), get, create, update
  (`PATCH`, partial; one without any member is 409 `no_changes`,
  `core.CodeNoChanges`) and delete (soft, 204), each declaring its codes.
  The memory, pgx and GORM repositories behave identically, and the
  generated tests — run against each — cover every operation and the soft
  delete. The start pages (React, Vue, Svelte, Astro, flat and FSD) and
  the server-rendered page list the newest five and show the start of each
  UUID; the `schema.d.ts` of a new project follows. Modules generated
  before are not converted.
- `gormdb.Model`: the embeddable common part of a row — a UUID the database
  generates, `CreatedAt`, `UpdatedAt` and `gorm.DeletedAt` (soft delete).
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
- Package `cache` (core): one cache store per application and a typed,
  namespaced view per module. `cache.Of[T](store, namespace, ttl)` gives
  `Get`, `Set`, `Delete` and `GetOrLoad`, which shares one load among
  concurrent callers of a key in the process, loads from the source when
  the store fails, does not cache a load error unless
  `cache.WithNotFound(err, ttl)` asks for the absence to be remembered,
  and keeps a load running across a `Set` or `Delete` of its key from
  storing. Values are JSON, every caller gets a copy; every entry has a
  time to live, with up to a tenth of jitter. `cache.NewMemory(cfg)` is the
  in-memory store (`CACHE__MAX_ENTRIES`, `CACHE__MAX_BYTES`, least
  recently used first), per instance. Failures of the store are logged on
  a change of state (`cache.unavailable`, `cache.available`) and the
  views skip a failed store for a second. `cachetest`: a clock, a failing
  store, and `RunStoreTests` for any store. Guide page `docs/cache.md`;
  the `AGENTS.md` of a project says to cache only through it.
- Module `github.com/ifzenelse-team/gosei/cache/redis`: the cache store on
  Redis, shared by every instance, chosen in `main.go` instead of the
  in-memory one (`CACHE__ADDRESS`, `CACHE__PASSWORD`, `CACHE__PREFIX` —
  the application name by default — `CACHE__TLS`, timeouts). It starts
  without the server and is not a readiness check.
- `web` serves the statistics of the cache stores at `/metrics`:
  `cache_hits_total`, `cache_misses_total`, `cache_loads_total`,
  `cache_load_errors_total`, `cache_errors_total` by store and namespace,
  `cache_available` by store.
- `data.DB.AfterCommit(ctx, fn)` and `gormdb.DB.AfterCommit(ctx, fn)`: run
  `fn` once the transaction is committed at the outermost `Tx`, never
  after a rollback, at once outside a transaction — to delete what a
  cache holds of a changed row.

### Changed

- **`jobs.Group(key)` is `jobs.Group(kind, key)`**: the kind of groups,
  named like a job with the module first, is the namespace of the keys;
  `Tracker.Progress` takes the kind and the key; `jobs.Info.Group` and
  `jobs.Options.Group` are a `jobs.GroupID`. Enqueue refuses an invalid
  group.
- The durable queue's `Wait` waits for a job that was due when it was
  enqueued even when another instance enqueued it a moment after Wait read
  its clock (the end of a group, enqueued by the last outcome).
- `gosei remove <name>` no longer counts a project of which nothing is
  left; with a shared name it lists the projects by path with what is left
  of each, and deletes nothing. `gosei list` names such a project by its
  path. A project whose directory is gone stays listed while Docker does
  not answer.

- `webtest.Response.RequireProblem` also checks the media type
  `application/problem+json`. The generated module tests use it for every
  error they expect.
- `gosei env --write` and `--check` refuse a value of `.env.example` the
  configuration refuses (it does not parse, or a `Validate` rejects it),
  naming the variable; `--write` kept it silently. `.env.example` is
  written wholly from the struct: the application's words for a variable
  of a framework section are its `doc.KEY` tag.
- `auth/gateway` checks that its trust is configured
  (`GATEWAY__TRUSTED_NETWORKS` or `GATEWAY__SECRET`) in `Start` instead of
  `Init`: `routes`, `openapi` and `gosei gen api` run without it; serving
  still refuses.
- One rule for where a section checks its settings
  ([Configuration](docs/configuration.md#where-a-setting-is-checked)): the
  shape of what is given when the configuration loads (`Validate`, each
  problem with `config.Invalid`), whether it is enough to serve in
  `Start`. Applied to every section of the framework: `data.Config`,
  `redis.Config`, `events.BrokerConfig`, `nats.Settings`, `session.Config`
  (new `Validate`), `rpc.ClientConfig` (new `Validate`; the client checks
  its CA file in a new `Start`), `httpclient.Config` (its messages carry no
  example of another service), and the outbox (the application's name with
  a broker, in `Start`).
- `jobs.Info.ID` is a string, a UUID (`jobs.NewID`), like the ID of an
  event; the durable queue stores it in a new column `uid` (a migration of
  the queue). `jobs status`, `jobs retry <id>` and `jobs cancel <id>` show
  and take that UUID. `jobstest.Run` gives a new ID per run.
- `web.Problem` has the members of `huma.ErrorModel` itself instead of
  embedding it, with `errors[]` of `web.ErrorDetail`; its JSON is the same
  but for the new `code` of an entry.
- A new project's `main.go` loads its configuration through
  `gosei.WithConfig`, and its `.env.example` is what `gosei env --write`
  writes: every variable of `Config` with its description.
- An `httpclient` call that got no answer names the URL it went to (base
  URL and path, without the query) next to the relative URL of the
  request.
- `datatest` names test databases `gosei_test_<unix time>_<random>`, gives
  each statement to the test server two minutes, and no longer fails a
  passing test when its database cannot be dropped (it logs it). A later
  test drops the databases `datatest` left behind: only names of that
  form, more than an hour old, with nobody connected.
- `goseitest`: the shutdown of a test application has 30 seconds (it had
  5), so a busy machine does not fail a passing test.
- `gosei new --local` points only the gosei modules the project uses at
  the checkout; it pointed all of them, `rpc` too.
- The migration `gosei gen module` writes into `migrations/` says that it
  may be edited until it is applied anywhere shared, with
  `gosei db reset --yes` to apply it again.
- The accounts warn about `AUTH__LOCAL_HTTP` when they start serving, not
  in every command of the binary.
- The start page of a new React, Vue or Svelte frontend no longer lists
  and creates the items of the first module, nor has an account block: the
  module has a page of its own, and signing in is a page. In the flat
  layout the start page is `src/pages/HomePage.*` instead of `src/App.*`
  (Svelte keeps `src/App.svelte` as the root: the shell with the router).
  In the Feature-Sliced Design layout the shell is the widget
  `widgets/shell`, and `features/create-<entity>` is
  `features/save-<entity>`. `gosei dev` names the start page a project
  has.
- A module of the flat layout can no longer be named `errors`, `query`,
  `paging` or `access` and keep a file in `src/api/` (as `client`, `schema`
  and `session` could not).
- `gosei add` recognises the `README.md` and `AGENTS.md` it wrote by a
  marker at their end — `<!-- gosei:generated format=1 kind=… sha256=… -->`,
  a hash of the text above it — instead of comparing them with every
  earlier rendering. CRLF line endings and whitespace at the end of the file
  do not count as an edit. Documents written before the marker are still
  recognised and get it.
- A module that uses another declares the dependency with an assertion in
  its `module.go`, `var _ core.Users = (*users.Module)(nil)`: the last
  step of "Using another module" in `docs/modules.md` and of "Let module A
  use module B" in the project `AGENTS.md`. It checks the interface where
  it is declared, and its import is the dependency when the interface
  names no type of the provider — without it `archtest` refused a foreign
  key that follows a real dependency. The message of
  `foreign-key-direction` suggests it before "drop the key".
- `web`: a query parameter an operation does not declare is refused as
  invalid input, 422 `invalid_argument` at `query.<name>` ("unknown query
  parameter"), like an unknown member of a body; it was ignored, so
  `?pagesize=5` or `?limit=0` silently got the first page. Plain routes,
  the probes, `/metrics` and the documentation take any query.
- `web`: a list is not nullable unless its member says `nullable:"true"`
  (`huma.DefaultArrayNullable = false`, set next to the `huma.NewError`
  hook). `null` where a list is expected was accepted and skipped every
  other check — a `[]T` with `minItems:"1"` let `null` through; it is
  invalid input now (422 at the member). In the OpenAPI document every
  slice was `[array, null]`; it is `array`, so a generated TypeScript type
  is `T[]`. A nil slice in a response is sent as `[]` wherever the
  document says array — also inside the items of a `web.Page`, which were
  sent as `null`.
- `web`: a `uuid.UUID` (and a pointer to one, an item of a list of them)
  is a string of format `uuid` in the OpenAPI document, in bodies, path
  and query parameters. A malformed UUID in a body is invalid input at its
  member (`body.targetId`, "expected string to be RFC 4122 uuid"); it was
  reported at `body`, with the error of the decoder and the whole body
  quoted. `format:"uuid"` on such members is no longer needed.
- `web`: the package name is a prefix of a schema name only on a word
  boundary. A name is kept as it is when it starts with the package name
  capitalised (or all upper-case) followed by an upper-case letter or
  nothing; it was kept when it started with the package name letter by
  letter, case-insensitively, so `FormSummaryResponse` of module `forms`
  stayed unprefixed. It is `FormsFormSummaryResponse` now; names of
  generated modules (`OrdersOrderResponse`, `HelloResponse`) do not change.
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

- A module generated with GORM answered a create on Linux with times the
  next read did not repeat: GORM took `CreatedAt` and `UpdatedAt` from a
  clock with nanoseconds, PostgreSQL stores microseconds, and the
  repository returned the struct as GORM left it — two values for one row
  for a client that compares or caches by `updatedAt`. The generated GORM
  repositories (the module's `Create` and `Update`, the pipeline module's
  `Create`) write with `clause.Returning{}` and answer with the stored
  row, and `gormdb` takes GORM's clock (`NowFunc`, also one given with
  `WithConfig`) at microseconds, so a struct GORM fills in holds the stored
  times ([Data](docs/data.md#queries-with-gorm)). The test of `gormdb`
  drives every write path with a clock that has nanoseconds, so this fails
  on macOS too.
- A command that connects to the database (`events status`, `jobs`,
  `users`, `migrate`) logged `db.connected` at INFO into the terminal next
  to its result; it logs it at DEBUG there, and at INFO when the
  application starts, as before.
- `gosei add` and the banner of `gosei dev` suggested adding a frontend to
  a service, whose kind is not asked for one; `gosei add frontend` still
  adds one to it when named.
- `docs/cache.md` says what a configuration polled from another service
  takes instead of a view of the cache: a `Run` loop keeping the last good
  value.
- The outbox logged an event as published (`events.published`) and, with
  no subscriber, as unheard (`events.unheard`) when it was stored, also
  when its transaction then rolled back. Both are logged once the
  transaction commits; a rolled-back event is neither (its count in
  `events status` was already in the transaction).
- `docs/testing.md` said a test's own request goes through
  `http.DefaultClient` "like the client's"; `webtest.Client` has an
  `http.Client` of its own on `http.DefaultTransport`, which such a request
  shares.
- `config.Load` reported the problems of the `Validate` methods only once
  every required variable was set and every value parsed: a configuration
  took two rounds to fix. All problems are reported together, a variable
  once.
- A failed start was silent: an application whose module failed `Init`
  while serving — a service behind a gateway without
  `GATEWAY__TRUSTED_NETWORKS` — exited with status 1 and printed nothing,
  and a failed `Start` or `Run` was only in the log. `Run` logs every
  failure (`app.config.failed`, `app.init.failed`, `app.start.failed`,
  `app.run.failed`, with the module), and `Main` prints it once on the
  standard error, for a command as for serving.
- `web`: a query parameter an operation does not declare was reported with
  `"value": ""`; it carries the value sent, none for a parameter without
  one.
- `web`: the errors of a multipart form were at the bare name of a file
  part and at `form.<name>`; they are at `body.<part>`.
- `gosei dev` named the start page of the frontend template after the
  application had replaced it; it names it only while it exists.
- `docs/http.md` had the paragraph about importing `web` twice; it says
  that a pointer to a struct takes `null` as absent while Huma refuses
  `nullable:"true"` on it.
- The guide used the delivery ID as the idempotency key of every call of a
  handler; it is one key per effect — the ID and what tells the calls
  apart.

- `gosei dev` stopped with `Ctrl+C` while it was starting the database
  (or installing the dependencies of the frontend) exited with status 1
  and the error of the interrupted command; an interrupt it handled ends
  with status 0.
- `gormdb` logged a query refused by a unique key, a foreign key or a
  check at ERROR — an expected 409 of the business showed up as a failure.
  Those, like a missing row, are logged at DEBUG now; other failures stay
  at ERROR.
- A test that sent requests with `http.DefaultClient` (concurrent ones,
  typically) could stall about 5 s at the end, and fail with "runners did
  not return within 5s": its transport keeps connections it opened and
  never used, and the server counts such a connection as idle only five
  seconds after accepting it. `goseitest.Run` (and so `webtest`) closes the
  idle connections of `http.DefaultTransport` before stopping the
  application, as `httptest.Server.Close` does.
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

[Unreleased]: https://github.com/ifZenElse-team/gosei/compare/v0.10.0...HEAD
[v0.10.0]: https://github.com/ifZenElse-team/gosei/compare/v0.9.0...v0.10.0
[v0.9.0]: https://github.com/ifZenElse-team/gosei/compare/v0.8.0...v0.9.0
[v0.8.0]: https://github.com/ifZenElse-team/gosei/compare/v0.7.0...v0.8.0
[v0.7.0]: https://github.com/ifZenElse-team/gosei/compare/v0.6.0...v0.7.0
[v0.6.0]: https://github.com/ifZenElse-team/gosei/compare/v0.5.0...v0.6.0
[v0.5.0]: https://github.com/ifZenElse-team/gosei/compare/v0.4.0...v0.5.0
[v0.4.0]: https://github.com/ifZenElse-team/gosei/compare/v0.3.0...v0.4.0
[v0.3.0]: https://github.com/ifZenElse-team/gosei/compare/v0.2.0...v0.3.0
[v0.2.0]: https://github.com/ifZenElse-team/gosei/compare/v0.1.1...v0.2.0
[v0.1.1]: https://github.com/ifZenElse-team/gosei/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/ifZenElse-team/gosei/releases/tag/v0.1.0
