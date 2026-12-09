package cache_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/cache/cachetest"
)

func TestMemoryStore(t *testing.T) {
	cachetest.RunStoreTests(t, func(t *testing.T) cachetest.Harness {
		store, clock := cachetest.New()
		return cachetest.Harness{Store: store, Wait: clock.Advance}
	})
}

func TestOfRefusesMistakes(t *testing.T) {
	store, _ := cachetest.New()
	for name, fn := range map[string]func(){
		"nil store":        func() { cache.Of[int](nil, "a", time.Minute) },
		"empty namespace":  func() { cache.Of[int](store, "", time.Minute) },
		"upper case":       func() { cache.Of[int](store, "Orders", time.Minute) },
		"colon":            func() { cache.Of[int](store, "a:b", time.Minute) },
		"leading digit":    func() { cache.Of[int](store, "1a", time.Minute) },
		"too long":         func() { cache.Of[int](store, strings.Repeat("a", 65), time.Minute) },
		"no ttl":           func() { cache.Of[int](store, "a", 0) },
		"negative ttl":     func() { cache.Of[int](store, "a", -time.Second) },
		"not found no ttl": func() { cache.Of[int](store, "a", time.Minute, cache.WithNotFound(errors.New("x"), 0)) },
		"not found no err": func() { cache.Of[int](store, "a", time.Minute, cache.WithNotFound(nil, time.Second)) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("Of did not panic")
				}
			}()
			fn()
		})
	}
	cache.Of[int](store, "orders.v2_counts-x", time.Minute) // valid
}

func TestInvalidKeys(t *testing.T) {
	ctx := t.Context()
	store, _ := cachetest.New()
	c := cache.Of[int](store, "keys", time.Minute)
	if _, _, err := c.Get(ctx, ""); err == nil {
		t.Error("Get of an empty key succeeded")
	}
	if err := c.Set(ctx, strings.Repeat("k", cache.MaxKeyLen+1), 1); err == nil {
		t.Error("Set of a too long key succeeded")
	}
	if err := c.Delete(ctx, "ok", ""); err == nil {
		t.Error("Delete with an empty key succeeded")
	}
	v, err := c.GetOrLoad(ctx, "", func(context.Context) (int, error) { return 3, nil })
	if err != nil || v != 3 {
		t.Fatalf("GetOrLoad of an empty key = %v, %v; want the loaded value", v, err)
	}
	if err := c.Set(ctx, strings.Repeat("k", cache.MaxKeyLen), 1); err != nil {
		t.Errorf("Set of a key of MaxKeyLen: %v", err)
	}
}

func TestMemoryEvictsTheLeastRecentlyUsed(t *testing.T) {
	ctx := t.Context()
	m := cache.NewMemory(cache.MemoryConfig{MaxEntries: 3})
	for _, k := range []string{"a", "b", "c"} {
		mustDo(t, m.Set(ctx, k, []byte(k), time.Minute))
	}
	if _, ok, _ := m.Get(ctx, "a"); !ok { // a is now the most recently used
		t.Fatal("a is missing")
	}
	mustDo(t, m.Set(ctx, "d", []byte("d"), time.Minute))
	if m.Len() != 3 {
		t.Fatalf("Len = %d; want the bound, 3", m.Len())
	}
	for k, want := range map[string]bool{"a": true, "b": false, "c": true, "d": true} {
		if _, ok, _ := m.Get(ctx, k); ok != want {
			t.Errorf("%s held: %v; want %v", k, ok, want)
		}
	}
}

func TestMemoryIsBoundedInBytes(t *testing.T) {
	ctx := t.Context()
	// About 100 bytes of overhead per entry: room for three entries of 200.
	m := cache.NewMemory(cache.MemoryConfig{MaxBytes: 1000})
	value := bytes.Repeat([]byte("x"), 199)
	for i := range 10 {
		mustDo(t, m.Set(ctx, fmt.Sprint(i), value, time.Minute))
	}
	if m.Len() != 3 {
		t.Fatalf("Len = %d; want 3 entries of 300 bytes in 1000", m.Len())
	}
	if _, ok, _ := m.Get(ctx, "9"); !ok {
		t.Error("the newest entry was evicted")
	}

	// A value larger than the bound is not held, and replaces what was there.
	mustDo(t, m.Set(ctx, "9", bytes.Repeat([]byte("x"), 2000), time.Minute))
	if _, ok, _ := m.Get(ctx, "9"); ok {
		t.Error("a value larger than MaxBytes is held, or the old value stayed")
	}
}

