# shop

A [gosei](https://github.com/ifzenelse-team/gosei) application.

## Stack

- **Kind:** app — a full application
- **Database:** none: the modules keep their data in memory
- **Authentication:** none
- **Frontend:** Vue, laid out by Feature-Sliced Design
- **gRPC:** no
- **Broker:** none

## Run

```sh
gosei dev
```

`gosei dev` runs everything the project needs and restarts the application
when the code changes:

- **the API** at http://127.0.0.1:8080, its documentation at
  http://127.0.0.1:8080/docs;
- **the frontend** (Vue, in `frontend/`) at http://localhost:5173, with the
  API proxied to it; whenever the application is rebuilt, the TypeScript
  types of the API are regenerated in `frontend/src/shared/api/schema.d.ts`.

Configuration is read from the environment and from `.env`; see
`.env.example`.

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

## Work on it

```sh
gosei gen module orders   # add a module in internal/orders
gosei modules             # the modules, what each depends on, its tables
gosei add                 # add a database
go test ./...             # run the tests
gosei routes              # list the API operations
gosei openapi             # print the OpenAPI document
```

## Layout

```
main.go          builds the application out of modules
config.go        typed configuration
architecture_test.go  checks the boundaries between the modules
internal/<name>  one module per directory: module.go and api.go (its
                 contract) and internal/core, closed to other modules
frontend/        the single-page application (Vue, Vite, TypeScript),
                 laid out by Feature-Sliced Design: src/app, pages, features,
                 entities, shared
```

A module owns its routes, its logic and its data. A module that needs
another takes the other's contract (`api.go`) in its constructor, wired in
`main.go`; the Go compiler keeps it out of the other's `internal/`. The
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

<!-- gosei:generated format=1 kind=app sha256=4ac1330f27d46e2bae32b5a68173062dfaa7156a198d16be3134a23fe9154cf0 — gosei add regenerates this file while it is unchanged; once edited, it is left alone -->
