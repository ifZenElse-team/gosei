package cachetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/cache"
)

// Harness is a fresh store for one test of RunStoreTests.
type Harness struct {
	// Store holds nothing yet and is not shared with another test.
	Store cache.Store
	// Wait lets d pass for the store: it moves a Clock on, or sleeps for a
	// store that keeps time itself.
	Wait func(d time.Duration)
}

// ttl is the time to live of the entries of the suite: short enough to
// sleep through with a real store, long enough to outlast a slow call.
const ttl = 400 * time.Millisecond

// RunStoreTests runs the behaviour every Store must have, and that a Cache
// built on it must have, as subtests of t. open is called once per subtest.
// The suite is the same for the in-memory store and the Redis store; run it
// for another implementation the same way:
//
//	func TestStore(t *testing.T) {
//		cachetest.RunStoreTests(t, func(t *testing.T) cachetest.Harness {
//			return cachetest.Harness{Store: newStore(t), Wait: time.Sleep}
//		})
//	}
func RunStoreTests(t *testing.T, open func(t *testing.T) Harness) {
	t.Helper()
	for _, tc := range []struct {
		name string
		fn   func(t *testing.T, h Harness)
	}{
		{"StoreMissingKey", storeMissingKey},
		{"StoreRoundTrip", storeRoundTrip},
		{"StoreOverwrite", storeOverwrite},
		{"StoreDelete", storeDelete},
		{"StoreExpiry", storeExpiry},
		{"StoreCopies", storeCopies},
		{"StoreConcurrent", storeConcurrent},
		{"StoreGetMany", storeGetMany},
		{"StoreIncrement", storeIncrement},
		{"StoreIncrementExpiry", storeIncrementExpiry},
		{"StoreIncrementConcurrent", storeIncrementConcurrent},
		{"StoreIncrementNotACounter", storeIncrementNotACounter},
		{"CounterNamespaces", counterNamespaces},
		{"TypedRoundTrip", typedRoundTrip},
		{"TypedZeroAndAbsent", typedZeroAndAbsent},
		{"TypedNamespaces", typedNamespaces},
		{"TypedTTL", typedTTL},
		{"TypedCopies", typedCopies},
		{"LoadOnceForConcurrentCallers", loadOnce},
		{"LoadErrorNotCached", loadErrorNotCached},
		{"LoadNotFoundCached", loadNotFoundCached},
		{"LoadSharedWhenOneCallerGivesUp", loadSharedWhenOneGivesUp},
		{"LoadCancelledWhenEveryCallerGivesUp", loadCancelledWhenAllGiveUp},
		{"DeleteDuringLoad", deleteDuringLoad},
		{"DeleteInvalidates", deleteInvalidates},
		{"LoadManyLoadsWhatIsMissing", loadManyMissing},
		{"LoadManyNotFoundCached", loadManyNotFound},
		{"LoadManyZeroIsAValue", loadManyZero},
		{"LoadManyError", loadManyError},
		{"LoadManyJoinsLoadsInFlight", loadManyJoins},
		{"LoadManyJoinedByConcurrentCallers", loadManyJoined},
		{"LoadManyCancelledWhenEveryCallerGivesUp", loadManyCancelled},
		{"DeleteDuringLoadMany", deleteDuringLoadMany},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, open(t)) })
	}
}

func storeMissingKey(t *testing.T, h Harness) {
	v, ok, err := h.Store.Get(t.Context(), "missing")
	if err != nil || ok || v != nil {
		t.Fatalf("Get of a missing key = %q, %v, %v; want nil, false, nil", v, ok, err)
	}
}