func TestMemoryRemovesExpiredEntries(t *testing.T) {
	ctx := t.Context()
	store, clock := cachetest.New()
	mustDo(t, store.Set(ctx, "k", []byte("v"), time.Minute))
	clock.Advance(time.Minute)
	if _, ok, _ := store.Get(ctx, "k"); ok {
		t.Fatal("an entry is held at the end of its time to live")
	}
	if store.Len() != 0 {
		t.Fatalf("Len = %d after reading an expired entry; want 0", store.Len())
	}
}

func TestJitterSpreadsExpiry(t *testing.T) {
	ctx := t.Context()
	store, clock := cachetest.New()
	c := cache.Of[int](store, "jitter", 10*time.Minute)
	for i := range 100 {
		mustDo(t, c.Set(ctx, fmt.Sprint(i), i))
	}
	clock.Advance(9 * time.Minute)
	if store.Len() != 100 {
		t.Fatalf("an entry expired before 90%% of its time to live")
	}
	clock.Advance(30 * time.Second)
	held := 0
	for i := range 100 {
		if _, ok, _ := c.Get(ctx, fmt.Sprint(i)); ok {
			held++
		}
	}
	if held == 0 || held == 100 {
		t.Fatalf("%d of 100 entries written together are held at 95%% of the time to live; want some", held)
	}
	clock.Advance(30 * time.Second)
	for i := range 100 {
		if _, ok, _ := c.Get(ctx, fmt.Sprint(i)); ok {
			t.Fatal("an entry outlived its time to live")
		}
	}
}

func TestStoreFailureDegradesToTheSource(t *testing.T) {
	ctx := t.Context()
	c := cache.Of[string](cachetest.Failing(nil), "degrade", time.Minute)
	loads := 0
	for range 3 {
		v, err := c.GetOrLoad(ctx, "k", func(context.Context) (string, error) { loads++; return "from the source", nil })
		if err != nil || v != "from the source" {
			t.Fatalf("GetOrLoad over a failing store = %q, %v; want the value of the source", v, err)
		}
	}
	if loads != 3 {
		t.Fatalf("loads = %d; want one per call", loads)
	}
	if s := c.Stats(); s.Errors == 0 || s.Loads != 3 || s.Hits != 0 {
		t.Fatalf("Stats = %+v", s)
	}
	if _, _, err := c.Get(ctx, "k"); err == nil {
		t.Error("Get over a failing store returned no error")
	}
	if err := c.Delete(ctx, "k"); !errors.Is(err, cachetest.ErrFailing) {
		t.Errorf("Delete over a failing store = %v; want the error of the store", err)
	}
}

// breakable is a Memory that fails while broken and counts the calls it
// gets.
type breakable struct {
	*cache.Memory
	broken atomic.Bool
	calls  atomic.Int64
}

var errDown = errors.New("connection refused")

func (b *breakable) Get(ctx context.Context, key string) ([]byte, bool, error) {
	b.calls.Add(1)
	if b.broken.Load() {
		return nil, false, errDown
	}
	return b.Memory.Get(ctx, key)
}

func (b *breakable) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	b.calls.Add(1)
	if b.broken.Load() {
		return nil, errDown
	}
	return b.Memory.GetMany(ctx, keys)
}

func (b *breakable) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	b.calls.Add(1)
	if b.broken.Load() {
		return errDown
	}
	return b.Memory.Set(ctx, key, value, ttl)
}

func (b *breakable) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	b.calls.Add(1)
	if b.broken.Load() {
		return 0, errDown
	}
	return b.Memory.Increment(ctx, key, ttl)
}

// records collects the log records of an application.
type records struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *records) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

func (r *records) count(msg string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Count(r.buf.String(), `"msg":"`+msg+`"`)
}

