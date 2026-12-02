# Modules and their boundaries

A gosei application is one process made of modules. What keeps it a
modular monolith rather than one big package is that every module has a
boundary: a small public part other modules may use, and everything else
closed to them. This page describes that boundary, how modules use each
other across it, the rules for their data, and the check that keeps them.

## The shape of a module

`gosei gen module orders` writes:

```
internal/orders/
  module.go            package orders: New, Name, Routes — the assembly
  api.go               package orders: the contract, what other modules may use
  templates/           the templates of its pages (server-rendered projects only)
  internal/core/       package core: everything else
    dto.go             the HTTP API: request and response types
    handler.go         the HTTP handlers and the error mapping
    pages.go           the page handlers (server-rendered projects only)
    service.go         the logic, and the interfaces it needs (Repository, …)
    repository.go      the storage behind that interface
    handler_test.go    tests through the HTTP API
```

The root package, `internal/orders`, is the face of the module: the module
value that `main.go` registers, and its contract. The rest lives in
`internal/orders/internal/core`, and the Go compiler enforces the
boundary: a package under `internal/orders/internal/` can be imported only
by packages under `internal/orders/`. Another module that tries — here
`orders` importing the closed part of `users` — does not build:

```
package example.com/shop/internal/orders/internal/core
	internal/orders/internal/core/peek.go:3:8: use of internal package example.com/shop/internal/users/internal/core not allowed
```

— no linter, no convention to remember.

The direction of imports inside a module is fixed: the root package
imports `core`, never the other way round (that would be a cycle).
`module.go` builds the parts — `core.NewService(core.NewRepository(db))`,
`core.NewHandler(service)` — and registers the handler's methods as routes.

The templates of the pages stay next to `module.go`, in `templates/`, and
`module.go` embeds them: templates are edited all the time, and they are
in the same place in every module and in `internal/site`. The closed part
holds Go code; the page handlers in `core` render the templates by name
(`orders/index`) through the view engine and never need the files.

The OpenAPI document names the schemas of `core` after the module —
`OrdersCreateOrderRequest`, as when the types were in `package orders` —
so that every module may call its closed part `core`.

## The contract

A fresh module has an `api.go` that declares nothing — nobody depends on
the module yet — and says what goes there. When another module needs
something, declare it there: plain types of the contract and methods of
`Module` that return them, mapped from the service. That mapping is a
small adapter: only what the contract declares is exposed, and the
domain model, the DTOs and the service can change without another module
noticing.

The example below is built from a project with a database
(`gosei new shop --db pgx`), `gosei gen module users` and
`gosei gen module orders`. An order is placed for a user, so `orders`
needs to know about users.

The contract of `users`:

<!-- file: internal/users/api.go -->
```go
package users

import (
	"context"

	"example.com/shop/internal/users/internal/core"
)

// User is a user as other modules see it.
type User struct {
	ID   int64
	Name string
}

// ErrNotFound is returned when there is no user with the ID.
var ErrNotFound = core.ErrNotFound

// User returns the user with the ID, or ErrNotFound.
func (m *Module) User(ctx context.Context, id int64) (User, error) {
	item, err := m.service.Get(ctx, id)
	if err != nil {
		return User{}, err
	}
	return User{ID: item.ID, Name: item.Name}, nil
}
```

The adapter needs the service, so the module keeps it:

<!-- excerpt: internal/users/module.go -->
```go
type Module struct {
	service *core.Service
	handler *core.Handler
}

// New creates the module.
func New(db *data.DB) *Module {
	service := core.NewService(core.NewRepository(db))
	return &Module{service: service, handler: core.NewHandler(service)}
}
```

Why not type aliases (`type User = core.User`)? An alias exposes the whole
internal type — every field and method, and every change to them — to
every module that uses it; the contract would be the internal model under
another name. Mapping costs a few lines and keeps the two apart. An error
value is different: `var ErrNotFound = core.ErrNotFound` exposes one value,
so `errors.Is(err, users.ErrNotFound)` works across the boundary.

## Using another module

The consumer takes the contract in its constructor. Two forms work:

- take the provider itself: `func New(db *data.DB, users *users.Module)`.
  Simple, but a test of the consumer then needs a real `users` module;
- **declare an interface with only what the consumer uses** — recommended.
  It documents exactly what crosses the boundary, and a test passes a
  stub.

`orders` declares what it needs from `users` in its closed part, next to
its other needs (`Repository`):

