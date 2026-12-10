# Cache

A cache keeps what is expensive to compute — the result of a heavy query,
the answer of another service, a rendered page — for a while, so that the
next request does not compute it again. gosei has one way to do it:

- **one store per application**, chosen in `main.go`: in memory
  (`cache.NewMemory`, package `github.com/ifzenelse-team/gosei/cache`, the
  core) or on Redis (`redis.New`, module
  `github.com/ifzenelse-team/gosei/cache/redis`);
- **a typed view per module**, `cache.Of[T](store, namespace, ttl)`, built
  in the module's constructor; the namespace keeps the keys of the modules
  apart;
- **`GetOrLoad`**, which returns the cached value or loads it from the
  source, once for all concurrent callers, and stores it;
  **`GetOrLoadMany`** does the same for a page of keys with one load.

The database stays the source of truth. A cache only ever holds a copy, for
a limited time, and the application works — slower — without it: a failing
store never fails `GetOrLoad`.

## Wiring

The store is a module like the database: constructed in `main.go`,
registered with `app.Use`, passed to the modules that cache.

```go
// config.go
import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Cache    cache.MemoryConfig // CACHE__MAX_ENTRIES, CACHE__MAX_BYTES
}
```

```go
// main.go
db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
store := cache.NewMemory(cfg.Cache)
app.Use(db, store) // before the modules that use it: it stops after them
app.Use(segments.New(db, store))
app.Use(web.New(cfg.Web))
```

With Redis, only the configuration section and one line change; the
modules do not:

```go
// config.go
	Cache redis.Config // CACHE__ADDRESS, CACHE__PASSWORD, CACHE__PREFIX, …
```

```go
// main.go — import "github.com/ifzenelse-team/gosei/cache/redis"
store := redis.New(cfg.Cache)
```

Both stores are modules named `cache`; registered, they log through the
application logger. Not registered — in a unit test — they work the same
and log nothing.

## A module that caches

The module takes the store in its constructor and builds its view there.
Its service declares what it needs, as for any dependency; the view is a
`*cache.Cache[T]`:

```go
// internal/segments/module.go
func New(db *data.DB, store cache.Store) *Module {
	sizes := cache.Of[int](store, "segments", 10*time.Minute,
		cache.WithNotFound(core.ErrNotFound, 30*time.Second))
	return &Module{service: core.NewService(db, core.NewRepository(db), sizes)}
}
```

The service declares what it needs of the database: transactions, and
running a function after the commit, which both `*data.DB` and
`*gormdb.DB` have:

```go
// internal/segments/internal/core/service.go

// Transactor runs a function in a transaction and, after the commit,
// what must wait for it.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
	AfterCommit(ctx context.Context, fn func(ctx context.Context))
}

type Service struct {
	tx    Transactor
	repo  Repository
	sizes *cache.Cache[int]
}
```

```go
// internal/segments/internal/core/service.go

// Size returns the number of subscribers of a segment: an expensive count,
// cached for ten minutes.
func (s *Service) Size(ctx context.Context, id string) (int, error) {
	return s.sizes.GetOrLoad(ctx, id, func(ctx context.Context) (int, error) {
		return s.repo.CountMembers(ctx, id) // returns ErrNotFound for an unknown segment
	})
}

// AddMember adds a subscriber and forgets the size, once it is committed.
func (s *Service) AddMember(ctx context.Context, id, email string) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.AddMember(ctx, id, email); err != nil {
			return err
		}
		s.tx.AfterCommit(ctx, func(ctx context.Context) {
			_ = s.sizes.Delete(ctx, id) // a failure is logged by the cache; the entry expires
		})
		return nil
	})
}
```

## The typed view

`cache.Of[T](store, namespace, ttl, options...)` returns a
`*cache.Cache[T]`:

| Method | |
|---|---|
| `GetOrLoad(ctx, key, load) (T, error)` | the value under `key`, or `load`'s, stored for next time |
| `GetOrLoadMany(ctx, keys, load) (map[string]T, error)` | the values under `keys`; one call of `load` for those missing |
| `Get(ctx, key) (T, bool, error)` | the value; `false` when there is none; an error when the store failed |
| `Set(ctx, key, value) error` | store a value you already have |
| `Delete(ctx, keys...) error` | forget values |
| `Stats() cache.Stats` | hits, misses, loads, load errors and errors of the namespace |

- **The namespace** is mandatory: 1 to 64 lower-case letters, digits, `.`,
  `_`, `-`, starting with a letter — the name of the module, or
  `module.thing` for a second kind of value. Two namespaces never share a
  key, whatever the keys.