func storeRoundTrip(t *testing.T, h Harness) {
	ctx := t.Context()
	values := map[string][]byte{
		"text":   []byte(`{"a":1}`),
		"binary": {0, 1, 2, 255, '\n', ':'},
		"empty":  {},
		"a:b c/": []byte("key with separators"),
	}
	for k, v := range values {
		if err := h.Store.Set(ctx, k, v, ttl); err != nil {
			t.Fatalf("Set(%q): %v", k, err)
		}
	}
	for k, want := range values {
		got, ok, err := h.Store.Get(ctx, k)
		if err != nil || !ok || !bytes.Equal(got, want) {
			t.Errorf("Get(%q) = %q, %v, %v; want %q, true, nil", k, got, ok, err, want)
		}
	}
}

func storeOverwrite(t *testing.T, h Harness) {
	ctx := t.Context()
	mustSet(t, h.Store, "k", "one")
	mustSet(t, h.Store, "k", "two")
	got, ok, err := h.Store.Get(ctx, "k")
	if err != nil || !ok || string(got) != "two" {
		t.Fatalf("Get after two Sets = %q, %v, %v; want two", got, ok, err)
	}
}

func storeDelete(t *testing.T, h Harness) {
	ctx := t.Context()
	mustSet(t, h.Store, "a", "1")
	mustSet(t, h.Store, "b", "2")
	mustSet(t, h.Store, "c", "3")
	if err := h.Store.Delete(ctx, "a", "b", "never-set"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := h.Store.Delete(ctx); err != nil {
		t.Fatalf("Delete of no keys: %v", err)
	}
	for k, want := range map[string]bool{"a": false, "b": false, "c": true} {
		if _, ok, err := h.Store.Get(ctx, k); err != nil || ok != want {
			t.Errorf("Get(%q) after Delete: ok=%v err=%v; want ok=%v", k, ok, err, want)
		}
	}
}

func storeExpiry(t *testing.T, h Harness) {
	ctx := t.Context()
	mustSet(t, h.Store, "k", "v")
	h.Wait(ttl / 2)
	if _, ok, err := h.Store.Get(ctx, "k"); err != nil || !ok {
		t.Fatalf("Get before the time to live is over: ok=%v err=%v", ok, err)
	}
	h.Wait(ttl/2 + ttl/4)
	if v, ok, err := h.Store.Get(ctx, "k"); err != nil || ok {
		t.Fatalf("Get after the time to live = %q, %v, %v; want nothing", v, ok, err)
	}
}

func storeCopies(t *testing.T, h Harness) {
	ctx := t.Context()
	in := []byte("value")
	if err := h.Store.Set(ctx, "k", in, ttl); err != nil {
		t.Fatal(err)
	}
	in[0] = 'X'
	out, _, _ := h.Store.Get(ctx, "k")
	if string(out) != "value" {
		t.Fatalf("the store kept the slice given to Set: %q", out)
	}
	out[0] = 'Y'
	again, _, _ := h.Store.Get(ctx, "k")
	if string(again) != "value" {
		t.Fatalf("the store returned its own slice from Get: %q", again)
	}
}

func storeConcurrent(t *testing.T, h Harness) {
	ctx := t.Context()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for j := range 20 {
				k := fmt.Sprintf("k%d", j%5)
				if err := h.Store.Set(ctx, k, []byte(fmt.Sprint(i)), ttl); err != nil {
					t.Error(err)
					return
				}
				if _, _, err := h.Store.Get(ctx, k); err != nil {
					t.Error(err)
					return
				}
				if j%7 == 0 {
					if err := h.Store.Delete(ctx, k); err != nil {
						t.Error(err)
						return
					}
				}
			}
		})
	}
	wg.Wait()
}

type item struct {
	ID     int               `json:"id"`
	Name   string            `json:"name"`
	Tags   []string          `json:"tags"`
	Attrs  map[string]string `json:"attrs"`
	Parent *item             `json:"parent,omitempty"`
}

