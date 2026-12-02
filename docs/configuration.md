# Configuration

Package `github.com/ifzenelse-team/gosei/config` loads the configuration of
an application from the environment into a typed struct.

```go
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
if err := config.Load(&cfg); err != nil {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
```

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
| `secret:"true"` | marks the value as sensitive (reported by `Describe`) |
| `doc:"text"` | description (reported by `Describe`) |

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

All problems are reported at once, each naming its variable:

```
BILLING__API_KEY is required
WEB__PORT: invalid int "eighty"
BILLING__TIMEOUT: invalid duration "10" (want e.g. 500ms, 10s, 5m)
```

A section can check its own invariants by implementing `config.Validator`
with a pointer receiver; nested sections are validated before the struct
that contains them:

```go
func (b *Billing) Validate() error {
	if b.Timeout > time.Minute {
		return errors.New("BILLING__TIMEOUT must not exceed 1m")
	}
	return nil
}
```

A struct that embeds a section with a `Validate` — `data.Config` with
settings of the application next to it — gets that method promoted; the
check runs once and its problem is reported once. When the struct declares
a `Validate` of its own, both run: the embedded section's and its own.

## Describing the configuration

`config.Describe(&cfg)` returns every variable the struct is loaded from —
name, Go type, default, `required`, `secret`, `doc` — in declaration order,
without reading the environment. It is the source for generated
`.env.example` files and reference tables.

## Conventions

- One section per module or integration, named after it.
- A module declares its own `Config` type; the application embeds it.
- Durations are durations (`10s`), never bare numbers.
- Secrets are tagged `secret:"true"` and are never given a default.
- Nothing reads `os.Getenv` outside `main`: a value that matters is a field
  of `Config`.