- **Keys** are any non-empty string up to 1024 bytes, built from the
  identity of the value: `id`, `id + ":" + locale`. An empty or too long
  key is an error (`GetOrLoad` then loads without the cache).
- **Values** are encoded to JSON. What JSON does not carry — unexported
  fields, the monotonic part of a `time.Time`, the type behind an
  interface — is not in the cache. Every value returned, from the cache or
  from `load`, is decoded from its JSON: a hit and a miss return the same
  value, and every caller gets a copy of its own; changing it changes
  nothing in the cache.
- **Absent and zero are different.** `Get` returns `(0, true, nil)` for a
  stored `0` and `(0, false, nil)` when nothing is stored. An entry that
  no longer decodes into `T` — written by an older version of the
  application — counts as absent.
- **Mistakes of the code panic in `Of`**: an invalid namespace, a time to
  live that is not positive, a nil store. Build the view in the
  constructor, so that they show at start.

Build one view per namespace, in the constructor: the protection against
concurrent loads is per view.

### Counting

`cache.CounterOf(store, namespace)` is the other view: it counts.
`Increment(ctx, key, window)` adds one to the count under `key` and returns
it — 1 for a key counted for the first time, or again after its window
ended. The window starts with the first increment and is not extended by
the next ones; the count is atomic in both stores (Redis counts with one
script, `INCR` and `PEXPIRE` together), so instances sharing the Redis
store share the count.

```go
attempts := cache.CounterOf(store, "exports")
n, err := attempts.Increment(ctx, userID, time.Hour)
if err == nil && n > 10 {
	return web.Error(http.StatusTooManyRequests, "too_many_exports", "ten exports an hour; try again later")
}
```