<!-- file: internal/orders/internal/core/users.go -->
```go
package core

import (
	"context"
	"errors"
	"fmt"

	"example.com/shop/internal/users"
)

// Users is what the orders module needs from the users module: its own,
// narrow view of the contract, so that a test can pass a stub.
type Users interface {
	User(ctx context.Context, id int64) (users.User, error)
}

// ErrNoSuchUser is returned for an order of a user that does not exist.
var ErrNoSuchUser = errors.New("orders: no such user")

// Buyer returns the user an order is placed for.
func (s *Service) Buyer(ctx context.Context, userID int64) (users.User, error) {
	user, err := s.users.User(ctx, userID)
	if errors.Is(err, users.ErrNotFound) {
		return users.User{}, ErrNoSuchUser
	}
	if err != nil {
		return users.User{}, fmt.Errorf("orders: user %d: %w", userID, err)
	}
	return user, nil
}
```

The interface names the contract's types, so `orders` imports the root
package of `users` — and that import is what makes the dependency visible
(see below). The service keeps it, and `New` passes it on:

<!-- excerpt: internal/orders/internal/core/service.go -->
```go
type Service struct {
	repo  Repository
	users Users
}

// NewService creates the service.
func NewService(repo Repository, users Users) *Service {
	return &Service{repo: repo, users: users}
}
```

<!-- excerpt: internal/orders/module.go -->
```go
func New(db *data.DB, users core.Users) *Module {
	service := core.NewService(core.NewRepository(db), users)
	return &Module{handler: core.NewHandler(service)}
}
```

`main.go` wires them, the provider first:

<!-- excerpt: main.go -->
```go
	usersModule := users.New(db)
	app.Use(
		usersModule,
		orders.New(db, usersModule),
		// gosei:modules — `gosei gen module` adds new modules above this line
	)
```

A test of `orders` passes a stub — no `users` module, no database:

<!-- file: internal/orders/internal/core/users_test.go -->
```go
package core_test

import (
	"context"
	"errors"
	"testing"

	"example.com/shop/internal/orders/internal/core"
	"example.com/shop/internal/users"
)

// stubUsers knows one user.
type stubUsers struct{}

func (stubUsers) User(_ context.Context, id int64) (users.User, error) {
	if id == 7 {
		return users.User{ID: 7, Name: "Ada"}, nil
	}
	return users.User{}, users.ErrNotFound
}

func TestBuyer(t *testing.T) {
	s := core.NewService(nil, stubUsers{})
	if user, err := s.Buyer(context.Background(), 7); err != nil || user.Name != "Ada" {
		t.Fatalf("Buyer(7) = %+v, %v", user, err)
	}
	if _, err := s.Buyer(context.Background(), 8); !errors.Is(err, core.ErrNoSuchUser) {
		t.Fatalf("Buyer(8): %v", err)
	}
}
```

The HTTP test of `orders` builds the module as `main.go` does, now with
`orders.New(db, users.New(db))`.

**The imports are the dependency graph.** A module depends on another
when one of its packages imports the other's root package; nothing else
declares it, so nothing can fall out of sync. Go refuses import cycles, so
two modules cannot depend on each other: when both seem to need each
other, one of them has a part that belongs to the other, or a third module
is missing.

**Modules never call each other over HTTP.** They share a process; a call
through the contract is a function call, typed and checked by the compiler.

## Data

Every module owns its tables, and the rules below keep the ownership
real in the database too.