func typedRoundTrip(t *testing.T, h Harness) {
	ctx := t.Context()
	items := cache.Of[item](h.Store, "items", time.Minute)
	want := item{ID: 7, Name: "lamp", Tags: []string{"a", "b"}, Attrs: map[string]string{"k": "v"}, Parent: &item{ID: 1}}
	if err := items.Set(ctx, "7", want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := items.Get(ctx, "7")
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("Get = %+v, %v, %v; want %+v", got, ok, err, want)
	}

	lists := cache.Of[[]int](h.Store, "lists", time.Minute)
	if err := lists.Set(ctx, "l", []int{3, 1, 2}); err != nil {
		t.Fatal(err)
	}
	gotList, ok, err := lists.Get(ctx, "l")
	if err != nil || !ok || !reflect.DeepEqual(gotList, []int{3, 1, 2}) {
		t.Fatalf("Get of a slice = %v, %v, %v", gotList, ok, err)
	}
}

func typedZeroAndAbsent(t *testing.T, h Harness) {
	ctx := t.Context()
	counts := cache.Of[int](h.Store, "counts", time.Minute)
	if v, ok, err := counts.Get(ctx, "absent"); err != nil || ok || v != 0 {
		t.Fatalf("Get of an absent key = %v, %v, %v; want 0, false, nil", v, ok, err)
	}
	if err := counts.Set(ctx, "zero", 0); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := counts.Get(ctx, "zero"); err != nil || !ok || v != 0 {
		t.Fatalf("Get of a stored zero = %v, %v, %v; want 0, true, nil", v, ok, err)
	}

	names := cache.Of[[]string](h.Store, "names", time.Minute)
	if err := names.Set(ctx, "none", nil); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := names.Get(ctx, "none"); err != nil || !ok || v != nil {
		t.Fatalf("Get of a stored nil slice = %v, %v, %v; want nil, true, nil", v, ok, err)
	}
	loads := 0
	v, err := counts.GetOrLoad(ctx, "zero", func(context.Context) (int, error) { loads++; return 5, nil })
	if err != nil || v != 0 || loads != 0 {
		t.Fatalf("GetOrLoad of a stored zero = %v, %v with %d loads; want 0 from the cache", v, err, loads)
	}
}

func typedNamespaces(t *testing.T, h Harness) {
	ctx := t.Context()
	a := cache.Of[string](h.Store, "a", time.Minute)
	b := cache.Of[string](h.Store, "b", time.Minute)
	ab := cache.Of[string](h.Store, "a.b", time.Minute)
	mustDo(t, a.Set(ctx, "b:k", "from a"))
	mustDo(t, b.Set(ctx, "k", "from b"))
	mustDo(t, ab.Set(ctx, "k", "from a.b"))
	for _, tc := range []struct {
		c    *cache.Cache[string]
		key  string
		want string
	}{{a, "b:k", "from a"}, {b, "k", "from b"}, {ab, "k", "from a.b"}} {
		got, ok, err := tc.c.Get(ctx, tc.key)
		if err != nil || !ok || got != tc.want {
			t.Errorf("%s: Get(%q) = %q, %v, %v; want %q", tc.c.Namespace(), tc.key, got, ok, err, tc.want)
		}
	}
	if _, ok, _ := a.Get(ctx, "k"); ok {
		t.Error(`namespace "a" sees the key of another namespace`)
	}
	mustDo(t, b.Delete(ctx, "k"))
	if got, ok, _ := ab.Get(ctx, "k"); !ok || got != "from a.b" {
		t.Error("Delete in one namespace removed the key of another")
	}
}

func typedTTL(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[string](h.Store, "ttl", ttl)
	mustDo(t, c.Set(ctx, "k", "v"))
	// The jitter takes up to a tenth off the time to live, never more.
	h.Wait(ttl * 8 / 10)
	if _, ok, err := c.Get(ctx, "k"); err != nil || !ok {
		t.Fatalf("Get at 80%% of the time to live: ok=%v err=%v", ok, err)
	}
	h.Wait(ttl * 4 / 10)
	if _, ok, err := c.Get(ctx, "k"); err != nil || ok {
		t.Fatalf("Get at 120%% of the time to live: ok=%v err=%v; want gone", ok, err)
	}
}