A failure of the store is an error, counted and logged like those of a
`Cache[T]`, and while the store is left alone `Increment` returns
`cache.ErrUnavailable` at once: decide what a count you cannot have means.
The rate limits of the web module (`web.RateLimit`, [HTTP](http.md#rate-limits))
are counted this way.

## `GetOrLoad`

```go
prefs, err := s.prefs.GetOrLoad(ctx, subscriberID, func(ctx context.Context) (Prefs, error) {
	return s.repo.Prefs(ctx, subscriberID)
})
```

- **A hit** returns the cached value.
- **A miss** calls `load`, stores its value and returns it.
- **Concurrent callers of one key share one call of `load`** in the
  process: a hundred requests for a cold key make one query. Each
  instance of the application loads on its own — with ten instances, up
  to ten loads; there is no lock across instances.
- **`load` runs in a goroutine of its own**, with the values of the first
  caller's context (request ID, user ID: its log records are joined to the
  request) but not its cancellation or deadline. A caller whose context
  ends returns `ctx.Err()` at once; the others keep waiting; when every
  caller has gone, the context of `load` is cancelled. A `load` that
  ignores its context runs to the end.
- **An error of `load`** is returned to every caller sharing the call and
  is not stored: the next call loads again. A panic in `load` is returned
  as an error.
- **A failing store is not an error.** `GetOrLoad` loads from the source,
  counts and logs the failure (below).
- **Never inside a transaction.** `load` would run in the caller's
  transaction, from another goroutine, and other callers would get what it
  has not committed. Read through the cache outside `db.Tx`.

## `GetOrLoadMany`

A page that shows twenty segments with their sizes would make twenty
loads when the cache is cold — twenty `COUNT` queries where one
`GROUP BY` does. `GetOrLoadMany` asks the store for every key at once (one
`MGET` with Redis) and calls `load` once, with the keys that were missing:

```go
// Sizes returns the sizes of the segments, by ID.
func (s *Service) Sizes(ctx context.Context, ids []string) (map[string]int, error) {
	return s.sizes.GetOrLoadMany(ctx, ids, func(ctx context.Context, missing []string) (map[string]int, error) {
		sizes, err := s.repo.CountMembersOf(ctx, missing) // SELECT segment_id, count(*) … GROUP BY segment_id
		if err != nil {
			return nil, err
		}
		for _, id := range missing {
			if _, ok := sizes[id]; !ok {
				sizes[id] = 0 // an empty segment has no row: zero is its size
			}
		}
		return sizes, nil
	})
}
```

- **`load` gets the missing keys**, each once, in the order of `keys`, and
  returns their values by key. Every value it returns — a zero too — is
  stored for the time to live of the view.
- **A key `load` leaves out has nothing in the source**, like the error of
  `WithNotFound` in `GetOrLoad`: it is absent from the result and not
  stored, so the next call loads it again — or, with `WithNotFound`
  ([below](#remembering-that-there-is-nothing)), its absence is stored for
  the time given there, and until it expires the key is absent from the
  result without a load. So decide what "no row" means. Where it is an
  answer — a `COUNT … GROUP BY` returns no row for an empty segment, whose
  size is 0 — put the zero into the map, as above, and it is cached like
  any size. Where it means "no such thing" — an unknown ID — leave the key
  out, and add `WithNotFound` when such keys are asked for often.
- **The result** holds every key that has a value, each a copy of its own.
- **Concurrent loads are shared per key**, across `GetOrLoad` and
  `GetOrLoadMany` of the view: a key that another call is loading is not
  loaded again — the call waits for that load — and the keys this call
  loads are joined by the calls that need them meanwhile. A hundred
  requests for one cold page make one query; two pages that overlap share
  the keys they have in common, and each loads the rest. `load` runs in a
  goroutine of its own and is cancelled when every caller waiting for one
  of its keys has given up, as with `GetOrLoad`.
- **An error of `load`** — or of a load the call waited for — is returned,
  and nothing of that load is stored. A failing store is not an error:
  every key is loaded.
- **Never inside a transaction**, as with `GetOrLoad`.

`Delete` and `Set` of a key keep a running `GetOrLoadMany` from storing
what it loaded for that key, and only for that key.

### Remembering that there is nothing

A lookup that misses often — an unknown ID in every tracked click — would
reach the database every time. `cache.WithNotFound(err, ttl)` remembers
the absence:

```go
prefs := cache.Of[Prefs](store, "prefs", 10*time.Minute,
	cache.WithNotFound(core.ErrNotFound, 30*time.Second))
```

When `load` returns an error that `errors.Is(err, core.ErrNotFound)`, the
absence is stored for 30 seconds, and until then `GetOrLoad` returns
`core.ErrNotFound` itself without calling `load`. Other errors are never
stored. Keep the time short, and delete the key when the value is
created, if it must be seen at once.

## Time to live

- **Every entry expires.** The time to live is given once, to `Of`; there
  are no immortal entries. It is the upper bound of how stale a value can
  be when everything else fails — a lost deletion, another instance
  holding its own copy.
- **Jitter.** Each entry lives between 90% and 100% of it, at random, so
  that entries written together — after a deploy, after a restart of the
  store — do not expire together and send their loads to the database at
  once.
- **Choose it from how stale the value may be**, not from how often it
  changes: the size of a segment shown on a dashboard may be a few minutes
  old; the price used at checkout may not be cached at all.

## The two stores

| | `cache.NewMemory` | `redis.New` |
|---|---|---|
| Where | in the process | a Redis server |
| Shared between instances | **no**: each instance has its own | yes |
| A `Delete` reaches | this instance only | every instance |
| Survives a restart | no | yes |
| Cost of a hit | a map lookup and a JSON decode | a network round trip and a JSON decode |
| Bounded by | `MAX_ENTRIES` and `MAX_BYTES`, least recently used first | the memory of the server (`maxmemory`) |

**The in-memory store** suits one instance, and several instances when a
value may be stale for its time to live: after a write, the instance that
wrote deletes its entry; the others keep theirs until it expires. It holds
at most `MAX_ENTRIES` entries and `MAX_BYTES` bytes (keys and values plus
about 100 bytes per entry); past either bound the least recently used
entries go first. A value larger than `MAX_BYTES` is not held. It starts no
goroutine: an expired entry is removed when it is read or evicted.

**The Redis store** suits several instances that must see a deletion at
once. Every key starts with a prefix — `CACHE__PREFIX`, the application
name by default — so that applications sharing a server do not collide:
`shop:segments:42`. Configure the server as a cache: `maxmemory` with
`maxmemory-policy allkeys-lru` (or `volatile-lru`: every entry has a time
to live). The store talks to one server or one endpoint (a managed
service, a proxy), not to a Redis Cluster.

### Configuration

The in-memory store, section `Cache`:

| Variable | Default | |
|---|---|---|
| `CACHE__MAX_ENTRIES` | `100000` | entries held at most |
| `CACHE__MAX_BYTES` | `67108864` (64 MiB) | bytes held at most |

The Redis store, section `Cache`:

| Variable | Default | |
|---|---|---|
| `CACHE__ADDRESS` | `localhost:6379` | `host:port` of the server; never a URL |
| `CACHE__USERNAME` | none | user, when the server has ACL users |
| `CACHE__PASSWORD` | none | password (secret) |
| `CACHE__DB` | `0` | number of the Redis database |
| `CACHE__TLS` | `false` | connect over TLS, checking the server's certificate |
| `CACHE__PREFIX` | the application name | prefix of every key; no `:` |
| `CACHE__DIAL_TIMEOUT` | `1s` | time to open a connection |
| `CACHE__READ_TIMEOUT` | `500ms` | time for an answer: a slow cache is worse than none |
| `CACHE__WRITE_TIMEOUT` | `500ms` | time to send a command |
| `CACHE__POOL_SIZE` | `0` (10 per CPU) | connections per instance |

The zero value of both configurations takes these defaults. An invalid
Redis configuration fails the start (`init cache: …`); the error never
quotes the password or an address that looks like a URL.

## Invalidation

A cached value is a copy that the source does not know about. Each of the
patterns below keeps it close enough; choose by what may be stale and for
how long.

### Delete after the commit, in the module that writes

The module that owns the data deletes its entries when it changes the
data — **after the transaction commits, never before**. Deleted before,
a request in between would read the old row, which is still the committed
one, and cache it again for a whole time to live. `db.AfterCommit` runs a
function once the transaction is committed, at the outermost `db.Tx`, and
never after a rollback ([Data](data.md#transactions)):

```go
func (s *Service) Rename(ctx context.Context, id, name string) error {
	return s.db.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.Rename(ctx, id, name); err != nil {
			return err
		}
		s.db.AfterCommit(ctx, func(ctx context.Context) {
			_ = s.segments.Delete(ctx, id) // a failure is logged by the cache
		})
		return nil
	})
}
```

With GORM, `orm.AfterCommit(ctx, fn)` does the same. Outside a
transaction, `AfterCommit` runs at once.

- A `Delete` (or `Set`) also keeps a `GetOrLoad` of the key running in the
  same process from storing what it read before the change. Across
  instances there is no such guarantee: a load in another instance that
  read the old row just before the commit may store it after the
  deletion, and it stays until it expires. The time to live bounds it.
- A `Delete` that fails (the store is down) leaves the entry until it
  expires. `Delete` returns the error; log it and go on — the change is
  committed.
- Delete the keys you know. There is no deletion by prefix or tag: Redis
  cannot do it atomically and cheaply. Shape the keys so that a write knows
  what it changes (one key per row, not one per page of a list), and give
  what cannot be enumerated — lists, searches — a short time to live.

### A short time to live

What may be a little stale — a count on a dashboard, a list of
categories, the answer of a slow service — needs no deletion at all: a
time to live of seconds or minutes is the whole invalidation.

### Across modules and instances: events

When the data of one module is cached by another — or must be cleared in
every instance with the in-memory store — the owner publishes an event and
the caching module deletes in its handler ([Events](events.md)):

```go
// internal/reports/module.go

// Subscribe implements events.Subscriber.
func (m *Module) Subscribe(s *events.Subscriptions) {
	events.On(s, func(ctx context.Context, e segments.Renamed) error {
		return m.titles.Delete(ctx, e.ID) // an error: delivered again later
	})
}
```

With the outbox the handler runs after the publisher's transaction
committed, and is retried when it fails. But each event is delivered to
**one** instance (with the in-process bus, the one that published it): with the Redis store that clears the entry for all;
with the in-memory store it clears that instance only, and the others keep
theirs until it expires. So: the Redis store when a deletion must reach
every instance, the in-memory store when the time to live is short enough
to be the bound.

There are no decorators that cache a query by its SQL: what a key means
and when it changes is known only to the module that writes it.

## When the store fails

The application keeps working; the cache steps aside.

- `GetOrLoad` loads from the source. `Get` and `Set` return an error
  (`errors.Is(err, cache.ErrUnavailable)` while the store is skipped);
  `Delete` returns the store's error.
- After a failure, the views leave the store alone for a second
  (`cache.RetryAfter`) — requests go to the source at once instead of
  waiting for a timeout — then try it again. `Delete` is never skipped.
- A caller whose context ends is not a failure of the store.
- The log carries the changes, not every call:

| Record | Level | |
|---|---|---|
| `cache.unavailable` | warn | an operation failed while the store was working; again at most once a minute while it keeps failing, with `failures` since the last record |
| `cache.available` | info | the store works again: `failures`, `down_ms` |
| `cache.failed` | warn | a value that does not encode or decode, an invalid key: at most once a minute per namespace and kind, with `suppressed` |
| `cache.connected` | info | the Redis store reached the server at start: `address`, `db`, `prefix` |

  The Redis client also writes a line to the standard error when it cannot
  open a connection (`redis: connection pool: failed to dial …`), through
  its own process-wide logger, which gosei leaves alone; with the views
  skipping the store, that is about one line a second per instance.
- **The Redis store does not take part in readiness** (`/readyz`): a
  cache that is down would take every instance out of the load balancer
  and turn a slower application into none. It starts when the server does
  not answer (`cache.unavailable`), and connects when it does.
- Size the database for the load without the cache, or decide what to
  refuse when the cache is down: a cold or absent cache sends every read
  to the source.

## Metrics

The web module serves the statistics of every registered store at
`/metrics`, by store and namespace:

| Metric | |
|---|---|
| `cache_hits_total` | lookups answered from the store (a remembered absence included) |
| `cache_misses_total` | lookups that found nothing usable |
| `cache_loads_total` | calls of `load`; concurrent callers sharing one count once, a `GetOrLoadMany` once for all its keys |
| `cache_load_errors_total` | calls of `load` that failed |
| `cache_errors_total` | failures of the store, operations skipped while it was down, values that did not encode or decode |
| `cache_available` | 1 while the store works, 0 from a failure until it works again (by store) |

In code, `view.Stats()` returns the counters of a namespace and
`store.Monitor().Stats()` those of every namespace.

## What not to cache

- **Per-user data under a shared key.** A key that does not contain the
  user (or the tenant) serves one user's data to another. Put the identity
  in the key: `prefs`, key `subscriberID` — not key `"current"`.
- **Secrets** — tokens, passwords, keys — neither as values nor in keys.
  Keys appear in Redis, in its tools and its logs.
- **What must be exact**: a balance being debited, stock being reserved, a
  permission being checked for a write. Read those from the database, in
  the transaction.
- **Values that are cheap to compute.** A cache adds a network round trip
  or a JSON decode, and a way to be wrong.
- **Results of a transaction not yet committed**: never fill the cache
  inside `db.Tx`.
- **A configuration polled from another service** — rules, flags, a price
  list — that must keep its last good value while the service is down. A
  view of the cache loads in the caller's path and does not keep a failed
  load, so every request would wait for the fetch and its timeout while
  the service is away. Refresh it in the module's `Run` instead, on a
  ticker, into an `atomic.Pointer`, keep the last good value on a failure
  (and log it), and read the pointer where it is used:

```go
func (m *Module) Run(ctx context.Context) error {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if rules, err := m.remote.Rules(ctx); err == nil {
			m.rules.Store(&rules)
		} else if ctx.Err() == nil {
			m.log.WarnContext(ctx, "rules.refresh.failed", "err", err) // the last good rules stay
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
```

## Testing

The in-memory store is the store of tests. `cachetest.New()` returns one
with a clock the test moves, so that nothing sleeps:

```go
func TestSizeIsCachedUntilAMemberIsAdded(t *testing.T) {
	db := datatest.DB(t, migrations.Files())
	store, clock := cachetest.New()
	c := webtest.New(t, []gosei.Module{db, store, segments.New(db, store)})
	// Views of a namespace share its counters.
	stats := func() cache.Stats { return cache.Of[int](store, "segments", time.Minute).Stats() }

	c.Get("/v1/segments/s-1/size").RequireStatus(http.StatusOK)
	c.Get("/v1/segments/s-1/size").RequireStatus(http.StatusOK)
	if s := stats(); s.Loads != 1 || s.Hits != 1 {
		t.Fatalf("stats %+v; want one load, then one hit", s)
	}

	c.Post("/v1/segments/s-1/members", map[string]string{"email": "a@example.com"}).
		RequireStatus(http.StatusCreated)
	c.Get("/v1/segments/s-1/size").RequireStatus(http.StatusOK)
	if s := stats(); s.Loads != 2 {
		t.Fatalf("stats %+v; adding a member must clear the size", s)
	}

	clock.Advance(11 * time.Minute) // past the time to live: no sleeping
	c.Get("/v1/segments/s-1/size").RequireStatus(http.StatusOK)
	if s := stats(); s.Loads != 3 {
		t.Fatalf("stats %+v; want a load after the time to live", s)
	}
}
```

- `view.Stats()` counts hits, misses and loads: assert on them, not on
  timing.
- `cachetest.Failing(nil)` is a store that always fails, like a Redis
  server that is down: build the module on it and check that it still
  answers from the source.
- `cachetest.RunStoreTests(t, open)` is the behaviour every store must
  have — `Get`, `GetMany`, `Set`, `Delete` and `Increment` of
  `cache.Store`, and the
  views built on it; the in-memory and the Redis store both pass it. A
  store of your own runs it the same way.
- The tests of the framework run the Redis store against a real server
  (`make redis`); an application rarely needs to: the stores behave alike,
  and the in-memory one is what its tests use.
