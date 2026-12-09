// Package cache is the cache of a gosei application: one Store per
// application, and a typed, namespaced view of it per module.
//
// A Store keeps bytes under string keys, each with a time to live. Two
// implementations exist, and a module cannot tell them apart:
//
//   - Memory, in this package: bounded, least recently used entries go
//     first, kept in the process. Every instance of the application has its
//     own: an entry deleted in one instance stays in the others until it
//     expires.
//   - the Redis store of the module github.com/ifzenelse-team/gosei/cache/redis,
//     shared by every instance of the application.
//
// main.go chooses the store, registers it with app.Use and passes it to the
// modules; a module builds its view in its constructor:
//
//	store := cache.NewMemory(cfg.Cache) // CACHE__MAX_ENTRIES, CACHE__MAX_BYTES
//	app.Use(db, store)
//	app.Use(segments.New(db, store))
//
//	// in the module
//	counts := cache.Of[int](store, "segments", 10*time.Minute)
//	n, err := counts.GetOrLoad(ctx, id, func(ctx context.Context) (int, error) {
//		return repo.CountMembers(ctx, id)
//	})
//
// A Cache[T] encodes values to JSON. Every entry has a time to live: the
// view's, shortened by up to a tenth at random so that entries written
// together do not expire together. The database stays the source of truth:
// a failing store never fails GetOrLoad, which then loads from the source.
//
// Statistics per namespace (hits, misses, loads, errors) are kept by the
// store's Monitor; the web module serves them as Prometheus metrics.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// Store keeps values under keys for a time. It is what an implementation
// provides; modules use a Cache[T] built on it with Of.
//
// An implementation must be safe for concurrent use and must:
//
//   - keep a value for at most ttl, which is always positive;
//   - return a value that the caller may keep and modify, and not keep the
//     slice given to Set;
//   - keep an empty value as present (it is how a Cache records that the
//     source has no value);
//   - not fail Delete for a key it does not hold;
//   - count atomically in Increment: of n concurrent increments of a key,
//     each returns a different count, and the last count is n higher.
//
// A store may drop any entry before it expires.
type Store interface {
	// Get returns the value held under key; ok is false when there is none.
	Get(ctx context.Context, key string) (value []byte, ok bool, err error)
	// GetMany returns the values held under keys, in one round trip to
	// the store: a key that holds nothing is absent from the map. Every
	// value is the caller's, as for Get.
	GetMany(ctx context.Context, keys []string) (map[string][]byte, error)
	// Set holds value under key for ttl, replacing what was there.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Delete removes the keys.
	Delete(ctx context.Context, keys ...string) error
	// Increment adds one to the counter under key and returns the new
	// count. A key that holds nothing — never counted, expired, evicted —
	// starts at 1 and expires ttl later; an increment of a counter that
	// exists keeps its expiry, so a counter lives ttl from its first
	// increment however often it is counted. It fails when key holds a
	// value Set put there that is not a counter (ErrNotACounter). Modules count through a
	// Counter (CounterOf).
	Increment(ctx context.Context, key string, ttl time.Duration) (int64, error)
}

// Monitored is implemented by a Store that keeps the statistics of the
// views built on it and logs its failures through the application logger.
// Memory and the Redis store implement it; the web module finds the
// registered modules that do and serves their statistics as metrics.
type Monitored interface {
	Monitor() *Monitor
}

// MaxKeyLen is the longest key a Cache accepts, in bytes.
const MaxKeyLen = 1024

// ErrUnavailable is returned (wrapped) by Get and Set of a Cache while its
// store is considered down: after a failure, a Cache leaves the store alone
// for a second before trying it again.
var ErrUnavailable = errors.New("cache: the store is unavailable")

// ErrNotACounter is returned (wrapped) by Store.Increment for a key that
// holds a value Set put there which is not a counter.
var ErrNotACounter = errors.New("cache: the key holds a value that is not a counter")

// Cache is the typed view of one namespace of a Store. Build it with Of.
// It is safe for concurrent use.
type Cache[T any] struct {
	store       Store
	namespace   string
	prefix      string // namespace + ":"
	ttl         time.Duration
	notFound    error
	notFoundTTL time.Duration
	mon         *Monitor
	stats       *counters

	mu      sync.Mutex
	flights map[string]*flight[T]
}

// Option configures a Cache.
type Option func(*options)

type options struct {
	notFound    error
	notFoundTTL time.Duration
}

