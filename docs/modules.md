# Modules and their boundaries

A gosei application is one process made of modules. What keeps it a
modular monolith rather than one big package is that every module has a
boundary: a small public part other modules may use, and everything else
closed to them. This page describes that boundary, how modules use each
other across it, the rules for their data, and the check that keeps them.

## The shape of a module

`gosei gen module orders` writes a bare module:

```
internal/orders/
  module.go            package orders: New, Name — the assembly
  api.go               package orders: the contract, what other modules may use (empty)
  internal/core/       package core: everything else
    service.go         the logic: an empty Service
```

— for the operations, the handlers of events and the jobs you write. It
has no test of its own: `TestTheApplicationStarts` of `main_test.go`
starts it with the rest; its first tests come with its first behaviour.

`gosei gen module orders --resource` writes a resource of one entity with
a name — list, get, create, a partial update, a soft delete — which shows
every part of a module at work:

```
internal/orders/
  module.go            package orders: New, Name, Routes — the assembly
  api.go               package orders: the contract, what other modules may use
  templates/           the templates of its pages (server-rendered projects only)
  internal/core/       package core: everything else
    dto.go             the HTTP API: request and response types
    handler.go         the HTTP handlers
    pages.go           the page handlers (server-rendered projects only)
    service.go         the logic, its errors, and what it needs of other modules
    repository.go      the storage: pgx, GORM or memory, as the project's
    handler_test.go    tests through the HTTP API
```

`gosei new` writes the first module the same way: bare, or a resource
with `--resource`.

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

### A module with both transports

A module of a project that serves gRPC (`gosei gen module orders --resource --grpc`)
has three more files, and one at the root of the project:

```
internal/orders/
  grpc.go              package orders: Services — registers the gRPC handler
  internal/core/
    grpc.go            the gRPC handler and the mapping between messages and the model
    grpc_test.go       tests through the gRPC API
proto/orders/v1/
  orders.proto         the gRPC contract, with its generated code next to it
```

The contract has the five operations of the HTTP API — list, get, create,
a partial update and a soft delete — with string UUID IDs. Both handlers
are thin: `handler.go` and `grpc.go` in `core` call the same
`Service` and return the same errors, which carry their answer, so a rule
lives once, in the service. The gRPC contract sits in `proto/` at the root,
not in `internal/`, because the clients in other applications import its
generated code; it is a contract with other *services*, like the HTTP API,
not with other modules — those still use `api.go`. See [gRPC](grpc.md).

### A pipeline

A module that is work in the background — sending, importing, rendering:
one job per item, and a table that records each item and how far it got —
has no resource to serve. `gosei gen module delivery --pipeline` writes
that shape instead:

```
internal/delivery/
  module.go            package delivery: New, Name, Jobs — the handler of its job
  api.go               the contract: Item, Submit, Item, and the job Process named from core
  internal/core/
    service.go         the job Process ("delivery.process"), Submit (the item and its job,
                       in one transaction) and the handler of the job
    repository.go      the storage of the items: pgx, GORM or memory, as the project's
    service_test.go    through the queue and its Wait, and through jobstest
migrations/
  00002_create_delivery.sql   the table delivery: id, state (pending, done), times
```

`New` takes the queue of jobs of the application (`jobs.Enqueuer`, the
`queue` of `main.go`), so a pipeline goes into a project that has one —
see [Jobs](jobs.md#wiring). The handler is idempotent the simple way: it
locks the item and leaves a done one as it is. The work itself is one
comment in `Process`; routes, events and more columns are added when the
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

	"example.com/shop/internal/billing/internal/core"
)

type Module struct {
	db      *data.DB
	handler *core.Handler
}

func New(db *data.DB) *Module { return &Module{db: db} }

func (m *Module) Init(app *gosei.App) error {
	service := core.NewService(core.NewRepository(m.db), app.Logger())
	m.handler = core.NewHandler(service)
	return nil
}
```

```go
// internal/billing/internal/core/service.go
import "log/slog"

func NewService(repo *Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, log: log}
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

	"example.com/shop/internal/users/internal/core"
)

