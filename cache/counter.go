package cache

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Counter is the view of one namespace of a Store that counts: the counts
// of a rate limit, of attempts, of events in a window. Build it with
// CounterOf. It is safe for concurrent use.
//
// Like a Cache, it shares the Monitor of its store: a failure is counted
// in the statistics of its namespace and logged without flooding the log,
// and after a failure the store is left alone for RetryAfter — Increment
// then returns ErrUnavailable at once instead of waiting for a timeout,
// and the caller decides what a count it cannot have means.
type Counter struct {
	store     Store
	namespace string
	prefix    string
	mon       *Monitor
	stats     *counters
}

// CounterOf returns the counting view of namespace in store. The rules of
// the namespace, and the panics, are those of Of.
func CounterOf(store Store, namespace string) *Counter {
	if store == nil {
		panic(fmt.Sprintf("cache: CounterOf(%q) was given a nil store; pass the store constructed in main.go", namespace))
	}
	if err := checkNamespace(namespace); err != nil {
		panic(err.Error())
	}
	var mon *Monitor
	if m, ok := store.(Monitored); ok {
		mon = m.Monitor()
	}
	if mon == nil {
		mon = NewMonitor()
	}
	return &Counter{
		store:     store,
		namespace: namespace,
		prefix:    namespace + ":",
		mon:       mon,
		stats:     mon.counters(namespace),
	}
}

// Namespace returns the namespace of the view.
func (c *Counter) Namespace() string { return c.namespace }

// Increment adds one to the count under key and returns it: 1 for a key
// counted for the first time, or again after its window ended. The window
// starts at the first increment and lasts window (which must be positive);
// later increments do not extend it (see Store.Increment). An error is a
// failure of the store — ErrUnavailable (wrapped) while it is left alone —
// or an invalid key.
func (c *Counter) Increment(ctx context.Context, key string, window time.Duration) (int64, error) {
	switch {
	case key == "":
		err := fmt.Errorf("cache: an empty key in the counter %q", c.namespace)
		c.mon.misuse(ctx, c.stats, c.namespace, "increment", err)
		return 0, err
	case len(key) > MaxKeyLen:
		err := fmt.Errorf("cache: a key of %d bytes in the counter %q; keys are at most %d bytes", len(key), c.namespace, MaxKeyLen)
		c.mon.misuse(ctx, c.stats, c.namespace, "increment", err)
		return 0, err
	case window <= 0:
		err := fmt.Errorf("cache: the counter %q was given a window of %s; every count expires", c.namespace, window)
		c.mon.misuse(ctx, c.stats, c.namespace, "increment", err)
		return 0, err
	}
	if !c.mon.usable() {
		c.stats.errors.Add(1)
		return 0, fmt.Errorf("cache: increment in %q: %w", c.namespace, ErrUnavailable)
	}
	n, err := c.store.Increment(ctx, c.prefix+key, window)
	if errors.Is(err, ErrNotACounter) {
		c.mon.misuse(ctx, c.stats, c.namespace, "increment", err)
		return 0, fmt.Errorf("cache: increment in %q: %w", c.namespace, err)
	}
	if err != nil {
		c.mon.storeFailed(ctx, c.stats, c.namespace, "increment", err)
		return 0, fmt.Errorf("cache: increment in %q: %w", c.namespace, err)
	}
	c.mon.storeWorked(ctx)
	return n, nil
}
