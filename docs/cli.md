# CLI

```sh
go install github.com/ifzenelse-team/gosei/cmd/gosei@latest
```

The CLI creates and runs projects. Applications never import it.

| Command | What it does |
|---------|--------------|
| `gosei new [dir]` | create a project (alias: `gosei init`) |
| `gosei gen module <name>` | add a module to the project |
| `gosei gen migration <name>` | add the next SQL migration to `migrations/` |
| `gosei gen api [--check]` | generate the TypeScript types of the API for the frontend |
| `gosei add [frontend\|db\|auth\|grpc\|broker]` | add a frontend, a database, authentication, gRPC or a broker to a project created without one |
| `gosei docs [--check]` | refresh what gosei keeps current — `README.md`, `AGENTS.md`, the files of shipping, the framework's files of the frontend — to what this gosei writes; check that they are current |
| `gosei modules [--check]` | the modules, what each depends on, their tables, the events each publishes and subscribes to, its jobs; the check of their boundaries |
| `gosei list` | the projects created on this machine |
| `gosei remove <name>` | delete a project and its development database |
| `gosei pin <version\|commit>` | require every gosei module of the project at one release or commit |
| `gosei dev` | run the project — database, application, frontend — and restart on changes |
| `gosei build` | build the frontend and the binary that embeds it |
| `gosei db …` | manage the development database |
| `gosei routes` | list the API operations and the plain routes (pages, downloads), with their access and limits |
| `gosei openapi` | print the OpenAPI document |
| `gosei env [--write\|--check [.env]]` | the configuration variables; write or check `.env.example` from them, check `.env` |
| `gosei migrate …` | apply or inspect database migrations |
| `gosei users …` | administer the users of own accounts |
| `gosei completion <shell>` | print a shell completion script |

`gosei <command> --help` shows the flags of a command.

## gosei new

The first choice is **what is being built**: an application or a
microservice. Both are the same architecture — the same structure, modules
and rules; the kind is a preset that decides which questions follow and
what they suggest.

| Kind | `--kind` | What it is |
|------|----------|------------|
| Application | `app` (the default) | an API with a frontend or server-rendered pages for its users |
| Microservice | `service` | an API (and gRPC) for other services, behind a gateway that signs users in; its events reach other services through a broker |

In a terminal the command is a conversation. It asks one question at a
time; an answered question collapses into a line that stays on screen, so
what has been chosen is always in view:

```
  gosei v0.2.0 · new project

  ✔ Kind           Application
  ✔ Directory      shop
  ✔ Module path    github.com/acme/shop
  ✔ Database       PostgreSQL · pgx
  ┃ PostgreSQL port  (5/11)
  ┃ The local port of the database started by compose.yaml (DATABASE__PORT in .env).
  ┃ Pick another one if 5432 is taken on this machine.
  ┃ > 5432
```

The questions, in order. The counter of a question counts the questions
the answers so far lead to: a database adds its port, gRPC its port.