func typedCopies(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[item](h.Store, "copies", time.Minute)
	got, err := c.GetOrLoad(ctx, "k", func(context.Context) (item, error) {
		return item{Tags: []string{"a"}, Attrs: map[string]string{"k": "v"}}, nil
	})
	mustDo(t, err)
	got.Tags[0], got.Attrs["k"] = "changed", "changed"
	again, ok, err := c.Get(ctx, "k")
	if err != nil || !ok || again.Tags[0] != "a" || again.Attrs["k"] != "v" {
		t.Fatalf("changing a returned value changed the cache: %+v", again)
	}
	again.Tags[0] = "changed"
	third, _, _ := c.Get(ctx, "k")
	if third.Tags[0] != "a" {
		t.Fatalf("two Gets share a slice: %+v", third)
	}
}

func loadOnce(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[[]int](h.Store, "once", time.Minute)
	release := make(chan struct{})
	var mu sync.Mutex
	loads := 0
	load := func(context.Context) ([]int, error) {
		mu.Lock()
		loads++
		mu.Unlock()
		<-release
		return []int{1, 2, 3}, nil
	}
	const callers = 50
	results := make([][]int, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			v, err := c.GetOrLoad(ctx, "k", load)
			if err != nil {
				t.Error(err)
			}
			results[i] = v
		})
	}
	waitFor(t, func() bool { return c.Stats().Misses == callers }) // every caller is past its lookup
	time.Sleep(10 * time.Millisecond)                              // and has joined the load
	close(release)
	wg.Wait()
	if loads != 1 {
		t.Fatalf("%d concurrent callers ran %d loads; want 1", callers, loads)
	}
	if s := c.Stats(); s.Loads != 1 {
		t.Fatalf("Stats().Loads = %d; want 1", s.Loads)
	}
	results[0][0] = 99
	for i, r := range results[1:] {
		if !reflect.DeepEqual(r, []int{1, 2, 3}) {
			t.Fatalf("caller %d got %v: callers share the value", i+1, r)
		}
	}
}

var errSource = errors.New("the source failed")

func loadErrorNotCached(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "errors", time.Minute)
	loads := 0
	load := func(context.Context) (int, error) { loads++; return 0, errSource }
	for range 2 {
		if _, err := c.GetOrLoad(ctx, "k", load); !errors.Is(err, errSource) {
			t.Fatalf("GetOrLoad = %v; want the error of load", err)
		}
	}
	if loads != 2 {
		t.Fatalf("loads = %d; a load error must not be cached", loads)
	}
	if s := c.Stats(); s.LoadErrors != 2 || s.Hits != 0 {
		t.Fatalf("Stats = %+v; want 2 load errors, no hit", s)
	}
}

var errNotFound = errors.New("not found")

func loadNotFoundCached(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "notfound", time.Minute, cache.WithNotFound(errNotFound, ttl))
	loads := 0
	load := func(context.Context) (int, error) { loads++; return 0, fmt.Errorf("segment 9: %w", errNotFound) }
	for range 3 {
		if _, err := c.GetOrLoad(ctx, "9", load); !errors.Is(err, errNotFound) {
			t.Fatalf("GetOrLoad = %v; want the not-found error", err)
		}
	}
	if loads != 1 {
		t.Fatalf("loads = %d; the absence must be cached", loads)
	}
	if _, ok, err := c.Get(ctx, "9"); ok || err != nil {
		t.Fatalf("Get of a remembered absence: ok=%v err=%v; want a miss", ok, err)
	}
	h.Wait(ttl + ttl/4)
	if _, err := c.GetOrLoad(ctx, "9", load); !errors.Is(err, errNotFound) || loads != 2 {
		t.Fatalf("after its time to live, loads = %d, err = %v; want a new load", loads, err)
	}
	if _, err := c.GetOrLoad(ctx, "other", func(context.Context) (int, error) { return 0, errSource }); !errors.Is(err, errSource) {
		t.Fatal(err)
	}
	if _, err := c.GetOrLoad(ctx, "other", func(context.Context) (int, error) { return 4, nil }); err != nil {
		t.Fatalf("another error was cached as not found: %v", err)
	}
}

