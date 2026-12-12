# Application and modules

Package `github.com/ifzenelse-team/gosei` — the core. It depends on the
standard library only.

## Application

```go
// main.go
import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
)

var cfg Config
err := config.Load(&cfg)
app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err)) // cfg.App is a gosei.Config
app.Use(moduleA, moduleB)
app.Main()
```

`gosei.WithConfig` hands the application its configuration and the error of
loading it. A configuration that does not load does not serve: `Main`
prints `configuration:` and every problem, each naming its variable, and
exits with status 1. The commands below still run when the only problems
are required variables that are not set — printing the routes needs no
base URL of another service —, after a warning `config.incomplete` that
names them; any other problem (a value that does not parse, a failed
`Validate`) refuses them too. See [Configuration](configuration.md).

`gosei.Config` is the part of the configuration the core needs:

| Field | Variable (as `App gosei.Config`) | Default | Meaning |
|-------|----------------------------------|---------|---------|
| `Name` | `APP__NAME` | required | application name; added to every log record |
| `Env` | `APP__ENV` | `local` | environment name; added to every log record |
| `LogLevel` | `APP__LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `LogFormat` | `APP__LOG_FORMAT` | `json` | `json` or `text` |
| `ShutdownTimeout` | `APP__SHUTDOWN_TIMEOUT` | `15s` | time given to the whole shutdown |

`app.Main()` runs the application until SIGINT or SIGTERM and exits with
status 1 on failure. With command-line arguments it runs a
[command](#commands) instead. `app.Run(ctx)` does the same without touching
signals, arguments or the exit status.

A failure is never silent. `Main` prints it once on the standard error, for
a person — `error: init auth-gateway: …`, `error: start db: …`, or
`configuration:` and every problem — and, while serving, the log has it
too, in its stream and format: `app.config.failed`, `app.init.failed`,
`app.start.failed` or `app.run.failed`, with the module (`module`) and the
error (`err`). `Run` logs the same records and prints nothing; the caller
of `Run` decides what to print. A command does not log its failure: its
log goes to the standard error, where `Main` prints the error already.

```text
$ ./shop
{"time":"…","level":"ERROR","msg":"app.init.failed","service":"shop","module":"broken","err":"…"}
error: init broken: …
$ echo $?
1
```

## Modules

A module is any value with a name:

```go
type Module interface {
	Name() string // unique within the application, non-empty
}
```

What a module takes part in depends on the optional interfaces it
implements:

| Interface | Method | When | Rules |
|-----------|--------|------|-------|
| `Initializer` | `Init(app *App) error` | first, in registration order | wiring only: find other modules, register hooks; no I/O |
| `Starter` | `Start(ctx) error` | after every `Init`, in registration order | acquire resources; **must return** |
| `Runner` | `Run(ctx) error` | after every `Start`, all concurrently | long-running work; **must return when `ctx` is cancelled** |
| `Stopper` | `Stop(ctx) error` | at shutdown, in **reverse** order | release resources; `ctx` carries the shutdown deadline |

The lifecycle, precisely:

1. `Init` of every module. An error aborts the run; nothing is started.
2. `Start` of every module. An error stops the modules already started, in
   reverse order, and aborts the run.
3. `Run` of every module, each in its own goroutine. The application now
   waits for the context to be cancelled or for a runner to fail. A runner
   returning `nil` just means its work is finished.
4. Shutdown: the context of the runners is cancelled, the application waits
   for them to return, then calls `Stop` in reverse registration order. One
   deadline — `ShutdownTimeout` — covers all of it. If runners do not return
   in time, the `Stop` hooks still run.

A panic in any phase is turned into a `*gosei.PanicError` (with the stack)
and handled like an error: one broken module cannot skip the shutdown of the
others.

`Run` returns `nil` after a clean shutdown requested through the context,
and the joined errors otherwise.

### Order

Register what others depend on first:

```go
app.Use(db)                     // closed last
people := users.New(db)
app.Use(people, orders.New(db, people)) // orders takes the contract of users
app.Use(web.New(cfg.Web))       // stops accepting requests first
```

How one module uses another — the contract in its `api.go`, which the
architecture test keeps the others to, the rules for tables — is in
[Modules and their boundaries](modules.md).

A publisher of [events](events.md) (`events.NewBus`, `outbox.New`) is
created before the modules that publish, so that they can take it, and
registered after the modules and before the HTTP server: it stops after the
server, so no request publishes any more, and before the modules, so no
handler runs on a stopped module.

### Hooks without a module

```go
app.OnStart("cache.warm", func(ctx context.Context) error { … })
app.OnStop("cache.flush", func(ctx context.Context) error { … })
app.Go("metrics.push", func(ctx context.Context) error { … }) // like Run
```

Hooks take part in the lifecycle exactly like modules, in registration
order. Names must be unique among modules and hooks. Registration is open
until the end of the `Init` phase; after that `Use` and the hook methods
panic.

## Extension points

Modules get their dependencies through constructors (see [Modules and
their boundaries](modules.md)). For the open-ended
case — "every module that has routes", "every module that has migrations" —
a module declares an interface and looks for the modules implementing it:

```go
type RouteProvider interface{ Routes(r *Router) }

