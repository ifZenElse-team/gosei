# Modules and their boundaries

A gosei application is one process made of modules. What keeps it a
modular monolith rather than one big package is that every module has a
boundary: a small public part other modules may use, and everything else
closed to them. This page describes that boundary, how modules use each
other across it, the rules for their data, and the check that keeps them.

## The shape of a module

A module is one directory of `internal/` and one Go package.
`gosei gen module orders` writes a bare module:

```
internal/orders/       package orders
  module.go            New, Name — the assembly
  api.go               the contract: what other modules may use (empty)
  service.go           the logic: an empty service
```

— for the operations, the handlers of events and the jobs you write. It
has no test of its own: `TestTheApplicationStarts` of `main_test.go`
starts it with the rest; its first tests come with its first behaviour.

`gosei gen module orders --resource` writes a resource of one entity with
a name — list, get, create, a partial update, a soft delete — which shows
every part of a module at work:

```
internal/orders/       package orders
  module.go            New, Name, Routes — the assembly
  api.go               the contract: what other modules may use
  dto.go               the HTTP API: request and response types
  handler.go           the HTTP handlers
  pages.go             the page handlers (server-rendered projects only)
  service.go           the logic, its errors, and what it needs of other modules
  repository.go        the storage: pgx, GORM or memory, as the project's
  handler_test.go      tests through the HTTP API (package orders_test)
templates/orders/      the templates of its pages (server-rendered projects only)
  index.html
```