func loadSharedWhenOneGivesUp(t *testing.T, h Harness) {
	c := cache.Of[string](h.Store, "giveup", time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var loadErr error
	load := func(ctx context.Context) (string, error) {
		once.Do(func() { close(started) })
		<-release
		loadErr = ctx.Err()
		return "value", nil
	}
	first, cancel := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, err := c.GetOrLoad(first, "k", load)
		firstErr <- err
	}()
	<-started
	second := make(chan string, 1)
	go func() {
		v, err := c.GetOrLoad(context.Background(), "k", load)
		if err != nil {
			t.Error(err)
		}
		second <- v
	}()
	waitFor(t, func() bool { return c.Stats().Misses == 2 }) // the second caller is past its lookup
	time.Sleep(10 * time.Millisecond)                        // and has joined the load
	cancel()
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up got %v; want context.Canceled", err)
	}
	close(release)
	if v := <-second; v != "value" {
		t.Fatalf("the caller still waiting got %q", v)
	}
	if loadErr != nil {
		t.Fatalf("the shared load was cancelled with the first caller: %v", loadErr)
	}
	if s := c.Stats(); s.Loads != 1 {
		t.Fatalf("loads = %d; want 1", s.Loads)
	}
}

func loadCancelledWhenAllGiveUp(t *testing.T, h Harness) {
	c := cache.Of[string](h.Store, "allgone", time.Minute)
	started := make(chan struct{})
	cancelled := make(chan error, 1)
	load := func(ctx context.Context) (string, error) {
		close(started)
		<-ctx.Done()
		cancelled <- ctx.Err()
		return "", ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.GetOrLoad(ctx, "k", load)
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("GetOrLoad = %v; want context.Canceled", err)
	}
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("load saw %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the load was not cancelled when its only caller gave up")
	}
	// A new caller starts a new load.
	v, err := c.GetOrLoad(t.Context(), "k", func(context.Context) (string, error) { return "fresh", nil })
	if err != nil || v != "fresh" {
		t.Fatalf("GetOrLoad after an abandoned load = %q, %v", v, err)
	}
}

func deleteDuringLoad(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[string](h.Store, "race", time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	got := make(chan string, 1)
	go func() {
		v, err := c.GetOrLoad(ctx, "k", func(context.Context) (string, error) {
			close(started)
			<-release
			return "read before the write", nil
		})
		if err != nil {
			t.Error(err)
		}
		got <- v
	}()
	<-started
	// The source changes and the key is deleted while the load runs.
	mustDo(t, c.Delete(ctx, "k"))
	close(release)
	<-got
	if v, ok, err := c.Get(ctx, "k"); err != nil || ok {
		t.Fatalf("a load that ran across a Delete stored %q", v)
	}
}

func deleteInvalidates(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "invalidate", time.Minute)
	value := 1
	load := func(context.Context) (int, error) { return value, nil }
	if v, _ := c.GetOrLoad(ctx, "k", load); v != 1 {
		t.Fatalf("first load = %d", v)
	}
	value = 2
	if v, _ := c.GetOrLoad(ctx, "k", load); v != 1 {
		t.Fatalf("before Delete = %d; want the cached 1", v)
	}
	mustDo(t, c.Delete(ctx, "k"))
	if v, _ := c.GetOrLoad(ctx, "k", load); v != 2 {
		t.Fatalf("after Delete = %d; want the new 2", v)
	}
}

// waitFor waits up to 5 seconds for cond.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(time.Millisecond)
	}
}

func mustSet(t *testing.T, s cache.Store, key, value string) {
	t.Helper()
	if err := s.Set(t.Context(), key, []byte(value), ttl); err != nil {
		t.Fatalf("Set(%q): %v", key, err)
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