// User is a user as other modules see it.
type User struct {
	ID   uuid.UUID
	Name string
}

// ErrNotFound is returned when there is no user with the ID.
var ErrNotFound = core.ErrNotFound

// User returns the user with the ID, or ErrNotFound.
func (m *Module) User(ctx context.Context, id uuid.UUID) (User, error) {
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

Why not a type alias (`type User = core.User`)? An alias exposes the whole
internal type — every field and method, and every change to them — to
every module that uses it; the contract would be the internal model under
another name. Mapping costs a few lines and keeps the two apart. An error
value is different: `var ErrNotFound = core.ErrNotFound` exposes one value,
so `errors.Is(err, users.ErrNotFound)` works across the boundary. So is an
event, a message declared for others to read
([below](#reacting-to-another-module-events)): the contract names it by an
alias.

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

	"github.com/google/uuid"

	"example.com/shop/internal/users"
)

// Users is what the orders module needs from the users module: its own,
// narrow view of the contract, so that a test can pass a stub.
type Users interface {
	User(ctx context.Context, id uuid.UUID) (users.User, error)
}

// ErrNoSuchUser is returned for an order of a user that does not exist.
var ErrNoSuchUser = errors.New("orders: no such user")

// Buyer returns the user an order is placed for.
func (s *Service) Buyer(ctx context.Context, userID uuid.UUID) (users.User, error) {
	user, err := s.users.User(ctx, userID)
	if errors.Is(err, users.ErrNotFound) {
		return users.User{}, ErrNoSuchUser
	}
	if err != nil {
		return users.User{}, fmt.Errorf("orders: user %s: %w", userID, err)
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
	repo  *Repository
	users Users
}

// NewService creates the service.
func NewService(repo *Repository, users Users) *Service {
	return &Service{repo: repo, users: users}
}
```

<!-- excerpt: internal/orders/module.go -->
```go
// The users module is what main.go passes as core.Users.
var _ core.Users = (*users.Module)(nil)

// New creates the module.
func New(db *data.DB, users core.Users) *Module {
	service := core.NewService(core.NewRepository(db), users)
	return &Module{handler: core.NewHandler(service)}
}
```

The assertion above `New` is the last step of the recipe. It checks, where
the interface is declared, that the provider still satisfies it — not only
in `main.go`, far from both — and it imports the root package of `users`,
which is what declares the dependency (below). Here the interface names
`users.User` and imports it anyway; an interface whose methods take and
return plain types only — `Exists(ctx, id uuid.UUID) (bool, error)` — needs
no import of `users` at all, and without the assertion the dependency would
be invisible: the architecture check would refuse a foreign key that
follows it.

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

	"github.com/google/uuid"

	"example.com/shop/internal/orders/internal/core"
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
	s := core.NewService(nil, stubUsers{})
	if user, err := s.Buyer(context.Background(), ada); err != nil || user.Name != "Ada" {
		t.Fatalf("Buyer(ada) = %+v, %v", user, err)
	}
	if _, err := s.Buyer(context.Background(), uuid.New()); !errors.Is(err, core.ErrNoSuchUser) {
		t.Fatalf("Buyer of somebody else: %v", err)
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
// Pause stops the sending of a campaign.
func (s *Service) Pause(ctx context.Context, id uuid.UUID) error {
	if err := s.delivery.Pause(ctx, id); err != nil { // idempotent, delivery's own transaction
		return fmt.Errorf("campaigns: pause the delivery of %s: %w", id, err)
	}
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		return s.repo.SetStatus(ctx, id, StatusPaused) // campaigns' own change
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
func (s *Service) Pause(ctx context.Context, id uuid.UUID) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.SetStatus(ctx, id, StatusPaused); err != nil {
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

  // internal/lists/internal/core/service.go
  members, total, err := s.repo.Members(ctx, listID, limit, offset) // lists_members, newest first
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

`orders` publishes the event when an order is placed. Its service
publishes it, so the event is declared in the closed part, next to the
service:

<!-- file: internal/orders/internal/core/events.go -->
```go
package core

import (
	"context"

	"github.com/google/uuid"
)

// Created is published when an order is placed, in the transaction that
// stores it. The contract names it (api.go): it only ever gains fields.
type Created struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// EventName implements events.Event. The name is stored with the event:
// never change it.
func (Created) EventName() string { return "orders.created" }

// Transactor runs a function in a transaction.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}
```

and the contract names it — which is all another module may import:

<!-- file: internal/orders/api.go -->
```go
package orders

import "example.com/shop/internal/orders/internal/core"

// Created is published when an order is placed, in the transaction that
// stores it.
type Created = core.Created
```

An event is the one kind of type the contract names by an alias: it is a
message, every field of it is meant to be seen, and it is declared apart
from the domain model (`Order`), which stays closed. `gosei modules` lists
it as published by `orders`, under the name `orders.Created`.

The service takes what opens a transaction — `*data.DB` satisfies
`Transactor` — and the publisher:

<!-- excerpt: internal/orders/internal/core/service.go -->
```go
type Service struct {
	repo   *Repository
	users  Users
	tx     Transactor
	events events.Publisher
}

// NewService creates the service.
func NewService(repo *Repository, users Users, tx Transactor, publisher events.Publisher) *Service {
	return &Service{repo: repo, users: users, tx: tx, events: publisher}
}
```

and stores the order and publishes the event in one transaction: with the
outbox, the event is committed with the order or not at all.

<!-- excerpt: internal/orders/internal/core/service.go -->
```go
// Create stores a new order and announces it, in one transaction.
func (s *Service) Create(ctx context.Context, name string) (*Order, error) {
	name, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	item := &Order{Name: name}
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.Create(ctx, item); err != nil {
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
func New(db *data.DB, users core.Users, publisher events.Publisher) *Module {
	service := core.NewService(core.NewRepository(db), users, db, publisher)
	return &Module{handler: core.NewHandler(service)}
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

<!-- file: internal/notifications/internal/core/orders.go -->
```go
package core

import (
	"context"
	"fmt"

	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/jobs"

	"example.com/shop/internal/orders"
)

// OrderCreated asks for a notification of a placed order, in the
// transaction of the handler: whatever else it writes there is committed
// with the job. It may run more than once for one order: the ID of the
// event, as the uniqueness key of the job, makes it ask once.
func (s *Service) OrderCreated(ctx context.Context, e orders.Created) error {
	d, _ := events.DeliveryFrom(ctx)
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		job := Notify{EventID: d.ID, Text: fmt.Sprintf("order %s placed: %s", e.ID, e.Name)}
		return s.queue.Enqueue(ctx, job, jobs.Unique(d.ID))
	})
}
```

The job is declared by the module that executes it. No other module
enqueues it, so it stays in the closed part:

<!-- file: internal/notifications/internal/core/jobs.go -->
```go
package core

import "context"

// Notify records one notification. The name of the job is stored with it:
// never change it.
type Notify struct {
	EventID string `json:"event_id"`
	Text    string `json:"text"`
}

// JobName implements jobs.Job.
func (Notify) JobName() string { return "notifications.notify" }

// Transactor runs a function in a transaction.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// Notify runs the job. It may run more than once for one job: the ID of
// the event makes it record one notification.
func (s *Service) Notify(ctx context.Context, j Notify) error {
	return s.repo.CreateOnce(ctx, j.EventID, j.Text)
}
```

The service keeps what it needs to open a transaction and to enqueue:

<!-- excerpt: internal/notifications/internal/core/service.go -->
```go
type Service struct {
	repo  *Repository
	tx    Transactor
	queue jobs.Enqueuer
}
```

and the repository a method:

<!-- excerpt: internal/notifications/internal/core/repository.go -->
```go
// CreateOnce stores a notification of an event, once: a second call with
// the same event ID does nothing.
func (r *Repository) CreateOnce(ctx context.Context, eventID, name string) error {
	_, err := r.db.Conn(ctx).Exec(ctx,
		"INSERT INTO notifications (name, event_id) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING",
		name, eventID)
	return err
}
```

The module takes the queue, subscribes to the event and handles the job
— it keeps its service, as `users` does:

<!-- excerpt: internal/notifications/module.go -->
```go
func New(db *data.DB, queue jobs.Enqueuer) *Module {
	service := core.NewService(core.NewRepository(db), db, queue)
```

<!-- excerpt: internal/notifications/module.go -->
```go
// Subscribe implements events.Subscriber: the handlers of the events of
// other modules.
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.On(s, m.service.OrderCreated)
}

// Jobs implements jobs.Worker: the jobs the module executes.
func (m *Module) Jobs(r *jobs.Registry) {
	jobs.On(r, m.service.Notify)
}
```

Its HTTP test passes a `jobstest.Recorder`, which records what is
enqueued and runs nothing: `notifications.New(db, &jobstest.Recorder{})`.

The handler names `orders.Created`, so `notifications` imports the root
package of `orders`: the dependency goes from the subscriber to the
publisher, and `orders` knows nothing of `notifications`. The other way
round — `orders` importing `notifications` — is an import cycle, and does
not build:

```
package example.com/shop
	imports example.com/shop/internal/notifications from main.go
	imports example.com/shop/internal/notifications/internal/core from module.go
	imports example.com/shop/internal/orders from orders.go
	imports example.com/shop/internal/orders/internal/core from api.go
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

<!-- file: internal/orders/internal/core/events_test.go -->
```go
package core_test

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
	"example.com/shop/internal/orders/internal/core"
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
	var order core.OrderResponse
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

	var lamp core.OrderResponse
	s.c.Post("/v1/orders", map[string]any{"name": "Lamp"}).RequireStatus(http.StatusCreated).JSON(&lamp)
	if got := notified(t, s); len(got) != 1 || got[0] != "order "+lamp.ID.String()+" placed: Lamp" {
		t.Fatalf("notifications: %q; want only the committed order", got)
	}
}
```

The second test runs the module as `main.go` assembles it, its real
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
event in its closed part, with the stable name and the fields it reads,
and subscribes with `events.OnExternal` instead of `events.On`:

```go
// internal/billing/internal/core/foreign.go

// OrderCreated is published by the orders service.
type OrderCreated struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

func (OrderCreated) EventName() string { return "orders.created" }
```

```go
// internal/billing/module.go
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.OnExternal(s, m.service.OrderCreated)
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
| `module-name` | a module whose name is not lower-case letters and digits |
| `table-owner` | a table that belongs to no module |
| `foreign-key-direction` | a foreign key from module A to module B where A does not depend on B |
| `foreign-key-action` | a foreign key between modules with `CASCADE`, `SET NULL` or `SET DEFAULT` |
| `import` | an import of a package of another module other than its root package |
| `foreign-table` | a module's query naming another module's table |
| `cannot-tell` | a migration statement the check cannot read (below) |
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
does not count it, does not look into it, and any module may import it.
gosei generates two: `internal/access` — the names of the roles of the
application ([Authentication](auth.md#the-model)), constants only — and,
with a JavaScript frontend, `internal/frontend`, its embedded build. A
project may add its own (a kit of its tests, helpers of its pages); keep
them free of tables and of calls into modules — the check cannot see a
dependency between modules that goes through such a package, and shared
code there is a way around the contracts. `gosei modules` lists them
("Packages of internal/ that are not modules").

`gosei modules` prints what the check sees — each module, its shape, what
it depends on, the tables it owns, and the events it publishes (with who
receives each), subscribes to and the jobs it executes — and
`gosei modules --check` lists the violations and fails when there is any:

```
$ gosei modules
notifications  (contract in api.go, the rest closed in internal/)
  depends on  orders
  tables      notifications
  subscribes  orders.created (from orders)
  jobs        notifications.notify

orders  (contract in api.go, the rest closed in internal/)
  depends on  users
  tables      orders
  publishes   orders.created → notifications

users  (contract in api.go, the rest closed in internal/)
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
   (`func NewRepository(db *data.DB) *Repository`). Compare with a module
   generated by `gosei gen module --resource` in a scratch project.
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
