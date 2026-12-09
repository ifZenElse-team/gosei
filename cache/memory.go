package cache

import (
	"container/list"
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/ifzenelse-team/gosei"
)

// MemoryConfig is the configuration of Memory. Embed it as the section
// Cache of the application config (CACHE__MAX_ENTRIES, CACHE__MAX_BYTES).
// The zero value is usable: every field left at zero takes its default.
type MemoryConfig struct {
	MaxEntries int   `default:"100000" doc:"entries held at most; the least recently used go first"`
	MaxBytes   int64 `default:"67108864" doc:"bytes held at most, keys and values plus about 100 bytes per entry; the least recently used go first"`
}

// Defaults of MemoryConfig.
const (
	DefaultMaxEntries = 100_000
	DefaultMaxBytes   = 64 << 20
)

// entryOverhead approximates what an entry costs beyond its key and value:
// the list element, the map slot, the expiry.
const entryOverhead = 100

// Memory is the in-memory Store: bounded by entries and by bytes, the least
// recently used entries evicted first, every entry dropped when its time to
// live is over. It is safe for concurrent use and starts no goroutine: an
// expired entry is removed when it is read or when it is the least recently
// used.
//
// Every process has its own Memory. With several instances of the
// application, a Delete in one instance does not reach the others: there,
// the entry stays until it expires. Use it for one instance, or for values
// that may be stale for their time to live; use the Redis store of
// github.com/ifzenelse-team/gosei/cache/redis when a deletion must reach
// every instance.
//
// Memory is a gosei module named "cache": registered with app.Use, it logs
// through the application logger. Not registered — in a unit test — it
// works the same and logs nothing. It is also the store of tests (see
// package cachetest).
type Memory struct {
	maxEntries int
	maxBytes   int64
	now        func() time.Time
	mon        *Monitor

	mu    sync.Mutex
	items map[string]*list.Element
	lru   list.List // front: most recently used
	bytes int64
}

type memEntry struct {
	key     string
	value   []byte
	expires time.Time
	size    int64
}

// MemoryOption configures Memory.
type MemoryOption func(*Memory)

// WithClock replaces time.Now as the clock of the time to live, so that a
// test moves time on instead of sleeping (cachetest.Clock).
func WithClock(now func() time.Time) MemoryOption {
	return func(m *Memory) { m.now = now }
}

// NewMemory returns an in-memory store.
func NewMemory(cfg MemoryConfig, opts ...MemoryOption) *Memory {
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = DefaultMaxEntries
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxBytes
	}
	m := &Memory{
		maxEntries: cfg.MaxEntries,
		maxBytes:   cfg.MaxBytes,
		now:        time.Now,
		items:      map[string]*list.Element{},
	}
	for _, opt := range opts {
		opt(m)
	}
	m.mon = NewMonitor()
	m.mon.now = m.now
	return m
}

// Name implements gosei.Module.
func (m *Memory) Name() string { return "cache" }

// Init takes the application logger.
func (m *Memory) Init(app *gosei.App) error {
	m.mon.SetLogger(app.Logger())
	return nil
}

// Monitor implements Monitored.
func (m *Memory) Monitor() *Monitor { return m.mon }

// Len returns the number of entries held, expired ones not yet removed
// included.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	el, ok := m.items[key]
	if !ok {
		return nil, false, nil
	}
	e := el.Value.(*memEntry)
	if !m.now().Before(e.expires) {
		m.remove(el)
		return nil, false, nil
	}
	m.lru.MoveToFront(el)
	return append([]byte{}, e.value...), true, nil
}

// GetMany implements Store.
func (m *Memory) GetMany(_ context.Context, keys []string) (map[string][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	values := make(map[string][]byte, len(keys))
	for _, key := range keys {
		el, ok := m.items[key]
		if !ok {
			continue
		}
		e := el.Value.(*memEntry)
		if !m.now().Before(e.expires) {
			m.remove(el)
			continue
		}
		m.lru.MoveToFront(el)
		values[key] = append([]byte{}, e.value...)
	}
	return values, nil
}

// Set implements Store. A value too large to be held at all — more than
// MaxBytes with its key — is not held, and what key held before is removed.
func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	e := &memEntry{
		key:     key,
		value:   append([]byte{}, value...),
		expires: m.now().Add(ttl),
		size:    int64(len(key)+len(value)) + entryOverhead,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.items[key]; ok {
		m.remove(el)
	}
	if e.size > m.maxBytes || ttl <= 0 {
		return nil
	}
	m.items[key] = m.lru.PushFront(e)
	m.bytes += e.size
	for len(m.items) > m.maxEntries || m.bytes > m.maxBytes {
		m.remove(m.lru.Back())
	}
	return nil
}

// Increment implements Store. The count is held as its decimal digits, the
// form in which the Redis store holds it.
func (m *Memory) Increment(_ context.Context, key string, ttl time.Duration) (int64, error) {
	if ttl <= 0 {
		return 0, fmt.Errorf("cache: Increment with a time to live of %s; every counter expires", ttl)
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.items[key]; ok {
		e := el.Value.(*memEntry)
		if now.Before(e.expires) {
			n, err := strconv.ParseInt(string(e.value), 10, 64)
			if err != nil {
				return 0, ErrNotACounter
			}
			n++
			value := strconv.AppendInt(nil, n, 10)
			size := int64(len(key)+len(value)) + entryOverhead
			m.bytes += size - e.size
			e.value, e.size = value, size
			m.lru.MoveToFront(el)
			for m.bytes > m.maxBytes && m.lru.Len() > 1 {
				m.remove(m.lru.Back())
			}
			return n, nil
		}
		m.remove(el)
	}
	e := &memEntry{key: key, value: []byte("1"), expires: now.Add(ttl)}
	e.size = int64(len(key)+len(e.value)) + entryOverhead
	if e.size > m.maxBytes {
		return 1, nil // counted, but too large to be held
	}
	m.items[key] = m.lru.PushFront(e)
	m.bytes += e.size
	for len(m.items) > m.maxEntries || m.bytes > m.maxBytes {
		m.remove(m.lru.Back())
	}
	return 1, nil
}

// Delete implements Store.
func (m *Memory) Delete(_ context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		if el, ok := m.items[key]; ok {
			m.remove(el)
		}
	}
	return nil
}

func (m *Memory) remove(el *list.Element) {
	e := m.lru.Remove(el).(*memEntry)
	delete(m.items, e.key)
	m.bytes -= e.size
}