// WithNotFound makes GetOrLoad remember, for ttl, that the source has no
// value: when load returns an error that errors.Is err, the absence is
// stored, and until it expires GetOrLoad returns err itself without calling
// load. Use it for lookups that miss often (an unknown ID on every tracked
// click); keep ttl short, because a value created meanwhile stays unseen
// until then — unless the code that creates it deletes the key.
//
//	prefs := cache.Of[Prefs](store, "prefs", 10*time.Minute,
//		cache.WithNotFound(core.ErrNotFound, 30*time.Second))
func WithNotFound(err error, ttl time.Duration) Option {
	return func(o *options) { o.notFound, o.notFoundTTL = err, ttl }
}

// Of returns the view of namespace in store, holding values of type T for
// ttl. Every module uses a namespace of its own: the keys of two namespaces
// never collide.
//
// A namespace is 1 to 64 characters: lower-case letters, digits, '.', '_'
// and '-', starting with a letter. Of panics when the namespace is invalid,
// ttl is not positive or store is nil — mistakes of the code, found when
// the module is constructed.
//
// Views of one namespace share the store's entries and statistics but not
// the protection against concurrent loads: build one view per namespace,
// in the constructor of the module.
func Of[T any](store Store, namespace string, ttl time.Duration, opts ...Option) *Cache[T] {
	if store == nil {
		panic(fmt.Sprintf("cache: Of(%q) was given a nil store; pass the store constructed in main.go", namespace))
	}
	if err := checkNamespace(namespace); err != nil {
		panic(err.Error())
	}
	if ttl <= 0 {
		panic(fmt.Sprintf("cache: Of(%q) needs a positive time to live; every entry expires", namespace))
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.notFound != nil && o.notFoundTTL <= 0 || o.notFound == nil && o.notFoundTTL != 0 {
		panic(fmt.Sprintf("cache: WithNotFound of %q needs an error and a positive time to live", namespace))
	}
	var mon *Monitor
	if m, ok := store.(Monitored); ok {
		mon = m.Monitor()
	}
	if mon == nil {
		mon = NewMonitor()
	}
	return &Cache[T]{
		store:       store,
		namespace:   namespace,
		prefix:      namespace + ":",
		ttl:         ttl,
		notFound:    o.notFound,
		notFoundTTL: o.notFoundTTL,
		mon:         mon,
		stats:       mon.counters(namespace),
		flights:     map[string]*flight[T]{},
	}
}

func checkNamespace(ns string) error {
	ok := len(ns) >= 1 && len(ns) <= 64 && ns[0] >= 'a' && ns[0] <= 'z'
	for i := 0; ok && i < len(ns); i++ {
		c := ns[i]
		ok = c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
	}
	if !ok {
		return fmt.Errorf("cache: the namespace %q is invalid; use 1 to 64 lower-case letters, digits, '.', '_' or '-', starting with a letter, e.g. the name of the module", ns)
	}
	return nil
}

// Namespace returns the namespace of the view.
func (c *Cache[T]) Namespace() string { return c.namespace }

// Stats returns the statistics of the namespace, shared by every view of it
// on the same store.
func (c *Cache[T]) Stats() Stats { return c.stats.snapshot(c.namespace) }

func (c *Cache[T]) checkKey(key string) error {
	switch {
	case key == "":
		return fmt.Errorf("cache: an empty key in %q; build keys from the identity of the value", c.namespace)
	case len(key) > MaxKeyLen:
		return fmt.Errorf("cache: a key of %d bytes in %q; keys are at most %d bytes", len(key), c.namespace, MaxKeyLen)
	}
	return nil
}

// Get returns the value under key. ok is false when there is none — never
// held, expired, evicted, deleted, or held in a form that no longer decodes
// into T. The value is a copy: changing it changes nothing in the cache.
// An error is a failure of the store; the caller decides whether a miss
// will do.
func (c *Cache[T]) Get(ctx context.Context, key string) (value T, ok bool, err error) {
	var zero T
	if err := c.checkKey(key); err != nil {
		c.mon.misuse(ctx, c.stats, c.namespace, "get", err)
		return zero, false, err
	}
	if !c.mon.usable() {
		c.stats.errors.Add(1)
		return zero, false, fmt.Errorf("cache: get from %q: %w", c.namespace, ErrUnavailable)
	}
	raw, ok, err := c.store.Get(ctx, c.prefix+key)
	if err != nil {
		c.mon.storeFailed(ctx, c.stats, c.namespace, "get", err)
		return zero, false, fmt.Errorf("cache: get from %q: %w", c.namespace, err)
	}
	c.mon.storeWorked(ctx)
	if !ok || len(raw) == 0 {
		c.stats.misses.Add(1)
		return zero, false, nil
	}
	v, err := decode[T](raw)
	if err != nil {
		c.mon.misuse(ctx, c.stats, c.namespace, "decode", err)
		c.stats.misses.Add(1)
		return zero, false, nil
	}
	c.stats.hits.Add(1)
	return v, true, nil
}

// Set holds value under key for the time to live of the view. A load of
// the key running in this process when Set is called does not store its
// result.
func (c *Cache[T]) Set(ctx context.Context, key string, value T) error {
	if err := c.checkKey(key); err != nil {
		c.mon.misuse(ctx, c.stats, c.namespace, "set", err)
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		err = fmt.Errorf("cache: a value of %q does not encode to JSON: %w", c.namespace, err)
		c.mon.misuse(ctx, c.stats, c.namespace, "encode", err)
		return err
	}
	c.invalidate(key)
	if !c.mon.usable() {
		c.stats.errors.Add(1)
		return fmt.Errorf("cache: set in %q: %w", c.namespace, ErrUnavailable)
	}
	if err := c.store.Set(ctx, c.prefix+key, data, jitter(c.ttl)); err != nil {
		c.mon.storeFailed(ctx, c.stats, c.namespace, "set", err)
		return fmt.Errorf("cache: set in %q: %w", c.namespace, err)
	}
	c.mon.storeWorked(ctx)
	return nil
}

// Delete removes the keys. A load of one of them running in this process
// does not store its result. Delete always asks the store, even while it is
// considered down; when it fails, the entries stay until they expire.
//
// Call it after the change of the source is committed, never before: a
// reader in between would load the old value again (see data.DB.AfterCommit).
func (c *Cache[T]) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	full := make([]string, len(keys))
	for i, key := range keys {
		if err := c.checkKey(key); err != nil {
			c.mon.misuse(ctx, c.stats, c.namespace, "delete", err)
			return err
		}
		full[i] = c.prefix + key
	}
	for _, key := range keys {
		c.invalidate(key)
	}
	if err := c.store.Delete(ctx, full...); err != nil {
		c.mon.storeFailed(ctx, c.stats, c.namespace, "delete", err)
		return fmt.Errorf("cache: delete from %q: %w", c.namespace, err)
	}
	c.mon.storeWorked(ctx)
	return nil
}

