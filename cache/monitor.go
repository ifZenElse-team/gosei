package cache

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Stats are the counters of one namespace since the store was created.
type Stats struct {
	Namespace string
	// Hits are lookups of Get and GetOrLoad answered from the store; a
	// remembered absence (WithNotFound) answered by GetOrLoad counts as a
	// hit.
	Hits uint64
	// Misses are lookups that found nothing usable.
	Misses uint64
	// Loads are calls of the load function of GetOrLoad: concurrent callers
	// sharing one call count once.
	Loads uint64
	// LoadErrors are loads that returned an error that was not cached.
	LoadErrors uint64
	// Errors are failures of the store, operations skipped while it was
	// considered down, and values that did not encode or decode.
	Errors uint64
}

type counters struct {
	hits, misses, loads, loadErrors, errors atomic.Uint64
}

func (c *counters) snapshot(ns string) Stats {
	return Stats{
		Namespace:  ns,
		Hits:       c.hits.Load(),
		Misses:     c.misses.Load(),
		Loads:      c.loads.Load(),
		LoadErrors: c.loadErrors.Load(),
		Errors:     c.errors.Load(),
	}
}

// Timings of a Monitor.
const (
	// RetryAfter is how long views leave a store alone after it failed.
	RetryAfter = time.Second
	// LogInterval is the shortest time between two records about the same
	// kind of failure.
	LogInterval = time.Minute
)

// Monitor keeps the statistics of the views of one store, logs its failures
// without flooding the log, and tells the views when to leave the store
// alone. A Store implementation that is a module creates one with
// NewMonitor, gives it the application logger in Init and returns it from
// Monitor (see Monitored). The views do the rest.
//
// What it logs, through the application logger:
//
//   - cache.unavailable (warn), when an operation of the store fails while
//     it was working, then at most once a LogInterval while it keeps
//     failing — or keeps failing and working again —, with the failures
//     since the last record;
//   - cache.available (info), when it works again after a
//     cache.unavailable, with the failures and how long it was down;
//   - cache.failed (warn), for a value that does not encode or decode, or a
//     key that is invalid, at most once a LogInterval per namespace and
//     kind, with the number of records left out.
//
// After a failure the views skip the store for RetryAfter — GetOrLoad goes
// to the source at once instead of waiting for a timeout — and then try it
// again. Delete is never skipped. A failure caused by the caller's context
// ending is not a failure of the store.
type Monitor struct {
	log atomic.Pointer[slog.Logger]
	now func() time.Time

	retryAt atomic.Int64 // unix nanoseconds; 0 while the store works

	mu         sync.Mutex
	namespaces map[string]*counters
	down       bool
	downSince  time.Time
	announced  bool // cache.unavailable was logged since the store went down
	failures   int  // since the last record
	total      int  // since the store went down
	lastLog    time.Time
	misuses    map[string]*limit
}

type limit struct {
	last       time.Time
	suppressed int
}

// NewMonitor returns a monitor that logs nothing until SetLogger.
func NewMonitor() *Monitor {
	m := &Monitor{now: time.Now, namespaces: map[string]*counters{}, misuses: map[string]*limit{}}
	m.log.Store(slog.New(slog.DiscardHandler))
	return m
}

// SetLogger sets the logger of the records above: the application logger,
// given to the store in Init.
func (m *Monitor) SetLogger(log *slog.Logger) {
	if log != nil {
		m.log.Store(log)
	}
}

// Stats returns the statistics of every namespace that has a view, sorted
// by namespace.
func (m *Monitor) Stats() []Stats {
	m.mu.Lock()
	out := make([]Stats, 0, len(m.namespaces))
	for ns, c := range m.namespaces {
		out = append(out, c.snapshot(ns))
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b Stats) int { return cmp.Compare(a.Namespace, b.Namespace) })
	return out
}

// Available reports whether the store is considered working: false from a
// failure until an operation succeeds again.
func (m *Monitor) Available() bool {
	return m.retryAt.Load() == 0
}

func (m *Monitor) counters(ns string) *counters {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.namespaces[ns]
	if !ok {
		c = &counters{}
		m.namespaces[ns] = c
	}
	return c
}

// usable reports whether views should use the store now: it works, or it
// failed more than RetryAfter ago and is to be tried again.
func (m *Monitor) usable() bool {
	at := m.retryAt.Load()
	return at == 0 || m.now().UnixNano() >= at
}

func (m *Monitor) storeFailed(ctx context.Context, c *counters, ns, op string, err error) {
	if ctx.Err() != nil {
		return // the caller gave up; the store did not fail
	}
	c.errors.Add(1)
	now := m.now()

	m.mu.Lock()
	m.retryAt.Store(now.Add(RetryAfter).UnixNano())
	m.failures++
	m.total++
	if !m.down {
		m.down, m.downSince, m.announced = true, now, false
	}
	// At most one record a LogInterval, also when the store keeps going
	// down and up.
	if now.Sub(m.lastLog) < LogInterval {
		m.mu.Unlock()
		return
	}
	failures := m.failures
	m.failures, m.lastLog, m.announced = 0, now, true
	m.mu.Unlock()

	m.log.Load().WarnContext(ctx, "cache.unavailable",
		"namespace", ns, "op", op, "failures", failures, "error", err.Error())
}

func (m *Monitor) storeWorked(ctx context.Context) {
	if m.retryAt.Load() == 0 {
		return
	}
	now := m.now()
	m.mu.Lock()
	// A call that started before the failure may succeed after it; only a
	// success once the store is tried again counts.
	if !m.down || now.UnixNano() < m.retryAt.Load() {
		m.mu.Unlock()
		return
	}
	total, since, announced := m.total, m.downSince, m.announced
	m.down, m.failures, m.total = false, 0, 0
	m.retryAt.Store(0)
	m.mu.Unlock()

	if announced {
		m.log.Load().InfoContext(ctx, "cache.available",
			"failures", total, "down_ms", now.Sub(since).Milliseconds())
	}
}

// misuse records a failure that is not the store's: a value that does not
// encode or decode, an invalid key.
func (m *Monitor) misuse(ctx context.Context, c *counters, ns, kind string, err error) {
	c.errors.Add(1)
	now := m.now()
	key := ns + "\x00" + kind

	m.mu.Lock()
	l, ok := m.misuses[key]
	if !ok {
		l = &limit{}
		m.misuses[key] = l
	}
	if ok && now.Sub(l.last) < LogInterval {
		l.suppressed++
		m.mu.Unlock()
		return
	}
	suppressed := l.suppressed
	l.last, l.suppressed = now, 0
	m.mu.Unlock()

	m.log.Load().WarnContext(ctx, "cache.failed",
		"namespace", ns, "op", kind, "suppressed", suppressed, "error", err.Error())
}