func (s *Server) Init(app *gosei.App) error {
	for _, m := range app.Modules() {
		if p, ok := m.(RouteProvider); ok { … m.Name() … }
	}
	return nil
}
```

`gosei.Find[T](app)` returns the modules implementing `T` when the names are
not needed. Both work from `Init` on, when every module is registered.

## Health checks

```go
type HealthChecker interface {
	CheckHealth(ctx context.Context) error
}
```

A module whose readiness depends on something external implements it. The
HTTP server reports the result at `/readyz` under the module name. The
interface lives in the core so that a module does not have to import the
HTTP layer to be checked.

## Commands

The application binary can do more than serve:

```
shop                 run the application (same as "shop serve")
shop help            list the commands
shop env             list the configuration variables; --write, --check: .env.example
shop openapi         print the OpenAPI document      (from the web module)
shop routes          list the API operations         (from the web module)
shop migrate status  list the database migrations    (from the data module)
shop events status   list the deliveries of events   (from the outbox of events)
```

A module adds commands by implementing `CommandProvider`:

```go
func (m *Module) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "reindex",
		Summary: "rebuild the search index",
		Run: func(ctx context.Context, out io.Writer, args []string) error { … },
	}}
}
```

`env` is built in (with `gosei.WithConfig`): it describes the configuration
from the `Config` struct and keeps `.env.example` in step with it
([Configuration](configuration.md#envexample)). It runs before `Init`, also
with a configuration that does not load.

A command runs **after the `Init` phase and without the `Start` phase**:
modules are wired, nothing is connected. A command that needs a resource
acquires it itself. While a command runs, the application log goes to the
standard error, so the standard output carries only the result and can be
piped: `shop openapi > api.yaml`.

A command that deletes says what it is about to delete, then asks with
`gosei.Confirm`, which reads the answer from the standard input — and,
without a terminal there (a script, a pipeline), does not ask and returns
`gosei.ErrNotConfirmed`: such a command takes `--yes` instead, as
`events discard` does:

```go
if !yes {
	ok, err := gosei.Confirm(ctx, out, "Delete them?") // "Delete them? [y/N]"
	if err != nil {
		return err // no terminal: "… pass --yes to confirm"
	}
	if !ok {
		fmt.Fprintln(out, "nothing deleted")
		return nil
	}
}
```

A test gives the answers with `gosei.WithStdin(strings.NewReader("n\n"),
true)` and runs the command with `app.Execute`.

## Development data

The data a developer wants in a fresh database — a few lists, a user to
sign in as — is the application's: only it knows what makes sense and
what "already there" means. gosei gives it no hook of its own; the place
is a module of the application, `internal/devdata`, that creates the data
when it starts, through the contracts of the other modules — never by
writing their tables:

```go
// internal/devdata/module.go
package devdata

// Config turns the data on: DEVDATA__SEED=true in .env, nowhere else.
type Config struct {
	Seed bool `default:"false" doc:"development only: create the example data at startup"`
}

// Lists is what devdata needs of the lists module.
type Lists interface {
	ListByName(ctx context.Context, name string) (lists.List, bool, error)
	CreateList(ctx context.Context, name string) (lists.List, error)
}

type Module struct {
	cfg   Config
	lists Lists
}

func New(cfg Config, l Lists) *Module { return &Module{cfg: cfg, lists: l} }

func (m *Module) Name() string { return "devdata" }

// Start creates what is missing: a second start changes nothing.
func (m *Module) Start(ctx context.Context) error {
	if !m.cfg.Seed {
		return nil
	}
	for _, name := range []string{"Newsletter", "Product updates"} {
		if _, found, err := m.lists.ListByName(ctx, name); err != nil || found {
			if err != nil {
				return err
			}
			continue
		}
		if _, err := m.lists.CreateList(ctx, name); err != nil {
			return err
		}
	}
	return nil
}
```

```go
// main.go, after the modules it fills
app.Use(devdata.New(cfg.DevData, listsModule))
```

- **Off unless asked.** It runs only with `DEVDATA__SEED=true`, which only
  the `.env` of a developer sets: never key it on `APP__ENV`, whose default
  is `local` — a deployment that forgets it would be seeded.
- **Idempotent by contract**: it creates what is missing and leaves the
  rest, so it runs at every start of `gosei dev`, and after
  `gosei db reset --yes` the next start fills the empty database.
- **At `Start`, after the modules it fills** (registration order), so their
  storage — the pool, GORM — is up; a command of the binary runs without
  `Start` and would find nothing connected.
- A user to sign in as is created the same way, through the accounts
  module (`UserByEmail`, then `CreateUser`), with a password from `.env`.

## Logging

`app.Logger()` returns a `*slog.Logger`. Pass it explicitly; the framework
never touches `slog.Default`, so a record through `slog.Default()` is a
plain line without any of what follows. A module takes the logger in its
`Init` ([The logger of a module](modules.md#the-logger-of-a-module)),
which works in `main.go` and in tests alike.

The logger (`github.com/ifzenelse-team/gosei/logger`):

- adds `service` and `env` to every record;
- adds `request_id`, `trace_id` and `user_id` from the context — always at
  the top level of the record, even after `WithGroup`. Log with the
  `…Context` methods so that the context is there:
  `log.InfoContext(ctx, "order.created", "order_id", id)`;
- masks the values of sensitive keys — `authorization`, `password`,
  `token`, `access_token`, `refresh_token`, `api_key`, `apikey`, `secret`,
  `cookie`, `set-cookie`, `x-api-key` — including inside groups.
  `logger.Config.SensitiveKeys` extends the list.

Message convention: `<area>.<thing>.<what happened>`, lower-case, dotted —
`app.started`, `http.request.completed`, `order.payment.failed`. The message
is an event name to search by; the details go into attributes.

`logger.Discard()` is a logger that drops everything, for tests.