**A table belongs to the module it is named after**: `orders`, or
`orders_<anything>` (`orders_lines`, `orders_audit`). When several module
names fit, the longest wins: with modules `order` and `order_lines`, the
table `order_lines_notes` is `order_lines`'. A table that belongs to no
module fails the check. Migrations all live in `migrations/` at the root
(see [Data](data.md#migrations)); each one changes the tables of one
module.

**A module reads and writes only its own tables.** No query and no join on
another module's table: keep the ID of the other module's row, and get its
data through the contract — `users.User(ctx, id)`, not
`JOIN users ON …`.

**A foreign key across modules has a direction.** A table of module A may
reference a table of module B only when A depends on B, and only with
`ON DELETE RESTRICT` or `NO ACTION` — the default when no action is
written — and likewise `ON UPDATE`. `CASCADE`, `SET NULL` and `SET DEFAULT`
across modules are violations. Foreign keys inside a module are free.

The migration of the example:

<!-- file: migrations/00003_add_user_to_orders.sql -->
```sql
-- +goose Up
ALTER TABLE orders ADD COLUMN user_id bigint REFERENCES users (id);

-- +goose Down
ALTER TABLE orders DROP COLUMN user_id;
```

Why these rules:

- **The integrity is kept.** The database still refuses an order of a user
  that does not exist, and refuses to delete a user who has orders.
- **No hidden reverse dependency.** A key from `orders` to `users` follows
  the import from `orders` to `users`. A key the other way would make
  `users` depend on `orders` in the database while its code does not show
  it — the kind of coupling a modular monolith exists to avoid.
- **No module changes another's rows through the database.** With
  `ON DELETE CASCADE` deleting a user would delete orders behind the back
  of the `orders` module: its logic, its invariants and its events never
  run. `RESTRICT` makes the database say no and leaves the decision to the
  modules.

When a delete is refused because a dependent still refers to the row —
the user has orders — decide it in the code, where the knowledge is:

- the provider asks the dependent through a contract before deleting
  (`orders` offers `HasOrders(ctx, userID)`; for that `users` must depend
  on `orders`, so the key above stays the only one between them), or
- the provider does not delete rows others refer to: a soft delete — a
  `deleted_at` column — keeps them, and the contract reports the user as
  gone.

**A transaction stays inside one module.** `db.Tx` / `orm.Tx` wrap the
work of one module's service. A transaction that spans two modules ties
their tables together in exactly the way the boundary is meant to prevent;
when two modules must change together, one of them owns the change and the
other is told through its contract. The check does not look at
transactions; this rule is for you and your reviewers.

## The architecture check

A generated project has `architecture_test.go` at its root:

```go
func TestArchitecture(t *testing.T) {
	archtest.Verify(t, ".")
}
```

It runs with `go test ./...`, needs no database — it reads the sources —
and fails with one error per violation, each naming the file and line, the
modules, the rule and what to do. In the example, changing the migration
to `ON DELETE CASCADE` gives

```
migrations/00003_add_user_to_orders.sql:2: foreign key orders(user_id) → users has ON DELETE CASCADE:
between modules only RESTRICT or NO ACTION (the default) are allowed, so that a change in users never
deletes or rewrites rows of orders behind its back. Write ON DELETE RESTRICT or leave the action out,
and let orders handle it in its own code.
```

(one line in the output). What it checks:

| Rule | Violation |
|------|-----------|
| `table-owner` | a table that belongs to no module |
| `foreign-key-direction` | a foreign key from module A to module B where A does not depend on B |
| `foreign-key-action` | a foreign key between modules with `CASCADE`, `SET NULL` or `SET DEFAULT` |
| `import` | an import of a package of another module other than its root package |
| `foreign-table` | a module's query naming another module's table |
| `cannot-tell` | a migration statement the check cannot read (below) |
| `directive` | an `archtest:allow` without a reason |

`gosei modules` prints what the check sees — each module, its shape, what
it depends on, the tables it owns — and `gosei modules --check` lists the
violations and fails when there is any:

```
$ gosei modules
orders  (contract in api.go, the rest closed in internal/)
  depends on  users
  tables      orders

users  (contract in api.go, the rest closed in internal/)
  depends on  —
  tables      users

No violations of the module boundaries.
```

`gosei modules --json` prints the same as data. The analysis is the Go
package `github.com/ifzenelse-team/gosei/archtest` (`archtest.Describe`
returns it); `gosei modules` runs it in the project with
`go run github.com/ifzenelse-team/gosei/archtest/cmd/archtest`, at the
version of gosei the project requires.

### What it reads

- **Modules**: the directories of `internal/` whose package declares a
  method `Name` (the `gosei.Module`). Other packages there (`internal/frontend`)
  are not modules. A module is *closed* when it has packages under its
  `internal/`, *flat* otherwise. `internal/site`, the shell of a
  server-rendered site, is a flat module without tables.
- **Dependencies**: the imports of every package of a module, tests left
  out. A test that builds another module for its setup is no dependency.
- **Tables and foreign keys**: the migrations in `migrations/` and in
  `internal/<name>/migrations/`, in the order goose applies them, the "up"
  part only. It follows `CREATE TABLE` (`REFERENCES` on a column,
  `FOREIGN KEY` constraints), `ALTER TABLE … ADD [COLUMN | CONSTRAINT]`,
  `DROP CONSTRAINT`, `DROP COLUMN`, `RENAME TO`, `RENAME CONSTRAINT`,
  `RENAME COLUMN`, and `DROP TABLE`, and judges what the migrations leave
  behind: a key added with `CASCADE` and dropped by a later migration is
  no violation. An unnamed key is known by the name PostgreSQL gives it
  (`orders_user_id_fkey`).
- **Queries**: string constants in the Go code of a module (tests left
  out), and concatenations of them, that start like SQL — `SELECT`,
  `INSERT`, `UPDATE`, `DELETE`, `WITH`, `MERGE`, or a `JOIN` clause for a
  query builder; the statements of `.sql` files of the module outside
  `migrations/`, such as the queries of sqlc; and a method `TableName`
  returning a constant (a GORM model). A table counts when it follows
  `FROM`, `JOIN`, `INTO` or `UPDATE … SET`.

### What it does not see

The check errs on the side of silence: a false alarm in a framework check
is worse than a miss. It does **not** detect:

- queries built at run time (`fmt.Sprintf` with a variable table name),
  passed through variables of other packages, or written in Go code that is
  not a string constant;
- tables named elsewhere in a query: in `DELETE … USING`, inside
  `WHERE x IN (SELECT …)` of a string that does not itself start like a
  query (a GORM `Where`), in GORM's `Table("…")`, `Joins` with a model, or
  associations;
- a string that starts like a query but is handed to `errors.New`,
  `fmt.Errorf` or a logging or printing method — those are messages;
- tables in a schema other than `public`, views, and what triggers and
  functions do at run time;
- foreign keys whose names PostgreSQL made unique with a number, or that
  were renamed and then dropped by their old name — such a key stays in
  the check's picture of the schema;
- a foreign key from or to a table of no module: the table is reported
  first, and the key is judged once the table is named after its module;
- transactions that span modules;
- whether a flat module's exports are used as a contract: an import of a
  flat module is reported as a note, not a violation, because it has no
  closed part to protect.

What it cannot follow in a migration it reports as `cannot-tell` rather
than guess: a function body or `DO` block that creates, alters or drops
tables or adds foreign keys, `SELECT … INTO`, `ALTER TABLE … SET SCHEMA`,
a table in another schema.

### Accepting a finding

A comment `archtest:allow <reason>` on the line of a finding, or in the
comment lines right above it, accepts it — `//` in Go, `--` in SQL:

```go
// archtest:allow the yearly report reads every module's tables, read-only
const report = "SELECT count(*) FROM users"
```

The reason is required; a directive without one is itself a violation.
For a `cannot-tell` statement, put the directive above the statement once
you have checked it by hand. There is no configuration file: the
exception stands where the code is, and a reviewer sees it.

## Moving a flat module

Projects generated before this layout have flat modules: `module.go`,
`dto.go`, `handler.go`, `service.go`, `repository.go` and the tests all in
`internal/<name>`. They keep working — they are just Go, and the
architecture test reports imports of them as notes. `gosei gen module`
creates new modules in the current shape next to them. To move one, say
`orders` (a person or an agent can follow these steps as they are):

1. Create `internal/orders/internal/core/` and move `dto.go`, `handler.go`,
   `service.go`, `repository.go`, `pages.go` and the `_test.go` files into
   it: `git mv internal/orders/dto.go internal/orders/internal/core/`.
   Keep `module.go`, `templates/` and `migrations/` (if the module carries
   its own) where they are.
2. In the moved files, change `package orders` to `package core` and
   `package orders_test` to `package core_test`.
3. Make what `module.go` uses exported: the handler methods become methods
   of a `Handler` type in `core` (`type Handler struct{ service *Service }`,
   `func NewHandler(s *Service) *Handler`, `List`, `Get`, `Create`, `Page`,
   `Submit`), the input and output types of the operations are exported
   (`ListInput`, …), and the repository gets a constructor
   (`func NewRepository(db *data.DB) Repository`). Compare with a module
   generated by `gosei gen module` in a scratch project.
4. In `module.go`, import `<module path>/internal/orders/internal/core`,
   keep only `New`, `Name`, `Routes` (registering `m.handler.List` and the
   others) and the methods that need the embedded files (`Templates`,
   `Migrations`), and build the parts in `New`.
5. In the tests, import both the module (`internal/orders`, for `New`) and
   `core` (for the types), and use `core.OrderResponse` and the like.
6. Add `api.go`. Every other module that used `orders` — its service, its
   types — now gets a compile error: give `api.go` a contract type and a
   method for what each of them used, and change them to use it.
7. Run `go vet ./...`, `go test ./...` and `gosei modules --check`. The
   OpenAPI document does not change: the schemas of `core` keep the name of
   the module.

A project without `architecture_test.go` gets it by copying the one from
a new project (`gosei new` in a scratch directory) — it needs a version of
gosei with the package `archtest`.