func registered(t *testing.T, m interface{ Init(*gosei.App) error }) *records {
	t.Helper()
	rec := &records{}
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(slog.New(slog.NewJSONHandler(rec, nil))))
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestFailuresAreLoggedOnChangeNotPerCall(t *testing.T) {
	ctx := t.Context()
	clock := cachetest.NewClock()
	store := &breakable{Memory: cache.NewMemory(cache.MemoryConfig{}, cache.WithClock(clock.Now))}
	rec := registered(t, store)
	c := cache.Of[int](store, "logs", time.Minute)
	load := func(context.Context) (int, error) { return 1, nil }

	store.broken.Store(true)
	for range 1000 {
		if v, err := c.GetOrLoad(ctx, "k", load); err != nil || v != 1 {
			t.Fatalf("GetOrLoad = %v, %v", v, err)
		}
	}
	if n := rec.count("cache.unavailable"); n != 1 {
		t.Fatalf("%d cache.unavailable records for 1000 failing calls; want 1", n)
	}
	if store.Monitor().Available() {
		t.Error("the monitor reports a failing store as available")
	}
	// The views leave the store alone for RetryAfter: one call failed and
	// the 999 others went to the source at once.
	if n := store.calls.Load(); n != 1 {
		t.Fatalf("the failing store got %d calls within RetryAfter; want 1", n)
	}

	// Still down after RetryAfter: tried again, not logged again.
	clock.Advance(cache.RetryAfter)
	mustLoad(t, c, load)
	if n := store.calls.Load(); n != 2 {
		t.Fatalf("calls after RetryAfter = %d; want the store tried again", n)
	}
	if n := rec.count("cache.unavailable"); n != 1 {
		t.Fatalf("%d cache.unavailable records; want 1 within LogInterval", n)
	}
	// Still down after LogInterval: one more record.
	clock.Advance(cache.LogInterval)
	mustLoad(t, c, load)
	if n := rec.count("cache.unavailable"); n != 2 {
		t.Fatalf("%d cache.unavailable records after LogInterval; want 2", n)
	}

	store.broken.Store(false)
	clock.Advance(cache.RetryAfter)
	mustLoad(t, c, load)
	mustLoad(t, c, load)
	if n := rec.count("cache.available"); n != 1 {
		t.Fatalf("%d cache.available records; want 1", n)
	}
	if !store.Monitor().Available() {
		t.Error("the monitor reports a working store as unavailable")
	}
	if s := c.Stats(); s.Hits != 1 {
		t.Fatalf("Stats = %+v; want the cache used again", s)
	}
}

func TestAFlappingStoreIsLoggedOnceAMinute(t *testing.T) {
	clock := cachetest.NewClock()
	store := &breakable{Memory: cache.NewMemory(cache.MemoryConfig{}, cache.WithClock(clock.Now))}
	rec := registered(t, store)
	c := cache.Of[int](store, "flaps", time.Minute)
	load := func(context.Context) (int, error) { return 1, nil }
	for range 10 { // down and up every two seconds
		store.broken.Store(true)
		mustLoad(t, c, load)
		clock.Advance(cache.RetryAfter)
		store.broken.Store(false)
		mustLoad(t, c, load)
		clock.Advance(cache.RetryAfter)
	}
	if u, a := rec.count("cache.unavailable"), rec.count("cache.available"); u != 1 || a != 1 {
		t.Fatalf("%d cache.unavailable and %d cache.available records in 20 seconds of flapping; want 1 and 1", u, a)
	}
	clock.Advance(cache.LogInterval)
	store.broken.Store(true)
	mustLoad(t, c, load)
	if n := rec.count("cache.unavailable"); n != 2 {
		t.Fatalf("%d cache.unavailable records a LogInterval later; want 2", n)
	}
}

func TestCancelledCallerIsNotAStoreFailure(t *testing.T) {
	clock := cachetest.NewClock()
	store := &breakable{Memory: cache.NewMemory(cache.MemoryConfig{}, cache.WithClock(clock.Now))}
	rec := registered(t, store)
	c := cache.Of[int](store, "cancel", time.Minute)
	store.broken.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.GetOrLoad(ctx, "k", func(context.Context) (int, error) { return 1, nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetOrLoad with a cancelled context = %v", err)
	}
	if rec.count("cache.unavailable") != 0 || !store.Monitor().Available() {
		t.Fatal("a cancelled caller made the store count as down")
	}
}

func TestUndecodableEntryIsAMiss(t *testing.T) {
	ctx := t.Context()
	store, _ := cachetest.New()
	rec := registered(t, store)
	// What an older version of the application stored under the same key.
	mustDo(t, store.Set(ctx, "versions:k", []byte(`{"old":"shape"}`), time.Minute))
	mustDo(t, store.Set(ctx, "versions:j", []byte(`"text"`), time.Minute))
	c := cache.Of[int](store, "versions", time.Minute)
	if _, ok, err := c.Get(ctx, "k"); ok || err != nil {
		t.Fatalf("Get of an undecodable entry: ok=%v err=%v; want a miss", ok, err)
	}
	v, err := c.GetOrLoad(ctx, "j", func(context.Context) (int, error) { return 5, nil })
	if err != nil || v != 5 {
		t.Fatalf("GetOrLoad over an undecodable entry = %v, %v", v, err)
	}
	if v, ok, _ := c.Get(ctx, "j"); !ok || v != 5 {
		t.Fatal("the loaded value did not replace the undecodable entry")
	}
	if n := rec.count("cache.failed"); n != 1 {
		t.Fatalf("%d cache.failed records for two undecodable entries; want 1 per LogInterval", n)
	}
}

func TestUnencodableValue(t *testing.T) {
	ctx := t.Context()
	store, _ := cachetest.New()
	c := cache.Of[func()](store, "funcs", time.Minute)
	if err := c.Set(ctx, "k", func() {}); err == nil {
		t.Fatal("Set of a value that does not encode succeeded")
	}
	v, err := c.GetOrLoad(ctx, "k", func(context.Context) (func(), error) { return func() {}, nil })
	if err != nil || v == nil {
		t.Fatalf("GetOrLoad of a value that does not encode: nil=%t, %v; want the loaded value", v == nil, err)
	}
	if store.Len() != 0 {
		t.Fatal("a value that does not encode was stored")
	}
}

func TestPanicInLoadIsAnError(t *testing.T) {
	store, _ := cachetest.New()
	c := cache.Of[int](store, "panics", time.Minute)
	_, err := c.GetOrLoad(t.Context(), "k", func(context.Context) (int, error) { panic("boom") })
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("GetOrLoad with a panicking load = %v", err)
	}
}

