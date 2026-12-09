# shop

A [gosei](https://github.com/ifzenelse-team/gosei) application.

## Stack

- **Kind:** app — a full application
- **Database:** PostgreSQL through pgx (`data`)
- **Authentication:** own accounts with sessions (`auth/session`)
- **Frontend:** Svelte, laid out by Feature-Sliced Design
- **gRPC:** no
- **Broker:** none

## Run

```sh
gosei dev
```

`gosei dev` runs everything the project needs and restarts the application
when the code changes:

- **PostgreSQL** — started with Docker from `compose.yaml` when it does not
  answer yet, and left running (`gosei db down` stops it);
- **the API** at http://127.0.0.1:8080, its documentation at
  http://127.0.0.1:8080/docs;
- **the frontend** (Svelte, in `frontend/`) at http://localhost:5173, with the
  API proxied to it; whenever the application is rebuilt, the TypeScript
  types of the API are regenerated in `frontend/src/shared/api/schema.d.ts`.

Configuration is read from the environment and from `.env`; see
`.env.example`.

## Sign in

Users have accounts of the application: an e-mail address and a password,
and a session cookie after signing in. Create the first administrator:

```sh
gosei users create you@example.com --role admin   # prints the password once
```

Operations declare who may call them (`web.Public()`, `web.SignedIn()`,
`web.Role("admin")`); the operations of the accounts are under `/v1/auth`.
See the `auth.md` page of the gosei guide.

## Build

```sh
gosei build        # the frontend, then one binary that embeds it: bin/shop
```

The binary serves both the API and the pages; nothing else is deployed.

## The API in the frontend

The frontend takes the types of every request and response from the
backend: `frontend/src/shared/api/schema.d.ts` is generated from the OpenAPI
document, which is generated from the `dto.go` files of the modules
(`internal/<name>/internal/core/dto.go`). Never
edit it, and never write those types by hand.

```sh
gosei gen api             # regenerate schema.d.ts (gosei dev does it on every rebuild)
gosei gen api --check     # in CI: fail when schema.d.ts is out of date
```

Commit `schema.d.ts` with the change of the API. A change that breaks the
frontend then fails `npm run check` in `frontend/`.

## Ship

```sh
gosei build --image       # the image shop:latest, from the Dockerfile
```

- `Dockerfile`, `.dockerignore` — the image: one static binary, the
  frontend built into it, on distroless, run as user 65532 with a read-only
  root filesystem; it builds against the released gosei that `go.mod`
  requires.
- No CI: `gosei add ci github` (or `gitlab`) writes a pipeline.

The configuration comes from the environment (`gosei env` lists it, the
secrets marked); see `deployment.md` of the gosei guide before the first
deployment.

## Work on it

```sh
gosei gen module orders   # add a module in internal/orders
gosei modules             # the modules, what each depends on, its tables
go test ./...             # run the tests
gosei routes              # list the API operations
gosei openapi             # print the OpenAPI document
gosei gen migration add_status_to_orders   # the next SQL migration in migrations/
gosei migrate status      # list the migrations and their state
gosei db psql             # open psql in the development database
gosei db reset            # delete the development database and start an empty one
```

Tests that touch the database need a PostgreSQL server to create throwaway
databases on, and are skipped without one:

```sh
export GOSEI_TEST_DATABASE_URL='postgres://shop:shop@127.0.0.1:5432/shop?sslmode=disable'
go test ./...
```

The schema is changed by SQL migrations in `migrations/`: one numbered
sequence for the whole project, applied when the application starts.
`gosei gen migration <name>` creates the next one. Never edit a migration
that has been applied anywhere; add a new one.

## Layout

```
main.go          builds the application out of modules
config.go        typed configuration
migrations/      the SQL migrations of the project, one numbered sequence
architecture_test.go  checks the boundaries between the modules
internal/<name>  one module per directory: module.go and api.go (its
                 contract) and internal/core, closed to other modules
frontend/        the single-page application (Svelte, Vite, TypeScript),
                 laid out by Feature-Sliced Design: src/app, pages, features,
                 entities, shared
```

A module owns its routes, its logic and its data. A module that needs
another takes the other's contract (`api.go`) in its constructor, wired in
`main.go`; the Go compiler keeps it out of the other's `internal/`. A
table belongs to the module it is named after, and a foreign key to another
module's table needs that dependency and never cascades. The
architecture test (`go test ./...`, or `gosei modules --check`) checks it;
see "Modules and their boundaries" in the gosei guide.
When other modules must react to what happens in a module, it publishes an
event declared in its `api.go`, and they subscribe; see "Events" in the
guide.

The frontend follows [Feature-Sliced Design](https://feature-sliced.design):
a module imports only from the layers below its own, and from a slice only
through its `index.ts`. `npm run lint:fsd` in `frontend/` checks it with
[Steiger](https://github.com/feature-sliced/steiger).

`AGENTS.md` describes the conventions of the project for AI coding agents.

<!-- gosei:generated format=1 kind=app sha256=6f34e6d5f6b4519c8433bd8d70840b02e5cf94c89b9afee2a4e08329696734e6 — gosei docs and gosei add regenerate this file while it is unchanged; once edited, it is left alone -->
