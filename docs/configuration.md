# Configuration

Package `github.com/ifzenelse-team/gosei/config` loads the configuration of
an application from the environment into a typed struct.

```go
// main.go
import (
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Billing  struct {
		APIKey  string        `required:"true" secret:"true" doc:"key of the payment provider"`
		Timeout time.Duration `default:"10s"`
		Regions []string      `default:"eu,us"`
	}
}

var cfg Config
err := config.Load(&cfg)
app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
```

The application refuses to serve while `err` is not nil and prints every
problem; the commands that need none of the missing variables still run
([Application](application.md#application)).

## Names

The variable name is the path of the field: sections joined by a double
underscore, each segment in upper snake case.

| Field | Variable |
|-------|----------|
| `Web.Port` | `WEB__PORT` |
| `Web.ReadTimeout` | `WEB__READ_TIMEOUT` |
| `Billing.APIKey` | `BILLING__API_KEY` |
| `Database.SSLMode` (tagged `env:"SSLMODE"`) | `DATABASE__SSLMODE` |

An embedded struct adds no segment. `config.WithPrefix("SHOP")` puts
`SHOP__` in front of every name.

## Tags

| Tag | Meaning |
|-----|---------|
| `env:"NAME"` | use `NAME` for this segment instead of the derived one; `env:"-"` skips the field |
| `default:"value"` | value when the variable is unset or empty |
| `required:"true"` | loading fails when the variable is unset or empty |
| `required:"KEY,…"` | on a section: its variables `KEY`, … are required too (below) |
| `secret:"true"` | marks the value as sensitive (reported by `Describe`) |
| `doc:"text"` | description (reported by `Describe`) |
| `example:"value"` | a value shown with the description and in a problem of the variable (`e.g. value`) |
| `doc.KEY:"text"`, `example.KEY:"value"` | on a section: the application's description or example of the section's variable `KEY` (below) |

### Requiring a setting of the framework

A section of the framework leaves optional what it can do without: the base
URL of `httpclient.Config` (without it, every request carries an absolute
URL), say. When the application needs it, it says so on the field of the
section, with the variables of the section without their prefix:

```go
type Config struct {
	App      gosei.Config
	Notifier httpclient.Config `required:"BASE_URL"` // NOTIFIER__BASE_URL is required
}
```

Loading then fails with `NOTIFIER__BASE_URL is required` when it is not
set, and `Describe` reports it as required. A key the section does not
read is an error of the program, reported at load time.

### Describing a setting of the framework

The description of a framework section's variable is the framework's:
"base URL of the remote service". What the application needs said about
it — which service, what an empty value means here, a value to copy — goes
on the field of the section, with the variable without its prefix:

```go
type Config struct {
	// Tracking is the analytics service; without a base URL tracking is off.
	Tracking httpclient.Config `doc.BASE_URL:"the analytics service; empty: tracking is off" example.BASE_URL:"http://analytics:8080"`
}
```

`gosei env` and `.env.example` show the application's text, and a problem
of the variable its example: `TRACKING__BASE_URL (off) is not an absolute
http or https URL; give the scheme, the host and at most a path; e.g.
http://analytics:8080`. As with `required`, a key the section does not read
is an error of the program.

## Types

`string`, `bool`, all integer and float types, `time.Duration` (`500ms`,
`10s`, `5m`), any type implementing `encoding.TextUnmarshaler` (for example
`slog.Level`), slices of those (comma-separated), nested structs. A field of
any other type is an error at load time — nothing is silently ignored.

## Sources and precedence

1. the process environment;
2. `.env.local`;
3. `.env`.

The first that has a non-empty value wins. Files are read into memory and
never written into the process environment. A variable that is set but empty
counts as unset. `config.WithFiles(paths...)` replaces the list of files
(later files override earlier ones; no arguments reads none);
`config.WithLookup(fn)` replaces the process environment, which is how tests
supply values.

The `.env` format: `KEY=value`, optional `export`, `#` comments (also after a
value, when preceded by a space), single quotes for literal values, double
quotes with `\n`, `\t`, `\"`, `\\` escapes.

## Validation

All problems are reported at once, each naming its variable — the
required variables that are not set, the values that do not parse, and
what the `Validate` methods find, together:

```
BILLING__API_KEY is required
WEB__PORT: invalid int "eighty"
BILLING__TIMEOUT: invalid duration "10" (want e.g. 500ms, 10s, 5m)
TRACKING__BASE_URL (off) is not an absolute http or https URL; give the scheme, the host and at most a path; e.g. http://analytics:8080
```

A section can check its own invariants by implementing `config.Validator`
with a pointer receiver; nested sections are validated before the struct
that contains them. `Validate` runs on what did load, also when other
variables are missing or do not parse (those fields hold their zero
value); a variable already reported is not reported again. A section does
not know the name of its variables — the application chooses the name of
the field — so a problem about one field is `config.Invalid(field,
message)`, with the Go name of the field, and `Load` reports it with the
name of its variable, followed by the variable's example when it has one:

```go
func (b *Billing) Validate() error {
	if b.Timeout > time.Minute {
		return config.Invalid("Timeout", "must not exceed 1m") // BILLING__TIMEOUT must not exceed 1m
	}
	return nil
}
```

Several problems are returned with `errors.Join`; a problem about the
section as a whole is any other error. The message never quotes a secret.

A struct that embeds a section with a `Validate` — `data.Config` with
settings of the application next to it — gets that method promoted; the
check runs once and its problem is reported once. When the struct declares
a `Validate` of its own, both run: the embedded section's and its own.

A variable that is required and not set is a `*config.RequiredError`
among the problems; `config.Missing(err)` lists those variables when they
are all the problems there are, and returns nil otherwise. The application
uses it to run the commands that need none of them (below).

### Where a setting is checked

One rule for every section, the framework's and the application's:

- **The shape, when the configuration loads.** `Validate` checks that
  each value that is given is well-formed — a URL is a URL, an address is
  `host:port`, a role is a role, a number is in range — and reports it
  with `config.Invalid`. It never decides whether what is given is enough:
  an empty value is not a problem of the shape.
- **That it is enough to serve, where it is used** — in the module's
  `Start`, or in the command that uses it (`migrate` opens the database).
  Never in `Init`: every command runs `Init`, and `routes`, `openapi` or
  `gosei gen api` need no database, no gateway trust and no other service.
- **What the application cannot do without** is `required` — on its own
  field, or on a framework section with `required:"KEY"` — and is reported
  with the other problems at load; the commands still run without it.

So the sections of the framework check:

| Section | At load (`Validate`) | At `Start` |
|---------|----------------------|------------|
| `gosei.Config` (`APP__`) | — | — |
| `web.Config`, `rpc.Config` | `TRUSTED_PROXIES` are networks; `ALLOWED_ORIGINS` (`web`) are origins | the port is free; every `web.Signed` operation with `web.HMAC` has a secret |
| `sign.Config` (`SIGN__`) | the secrets, when set, are 32 characters or more | `SECRET` is set |
| `data.Config` (`DATABASE__`) | `URL` is a URL | `URL`, or `HOST`, `USER` and `NAME`, are set (also `migrate`) |
| `httpclient.Config` | `BASE_URL`, when set, is an absolute http(s) URL | — (empty is "not configured"; a request without a host fails) |
| `rpc.ClientConfig` | not both `INSECURE` and `CA_FILE` | the CA file reads (empty `TARGET` is "not configured"; a call fails) |
| `gateway.Config` (`GATEWAY__`) | networks, a secret of 16 characters or more, distinct headers, the role map | `TRUSTED_NETWORKS` or `SECRET` is set |
| `session.Config` (`SESSION__`) | — | one module of the application knows its users (`session.Users`) |
| `redis.Config` (`CACHE__`) | `ADDRESS` is `host:port`, `PREFIX` has no `:`, `DB` ≥ 0 | — (a server that does not answer is logged, not fatal) |
| `events.BrokerConfig`, `nats.Settings` (`BROKER__`) | the prefix, the URLs, the stream name, one way of authenticating, … | the stream exists or can be created; with a broker, `APP__NAME` is set (outbox) |

A new section follows the same rule: its `Validate` returns
`config.Invalid` for each field (never a hard-coded prefix such as
`NOTIFIER__`, which is the application's choice), its examples are
`example` tags, and what it needs to serve is checked in `Start`.

### An optional integration

A client of another service whose base URL is empty is "not configured".
An application that cannot do without the service marks it required
(``Notifier httpclient.Config `required:"BASE_URL"` ``). One whose
integration is optional — analytics, say — treats the empty base URL as
"off", with no sentinel value: `main.go` registers no client then, and the
module that would use it in a form that does nothing and says so when it
starts ([HTTP client](httpclient.md#an-optional-service)).

## Describing the configuration

`config.Describe(&cfg)` returns every variable the struct is loaded from —
name, Go type, default, `required`, `secret`, `doc`, `example` — in
declaration order, without reading the environment. The `env` command of
the application is built on it.

## .env.example

`.env.example` is the configuration for local development, and `.env`
starts as a copy of it. It is written from the `Config` struct, so that it
names every variable the application reads, with its description, and
nothing else:

```sh
gosei env              # the variables: name, type, default, required, secret, description
gosei env --write      # write .env.example from the Config struct
gosei env --check      # fail when .env.example is not what --write would write (CI)
gosei env --check .env # fail when .env is not a configuration of the application
```

(`gosei env` is `go run . env` in the project.) The file is written wholly
from the struct — one source of truth: every variable under its `doc` and
its example, marked `required` or `secret`; the sections are apart. A
comment written by hand in the file is not kept: an explanation of a
variable belongs in its `doc` tag, and an explanation of a variable of a
framework section in the tag `doc.KEY` of the section field
([above](#describing-a-setting-of-the-framework)). A value the file holds
is kept — it is the value for local development —; a variable without one
is commented out with its default, or left empty when it is required:

```sh
# base URL of the notifier; required
NOTIFIER__BASE_URL=http://127.0.0.1:18091
# total time of one call: every attempt, the waits between them and reading the answer
# NOTIFIER__TIMEOUT=10s
```

So a new setting is a field with its tags, then `gosei env --write`; a
description or a default changes in the struct, a local value in the file.
`--check` fails when the file is not what `--write` would write, and
names every difference in one run, each with its variable — so that a
reviewer of the change sees from CI what moved:

```
.env.example is not what gosei env --write writes:
  WEB__DRAIN_DELAY is missing
  GATEWAY__ROLE_MAP is missing
  TRACKING__OFF is read by no field of the configuration
  APP__LOG_FORMAT: the description changed to "json or text"
  NOTIFIER__TIMEOUT: the default changed from "5s" to "10s"
  APP__NAME is out of its place
update it with: gosei env --write
```

Run it in CI next to the tests. A secret is marked, never filled: give it a value in `.env` only.

A value the configuration refuses — one that does not parse, or that a
`Validate` rejects — is never kept silently: `--write` and `--check` fail,
naming the variable, and `--write` changes nothing until it is fixed in the
file. A required variable left empty is not a problem there: it is filled
in `.env`.

### Checking .env

`.env` is the configuration a person edits. `gosei env --check .env`
checks it against the struct, without the process environment:

```text
.env is not a configuration of the application:
  APP__LOG_LEVEL: invalid value "loud": slog: level string "loud": unknown name
  GATEWAY__ROLE_HEADER is read by no field of the configuration; a misspelt name? `gosei env` lists them
  GATEWAY__ROLES_HEADER is set in .env.example (X-User-Role) and not here
```

It reports a required variable that is not set, a value that is refused, a
variable of a section of the configuration that no field reads (a
misspelt name — variables of other tools, outside the sections, are not
its business), and a variable `.env.example` sets that `.env` does not:
`.env` starts as a copy of it, so a value left out there is usually one
forgotten.

## Conventions

- One section per module or integration, named after it.
- A module declares its own `Config` type; the application embeds it.
- Durations are durations (`10s`), never bare numbers.
- Secrets are tagged `secret:"true"` and are never given a default.
- Nothing reads `os.Getenv` outside `main`: a value that matters is a field
  of `Config`.