func TestStatsPerNamespace(t *testing.T) {
	ctx := t.Context()
	store, _ := cachetest.New()
	a := cache.Of[int](store, "b-second", time.Minute)
	b := cache.Of[int](store, "a-first", time.Minute)
	load := func(context.Context) (int, error) { return 1, nil }
	mustLoad(t, a, load)
	mustLoad(t, a, load)
	mustLoad(t, b, load)
	if _, _, err := a.Get(ctx, "absent"); err != nil {
		t.Fatal(err)
	}
	if s := a.Stats(); s != (cache.Stats{Namespace: "b-second", Hits: 1, Misses: 2, Loads: 1}) {
		t.Errorf("a.Stats() = %+v", s)
	}
	// A second view of a namespace shares its counters.
	if s := cache.Of[int](store, "b-second", time.Minute).Stats(); s.Hits != 1 {
		t.Errorf("another view of the namespace: %+v", s)
	}
	all := store.Monitor().Stats()
	if len(all) != 2 || all[0].Namespace != "a-first" || all[1].Namespace != "b-second" {
		t.Fatalf("Monitor().Stats() = %+v; want both namespaces, sorted", all)
	}
}

func TestMemoryIsAModule(t *testing.T) {
	var _ gosei.Module = cache.NewMemory(cache.MemoryConfig{})
	var _ gosei.Initializer = cache.NewMemory(cache.MemoryConfig{})
	var _ cache.Monitored = cache.NewMemory(cache.MemoryConfig{})
	if name := cache.NewMemory(cache.MemoryConfig{}).Name(); name != "cache" {
		t.Fatalf("Name = %q", name)
	}
}

func mustLoad(t *testing.T, c *cache.Cache[int], load func(context.Context) (int, error)) {
	t.Helper()
	if _, err := c.GetOrLoad(t.Context(), "k", load); err != nil {
		t.Fatal(err)
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCounterLeavesAFailedStoreAlone(t *testing.T) {
	ctx := t.Context()
	clock := cachetest.NewClock()
	store := &breakable{Memory: cache.NewMemory(cache.MemoryConfig{}, cache.WithClock(clock.Now))}
	rec := registered(t, store)
	hits := cache.CounterOf(store, "hits")

	store.broken.Store(true)
	if _, err := hits.Increment(ctx, "k", time.Minute); !errors.Is(err, errDown) {
		t.Fatalf("Increment of a failing store = %v; want its error", err)
	}
	if _, err := hits.Increment(ctx, "k", time.Minute); !errors.Is(err, cache.ErrUnavailable) {
		t.Fatalf("Increment within RetryAfter = %v; want cache.ErrUnavailable", err)
	}
	if n := store.calls.Load(); n != 1 {
		t.Fatalf("the failing store got %d calls within RetryAfter; want 1", n)
	}
	if rec.count("cache.unavailable") != 1 {
		t.Errorf("the failure was not logged once:\n%s", rec.buf.String())
	}
	if st := store.Monitor().Stats(); len(st) != 1 || st[0].Namespace != "hits" || st[0].Errors != 2 {
		t.Errorf("stats = %+v; want 2 errors in hits", st)
	}

	store.broken.Store(false)
	clock.Advance(cache.RetryAfter)
	if n, err := hits.Increment(ctx, "k", time.Minute); err != nil || n != 1 {
		t.Fatalf("Increment once the store works = %d, %v; want 1", n, err)
	}
	if !store.Monitor().Available() {
		t.Error("the store is not available again")
	}
}

func TestMemoryCountersExpireOnItsClock(t *testing.T) {
	store, clock := cachetest.New()
	ctx := t.Context()
	for range 3 {
		if _, err := store.Increment(ctx, "k", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(time.Minute)
	if n, err := store.Increment(ctx, "k", time.Minute); err != nil || n != 1 {
		t.Fatalf("Increment after the window = %d, %v; want 1", n, err)
	}
	if v, ok, _ := store.Get(ctx, "k"); !ok || string(v) != "1" {
		t.Fatalf("a counter is held as %q, %v; want its decimal digits", v, ok)
	}
}