// GetOrLoad returns the value under key, or calls load, stores what it
// returns and returns that. Whether it came from the cache or from load,
// the value is decoded from its JSON, so a hit and a miss return the same
// value, and every caller gets a copy of its own.
//
// Concurrent calls for one key in one process share one call of load; each
// instance of the application loads on its own. load runs in a goroutine of
// its own with a context that keeps the values of the first caller's ctx
// but not its cancellation or deadline: a caller that gives up returns
// ctx.Err() at once and the others keep waiting. When every caller has
// given up, the context of load is cancelled. A panic in load is returned
// to the callers as an error.
//
// Do not call GetOrLoad inside a database transaction: load would run in
// it, from another goroutine, and other callers would get what it has not
// committed.
//
// An error of load is returned to every caller sharing the call and is not
// stored — unless it matches the error given to WithNotFound. A failure of
// the store is not an error of GetOrLoad: the value is loaded from the
// source, the failure is counted and logged.
func (c *Cache[T]) GetOrLoad(ctx context.Context, key string, load func(ctx context.Context) (T, error)) (T, error) {
	var zero T
	if err := c.checkKey(key); err != nil {
		c.mon.misuse(ctx, c.stats, c.namespace, "get", err)
		c.stats.loads.Add(1)
		return load(ctx)
	}
	if c.mon.usable() {
		raw, ok, err := c.store.Get(ctx, c.prefix+key)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			c.mon.storeFailed(ctx, c.stats, c.namespace, "get", err)
		case !ok:
			c.mon.storeWorked(ctx)
		case len(raw) == 0:
			c.mon.storeWorked(ctx)
			if c.notFound != nil {
				c.stats.hits.Add(1)
				return zero, c.notFound
			}
		default:
			c.mon.storeWorked(ctx)
			v, err := decode[T](raw)
			if err == nil {
				c.stats.hits.Add(1)
				return v, nil
			}
			c.mon.misuse(ctx, c.stats, c.namespace, "decode", err)
		}
	} else {
		c.stats.errors.Add(1)
	}
	c.stats.misses.Add(1)
	return c.load(ctx, key, load)
}

func decode[T any](raw []byte) (T, error) {
	var v T
	err := json.Unmarshal(raw, &v)
	return v, err
}

// jitter shortens ttl by up to a tenth, at random.
func jitter(ttl time.Duration) time.Duration {
	if spread := ttl / 10; spread > 0 {
		return ttl - rand.N(spread)
	}
	return ttl
}