`gosei new` writes the first module the same way: bare, or a resource
with `--resource`. A module that publishes events declares them in
`api.go`, and keeps its subscriptions — `Subscribe` and the handlers of
other modules' events — in `events.go`; its jobs go into `jobs.go`. None
of that is generated: the [example below](#reacting-to-another-module-events)
writes them.

**The boundary is `api.go`.** Other modules, `main.go` and every other
package of the project use only what `api.go` declares — and, to assemble
the module, what `module.go` declares: `New`, `Module`. Nothing else of the
package is theirs, exported or not. Everything only the module uses is
unexported, so the compiler refuses it to them: the service
(`service`, `newService`), the repository, the handlers, the errors
(`errNotFound`), the domain model (`order`). What has to be exported for
another reason — the types of `dto.go`, whose names are the names of the
schemas in the OpenAPI document (`OrdersCreateOrderRequest`) and which the
module's own tests decode the answers into — is still not the contract:
the [architecture check](#the-architecture-check) reports every use of a
name of the package that `api.go` (or `module.go`) does not declare, with
the file and the line, the name, and the fix:

```
internal/orders/peek.go:5: orders uses users.UserResponse (internal/users/dto.go:18), which is not in the
contract of users: outside internal/users, only what internal/users/api.go declares may be used, and what
internal/users/module.go declares to assemble the module (New, Module). Declare what is needed in
internal/users/api.go — a type of the contract, a method of Module mapped from the service — or stop using it.
```

(one line in the output). It runs with `go test ./...`, so a use past
the contract fails the tests like a compile error would.

The tests of a module are its own: `handler_test.go` is package
`orders_test`, builds the module by `orders.New` as `main.go` does, and
decodes the answers into `orders.OrderResponse`. A test of the logic
alone, with a stub, is package `orders` and builds what it needs —
`newService(nil, stubUsers{})` ([below](#using-another-module)).

The templates of its pages are in the directory of the project's
templates named after it, `templates/orders/`, next to the layout they are
rendered in; the directory is the module's as its tables are, and the
architecture check reports another module rendering a page of it
(`foreign-template`, [Server-rendered pages](pages.md#where-things-are)).

### A module with both transports

A module of a project that serves gRPC (`gosei gen module orders --resource --grpc`)
has two more files, and one at the root of the project:

```
internal/orders/
  grpc.go              Services, and the gRPC handler: the mapping between messages and the model
  grpc_test.go         tests through the gRPC API
proto/orders/v1/
  orders.proto         the gRPC contract, with its generated code next to it
```

The contract has the five operations of the HTTP API — list, get, create,
a partial update and a soft delete — with string UUID IDs. Both handlers
are thin: `handler.go` and `grpc.go` call the same service and return the
same errors, which carry their answer, so a rule lives once, in the
service. The gRPC contract sits in `proto/` at the root, not in
`internal/`, because the clients in other applications import its
generated code; it is a contract with other *services*, like the HTTP API,
not with other modules — those still use `api.go`. See [gRPC](grpc.md).

### A pipeline

A module that is work in the background — sending, importing, rendering:
one job per item, and a table that records each item and how far it got —
has no resource to serve. `gosei gen module delivery --pipeline` writes
that shape instead:

```
internal/delivery/
  module.go            New, Name, Jobs — the handler of its job
  api.go               the contract: the job Process ("delivery.process"), Item, Submit, Item
  service.go           Submit (the item and its job, in one transaction) and the handler of the job
  repository.go        the storage of the items: pgx, GORM or memory, as the project's
  service_test.go      through the queue and its Wait, and through jobstest
migrations/
  00002_create_delivery.sql   the table delivery: id, state (pending, done), times
```

`New` takes the queue of jobs of the application (`jobs.Enqueuer`, the
`queue` of `main.go`), so a pipeline goes into a project that has one —
see [Jobs](jobs.md#wiring). The handler is idempotent the simple way: it
locks the item and leaves a done one as it is. The work itself is one
comment in `process`; routes, events and more columns are added when the
pipeline needs them.

### The name of a module

A module name is lower-case letters and digits, starting with a letter:
`orders`, `formtypes`, `billing2`. Several words are written together. The
name is the directory and the Go package (`package orders` — Go package
names have no underscores), the path of the module's API (`/v1/orders`),
the tag of its operations, and the prefix of its tables (see
[Data](#data)). An underscore is not allowed because it would make the
owner of a table ambiguous: with modules `order` and `order_lines`, the
table `order_lines` could belong to either. `gosei gen module` refuses such
a name, and the architecture check reports a module whose directory has
one (`module-name`).

The domain model of a resource is its entity unexported — `order` in
`orders` — so that `api.go` is free to declare the `Order` other modules
see. Where that name is taken in the package — a keyword or a predeclared
identifier of Go, or a name the module declares or imports — it is
`<entity>Model`: the module `errors` has `errorModel`, `services` has
`serviceModel`.

### The logger of a module

A module logs through the logger of the application, which it takes in
`Init` (`gosei.Initializer`): `New` keeps the dependencies, `Init` builds
what needs the logger — `Init` runs before the routes, the subscriptions
and the jobs are collected.

```go
// internal/billing/module.go
import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
)

type Module struct {
	db      *data.DB
	handler *handler
}

func New(db *data.DB) *Module { return &Module{db: db} }

func (m *Module) Init(app *gosei.App) error {
	service := newService(newRepository(m.db), app.Logger())
	m.handler = newHandler(service)
	return nil
}
```

```go
// internal/billing/service.go
import "log/slog"

func newService(repo *repository, log *slog.Logger) *service {
	return &service{repo: repo, log: log}
}

	s.log.InfoContext(ctx, "billing.stale.released", "count", n)
```

`Init` is the one way that works everywhere: in `main.go`, and in a test,
where `webtest` or `goseitest` builds the application — so the records of
the module are among the log of the test that a failing test prints. Its
records are JSON in production, carry `service` and `env`, and the IDs of
the request, the event or the job from the context of a `…Context` call
([Logging](application.md#logging)). `slog.Default()` is **not** the
application's logger — gosei never sets it — and a record through it is a
plain line of the standard library without any of that:
`2026/12/11 01:24:00 INFO billing.stale.released`.

## The contract

A fresh module has an `api.go` that declares nothing — nobody depends on
the module yet — and says what goes there. When another module needs
something, declare it there: plain types of the contract and methods of
`Module` that return them, mapped from the service. That mapping is a
small adapter: only what the contract declares is exposed, and the
domain model, the DTOs and the service can change without another module
noticing.

The example below is built from a project with a database
(`gosei new shop --db pgx`), `gosei gen module users --resource` and
`gosei gen module orders --resource`. An order is placed for a user, so `orders`
needs to know about users.

The contract of `users`:

<!-- file: internal/users/api.go -->
```go
package users

import (
	"context"

	"github.com/google/uuid"
)

// User is a user as other modules see it.
type User struct {
	ID   uuid.UUID
	Name string
}

// ErrNotFound is returned when there is no user with the ID.
var ErrNotFound = errNotFound

// User returns the user with the ID, or ErrNotFound.
func (m *Module) User(ctx context.Context, id uuid.UUID) (User, error) {
	item, err := m.service.get(ctx, id)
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
	service *service
	handler *handler
}

// New creates the module.
func New(db *data.DB) *Module {
	service := newService(newRepository(db))
	return &Module{service: service, handler: newHandler(service)}
}
```

Why not hand out the domain model — export `user` and return it? It would
expose the whole internal type — every field and method, and every change
to them — to every module that uses it; the contract would be the internal
model under another name. Mapping costs a few lines and keeps the two
apart. An error value is different: `var ErrNotFound = errNotFound`
exposes one value, so `errors.Is(err, users.ErrNotFound)` works across the
boundary. So is an event, a message declared for others to read
([below](#reacting-to-another-module-events)): it is declared in `api.go`
itself.

## Using another module

The consumer takes the contract in its constructor. Two forms work:

- take the provider itself: `func New(db *data.DB, users *users.Module)`.
  Simple, but a test of the consumer then needs a real `users` module;
- **declare an interface with only what the consumer uses** — recommended.
  It documents exactly what crosses the boundary, and a test passes a
  stub.

`orders` declares what it needs from `users` next to the code that uses
it:

<!-- file: internal/orders/users.go -->
```go
package orders

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"example.com/shop/internal/users"
)

// Users is what the orders module needs from the users module: its own,
// narrow view of the contract, so that a test can pass a stub.
type Users interface {
	User(ctx context.Context, id uuid.UUID) (users.User, error)
}

// errNoSuchUser is returned for an order of a user that does not exist.
var errNoSuchUser = errors.New("orders: no such user")

// buyer returns the user an order is placed for.
func (s *service) buyer(ctx context.Context, userID uuid.UUID) (users.User, error) {
	user, err := s.users.User(ctx, userID)
	if errors.Is(err, users.ErrNotFound) {
		return users.User{}, errNoSuchUser
	}
	if err != nil {
		return users.User{}, fmt.Errorf("orders: user %s: %w", userID, err)
	}
	return user, nil
}
```

The interface names the contract's types, so `orders` imports the package
of `users` — and that import is what makes the dependency visible (see
below). `Users` is exported because `New` takes it. The service keeps it,
and `New` passes it on:

<!-- excerpt: internal/orders/service.go -->
```go
type service struct {
	repo  *repository
	users Users
}

func newService(repo *repository, users Users) *service {
	return &service{repo: repo, users: users}
}
```

<!-- excerpt: internal/orders/module.go -->
```go
// The users module is what main.go passes as Users.
var _ Users = (*users.Module)(nil)

// New creates the module.
func New(db *data.DB, users Users) *Module {
	service := newService(newRepository(db), users)
	return &Module{handler: newHandler(service)}
}
```

The assertion above `New` is the last step of the recipe. It checks, where
the interface is declared, that the provider still satisfies it — not only
in `main.go`, far from both — and it imports the package of `users`,
which is what declares the dependency (below). Here the interface names
`users.User` and imports it anyway; an interface whose methods take and
return plain types only — `Exists(ctx, id uuid.UUID) (bool, error)` — needs
no import of `users` at all, and without the assertion the dependency would
be invisible: the architecture check would refuse a foreign key that
follows it. The architecture check also follows the conversion: the
methods of `*users.Module` that satisfy `Users` must be declared in
`users/api.go`.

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

A test of the logic of `orders` passes a stub — no `users` module, no
database. It is in the package (`package orders`), where it can build the
service:

<!-- file: internal/orders/users_test.go -->
```go
package orders

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"example.com/shop/internal/users"
)

var ada = uuid.MustParse("0b6f3c1e-7f1d-4a61-9d2c-5e8a4f0c2b17")

// stubUsers knows one user, Ada.
type stubUsers struct{}

func (stubUsers) User(_ context.Context, id uuid.UUID) (users.User, error) {
	if id == ada {
		return users.User{ID: ada, Name: "Ada"}, nil
	}
	return users.User{}, users.ErrNotFound
}

func TestBuyer(t *testing.T) {
	s := newService(nil, stubUsers{})
	if user, err := s.buyer(context.Background(), ada); err != nil || user.Name != "Ada" {
		t.Fatalf("buyer(ada) = %+v, %v", user, err)
	}
	if _, err := s.buyer(context.Background(), uuid.New()); !errors.Is(err, errNoSuchUser) {
		t.Fatalf("buyer of somebody else: %v", err)
	}
}
```

The HTTP test of `orders` builds the module as `main.go` does, now with
`orders.New(db, users.New(db))`.

**The imports are the dependency graph.** A module depends on another
when one of its packages imports the other's package; nothing else
declares it, so nothing can fall out of sync. Go refuses import cycles, so
two modules cannot depend on each other: when both seem to need each
other, one of them has a part that belongs to the other, or a third module
is missing.

**Modules never call each other over HTTP.** They share a process; a call
through the contract is a function call, typed and checked by the compiler.

## Data

Every module owns its tables, and the rules below keep the ownership
real in the database too.

**The tables of the framework** (`gosei_*`, created by its own migrations)
belong to no module. A module refers to a user of the framework's own
accounts by ID — a `uuid` column, and a foreign key to
`gosei_auth_users (id)` with RESTRICT or NO ACTION is allowed — and reads
users through the accounts module, never with a query of a `gosei_*` table.
The architecture check reports anything else. See
[Authentication](auth.md#referring-to-a-user-from-a-module).

**A table belongs to the module it is named after**: `orders`, or
`orders_<anything>` (`orders_lines`, `orders_audit`): the part of its name
before the first underscore names the module, so a table has one owner at
most. With modules `order` and `orderlines`, the table `order_lines` is
`order`'s and `orderlines_notes` is `orderlines`'. A table that belongs
to no module fails the check. Migrations all live in `migrations/` at the
root (see [Data](data.md#migrations)); each one changes the tables of one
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
ALTER TABLE orders ADD COLUMN user_id uuid REFERENCES users (id);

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
their tables together in exactly the way the boundary is meant to prevent.
When a change in one module must lead to a change in another, the first
commits its change and publishes an event in the same transaction; the
other reacts in a transaction of its own (next section). The check does not
look at transactions; this rule is for you and your reviewers.

### A state change across two modules

Some changes must happen in two modules now, as one request, and an event
cannot carry them: pausing a campaign pauses its delivery. `campaigns`
depends on `delivery` (it hands the messages to it), so `delivery` cannot
subscribe to an event of `campaigns` — it would import `campaigns`, a
cycle. And one transaction is not the answer either: it stays inside one
module (above).

When the **other module owns the thing**, the change is two steps, in this
order:

1. **the call through the other module's contract**, which must be
   idempotent — pausing what is paused already succeeds and changes
   nothing;
2. **the module's own change**, in its own transaction.

```go
// pause stops the sending of a campaign.
func (s *service) pause(ctx context.Context, id uuid.UUID) error {
	if err := s.delivery.Pause(ctx, id); err != nil { // idempotent, delivery's own transaction
		return fmt.Errorf("campaigns: pause the delivery of %s: %w", id, err)
	}
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		return s.repo.setStatus(ctx, id, statusPaused) // campaigns' own change
	})
}
```

When the second step fails, the delivery is paused and the campaign still
says it is sending. The request failed, so the client repeats it; the
first step is idempotent, so repeating it is safe, and the second step
then completes. The other order would be worse: a campaign marked paused
whose messages are still sent, and a repeated request that finds the
campaign paused already and has nothing left to do. Put first the step
whose effect is harmless alone and safe to repeat, and last the one that
records the result.

When the **caller owns the thing the other module acts on**, it is one
transaction. The jobs of a campaign's mailing are the campaign's: it
enqueued them into a group of its own, `jobs.Group("campaigns.mailing",
id.String())`, and the queue steers a group in the caller's transaction
([Steering a group](jobs.md#steering-a-group)). Pausing the campaign and
its jobs is then one change, committed or rolled back together:

```go
func (s *service) pause(ctx context.Context, id uuid.UUID) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.setStatus(ctx, id, statusPaused); err != nil {
			return err
		}
		return s.queue.PauseGroup(ctx, "campaigns.mailing", id.String())
	})
}
```

`ResumeGroup`, `CancelGroup` and `SealGroup` go the same way.

### Filtering by a relation another module owns

"The subscribers in list X" crosses a boundary: the subscribers are
`subscribers`', the membership is `lists`' (`lists_members`, with a key to
`subscribers`, because `lists` depends on `subscribers`). `subscribers`
may not read `lists_members`, and may not depend on `lists` — that would
be a cycle. Two shapes, by who serves the page:

- **The owner of the relation serves the joined list.** `lists` pages its
  own table and asks `subscribers` for the rows of that page in one call
  of its contract — never one call per row:

  ```go
  // internal/subscribers/api.go
  func (m *Module) Subscribers(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Subscriber, error)

  // internal/lists/service.go
  members, total, err := s.repo.members(ctx, listID, limit, offset) // lists_members, newest first
  people, err := s.subscribers.Subscribers(ctx, memberIDs(members))  // one call for the page
  ```

  The page, its order and its total are `lists`'. A member whose
  subscriber is gone is left out or shown as such — the contract says
  which.
- **The owner of the rows filters by an ID set.** When the filter combines
  with the other module's own filters, order and paging — "active
  subscribers of list X, by e-mail address" — `subscribers` takes the IDs
  as a filter, and whoever composes the two (`lists`, or a module above
  both) gets them from the owner of the relation:

  ```go
  ids, err := s.lists.MemberIDs(ctx, listID)                      // lists' contract
  page, err := s.subscribers.Find(ctx, subscribers.Filter{IDs: ids, Status: "active"}, q)
  ```

  This is right while the set is small — hundreds, a few thousand IDs in
  one `= ANY($1)`. Its limits are real: the set is read whole on every
  page, and it may change between the two calls.

Past those limits, the relation belongs where it is filtered: keep a copy
of it in the module that filters — `subscribers_lists`, filled by a
handler of `lists`' events (`lists.member_added`, `lists.member_removed`)
— and filter on that table in one query. The copy is eventually
consistent, and it is the subscriber's own table, so its queries may join
it freely. Never read the other module's table instead: that is the
coupling the boundary exists to prevent, and the architecture check
reports it.

## Reacting to another module: events


A call through the contract is for when a module needs an answer now. When
something happens in a module and others react to it — a placed order
becomes a notification, a line in a report, an e-mail — the module
publishes an **event** and does not know who reacts. [Events](events.md)
describes the model, the two publishers and their guarantees; this section
adds a third module to the example.

<!-- example: events -->

`orders` publishes the event when an order is placed. An event is a
message for other modules to read — every field of it is meant to be
seen — so it is part of the contract, and declared in `api.go`, apart from
the domain model (`order`), which stays the module's own:

<!-- file: internal/orders/api.go -->
```go
package orders

import "github.com/google/uuid"

// Created is published when an order is placed, in the transaction that
// stores it. It only ever gains fields.
type Created struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// EventName implements events.Event. The name is stored with the event:
// never change it.
func (Created) EventName() string { return "orders.created" }
```

`gosei modules` lists it as published by `orders`, under the name
`orders.Created`.

The service takes what opens a transaction — `*data.DB` satisfies
`transactor` — and the publisher:

<!-- excerpt: internal/orders/service.go -->
```go
// transactor runs a function in a transaction.
type transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// service holds the logic of the module.
type service struct {
	repo   *repository
	users  Users
	tx     transactor
	events events.Publisher
}

func newService(repo *repository, users Users, tx transactor, publisher events.Publisher) *service {
	return &service{repo: repo, users: users, tx: tx, events: publisher}
}
```

and stores the order and publishes the event in one transaction: with the
outbox, the event is committed with the order or not at all.

<!-- excerpt: internal/orders/service.go -->
```go
// create stores a new order and announces it, in one transaction.
func (s *service) create(ctx context.Context, name string) (*order, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	item := &order{Name: name}
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.create(ctx, item); err != nil {
			return err
		}
		return s.events.Publish(ctx, Created{ID: item.ID, Name: item.Name})
	})
	if err != nil {
		return nil, err
	}
	return item, nil
}
```

`New` takes the publisher, like any dependency:

<!-- excerpt: internal/orders/module.go -->
```go
func New(db *data.DB, users Users, publisher events.Publisher) *Module {
	service := newService(newRepository(db), users, db, publisher)
	return &Module{handler: newHandler(service)}
}
```

`TestBuyer` passes `nil` for the two new arguments, and the HTTP test of
`orders` passes an `eventstest.Recorder`, which records what is published
and delivers nothing:
`orders.New(db, users.New(db), &eventstest.Recorder{})`.

`gosei gen module notifications --resource` adds the module that reacts. It records a
notification for every order, once — a handler may run more than once for
one event, and the ID of the event makes the second time a no-op. Sending
a notification is work of its own, which in a real application may fail
and be retried — an e-mail, a push message — so the handler of the event
does not do it: it enqueues a [job](jobs.md), and the job records the
notification:

<!-- file: migrations/00005_add_event_to_notifications.sql -->
```sql
-- +goose Up
ALTER TABLE notifications ADD COLUMN event_id uuid UNIQUE;

-- +goose Down
ALTER TABLE notifications DROP COLUMN event_id;
```

The subscriptions of a module — `Subscribe` and its handlers of other
modules' events — go into `events.go`:

<!-- file: internal/notifications/events.go -->
```go
package notifications

import (
	"context"
	"fmt"

	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/jobs"

	"example.com/shop/internal/orders"
)

// Subscribe implements events.Subscriber: the handlers of the events of
// other modules.
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.On(s, m.service.orderCreated)
}

// orderCreated asks for a notification of a placed order, in the
// transaction of the handler: whatever else it writes there is committed
// with the job. It may run more than once for one order: the ID of the
// event, as the uniqueness key of the job, makes it ask once.
func (s *service) orderCreated(ctx context.Context, e orders.Created) error {
	d, _ := events.DeliveryFrom(ctx)
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		job := notify{EventID: d.ID, Text: fmt.Sprintf("order %s placed: %s", e.ID, e.Name)}
		return s.queue.Enqueue(ctx, job, jobs.Unique(d.ID))
	})
}
```

The job is declared by the module that executes it, in `jobs.go`. No
other module enqueues it, so it is unexported:

<!-- file: internal/notifications/jobs.go -->
```go
package notifications

import (
	"context"

	"github.com/ifzenelse-team/gosei/jobs"
)

// notify records one notification. The name of the job is stored with it:
// never change it.
type notify struct {
	EventID string `json:"event_id"`
	Text    string `json:"text"`
}

// JobName implements jobs.Job.
func (notify) JobName() string { return "notifications.notify" }

// Jobs implements jobs.Worker: the jobs the module executes.
func (m *Module) Jobs(r *jobs.Registry) {
	jobs.On(r, m.service.send)
}

// transactor runs a function in a transaction.
type transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// send runs the job notify. It may run more than once for one job: the ID
// of the event makes it record one notification.
func (s *service) send(ctx context.Context, j notify) error {
	return s.repo.createOnce(ctx, j.EventID, j.Text)
}
```

The service keeps what it needs to open a transaction and to enqueue:

<!-- excerpt: internal/notifications/service.go -->
```go
type service struct {
	repo  *repository
	tx    transactor
	queue jobs.Enqueuer
}
```

and the repository a method:

<!-- excerpt: internal/notifications/repository.go -->
```go
// createOnce stores a notification of an event, once: a second call with
// the same event ID does nothing.
func (r *repository) createOnce(ctx context.Context, eventID, name string) error {
	_, err := r.db.Conn(ctx).Exec(ctx,
		"INSERT INTO notifications (name, event_id) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING",
		name, eventID)
	return err
}
```

The module takes the queue and keeps its service, as `users` does:

<!-- excerpt: internal/notifications/module.go -->
```go
func New(db *data.DB, queue jobs.Enqueuer) *Module {
	service := newService(newRepository(db), db, queue)
```

Its HTTP test passes a `jobstest.Recorder`, which records what is
enqueued and runs nothing: `notifications.New(db, &jobstest.Recorder{})`.

The handler names `orders.Created`, so `notifications` imports the
package of `orders`: the dependency goes from the subscriber to the
publisher, and `orders` knows nothing of `notifications`. The other way
round — `orders` importing `notifications` — is an import cycle, and does
not build:

```
package example.com/shop
	imports example.com/shop/internal/notifications from main.go
	imports example.com/shop/internal/orders from events.go
	imports example.com/shop/internal/notifications from peek.go: import cycle not allowed
```

`main.go` creates the outbox and gives it to the publisher, and the queue
of jobs and gives it to `notifications`; both are registered after the
modules, so that they stop before them:

<!-- excerpt: main.go -->
```go
	usersModule := users.New(db)
	bus := outbox.New(db, cfg.Events)
	queue := jobqueue.New(db, cfg.Jobs)
	app.Use(
		usersModule,
		orders.New(db, usersModule, bus),
		notifications.New(db, queue),
		// gosei:modules — `gosei gen module` adds new modules above this line
	)

	// The relay of events and the workers of jobs go after the modules
	// whose handlers they run, so that they stop before them.
	app.Use(bus, queue)
```

<!-- excerpt: config.go -->
```go
type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Events   outbox.Config
	Jobs     jobqueue.Config
}
```

A test of `orders` proves that an order becomes a notification, and that
an order whose transaction rolls back does not. It runs the real outbox
and the real queue, and waits with their `Wait` until every event is
delivered and every job done:

<!-- file: internal/orders/events_test.go -->
```go
package orders_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"

	"example.com/shop/internal/notifications"
	"example.com/shop/internal/orders"
	"example.com/shop/internal/users"
	"example.com/shop/migrations"
)

type notification struct {
	Name string `json:"name"`
}

// shop is the application of the tests, with the outbox and the queue.
type shop struct {
	db    *data.DB
	bus   *outbox.Outbox
	queue *jobqueue.Queue
	c     *webtest.Client
}

func run(t *testing.T) shop {
	t.Helper()
	db := datatest.DB(t, migrations.Files())
	bus := outbox.New(db, outbox.Config{})
	queue := jobqueue.New(db, jobqueue.Config{})
	people := users.New(db)
	c := webtest.New(t, []gosei.Module{db, people, orders.New(db, people, bus), notifications.New(db, queue), bus, queue})
	return shop{db, bus, queue, c}
}

// notified waits until the events are delivered and the jobs they asked
// for are done, and returns the notifications.
func notified(t *testing.T, s shop) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.bus.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.queue.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	var page web.Page[notification]
	s.c.Get("/v1/notifications").RequireStatus(http.StatusOK).JSON(&page)
	var names []string
	for _, n := range page.Items {
		names = append(names, n.Name)
	}
	return names
}

func TestAPlacedOrderIsNotified(t *testing.T) {
	s := run(t)
	var order orders.OrderResponse
	s.c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated).JSON(&order)
	if got := notified(t, s); len(got) != 1 || got[0] != "order "+order.ID.String()+" placed: Lamp" {
		t.Fatalf("notifications: %q", got)
	}
}

func TestARolledBackOrderIsNotNotified(t *testing.T) {
	s := run(t)
	// The commit of the next transaction that writes to orders fails —
	// after the module stored the chair and published its event.
	datatest.FailNextCommit(t, s.db, "orders")
	s.c.Post("/v1/orders", map[string]any{"name": "Chair"}).RequireStatus(http.StatusInternalServerError)

	var lamp orders.OrderResponse
	s.c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated).JSON(&lamp)
	if got := notified(t, s); len(got) != 1 || got[0] != "order "+lamp.ID.String()+" placed: Lamp" {
		t.Fatalf("notifications: %q; want only the committed order", got)
	}
}
```

It is a test of `orders` itself, so it decodes the answers into
`orders.OrderResponse`, which no other module may use. The second test
runs the module as `main.go` assembles it, its real
publisher included: `datatest.FailNextCommit` makes the database
refuse the commit of the next transaction that writes to `orders`, after
the order and its event were written in it, so the request fails with 500
and nothing of it may be delivered. A test that rolls back a transaction
of its own around the service would have to build the service by hand.

`gosei modules` shows the new dependency and why — which module publishes
`orders.created` and which subscribes to it —, `gosei events status` the
deliveries of the running application and `gosei jobs status` its jobs; see
[Events](events.md#failures-and-the-events-command) and
[Jobs](jobs.md#the-jobs-command).

### Reacting to another service

When the event comes from **another service** — the orders service
publishes `orders.created`, a billing module of this application reacts —
the module cannot import the package that declares it. It declares the
event itself, with the stable name and the fields it reads, next to its
other subscriptions in `events.go`, and subscribes with
`events.OnExternal` instead of `events.On`:

```go
// internal/billing/events.go

// OrderCreated is published by the orders service. It is exported for the
// tests of billing (package billing_test); it is not in api.go, so it is no
// part of the contract.
type OrderCreated struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

func (OrderCreated) EventName() string { return "orders.created" }

func (m *Module) Subscribe(s *events.Subscriptions) {
	events.OnExternal(s, m.service.orderCreated)
}
```

There is no import between the two, so the dependency is not in the code:
the name of the event and the meaning of its fields are the contract, and
the publishing service only ever adds fields to it. `main.go` connects the
outbox to a broker; without one, the start fails and names the module.
The handler, its idempotency and its tests are those of any handler;
[Events between services](broker.md) describes the wiring, the envelope
and the guarantees.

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
| `contract` | code outside a module uses a name of its package that its `api.go` (or, to assemble it, its `module.go`) does not declare |
| `module-name` | a module whose name is not lower-case letters and digits |
| `table-owner` | a table that belongs to no module |
| `foreign-key-direction` | a foreign key from module A to module B where A does not depend on B |
| `foreign-key-action` | a foreign key between modules with `CASCADE`, `SET NULL` or `SET DEFAULT` |
| `import` | an import of a package of another module other than its own package (`internal/<name>`) |
| `foreign-table` | a module's query naming another module's table |
| `foreign-template` | a module rendering a page of another module's directory of templates (`c.Render("orders/index")` outside `orders`), named by a string constant |
| `cannot-tell` | a migration statement the check cannot read (below), or a project the go command cannot list |
| `directive` | an `archtest:allow` without a reason |
| `registration-order` | `main.go` registers a module before a module it depends on (read from the arguments of `app.Use`: calls of `New`, and variables assigned one) |
| `migration-order` | a foreign key of a migration in `migrations/` refers to a table a later migration creates — or a statement further down the same one —, which fails on an empty database |

The last two are what happens when a module generated first comes to
depend on one generated after it: `gosei gen module` puts a new module
last, and numbers its migration last, because nothing depends on it yet.
Move its `New` above the modules that use it, and — while the migrations
are applied nowhere but on your machine — renumber its migration before
theirs and run `gosei db reset`; once they are applied elsewhere, add the
key in a new migration instead.

A package of `internal/` without a `Name` method is not a module: the check
does not count it and does not look into it, and any module may import it.
gosei generates two: `internal/access` — the names of the roles of the
application ([Authentication](auth.md#the-model)), constants only — and,
with a JavaScript frontend, `internal/frontend`, its embedded build. A
project may add its own (a kit of its tests, helpers of its pages); keep
them free of tables and of calls into modules — the check cannot see a
dependency between modules that goes through such a package, and shared
code there is a way around the contracts. Its uses of a module's package
are held to the contract like anybody's. `gosei modules` lists them
("Packages of internal/ that are not modules").

`gosei modules` prints what the check sees — each module, its shape, what
it depends on, the tables it owns, and the events it publishes (with who
receives each), subscribes to and the jobs it executes — and
`gosei modules --check` lists the violations and fails when there is any:

```
$ gosei modules
notifications  (one package, its contract in api.go)
  depends on  orders
  tables      notifications
  subscribes  orders.created (from orders)
  jobs        notifications.notify

orders  (one package, its contract in api.go)
  depends on  users
  tables      orders
  publishes   orders.created → notifications

users  (one package, its contract in api.go)
  depends on  —
  tables      users

No violations of the module boundaries.
```

An event of a contract that no module subscribes to, and that `main.go`
does not make public, is shown as `→ no subscriber` and is a note of
`--check` (not a violation): the outbox stores nothing for it, so it is
delivered to nobody, then or later ([Events](events.md#subscribing)).

`gosei modules --json` prints the same as data. The analysis is the Go
package `github.com/ifzenelse-team/gosei/archtest` (`archtest.Describe`
returns it); `gosei modules` runs it in the project with
`go run github.com/ifzenelse-team/gosei/archtest/cmd/archtest`, at the
version of gosei the project requires.

### What it reads

- **Modules**: the directories of `internal/` whose package declares a
  method `Name` (the `gosei.Module`). Other packages there (`internal/frontend`)
  are not modules. A module is *single* — one package with its contract
  in `api.go`, what gosei generates —, *closed* when it has packages under
  its `internal/` (gosei v0.5.0 to v0.8.0), and *flat* when it has
  neither (gosei v0.4.0 and before). `internal/site`, the shell of a
  server-rendered site, is a flat module without tables.
- **Uses of the contracts**: every Go file of the project outside the
  directory of a module with an `api.go` — another module and its tests,
  `main.go` and its tests, any other package — read with `go/types`: the
  packages of the project from their sources, what they import from the
  export data the go command builds (`go list -export`, cached by the
  build). A name of the module's package counts however it is reached:
  by name (`users.UserResponse`, through any alias of the import), a
  method or a field selected on a value of the module
  (`m.Lookup(…)`), one promoted through an embedded field, and the methods
  that satisfy an interface a value of the module is converted to — as
  an argument, in an assignment, a result, a composite literal or a
  conversion (`var _ Users = (*users.Module)(nil)`). It is allowed when it
  is declared in the module's `api.go` or `module.go`. The module's own
  tests, in its directory, use what they like. The check needs no go
  command when no file outside a module imports one with an `api.go`.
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
  flat module (no `api.go`) is reported as a note, not a violation, because
  it has no contract to keep;
- a use of a contract that does not resolve: in code that does not
  compile, or behind build constraints of another platform, a name is not
  judged — the compiler reports the first;
- what reflection reaches (`reflect`, `encoding/json` of a value's
  unexported structure) and what an interface of the framework calls
  (`Routes`, `Subscribe` and the like are called by gosei, not by another
  module);
- a value of a module converted to an interface outside the forms above
  (a channel receive, a type switch back to the module's type), and the
  methods of an `any` passed around;
- what a type of `api.go` exposes by its shape rather than by name: a
  method of `api.go` that returns the domain model hands it out, and the
  check judges the uses of its fields and methods, not the declaration —
  declare a type of the contract and map to it.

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


## Modules of earlier shapes

A project keeps the shape its modules were generated in; gosei never
converts a module. `gosei gen module` writes new modules of one package
next to the old ones, the commands that look into modules find their
files in either shape, and the project's `README.md` and `AGENTS.md`
describe the shapes the project has.

### A module without a contract

gosei v0.4.0 and before generated flat modules: `module.go`, `dto.go`,
`handler.go`, `service.go`, `repository.go` and the tests in
`internal/<name>`, without `api.go`. They keep working — they are just Go,
and the architecture check reports imports of them as notes: with no
`api.go`, everything they export is theirs to use. Giving one a contract is
adding its `api.go`:

1. Write `internal/orders/api.go` with what other modules use of `orders`
   — a type of the contract and a method of `Module` for each, mapped from
   the service — and change them to use it.
2. Run `gosei modules --check`: every remaining use of the package past
   `api.go` is listed with its file and line. Declare it in `api.go`, or
   stop using it.
3. Unexport what only the module uses, so that the compiler keeps it in
   too (`Service` → `service`).

A project without `architecture_test.go` gets it by copying the one from
a new project (`gosei new` in a scratch directory) — it needs a version of
gosei with the package `archtest`.

### A module with a closed part

gosei v0.5.0 to v0.8.0 generated modules of two packages: `module.go`
and `api.go` in `internal/<name>`, everything else in its closed part
`internal/<name>/internal/core`, which the compiler closes to other
modules; the contract named the closed part's events and errors by
aliases (`type Created = core.Created`). They keep working, and the
architecture check holds the code outside them to their root package —
`api.go`, `module.go` — like any contract. To move one to one package, say
`orders` (a person or an agent can follow these steps as they are):

1. Find the names both packages declare: after the move they are
   declared twice. The usual ones are the domain model and the type of
   the contract (`User` in `core` and `User` in `api.go`), the errors and
   events the contract re-exports (`var ErrNotFound = core.ErrNotFound`,
   `type Created = core.Created`), and an interface both declare (the
   `Queue` the module and its service take). While the module still
   builds, rename the closed part's model to a name of its own with your
   editor or `gopls rename -w internal/orders/internal/core/service.go:#<offset of User> UserRecord`
   — it renames every use, in the root package too.
2. Move the files of the closed part next to `module.go`:
   `git mv internal/orders/internal/core/*.go internal/orders/`. A file of
   the same name at both places — `grpc.go` in a module with gRPC — is
   moved under another name first
   (`git mv internal/orders/internal/core/grpc.go internal/orders/grpchandler.go`).
3. In the moved files, change `package core` to `package orders` and
   `package core_test` to `package orders_test`.
4. Everywhere in `internal/orders`, drop the import of
   `<module path>/internal/orders/internal/core`; in the files of
   `package orders`, drop the qualifier `core.` (`core.NewService(…)` →
   `NewService(…)`); in the tests of `package orders_test`, write
   `orders.` for it (`core.OrderResponse` → `orders.OrderResponse`).
5. Run `go build ./...`: it lists each name declared twice. A line of
   `api.go` that named the closed part is now `var ErrNotFound =
   ErrNotFound` or `type Created = Created`: replace it with the
   declaration itself, moved from the closed part's file into `api.go`,
   so that it stays the contract. Of two declarations of the same thing —
   the interface `Queue` — keep one. Then, now that it builds, give the
   renamed model its final, unexported name (`gopls rename`, `userRecord`
   → `user`).
6. Run `go vet ./...`, `go test ./...` and `gosei modules --check`; what
   another module used past `api.go` is listed — declare it there, or
   stop using it. The OpenAPI document does not change: `web` names the
   schemas of either package after the module (`OrdersCreateOrderRequest`):
   `go run . openapi` gives the same bytes before and after, and
   `gosei gen api --check` passes.
7. Optionally unexport what only the module uses — `Service`, `Handler`,
   `Repository`, `NewService`, the errors no other module needs — so that
   the compiler keeps it in, as in a module gosei generates now.
