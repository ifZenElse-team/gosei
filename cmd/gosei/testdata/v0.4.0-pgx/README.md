# shop

A [gosei](https://github.com/ifzenelse-team/gosei) application.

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

Configuration is read from the environment and from `.env`; see
`.env.example`.

## Work on it

```sh
gosei gen module orders   # add a module in internal/orders
gosei add                 # add a frontend
go test ./...             # run the tests
gosei routes              # list the API operations
gosei openapi             # print the OpenAPI document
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

## Layout

```
main.go          builds the application out of modules
config.go        typed configuration
internal/<name>  one module per directory
```

A module owns its routes, its logic and its data. Modules talk to each other
through the interfaces they are given in `main.go`, never through each
other's internals.

`AGENTS.md` describes the conventions of the project for AI coding agents.
