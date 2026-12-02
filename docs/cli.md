# CLI

```sh
go install github.com/ifzenelse-team/gosei/cmd/gosei@latest
```

The CLI creates and runs projects. Applications never import it.

| Command | What it does |
|---------|--------------|
| `gosei new [dir]` | create a project (alias: `gosei init`) |
| `gosei gen module <name>` | add a module to the project |
| `gosei dev` | run the project, rebuild and restart on changes |
| `gosei routes` | list the API operations |
| `gosei openapi` | print the OpenAPI document |
| `gosei migrate …` | apply or inspect database migrations |
| `gosei completion <shell>` | print a shell completion script |

`gosei <command> --help` shows the flags of a command.

## gosei new

In a terminal the command is a conversation. It asks one question at a
time; an answered question collapses into a line that stays on screen, so
what has been chosen is always in view:

```
  gosei v0.2.0 · new project

  ✔ Directory      shop
  ✔ Module path    github.com/acme/shop
  ✔ Database       PostgreSQL · pgx
  ┃ PostgreSQL port  (4/7)
  ┃ The local port of the database started by compose.yaml (DATABASE__PORT in .env).
  ┃ Pick another one if 5432 is taken on this machine.
  ┃ > 5432
```

The questions:

1. the project directory — must not exist yet, or be empty;
2. the Go module path — suggested from the directory;
3. the database — none, PostgreSQL with pgx, or PostgreSQL with GORM;
4. the PostgreSQL port for local development — only with a database;
5. the first module — a working example; empty means none;
6. the HTTP port for local development;
7. whether to initialize a git repository.

Then, with every answer on screen: **Create**, **Change the answers** (go
through the questions again, each answer kept as the suggestion) or
**Cancel**. Nothing is written before that. `Ctrl+C` cancels at any point.

While the project is created each step is reported — writing the files,
resolving dependencies, initializing git. The output of the tools behind
them is shown only if one fails. The closing block lists the commands to
run next.

```
  ✔ Wrote the project · 18 files
  ✔ Resolved dependencies · 3.4s
  ✔ Initialized a git repository

  ✔ shop is ready

  Next steps
    cd shop
    docker compose up -d   PostgreSQL for local development
    gosei dev              run, and restart on changes
```

Flags set the suggested answers. With `--yes`, or when the input is not a
terminal (CI, a script), nothing is asked: the flags are used as they are
and the same steps are reported as plain text, without colours or
animation. `NO_COLOR` turns the colours off in a terminal too.

| Flag | Default | Meaning |
|------|---------|---------|
| `--module path` | directory name | Go module path |
| `--db none\|pgx\|gorm` | `none` | storage of the modules |
| `--db-port n` | `5432` | PostgreSQL port for local development |
| `--first-module name` | `hello` | example module; `""` for none |
| `--port n` | `8080` | HTTP port for local development |
| `--git` | `true` | run `git init` (skipped inside a repository, or without git) |
| `--no-tidy` | | do not run `go mod tidy` |
| `--local dir` | `$GOSEI_LOCAL` | use a gosei checkout instead of the published modules |
| `--yes`, `-y` | | ask nothing |

```sh
gosei new                                  # ask everything
gosei new shop --db pgx                    # ask everything, with suggestions
gosei new shop --db gorm --yes             # ask nothing
gosei init . --module github.com/acme/shop --first-module orders --yes
```

With `ACCESSIBLE=1` or `TERM=dumb` the questions are plain line-by-line
prompts; each shows in brackets the suggestion an empty answer keeps.

What is created:

```
main.go  config.go  go.mod
.env  .env.example  .gitignore
README.md  AGENTS.md  (CLAUDE.md, GEMINI.md → AGENTS.md)
compose.yaml                  with a database
internal/<first-module>/      module.go dto.go handler.go service.go
                              repository.go handler_test.go migrations/
```

A released CLI creates the project on the framework version it was built
for: `gosei` v0.3.0 requires every gosei module at v0.3.0. To move a project
to a newer framework, `go get` the modules it uses at the new version.

`.env` is a working copy of `.env.example`, so the project runs right away;
it is in `.gitignore`.

## gosei gen module

```sh
gosei gen module orders
gosei gen module people --entity Person
gosei gen module cache --db none
```

Creates `internal/<name>` — routes for list, get and create (`module.go`),
the API types (`dto.go`), the handlers (`handler.go`), a service, a
repository, tests, and with a database a first migration — and registers the
module in `main.go`: adds the import and a line above the
`// gosei:modules` marker.

- The name must be a lower-case Go package name.
- The main type is the singular of the name (`orders` → `Order`,
  `categories` → `Category`); `--entity` overrides the guess.
- The storage is what the project uses, detected from the imports of
  `main.go`; `--db` overrides it.
- If `main.go` has no marker, or declares no `db` / `orm` variable the
  module needs, the files are still created and the command prints what to
  add by hand.
- An existing `internal/<name>` is never overwritten.

## gosei dev

Builds and runs the project and, when a `.go` file, `go.mod`, `go.sum` or a
`.env` file changes, rebuilds and restarts it.

- The application is stopped with an interrupt, so it shuts down gracefully.
- **A build that fails leaves the previous process running.** The compiler
  errors are printed and the command waits for the next change.
- Test files, `.env.example`, editor temporary files and the directories
  `node_modules`, `vendor`, `dist`, `bin`, `tmp`, `testdata` and anything
  starting with `.` or `_` are ignored.
- Arguments after `--` are passed to the application.

## Commands of the application

`gosei routes`, `gosei openapi` and `gosei migrate` run the corresponding
command of the application binary in the project directory —
`gosei routes` is `go run . routes`. See [HTTP](http.md#openapi) and
[Data](data.md#migrations).

```sh
gosei openapi -o api.yaml
gosei openapi -json
gosei migrate status
gosei migrate down orders
```