| # | Choice | Flag | Values | Default: app | Default: service | Asked |
|---|--------|------|--------|--------------|------------------|-------|
| 1 | kind | `--kind` | `app`, `service` | `app` | | always |
| 2 | directory | the argument | must not exist yet, or be empty | | | always |
| 3 | Go module path | `--module` | | the directory name | the directory name | always |
| 4 | database | `--db` | `none`; `pgx` (PostgreSQL, plain SQL); `gorm` (PostgreSQL with GORM) | `none` | `none` | always |
| 5 | PostgreSQL port | `--db-port` | | `5432` | `5432` | with a database |
| 6 | authentication | `--auth` | `none`; `gateway` (a gateway in front signs users in); `session` (own accounts, only with a database) — see [Authentication](auth.md) | `none` | `gateway` | always |
| 7 | frontend | `--frontend` | `none`; `react`, `vue`, `svelte`; `astro`; `templates` (Go templates with htmx) | `none` | `none` | for an app |
| 8 | frontend layout | `--fsd` | flat (one App component) or Feature-Sliced Design — see [Frontend](frontend.md#two-layouts) | flat | flat | with `react`, `vue` or `svelte` |
| 9 | serve gRPC | `--grpc` | no, or a gRPC server next to the HTTP API, for other services to call — see [gRPC](grpc.md); needs buf. A service that only *calls* another's gRPC answers no: it needs no server and nothing generated ("A service that only calls" in [gRPC](grpc.md#a-service-that-only-calls)) | no | no | always |
| 10 | gRPC port | `--grpc-port` | must differ from the HTTP port | `9090` | `9090` | with gRPC |
| 11 | broker | `--broker` | `none`; `nats` (NATS JetStream, fed by the outbox) — see [Events between services](broker.md) | `none` | `none` | for a service with a database |
| 12 | first module | `--first-module` | the first module, named after what it holds (`orders`); empty for none | none | none | always |
| 13 | what it starts as | `--resource` | bare (its wiring, its contract, an empty service) or a resource (list, get, create, update, delete of one entity with a name, with storage, pages and tests) | bare | bare | with a first module |
| 14 | HTTP port | `--port` | | `8080` | `8080` | always |
| 15 | git | `--git` | a repository with a first commit, `Initial commit`, when git knows your `user.name` and `user.email` | yes | yes | always |

The choices 1, 4, 6, 7, 8, 9 and 11 are the **stack**; the others are
settings of the project. Every project gets a `Dockerfile` and
`.dockerignore`, whatever the answers: the image of the project
([Deployment](deployment.md)); gosei writes no pipeline of a CI and no
manifests of a deployment. `gosei new --choices` prints this list from the
CLI itself, so it is always the list of the installed version (below).

**The defaults of an application** are what `gosei new` did before there
were kinds: no sign-in, no frontend, no gRPC. Own accounts are not the
default even with a database: an authenticator makes every operation that
declares no access require a signed-in user, which a default must not do
unasked. **A service** is asked no frontend and gets none, and its
authentication defaults to the gateway headers — a service sits behind a
gateway.

**Every flag works with either kind.** The kind only decides what is asked
and suggested: `gosei new api --kind service --frontend react` creates a
service with a React frontend, and an application may have a broker
(`--broker nats`). A flag the kind does not ask about is kept as given.
What cannot work is refused with the reason — own accounts or a broker
without a database (the broker is fed by the transactional outbox, which
lives in PostgreSQL), a layout without a single-page frontend — and the
wizard does not offer it.

The closing block names the kind and the layout of a frontend laid out by
Feature-Sliced Design: `Frontend  http://localhost:5173  (React,
Feature-Sliced Design, in frontend/)`.

Then, with every answer on screen: **Create**, **Change the answers** (go
through the questions again, each answer kept as the suggestion) or
**Cancel**. Nothing is written before that. `Ctrl+C` cancels at any point.
Changing the kind in the second round asks what the new kind asks; a
choice it does not ask (the frontend of a service, the broker of an
application) goes back to its default unless a flag gave it.

While the project is created each step is reported — writing the files,
resolving dependencies, installing the dependencies of the frontend,
initializing git and making the first commit. The output of the tools behind
them is shown only if one fails. The closing block lists the commands to
run next.

```
  ✔ Wrote the project · 18 files
  ✔ Resolved dependencies · 3.4s
  ✔ Initialized a git repository
  ✔ Made the first commit · Initial commit

  ✔ shop is ready

  Next steps
    cd shop
    gosei dev   start PostgreSQL, run the API; restart on changes

  Kind           Application  (the stack is recorded in AGENTS.md and README.md)
```

Flags set the suggested answers. With `--yes`, or when the input is not a
terminal (CI, a script), nothing is asked: the flags are used as they are
and the same steps are reported as plain text, without colours or
animation. `NO_COLOR` turns the colours off in a terminal too. The stack
choices that apply to the project and were not given as flags are listed,
with the flags that would give them, so that a default taken silently
shows in the output:

```
  Defaulted, not given as flags: --kind app, --auth none, --frontend none, --grpc=false.
  Every choice: gosei new --choices. Give each as a flag, or --explicit to refuse defaults.
```

| Flag | Default | Meaning |
|------|---------|---------|
| `--kind app\|service` | `app` | what is built; decides which questions are asked and what they suggest |
| `--module path` | directory name | Go module path |
| `--db none\|pgx\|gorm` | `none` | storage of the modules |
| `--db-port n` | `5432` | PostgreSQL port for local development |
| `--auth none\|gateway\|session` | `none` for an app, `gateway` for a service | how users sign in; `session` needs a database |
| `--frontend none\|react\|vue\|svelte\|astro\|templates` | `none` | `react`, `vue`, `svelte`: a Vite application in `frontend/`; `astro`: a static site with a page per route in `frontend/`, see [Frontend](frontend.md); `templates`: pages rendered by the application with Go templates and htmx, see [Server-rendered pages](pages.md) |
| `--fsd` | | lay the frontend out by Feature-Sliced Design; only with `react`, `vue` or `svelte` — with `astro`, `templates` or no frontend it is an error that says why |
| `--grpc` | | serve gRPC next to the HTTP API, for other services to call (see [gRPC](grpc.md)); with a first resource it needs `buf`, and fails before writing anything without it. Not for a service that only calls another's gRPC |
| `--grpc-port n` | `9090` | gRPC port for local development; must differ from `--port` |
| `--broker none\|nats` | `none` | a broker of events between services: NATS JetStream, fed by the outbox; needs a database |
| `--first-module name` | none | the first module, `internal/<name>`, as `gosei gen module` writes it: bare |
| `--resource` | | the first module is a resource, as `gosei gen module --resource` writes it; with `--grpc` it serves its operations over gRPC too |
| `--port n` | `8080` | HTTP port for local development |
| `--git` | `true` | run `git init` and commit the generated project as `Initial commit` (skipped inside a repository, or without git; see below) |
| `--no-install` | | do not install the dependencies of the frontend |
| `--no-tidy` | | do not run `go mod tidy` |
| `--local dir` | `$GOSEI_LOCAL` | point the gosei modules the project uses at a checkout (`replace`), for work on gosei itself; see below |
| `--yes`, `-y` | | ask nothing |
| `--explicit` | | refuse to default a stack choice: fail, naming them, when one that applies is not given as a flag |
| `--choices` | | print every choice and create nothing; with `--json`, as JSON |

```sh
gosei new                                  # ask everything
gosei new shop --db pgx                    # ask everything, with suggestions
gosei new shop --db gorm --yes             # ask nothing
gosei new shop --frontend react --fsd --yes   # React, laid out by Feature-Sliced Design
gosei new shop --db pgx --grpc --yes       # with gRPC next to the HTTP API
gosei new orders --kind service --db pgx --grpc --broker nats --yes   # a service
gosei init . --module github.com/acme/shop --first-module orders --yes
```

### The list of the choices: `--choices`

`gosei new --choices` prints every choice of the wizard in its order —
its flag, the question, the values with what each means, the default
(per kind where it depends on the kind), and when it is asked — and
creates nothing. It is generated from the same definitions that drive the
questions, the flags and the checks, so it cannot drift from them:

```
1. kind *  --kind
   Kind of project — what is being built: the same architecture either way; the kind decides which questions follow and what they suggest
     app      a full application: an API with a frontend or server-rendered pages; asks for the frontend
     service  a service among other services: an API (and gRPC) for them, users signed in by a gateway in front; asks for a broker of events
   default: app
   asked: for every kind
…
11. broker *  --broker
   Broker — a message broker for events between services, relayed by the transactional outbox
     none  no broker: events stay inside the application
     nats  NATS JetStream, with the transactional outbox; needs a database (only with a database)
   default: none
   asked: for service; only with a database
```

`gosei new --choices --json` gives the same as JSON, for an agent:

```json
{
  "format": 1,
  "command": "gosei new",
  "kinds": ["app", "service"],
  "choices": [
    {
      "name": "auth",
      "flag": "--auth",
      "question": "Authentication",
      "help": "how users sign in; operations declare web.Public, web.SignedIn or web.Role",
      "type": "select",
      "stack": true,
      "values": [
        {"value": "none", "meaning": "no sign-in: every operation is public"},
        {"value": "gateway", "meaning": "a gateway in front signs users in and passes them in X-User-ID and X-User-Roles"},
        {"value": "session", "meaning": "accounts of the application: e-mail and password, a session cookie; kept in PostgreSQL", "when": "only with a database"}
      ],
      "defaultByKind": {"app": "none", "service": "gateway"},
      "defaultText": "none for an app, gateway for a service",
      "askedFor": ["app", "service"]
    }
  ]
}
```

A choice has `name`, `flag` (none for the directory, the argument),
`question`, `help`, `type` (`select`, `text`, `number`, `confirm`), `stack`,
`values` (each with `value`, `meaning` and, for a value offered only
sometimes, `when`), the default as `default` when it does not depend on
the kind or `defaultByKind` when it does, `defaultText` in words,
`required` for the directory, `askedFor` (the kinds whose wizard asks it)
and `when` (the condition on earlier answers; absent means always). **The
JSON only grows**: fields are added, never renamed or removed, and
`format` changes only if that promise has to be broken. A choice itself —
an entry of `choices`, or a value of one — goes when gosei stops offering
it, so an agent reads the list each time instead of keeping one.

An AI agent asked to create an application settles the stack with the
person first, from this list — see [the guide's entry page](README.md#creating-an-application-settle-the-stack-first) — and then
runs `gosei new` with `--explicit` and a flag for every stack choice:

```sh
gosei new orders --explicit --kind service --db pgx --auth gateway --grpc=false --broker nats --yes
```

With `ACCESSIBLE=1` or `TERM=dumb` the questions are plain line-by-line
prompts; each shows in brackets the suggestion an empty answer keeps.

**The repository.** With `--git` the project gets a repository and a first
commit of everything generated (`.env` and the other ignored files left
out): `git status` is clean, and your changes show against what the
generator wrote. The commit is made under the identity you gave git — its
`user.name` and `user.email`. Without one there is no commit — git would
otherwise make an identity up from the name of the machine — and a note
says how to make it yourself; the command does not fail. Neither does it
when the commit fails (signing it, say): the note quotes git.

What is created:

```
main.go  config.go  go.mod
main_test.go                  the application as main.go assembles it, in a test
.env  .env.example  .gitignore
README.md  AGENTS.md  (CLAUDE.md, GEMINI.md → AGENTS.md)
Dockerfile  .dockerignore     the image
compose.yaml                  with a database
migrations/                   with a database: migrations.go, and with a first
                              resource 00001_create_<first-module>.sql
frontend/  internal/frontend/ with a JavaScript frontend
templates/  internal/site/    with server-rendered pages: every template (the
                              layout, the start and error pages, auth/, a
                              directory per module); the start page, the
                              view engine and static/
internal/access/              with authentication: the names of the roles
internal/<first-module>/      with --first-module, one package: module.go api.go
                              service.go; with --resource also dto.go
                              handler.go repository.go handler_test.go
architecture_test.go          the check of the boundaries between modules
```

`go.mod` says `go 1.27` and `toolchain go1.27.5`: the standard library
before Go 1.27.5 has vulnerabilities the binary would carry (GO-2026-7052,
GO-2026-7038). With `GOTOOLCHAIN=auto`, the default, an older Go 1.27
downloads and runs 1.27.5 for the project, and a newer Go is used as it
is; with `GOTOOLCHAIN=local` the line is ignored — build with 1.27.5 or
later yourself. The image builds with the latest 1.27 (`golang:1.27-…`).

A new project holds nothing to delete before the first feature: no
example module unless `--first-module` names one — and that one bare unless
`--resource` asks for the full resource —, and a start page with the name
of the application (with own accounts, who is signed in) — the page to
replace with the application's own.

`main.go` assembles the application in a function, `assemble(app, cfg)`,
which `main` runs and so does `run(t)` in `main_test.go`: the whole
application on a database of the test (`datatest.Config`), with the
defaults of every setting but the ports. A test across modules starts
there, with the wiring of `main.go` rather than a copy of it
([Testing](testing.md#the-whole-application)); `TestTheApplicationStarts`
is its first test. `gosei gen module` and `gosei add` edit `assemble` as
they edit `main` of a project generated before it.

`README.md` and `AGENTS.md` start with the **stack** the project was created
with — kind, database, authentication, frontend and its layout, gRPC,
broker — so that whoever works on it later, an AI agent included, knows the
choices without inferring them from the code; `gosei add` keeps the list
current. Both end with a marker, an HTML comment that does not show when
the file is rendered:

```
<!-- gosei:generated format=2 kind=app sha256=… — gosei docs and gosei add regenerate this file while it is unchanged, keeping the project's region; once edited elsewhere, it is left alone -->
```

The hash covers the text above it, except the **region of the project**:
the lines between the two `gosei:project` comments just above the marker.

```markdown
<!-- gosei:project — the project's own section goes between this line and the next: … -->
## This project

Orders are never deleted. `GAPS.md` lists what the framework lacks.
<!-- /gosei:project -->
```

What is particular to the project — its domain, its rules, where to look —
goes there, in `README.md` as in `AGENTS.md`: the file is still as gosei
wrote it, and whenever gosei rewrites it — `gosei add` for the new shape of
the project, `gosei docs` for a newer gosei ([below](#gosei-docs)) — the
region is carried over as it is. Once you edit the file anywhere else — or
move the two lines, or remove the marker — it is yours and is left alone.
Line endings (CRLF) and blank lines or whitespace at the end of the file,
which editors and git change on their own, do not count as an edit. The
marker also records the kind of the project, the one choice the code does
not show. A document of `format=1`, written before the region, is
recognised all the same (its hash covers all of its text) and is rewritten
with an empty region.

With a broker (`--broker nats`) `main.go` gets the broker and the outbox
that feeds it, `config.go` their sections (`Events outbox.Config`,
`Broker nats.Config`) and `.env` the `BROKER__…` settings:

```go
// main.go — the imports it gains: "github.com/ifzenelse-team/gosei/data/outbox",
// "github.com/ifzenelse-team/gosei/events/nats"

// Events between services. The broker goes before the outbox: it is
// started before it and stopped after it.
broker := nats.New(cfg.Broker)
app.Use(broker)

// … Only the events listed in WithBroker leave the
// service — outbox.WithBroker(broker, orders.Created{}); see broker.md
// of the gosei guide.
box := outbox.New(db, cfg.Events, outbox.WithBroker(broker))

app.Use(
	orders.New(db),
	// gosei:modules — `gosei gen module` adds new modules above this line
)

// The relay of events goes after the modules whose handlers it runs, so
// that it stops before them.
app.Use(box)
```

No event is public yet: list the ones other services may consume in
`outbox.WithBroker`, and pass `box` to the modules that publish (see
[Events between services](broker.md)). `gosei dev` does not start NATS;
the application runs without it and relays the events once it answers.

With a database the project keeps its migrations in `migrations/`, one
numbered sequence for the whole project; `migrations.go` embeds the
directory and `main.go` hands it to the database. It compiles while the
directory holds no migration yet. See [Data](data.md#migrations).

A released CLI creates the project on the framework version it was built
for: `gosei` v0.3.0 requires every gosei module at v0.3.0. To move a project
to a newer framework, run [`gosei pin`](#gosei-pin) with the new version.

**An unreleased framework.** To build a project on a commit of gosei's
`main` that is not released yet, pin it to that commit:
`gosei pin 3ab08bc` (or `gosei pin main`, the commit `main` is at now). Every
gosei module the project requires gets the pseudo-version of that commit,
with no `replace`: the project builds anywhere, like on a release; move it
to the release later with `gosei pin v0.6.0`.

`--local dir` is for working on gosei itself: it points the modules the
project uses at the checkout with `replace` directives — a project that
cannot be built without that directory. Go requires a module replaced by a
directory at some version: a module without a release is written as
`v0.0.0-00010101000000-000000000000`, which only the `replace` resolves.
`gosei add` points what it adds at the checkout too. Before publishing such
a project, `gosei pin` it to a commit that is on `main`: the pin drops
these replaces and the placeholder versions with them.

`.env` is a working copy of `.env.example`, so the project runs right away;
it is in `.gitignore`. `.env.example` is what `gosei env --write` writes
from the `Config` struct: every variable with its description, the values
for local development set ([Configuration](configuration.md#envexample)).

### A database of its own

`compose.yaml` of a new project names its Compose project — the application
name and a short random suffix, `shop-3f9a2c`. That is the name Docker gives
to the containers and the volume of the development database, so a new
project never ends up with the database of another one: not even of a
project with the same name that lived in the same directory and was deleted.

If an earlier project of the same name left its database in Docker,
`gosei new` notices. In a terminal it asks whether to delete it; otherwise
it says so and prints the command that deletes it. It is never deleted
unasked, and never when the registry shows a project of that name alive in
another directory.

## gosei list

```
  gosei · projects

  api            ~/work/api        PostgreSQL · pgx
  orders         ~/work/orders     Microservice, PostgreSQL · pgx
  shop           ~/work/shop       PostgreSQL · GORM, Vue
  old-site       ~/work/old-site   the directory is gone, its database is still in Docker — gosei remove old-site
```

The projects created on this machine, where they are and what they have;
a microservice says so.
The list is kept in the configuration directory of the user
(`projects.json` under `gosei/`; `$GOSEI_HOME` overrides the location) and
is updated by `gosei new`, `gosei add` and `gosei dev` — a project made by
an earlier version appears once one of the last two has run in it.

A project whose directory is gone is marked, or forgotten, by what it left:

- nothing in Docker — it is forgotten, by `gosei list` and `gosei remove`
  alike. Its record pointed at nothing, so forgetting it deletes nothing,
  and there is no command to prune the list;
- its database in Docker — it stays, marked, with the command that deletes
  the database: `gosei remove <name>`, or `gosei remove <path>` when
  another project has the name. The record is the one way left to find
  that database;
- Docker installed but not answering — it stays, marked as undecided,
  until Docker answers.

## gosei remove

```sh
gosei remove shop                 # ask, then delete the database and the directory
gosei remove shop --keep-files    # only the database
gosei remove ./old/shop --yes     # by path, without asking
```

Deletes a project: its development database in Docker — containers, volume,
network — and its directory. It says exactly what it is about to delete and
asks; without a terminal it requires `--yes`.

- The database is deleted by its Compose project name, so it works after the
  directory is gone — which is the usual reason to run it.
- A directory is deleted only if it still is the project that was recorded:
  a Go module of that name with a `main.go`. Anything else at that path is
  left alone and the command says so.
- When several projects share a name, the command deletes nothing: it lists
  them by path, with what is left of each, and asks for the path. A project
  of which nothing is left is forgotten first and does not count.

```
gosei: several projects are named "shop"; name the one to remove by its path:
  ~/old/shop  (the directory is gone, its database is in Docker)
  ~/work/shop
```

## gosei pin

```sh
gosei pin v0.6.0     # a release
gosei pin 3ab08bc    # a commit of main that is not released yet
gosei pin main       # the commit main is at now
```

```
  gosei · pin 3ab08bc

  ✔ Resolved 3ab08bc · 5 modules · 4.1s
  · gosei          v0.5.0 → v0.5.1-0.20261208120000-3ab08bc5d2e1
  · auth/session   v0.0.0-00010101000000-000000000000 → v0.0.0-20261208120000-3ab08bc5d2e1
  · data           v0.5.0 → v0.5.1-0.20261208120000-3ab08bc5d2e1
  · data/gormdb    v0.0.0-00010101000000-000000000000 → v0.5.1-0.20261208120000-3ab08bc5d2e1
  · web            v0.5.0 → v0.5.1-0.20261208120000-3ab08bc5d2e1
  · Replaces       5, of the checkout /home/me/gosei (--local) — dropped

  ✔ Pinned go.mod
```

Requires every gosei module the project requires — the core, `web`,
`data`, whatever it uses — at the version Go resolves for the reference: a
release, a commit or a branch, which is resolved once, so a branch that
moves meanwhile cannot split the modules between two commits. All gosei
modules are released together, so they are moved together. The replaces
`--local` wrote are dropped, with the placeholder versions only they
resolved; then `go mod tidy` runs.

- Nothing is changed until every module is resolved. A reference that does
  not exist, or a module proxy that cannot be reached, is reported, and
  `go.mod` is left as it was.
- A `replace` of a gosei module that `--local` did not write — by another
  module, by a version, by directories of different checkouts — is refused:
  the command does not guess what it is for. Drop it by hand
  (`go mod edit -dropreplace=…`) and run the command again. Replaces of
  other modules are kept.
- When `go mod tidy` fails — the reference lacks a package the project
  imports — `go.mod` and `go.sum` are put back as they were, and the output
  of Go is shown.

## gosei gen module

```sh
gosei gen module notifications                # bare
gosei gen module orders --resource
gosei gen module people --resource --entity Person
gosei gen module cache --resource --db none
gosei gen module audits --resource --no-page  # no page, on the server or in the frontend
gosei gen module orders --resource --grpc
gosei gen module delivery --pipeline
```

Creates `internal/<name>` and registers the module in `main.go`: adds the
import and a line above the `// gosei:modules` marker.

**A module is one package**, and it starts bare: `module.go` (`New`,
`Name`), `api.go` (its contract with other modules, empty) and
`service.go` (an empty `service`), for what you write — operations, handlers of events,
jobs, calls of another service (see [Modules and their
boundaries](modules.md)). No table, no migration, no routes, nothing in the
frontend, and no test of its own: `TestTheApplicationStarts` starts it with
the rest. `--bare` is still taken: it is what a module is anyway.

```
Created internal/notifications, a bare module, and registered it in main.go.
```

**`--resource`** makes it a complete resource of one entity with a name
([HTTP](http.md#routes)): `module.go` with the routes for list, get,
create, update and delete, `api.go`, and next to them the API types
(`dto.go`), the handlers (`handler.go`), the service, the repository and
tests — unexported where only the module uses them, and none of them the
contract: other modules use only what `api.go` declares, which the
architecture test checks. Its key is a UUID the storage
generates, a delete is soft, the list is newest first — the same with
every storage, in memory, with pgx and with GORM
([Data](data.md#keys-and-soft-delete)). Its tests cover every operation
and the soft delete. `--entity`, `--db`, `--no-page` and `--grpc` describe
a resource and need `--resource`. Modules generated by v0.5.0 or earlier
(integer keys, no soft delete) are left as they are; the new module is
written next to them. The module always has this shape, also in a project
whose other modules are flat or have a closed part
(`internal/<name>/internal/core`, gosei v0.5.0 to v0.8.0): they are left
as they are ([Modules of earlier shapes](modules.md#modules-of-earlier-shapes)).
`--entity Module` and `--entity New` are refused: the module declares
them itself. With a database the migration of the
module's table goes to `migrations/` of the project as the next number,
`migrations/00004_create_<name>.sql`:

```
Created internal/payments and registered the module in main.go.
Created migrations/00004_create_payments.sql, the migration of its table.
```

**The order of the modules.** `main.go` registers the modules in
dependency order — what others use goes first — and the migrations are
applied in the order of their numbers. A new module goes last, after the
modules already there, and so does its migration: nothing depends on it
yet. When an existing module comes to depend on it (`issues` takes the
contract of a new `projects`, and its table refers to theirs), move it:
its `New` above theirs in `main.go`, and — while its migration is applied
nowhere but on your machine — its migration renumbered before theirs, then
`gosei db reset`. `gosei modules --check` and the architecture test report
a module registered before one it depends on, and a migration that refers
to a table a later migration creates, with that fix.

- The name is lower-case letters and digits, starting with a letter, with
  no underscores: `formtypes`, not `form_types` (see
  [the name of a module](modules.md#the-name-of-a-module)).
- The main type is the singular of the name (`orders` → `Order`,
  `categories` → `Category`); `--entity` overrides the guess. An entity of
  several words keeps its case in identifiers (`FormTypeResponse`) and is
  snake_case in the error code of the module (`--entity FormType` →
  `form_type_not_found`).
- The storage is what the project uses, detected from the imports of
  `main.go`; `--db` overrides it.
- In a project with server-rendered pages the resource also gets
  `pages.go`, `pages_test.go` and its page `templates/<name>/index.html`
  (in a site generated by v0.8.0 or before, without `templates/templates.go`,
  `internal/<name>/templates/index.html`, embedded by the module), and puts
  itself into the navigation of the site; `--no-page` leaves them out. The
  name `partials` is refused there: `templates/partials/` is the shell's. The page test builds
  the view engine with `site.Views`, as `main.go` does (in a site generated
  before it, with `view.New(view.Config{}, site.Files())`).
- If `main.go` has no marker, or declares no `db` / `orm` variable the
  module needs, the files are still created and the command prints what to
  add by hand. `--db pgx` in a project without a database writes the
  migration to `migrations/` (creating it with `migrations.go`) and prints
  the `data.WithMigrations` line too; `gosei add db` later keeps the
  directory and wires it.
- An existing `internal/<name>` is never overwritten.
- Where the migration goes is read from the project. A project generated
  by gosei v0.4.0 or before has no `migrations/` handed to the database in
  `main.go`, and its modules carry their own migrations; there the new
  module does too, in `internal/<name>/migrations/00001_create_<name>.sql`,
  with a `Migrations()` method. A project with only one half — a
  `migrations/` directory that `main.go` does not hand to the database, or
  the other way round — is refused with what to fix: the layouts are never
  mixed. [Data](data.md#moving-to-one-migrations-directory) says how to move
  a project to one directory.
- In a project with a JavaScript frontend the module also gets its place
  in the frontend, and `schema.d.ts` is regenerated so that it type-checks
  (see `gosei gen api`). What it gets depends on the frontend, which the
  command reads from the project:
  - React, Vue or Svelte: the module of the API — its type, its queries
    and its mutations over the query layer — and **its page**: a list with
    pages, a form that adds one and renames one, a button that deletes one
    (see [Frontend](frontend.md#what-gosei-gen-module-adds)). The page is
    added to the routes and the navigation: a line above `// gosei:pages`
    in `src/routes.ts` (`src/app/routes.ts`). Without that line, exactly
    once, the file is not changed and the command prints the line to add.
    `--no-page` writes the module of the API alone.
    - flat: `frontend/src/api/<name>.ts`; the page
      `frontend/src/pages/<Name>Page.*` and its parts in
      `frontend/src/components/` (`<Entity>List`, `<Entity>Form`,
      `Delete<Entity>Button`). A module named like a file of `src/api/`
      (`client`, `schema`, `session`, `errors`, `query`, `paging`,
      `access`) gets no file there.
    - Feature-Sliced Design: the entity slice of the module,
      `frontend/src/entities/<entity>/` — `api/<name>.ts`, `ui/<Entity>List`
      and `index.ts`, its public API — the features `<entity>/save` and
      `<entity>/delete` (grouped by the entity), and the page slice `pages/<name>`. The slices are
      named after the entity in kebab case (`--entity OrderLine` →
      `order-line`). An existing slice is not overwritten, and a slice
      named like a segment of `shared` (`api`, `ui`) is refused.
  - An Astro site, and a React, Vue or Svelte frontend generated before the
    router and the query layer (it has no `query.ts` next to its client):
    the calls of the module, as such a frontend has them —
    `src/api/<name>.ts`, or the entity slice with `api/<name>.ts` and
    `index.ts` — and no page. The command says so, and what the frontend
    gains by [adopting the skeleton](frontend.md#adopting-the-skeleton).

  None of it fails the command: when the types cannot be generated — the
  frontend's dependencies are not installed, the application does not
  compile — or a file cannot be written, it says why and what to do.

```
Created internal/payments and registered the module in main.go.
  ✔ Wrote the module of the API for the frontend · frontend/src/api/payments.ts
  ✔ Wrote the page of the module · frontend/src/components/DeletePaymentButton.tsx, frontend/src/components/PaymentForm.tsx, frontend/src/components/PaymentList.tsx, frontend/src/pages/PaymentsPage.tsx
  ✔ Added the page to the routes and the navigation · frontend/src/routes.ts
  ✔ Generated the API types · frontend/src/api/schema.d.ts · 2.1s
```

In a frontend laid out by Feature-Sliced Design:

```
Created internal/payments and registered the module in main.go.
  ✔ Wrote the module of the API for the frontend · frontend/src/entities/payment/
  ✔ Wrote the page of the module · frontend/src/features/payment/delete/, frontend/src/features/payment/save/, frontend/src/pages/payments/
  ✔ Added the page to the routes and the navigation · frontend/src/app/routes.ts
  ✔ Generated the API types · frontend/src/shared/api/schema.d.ts · 2.1s
```

**A pipeline** — work in the background, one job per item, with a table
that records each item and no routes — is
`gosei gen module <name> --pipeline`: `module.go` (`New`, `Name`, `Jobs`
registering the handler of its job), `api.go` (the job `Process`, named
`<name>.process`, the `Item`, and `Submit` and `Item` for other modules),
the service with the handler — idempotent: it locks the item and leaves a
done one alone — the repository of the items on the project's storage
(pgx, GORM, or memory with `--db none`), the migration of the table in
`migrations/`, and tests through the queue's `Wait` and `jobstest`.
Nothing in the frontend. It takes `--db`, not `--resource`, `--entity`,
`--grpc` or `--no-page`. The module's `New` takes the queue of jobs of the
application, the variable `queue` of `main.go`: in a project that has it,
the module is registered (`delivery.New(db, queue)`); in one that does
not, `main.go` is left alone and the command prints the lines to add —
the queue (`jobqueue.New(db, cfg.Jobs)` with a database,
`jobs.NewRunner(cfg.Jobs)` without), its section in `Config`, and the
module:

```
  ✔ Created internal/delivery, a pipeline: the job delivery.process, its handler, the storage of its items, tests
  ✔ Created migrations/00002_create_delivery.sql, the migration of its table
  ! main.go was not changed (main.go declares no "queue" variable to pass to the module). The module runs its jobs on the queue of the application; add by hand:
  …
```

See [Modules](modules.md#a-pipeline) and [Jobs](jobs.md).

## gosei gen migration

```sh
$ gosei gen migration add_status_to_orders
migrations/00005_add_status_to_orders.sql
```

Creates the next numbered migration in `migrations/` — the highest number
there plus one, in five digits — with an empty goose skeleton, and prints
its path:

```sql
-- +goose Up

-- +goose Down
```

Write the change under `Up` and its reversal under `Down`. **A migration
without statements is never applied**: the application skips it with a
warning (`db.migration.empty`) while it is the last one, and refuses to
start while migrations after it wait. So `gosei dev`, which restarts the
application when the file appears, applies it at the first save that gives
it a statement. The name must be snake_case: lower-case
letters and digits in words joined by underscores. The command refuses a
project without a database (add one with `gosei add db`) and a project whose
modules carry their own migrations, with what to do instead. Never edit a
migration that has been applied anywhere but on your machine; add a new
one. On your machine, after an edit, `gosei migrate redo` rolls the last
migration back — with the `Down` of the file as it was applied — and
applies the file again; `gosei db reset` empties the database. The warning
`db.migration.changed` names the one to run. See [Data](data.md#migrations).

With `--resource --grpc`, in a project that serves gRPC (`gosei add grpc`), the module
also serves its operations over gRPC: `proto/<name>/v1/<name>.proto` (list,
get, create, a partial update with `optional` fields and delete, like its
HTTP API), `internal/<name>/grpc.go` (the
`Services` method and the handler over the same service) and
`grpc_test.go`; then the code of the contract is
generated as by `gosei gen proto`. Without gRPC in the project, or without
buf, the command refuses before writing anything. See [gRPC](grpc.md).

## gosei gen proto

```sh
gosei gen proto            # regenerate the Go code of the contracts in proto/
gosei gen proto --check    # write nothing; fail when it is out of date
```

Runs `buf generate` with the project's `buf.gen.yaml`, which writes the Go
code of every `.proto` file in `proto/` next to it. The plugins are tools of
the project's `go.mod` (`go tool protoc-gen-go`, `go tool
protoc-gen-go-grpc`): only `buf` is installed, and without it the command
says how. `--check` generates into a temporary directory and fails, naming
the files, when a committed `*.pb.go` differs from what the contracts
produce now, or no contract produces it. Run it in CI with `buf lint` and
`buf breaking`. See [gRPC](grpc.md#contracts-and-generated-code).

## gosei gen api

```sh
gosei gen api            # regenerate schema.d.ts
gosei gen api --check    # write nothing; fail when it is out of date
```

Generates the TypeScript types of every request and response of the API,
`schema.d.ts`, from the OpenAPI document of the application. The file is
written next to the API client of the frontend, wherever the project has
it: `frontend/src/api/` in the flat layout, `frontend/src/shared/api/` in a
frontend laid out by Feature-Sliced Design. The layout is read from the
project — which of the two `client.ts` exists — and stored nowhere else;
with both or neither the command fails and says why. It runs
`go run . openapi -json` and gives the document to `openapi-typescript`
from the frontend's own `node_modules`, through the package manager of the
frontend (`npm exec --no`, `pnpm exec`, `yarn run`, `bun run`) — nothing is
downloaded. The file is written only when its
content changes.

`--check` writes nothing and fails, naming the file, when the file is not
what the backend produces now — or does not exist. Run it in CI next to
`npm run check`. See [Frontend](frontend.md#keeping-the-types-current).

The command fails with an explanation when the project has no JavaScript
frontend, when the package manager is not installed, when the dependencies
of the frontend are not installed, or when the application does not
compile (the compiler output is shown).

`gosei dev` runs the same generation after every build, `gosei gen module`
and `gosei add frontend` after they change the project.

## gosei add

Adds to an existing project what it was created without.

```sh
gosei add                    # look at the project, offer what it lacks
gosei add frontend           # ask which framework
gosei add frontend svelte    # react, vue, svelte, astro or templates
gosei add frontend react --fsd   # laid out by Feature-Sliced Design
gosei add db pgx             # pgx or gorm
gosei add auth gateway       # gateway headers, or session (own accounts; needs a database)
gosei add grpc               # a gRPC server next to the HTTP API
gosei add broker nats        # events between services through NATS; needs a database
gosei add docker             # the Dockerfile and .dockerignore of the image
```

`gosei add auth` wires the way of signing in into `main.go` and
`config.go` and its settings into `.env`; for own accounts it also writes
the sign-in page of a site; in a React, Vue or Svelte frontend the session
calls, who may open a page (`access.ts`) and the sign-in page, and it
rewrites the router, the shell and the query client for them — each only
while it is what the generator wrote; a file changed since is named, to be
changed by hand, and so is `routes.ts`, where the pages that need a
signed-in user say so (see [Authentication](auth.md#frontend)). In an Astro
site, or a frontend generated before the router and the query layer, it
writes the session calls and the account block (the start page itself is
not rewritten). The modules the
project has are not rewritten either: they declare no access, so their
operations now require a signed-in user — declare `web.Public()`,
`web.SignedIn()` or `web.Role(…)` on each. A module generated afterwards
declares its access, and its tests act as a user (`webtest.Auth`).

Without arguments the command says what the project has and offers the
rest: with both a database and a frontend missing it asks which to add,
with one missing it goes straight to the choice of the variant, with
nothing missing it says so. Without a terminal it does not ask: it prints
the commands to run, and `gosei add frontend` / `gosei add db` require the
variant. When the framework is chosen in the terminal and it is React, Vue
or Svelte, the layout is asked next — flat or Feature-Sliced Design — unless
`--fsd` was given; with the framework on the command line the layout is
flat unless `--fsd` says otherwise. `--fsd` with `astro`, `templates` or
`db` is an error.

```
  gosei · add to shop

  · Database       PostgreSQL · pgx
  · Frontend       none

  ✔ Frontend       Svelte

  ✔ Wrote the frontend · frontend/
  ✔ Wired it into main.go
  ✔ Updated README.md and AGENTS.md
  ✔ Installed frontend dependencies · 6.4s
```

**`add frontend`** writes `frontend/` and `internal/frontend/`, adds
`web.WithFrontend(frontend.Dist())` to the `web.New` call in `main.go`,
appends the frontend lines to `.gitignore` and installs the dependencies
(`--no-install` skips that). The first module registered in `main.go` that
still has the generated API gets its place in the frontend:
`frontend/src/api/<module>.ts` (with `--fsd`, the entity slice of the
module) and, in React, Vue and Svelte, its page; the start page says
whether the backend answers. Last, it generates
`schema.d.ts` (`frontend/src/api/`, or `frontend/src/shared/api/` with
`--fsd`) from the API of the project — all its modules (see
`gosei gen api`). When that cannot run (`--no-install`, no
Node.js, the application does not compile) the command says so and leaves
no `schema.d.ts` behind rather than one that might not match the project;
`gosei gen api`, or `gosei dev`, writes it later.

**`add frontend templates`** makes the project render pages on the server:
it writes the templates (`templates/`: the layout, the start page, the
error page) and the site module (`internal/site`: the start page, the view
engine, static files with htmx), adds the view engine, the site module and
`web.WithViews` to `main.go`, the `View` section to `config.go` and the
setting to `.env`. Existing modules get no pages — the command lists them,
and [Server-rendered pages](pages.md#giving-a-module-pages) says how to give
one pages; modules created afterwards have them.

**`add db`** adds the `Database` section to `config.go`, the database module
— and GORM, for `gorm` — to `main.go` where the assembly starts (at the
top of `assemble`, or right after `gosei.New`), the run of `main_test.go`
a database of the test, the
`DATABASE__…` settings to `.env` and `.env.example`, and writes
`compose.yaml` and `migrations/` with its `migrations.go`, handed to the
database in `main.go`
(`data.New(cfg.Database, data.WithMigrations(migrations.Files()))`).
`--db-port` sets the local port. Then it resolves the dependencies
(`--no-tidy` skips that). A `migrations/` directory the project already has
for something else is refused.

Existing modules are **not rewritten** — neither their storage nor their
kind of key. The command lists the ones that still keep their data in
memory; [Data](data.md#moving-a-module-to-the-database) says how to move
one — its migration goes to `migrations/` like any other.

Modules created afterwards with `gosei gen module` use the database, with
the migration of their table in `migrations/`.

**`add grpc`** writes `buf.yaml` and `buf.gen.yaml`, adds the `GRPC`
section to `config.go`, `app.Use(rpc.New(cfg.GRPC))` to `main.go` right
before the statement with `web.New` (and above its comment), the
`GRPC__…` settings to `.env` and `.env.example` (`--grpc-port`, `9090` by
default), and the plugins of the generation as tools to `go.mod`; then it
resolves the dependencies. A `main.go` without the `web.New` call is left
alone, as is `config.go`, and the lines to add are printed. Existing
modules get no gRPC service: `gosei gen module <name> --grpc` creates
modules that have one, and [gRPC](grpc.md#a-module-that-serves-grpc) shows
the three steps by hand. It is not among what `gosei add` without
arguments offers.

What the command guarantees:

- **It extends, never rewrites.** Where a file was reworked so much that the
  place to extend is not found — no `web.New` call, no `Config` struct, a
  variable named `db` already taken — the file is left untouched and the
  command prints the lines to add by hand. `main.go` and `config.go` are
  changed together or not at all.
- **Asking twice changes nothing.** A project that already has a frontend
  or a database gets an error naming what it has.
- **Your documents stay yours.** `README.md` and `AGENTS.md` are
  regenerated for the new shape of the project — their stack included —
  only when they are still exactly what the generator wrote: their marker
  is there and matches. An edited one is left alone, with a note. A
  document written before the marker existed is recognised as what that
  version of gosei wrote for the project, and comes out in the current
  form, with the marker.
- `.env.local` is never touched.

Replacing one variant with another — pgx with GORM, React with Vue — is not
something the command does.

**`add broker nats`** wires what `gosei new --broker nats` writes: the
broker and the outbox after the database in `main.go` (after GORM in a
GORM project), `app.Use(box)` after the statement that registers the
modules, the `Events` and `Broker` sections in `config.go`, the
`BROKER__…` settings in `.env` and `.env.example`; then it resolves the
dependencies. It needs a database — the outbox keeps the events in
PostgreSQL — and refuses without one. No event is made public: which
events a service announces is its own decision, listed in
`outbox.WithBroker` (see [Events between
services](broker.md#making-an-event-public)); pass `box` to the modules
that publish. A `main.go` that creates an outbox already is left alone, as
is `config.go`, and the lines to add are printed — the existing outbox
takes `outbox.WithBroker(broker)`. Without arguments, `gosei add` offers a
broker to a service with a database.

**`add docker`** writes the `Dockerfile` and `.dockerignore` that build
the image of the project ([Deployment](deployment.md)) into a project that
lacks them — one made before they existed, or that removed them. It
writes only files that are not there: a `.dockerignore` of the project,
say, stops it, naming it. It is not offered by `gosei add` without
arguments. From then on they are generated files: `gosei add` and
`gosei docs` keep each current while it is unchanged — a frontend added
later gets its stage in the Dockerfile, `add grpc` the port. gosei writes
no pipeline of a CI and no manifests of a deployment: `add ci` and
`add deploy` say so.

When the variant is not given and there is no terminal, `gosei add` fails
and names the command with the variants instead of choosing one; an agent
asks the person which variant they want.

## gosei modules

```sh
gosei modules            # each module: its shape, what it depends on, its tables, events, jobs
gosei modules --check    # the violations of the module boundaries; fails on any
gosei modules --json     # the description as data
```

```
notifications  (one package, its contract in api.go)
  depends on  orders
  tables      notifications
  subscribes  orders.created (from orders)
  jobs        notifications.notify

orders  (one package, its contract in api.go)
  depends on  users
  tables      orders, orders_lines
  publishes   orders.cancelled → no subscriber; orders.created → notifications

users  (one package, its contract in api.go)
  depends on  —
  tables      users

No violations of the module boundaries.
```

The shape is "one package, its contract in api.go" for a module gosei
generates; "contract in api.go, the rest closed in internal/" for one
generated by v0.5.0 to v0.8.0, with a closed part; "flat: everything it
exports is reachable" for one without `api.go`. A module depends on
another when it imports its package; it owns the
tables named after it. The lines of events and jobs appear for a module
that has any: an event declared in its `api.go` is one it publishes, with
who receives it — the subscribing modules, the broker (listed in
`outbox.WithBroker`), or no subscriber, which `--check` also notes —; the
events it subscribes to, with their publisher or "another service"; the
kinds of jobs it declares and so executes. They are read from the sources
by the conventions of [Events](events.md); what actually ran is in
`gosei events status`. `--check` lists every violation with its file and
line, the rule and what to do — a use of a name of another module that its
`api.go` does not declare among them —, and exits with an error when there is any —
the same check as the project's `architecture_test.go`. [Modules and their
boundaries](modules.md) explains the rules.

The analysis is the package `archtest` of the core module, at the version
the project requires: the command runs
`go run github.com/ifzenelse-team/gosei/archtest/cmd/archtest` in the
project (the CLI does not import the framework). In a project whose gosei
has no `archtest` yet, it says so and how to upgrade.

## gosei docs

```sh
gosei docs           # refresh README.md, AGENTS.md, the files of shipping, the framework's files of the frontend
gosei docs --check   # fail when one gosei wrote is behind (CI)
gosei docs --offer   # also write what gosei would next to every file that is the project's
```

`README.md` and `AGENTS.md` carry the rules of the framework for whoever
works on the project — an AI agent first —, and those rules grow with
gosei. `gosei docs` rewrites each document to what this version of gosei
writes for the project, while its marker says it is still what gosei
wrote, and says per file what it did:

```text
  ✔ README.md is up to date
  ✔ Updated AGENTS.md
  – AGENTS.md · edited by hand: the project's, left alone; what gosei writes now is in AGENTS.md.gosei — compare (git diff --no-index AGENTS.md AGENTS.md.gosei), take what you want and its last line, the marker, then delete AGENTS.md.gosei: gosei offers again only when what it writes changes
```

A document edited by hand, or without its marker, is the project's and is
never touched. What gosei offers for it, next to it in `<name>.gosei`,
follows one rule:

- **Edited, with its marker**: the marker records the hash of the text
  gosei wrote. While what gosei writes now is that same text, nothing is
  offered (`what gosei writes for it has not changed since`). When it
  differs — a newer gosei — the new text goes into `<name>.gosei`, to
  compare and adopt by hand: copy it over the document to make it gosei's
  again, or take what you want and its last line, the marker, which
  records that the project has seen this text; then delete
  `<name>.gosei`. It comes back only when gosei writes something else.
- **Without a marker** — a README the project wrote itself, or a document
  whose marker the project removed to say "this one is ours": nothing is
  offered, ever, until asked: `gosei docs --offer` writes `<name>.gosei`
  next to every file that is the project's, with a marker or without.

`<name>.gosei` is written only when its content changes, so running
`gosei docs` again leaves the tree as it was. It is not in the generated
`.gitignore` on purpose: it appears only when gosei has something new for
the project, and an untracked file is how that shows; delete it once
read. A section the project added to an edited document goes into the
region of `<name>.gosei` before it is copied over; from then on
`gosei docs` keeps it by itself. `--check` writes nothing and fails when a
document gosei wrote is behind; an edited one does not fail it, and the
check says whether gosei has something new for it. Run it after moving
the project to a new gosei, or in CI. `gosei dev` says once, at its start,
when a document is behind.

The same goes for the other files gosei keeps current, each with the
marker in a comment of its syntax: the files of shipping, the
`Dockerfile` and `.dockerignore` ([Deployment](deployment.md)), and, in a React, Vue or Svelte frontend with
the skeleton, [the framework's files](frontend.md#the-frameworks-files) —
the API client, the query layer, errors, paging, the guards and the router,
their tests:

```text
  ✔ Updated frontend/src/shared/api/query.ts
  ✔ Wrote frontend/src/shared/api/paging.ts
  – frontend/src/shared/api/index.ts · edited by hand: the project's, left alone; what gosei writes now is in frontend/src/shared/api/index.ts.gosei — compare (…), take what you want and its last line, the marker, then delete frontend/src/shared/api/index.ts.gosei: …
  The framework's files of the frontend are written for newer libraries than frontend/package.json asks (@tanstack/react-query: ^5.90.0 → ^5.108.7); in frontend/: npm install @tanstack/react-query@^5.108.7
```

A framework's file the frontend lacks is written; one generated by
v0.6.0, before the marker, is recognised by its text and gets the marker.
`package.json` is the project's: a library it asks in an older version
than the framework's files are written for is reported, never changed.
What gosei writes follows the version of the CLI, not the version of the
framework in `go.mod`: `gosei pin` moves the latter and leaves the files
alone; installing a newer CLI and running `gosei docs` moves the former.

## gosei dev

Runs everything the project needs in development, and stops it all on
`Ctrl+C` — except the database, which is left running for the next time.
Stopped so, also in the middle of starting, it exits with status 0.

Once everything is up, it says where everything is and what to do next;
then the log of the application follows:

```
  gosei · dev · shop

  ✔ Started the database · 127.0.0.1:5432 · 2.8s
  ✔ Started the frontend dev server
  ✔ Built the application · 2s

  Frontend       http://localhost:5173             open this one in the browser; the page is frontend/src/pages/HomePage.tsx
  API            http://127.0.0.1:8080
  API docs       http://127.0.0.1:8080/docs        try the operations from the browser
  Database       PostgreSQL · 127.0.0.1:5432/shop  gosei db psql opens it

  In another terminal
    gosei gen module <name>   add a module: routes, handlers, service, tests
    gosei routes              list the API operations and the plain routes
    gosei migrate status      the migrations and their state
    gosei gen migration <name>  add the next migration to migrations/
    gosei build               one binary with the frontend inside

  Saving a .go or .env file rebuilds and restarts the API. The frontend updates in place.
  Ctrl+C stops it all except the database, which keeps running (gosei db down).

  ── log ─────────────────────────────────────────────────────────
```

The block lists only what the project has. Every address in it is one the
running program reported, not one read from a file: the frontend's is the one
its dev server prints — it takes another port when its usual one (5173 for
Vite, 4321 for Astro) is busy — and those of the API and the database are
the ones the application logs, `web.listening` and `db.connected` — where
it really listens, also when the environment overrides `.env`. An
application with gRPC adds the line `gRPC` with the address of
`grpc.listening`, and `grpcurl -plaintext <address> list` as the hint when
reflection is on. The log of the
application is held back until it logs `web.listening`, then follows the
block in full. An application that stops before it listens has its output
shown at once, and the block waits for a start that listens; one that runs
for 15 seconds without logging `web.listening` — with a log level above
`info` it never does — gets the block without the addresses of the API.
If the first build fails, the compiler errors are shown and the application
starts as soon as a save makes it compile.

**Names the CLI still reads.** What happens before the application runs, or
without it, cannot be learnt from its log, and is read from `.env` under
gosei's default names:

- whether the database answers before the application starts, and
  `gosei db psql`: `DATABASE__HOST`, `DATABASE__PORT`, `DATABASE__USER`,
  `DATABASE__NAME` (or `DATABASE__URL`) — the names `compose.yaml` passes
  to the container, so they stay right as long as the two agree;
- the proxy of the frontend dev server: `WEB__PORT` in `../.env`
  (`vite.config.ts`, `astro.config.mjs`), with the port the project was
  generated with as the fallback;
- `gosei add`: the ports it writes into new files (the proxy above,
  `compose.yaml`) are `WEB__PORT` and `DATABASE__PORT` of `.env` or
  `.env.example`, 8080 and 5432 without them.

**The database.** When the project has a `compose.yaml` and the database
configured in `.env` does not answer, `gosei dev` runs
`docker compose up --detach --wait` and goes on once the database accepts
connections. A database that already answers is left alone — whether it was
started earlier or is not run by Docker at all. Without Docker the command
says so and carries on. `--no-services` skips this step.

**The application.** Built and run; when a `.go` file, `go.mod`, `go.sum`,
a `.env` file — or a template, a static file or a migration (`.html`,
`.css`, `.js`, `.svg`, `.sql`), which are embedded into the binary — changes,
rebuilt and restarted. With server-rendered pages the page in the browser
then reloads itself.

**The frontend.** When the project has one, its dev server (`npm run dev`
in `frontend/`) runs next to the application; the dependencies are installed
first if `node_modules` is missing. It is started with
`ASTRO_DEV_BACKGROUND=0`, so that Astro, when it detects an AI agent, does
not detach its dev server from `gosei dev`. See [Frontend](frontend.md).

**The API types.** In a project whose frontend generates them (it has
`openapi-typescript` among its dependencies), every successful build of the
application is followed by the generation of `gosei gen api`, from the
binary just built — `<binary> openapi -json`, no second compile. The file
is written only when it changed, and then the log says so:

```
gosei: internal/orders/dto.go changed; restarting
gosei: the API changed; regenerated frontend/src/api/schema.d.ts
```

A failure to generate does not stop anything: it is reported once, and
again only after the generation has worked in between.

- The application is stopped with an interrupt, so it shuts down gracefully.
- **An application that ends on its own** — it panicked, called `os.Exit`,
  was killed — is reported with how it ended (`exit status 2`,
  `signal: killed`). It is not started again at once: a crash at the start
  would loop and scroll its own explanation away. The next save of a
  watched file starts it, even a save that changes nothing.
- A burst of events — one save writes, renames and touches — is one
  rebuild, when the events stop coming for 150 ms. Events that arrive
  later for files whose content is what it was at that rebuild do not make
  a second one; a file saved again unchanged does not restart a running
  application.
- **A build that fails leaves the previous process running.** The compiler
  errors are printed and the command waits for the next change.
- Test files, `.env.example`, editor temporary files and the directories
  `frontend` (its dev server watches it), `node_modules`, `vendor`, `dist`,
  `bin`, `tmp`, `testdata` and anything starting with `.` or `_` are
  ignored.
- Arguments after `--` are passed to the application.

## gosei build

```sh
gosei build              # bin/<project>
gosei build -o shop
gosei build --image      # the image <project>:latest, from the Dockerfile
gosei build --image registry.example.com/shop:1.4.0 --build-arg GO_IMAGE=mirror.gcr.io/library/golang:1.27-alpine3.25
```

Builds the project into one binary. With a frontend: installs its
dependencies if needed, builds it into `internal/frontend/dist`, then builds
the Go binary, which embeds it. The binary carries the zone database
(`-tags timetzdata`), like the image: the time zones of the schedules of
jobs need nothing of the machine.

With `--image` it builds the image instead, from the project's
`Dockerfile`: `docker build --tag <tag> .`, the tag the argument or
`<project>:latest`, with the commit as `REVISION` when git knows it and
each `--build-arg` passed on. Before Docker runs it refuses what the image
cannot be built from, naming it: a `go.mod` that replaces a module with a
directory (a project of `--local`), a frontend without its
`package-lock.json` or with another package manager. A project without a
Dockerfile gets one with `gosei add docker`. See
[Deployment](deployment.md#the-image).

## gosei db

The development database: the services of `compose.yaml`, run by Docker.
`gosei dev` starts it when needed; these commands are for doing it by hand.

| Command | What it does |
|---------|--------------|
| `gosei db up` | start the database and wait until it accepts connections |
| `gosei db down` | stop it; the data is kept |
| `gosei db reset` | **delete it with all its data** and start an empty one; asks first, `--yes` skips the question and is required when there is no terminal |
| `gosei db status` | show the state of the services |
| `gosei db psql` | open `psql` inside the database container; arguments after `--` go to `psql` |

After `gosei db reset` the migrations are applied again the next time the
application starts.

**A database of your own is not gosei's.** When the database `.env` points
to answers and Docker has no container of the project's `compose.yaml` —
a PostgreSQL started some other way, or a project without `compose.yaml` —
gosei does not stop, delete or open it: `gosei db down` and `psql` refuse
before they do anything, and say what to run instead (`psql` against that
server); `gosei db up` says there is nothing to start; `gosei dev` uses it
as it is. `gosei db reset` **empties** it instead of deleting it: the
application lists the schemas it uses with their tables, and the other
schemas it leaves alone (`go run . migrate reset`), asks — `--yes` without
a terminal — and drops them and applies every migration again
(`migrate reset --yes`). A "no" runs nothing but the listing. The
application does this only on a development database —
`DATABASE__DEVELOPMENT=true`, which the `.env` of a new project sets, and
`APP__ENV=local` — and refuses otherwise; `gosei db reset` shows its
refusal. It needs a framework whose `migrate` command has `reset`; with an
older one the command says to update `data`.

## Commands of the application

`gosei routes`, `gosei openapi`, `gosei env`, `gosei grpc-methods`,
`gosei migrate`, `gosei events`, `gosei jobs` and `gosei users` run the
corresponding command of the application binary in the project directory —
`gosei routes` is `go run . routes`. They run with a configuration that
misses required variables, after a warning naming them; only serving needs
them ([Application](application.md#application)). `gosei env --check` fails
when `.env.example` is not what `gosei env --write` writes from the
`Config` struct, or holds a value the configuration refuses: run it in CI.
`gosei env --check .env` checks the local configuration — a misspelt
variable, a required one not set, a refused value, a value
`.env.example` sets and `.env` does not ([Configuration](configuration.md#envexample)). See [HTTP](http.md#openapi), [Data](data.md#migrations),
[Events](events.md#failures-and-the-events-command),
[Jobs](jobs.md#the-jobs-command) and
[Authentication](auth.md#users-and-the-first-administrator). `gosei events`
works in an application that registers the outbox of events
(`outbox.New`), `gosei jobs` in one that registers the queue of jobs
(`jobqueue.New`), `gosei users` in one with own accounts (`session.New`);
without them the binary has no such command. With a broker, `gosei events
status` also shows what the application publishes to it and receives from
it (see [Events between services](broker.md#operations)).
`gosei grpc-methods` lists the gRPC methods, with the module and the access
of each, in an application with the gRPC server (see [gRPC](grpc.md)).

```sh
gosei openapi -o api.yaml
gosei openapi -json
gosei migrate status
gosei migrate down            # the last migration of the project
gosei migrate down billing    # the last migration of a module that ships its own
gosei migrate redo            # the last migration rolled back as it was applied, and applied again
gosei migrate reset           # list the schemas the application uses; with --yes, empty them and
                              # apply every migration again (gosei db reset runs it)
                              # redo and reset: only with DATABASE__DEVELOPMENT=true and APP__ENV=local
gosei events status           # the deliveries of events, per subscriber, and the failed ones;
                              # the events published to nobody (no subscriber);
                              # with a broker, the events published and received
gosei events retry            # deliver the failed deliveries again
gosei events retry notifications   # … those of one module
gosei events retry broker     # … the events the broker rejected
gosei events status --wide    # … with every error whole
gosei events discard <event ID>    # delete the failed deliveries of one event for good (asks; --yes)
gosei events discard notifications # … those of one module or subscription
gosei events contract --write # events.json: the contract of the public events (broker.md)
gosei events contract --check # fail when events.json is behind the code
gosei jobs status             # the jobs of every kind, the schedules, the failed jobs
gosei jobs retry              # run the failed jobs again
gosei jobs retry campaigns.send    # … those of one kind; or give the ID of one job
gosei jobs status --wide      # … with every error whole
gosei jobs cancel <id>        # cancel a job that waits, a failed one included, for good; its ID is a UUID
gosei jobs run weekly         # enqueue one run of a schedule now, as its tick would
gosei jobs pause --group campaigns.mailing:42   # keep the waiting jobs of a group from starting
gosei jobs resume --group campaigns.mailing:42  # … let them start again
gosei jobs cancel --group campaigns.mailing:42  # cancel the waiting jobs of a group for good
gosei users create you@example.com --role admin   # own accounts: the password is printed once
echo "$PASSWORD" | gosei users set-password ann@example.com --password-stdin
gosei users invite ann@example.com --role editor  # prints the link of the invitation (AUTH__SIGN_UP=invitation)
gosei users reset-link ann@example.com            # prints a link that sets a new password (AUTH__PASSWORD_RESET)
```

`gosei users` works in an application with own accounts
(`session.New`); its standard input is passed through for
`--password-stdin`. `gosei routes` shows the access of every operation.
