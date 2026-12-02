# Testing

Tests run the application for real — modules go through their lifecycle, the
server listens on a port, the database is PostgreSQL — and stay fast enough
to run on every save.

| Package | Gives a test |
|---------|--------------|
| `gosei/goseitest` | an application that lives as long as the test |
| `gosei/web/webtest` | the same, with an HTTP server and a client |
| `gosei/data/datatest` | an empty PostgreSQL database of its own |

## A module through HTTP

```go
func TestCreateOrder(t *testing.T) {
	c := webtest.New(t, []gosei.Module{orders.New()})

	var created orders.OrderResponse
	c.Post("/v1/orders", map[string]any{"name": "first"}).
		RequireStatus(http.StatusCreated).
		JSON(&created)

	p := c.Get("/v1/orders/42").RequireStatus(http.StatusNotFound).Problem()
	if p.Code != "order_not_found" {
		t.Fatalf("errorCode = %q", p.Code)
	}
}
```

`webtest.New(t, modules, options...)` builds an application from the given
modules plus a server on a free local port, starts it, and stops it when the
test ends. A failure to start or an error on shutdown fails the test.

The client:

- `Get`, `Delete`, `Post`, `Put`, `Patch`, `Do(method, path, body)`. A body
  is sent as JSON; a `string` or `[]byte` body is sent as it is.
- `c.With(header, value)` — a client that adds a header to every request.
- `c.URL(path)`, `c.Server`, `c.App` — for what the helpers do not cover.

The response: `Status`, `Header`, `Body`, and

- `RequireStatus(code)` — fails the test with the response body in the
  message; returns the response for chaining;
- `JSON(&v)` — decodes the body;
- `Problem()` — decodes an error response into `web.Problem`.

Assert on `errorCode`, not on `detail`: the code is the contract, the text
is for people.

## With a database

```go
import "example.com/shop/migrations"

func client(t *testing.T) *webtest.Client {
	db := datatest.DB(t, migrations.Files())
	return webtest.New(t, []gosei.Module{db, orders.New(db)})
}
```

`datatest.DB(t, migrations.Files())` creates an empty database for this
one test, drops it when the test ends, and returns the database module with
the project's migrations. They are applied when the application starts, as
in production — all of them, so a module's test runs on the schema of the
whole project. Tests are isolated from each other and can run in parallel.

For a repository without HTTP, `datatest.NewWithMigrations(t,
migrations.Files())` returns a started `*data.DB` with the project's
migrations applied.

With GORM:

```go
db := datatest.DB(t, migrations.Files())
orm := gormdb.New(db)
c := webtest.New(t, []gosei.Module{db, orm, orders.New(orm)})
```

A reusable module that ships its own migrations (`data.Migrator`) is
tested with the database configuration alone — its migrations come with
it: `db := data.New(datatest.Config(t))`, or `datatest.New(t, module)` for
a started database with the migrations of the given modules applied.
`datatest.Config(t)` is the configuration of a fresh, empty database,
for anything else.

### The test server

Database tests need a PostgreSQL server to create databases on, named by
`GOSEI_TEST_DATABASE_URL`; the user must be allowed to create databases:

```sh
export GOSEI_TEST_DATABASE_URL='postgres://shop:shop@127.0.0.1:5432/shop?sslmode=disable'
go test ./...
```

A project created with a database has a `compose.yaml` that starts such a
server: `docker compose up -d`.

**Without the variable these tests are skipped**, so `go test ./...` passes
on a machine without a database. In CI, set the variable and check that
nothing was skipped — a green run with every database test skipped proves
nothing.

## Pages

Server-rendered pages are tested the same way, with the view engine and the
shell of the site among the modules; the body is HTML. See
[Server-rendered pages](pages.md#testing).

## Without HTTP

```go
app := goseitest.New()          // named "test", logs nothing
app.Use(worker)
goseitest.Run(t, app)           // returns when every module has started
```

## Unit tests

The service of a module depends on a `Repository` interface it declares
itself. Test its logic with a hand-written in-memory fake of that interface;
no framework is involved and no mocking library is needed.

## Conventions

- Test a module through its API first: that is what its users rely on.
- One application per test (or per subtest that needs a clean state).
- A test never depends on data left by another test.
- Tests live next to the code, in the `<package>_test` package, and use the
  module only through what it exports.
