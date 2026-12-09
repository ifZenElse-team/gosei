package cachetest

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/cache"
)

// The tests of RunStoreTests for GetMany and GetOrLoadMany.

func storeGetMany(t *testing.T, h Harness) {
	ctx := t.Context()
	mustSet(t, h.Store, "a", "1")
	mustSet(t, h.Store, "empty", "")
	mustSet(t, h.Store, "b", "2")
	got, err := h.Store.GetMany(ctx, []string{"a", "missing", "empty", "b"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{"a": []byte("1"), "empty": {}, "b": []byte("2")}
	if len(got) != len(want) {
		t.Fatalf("GetMany = %q; want %q", got, want)
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || !bytes.Equal(g, v) {
			t.Fatalf("GetMany[%q] = %q, %v; want %q", k, g, ok, v)
		}
	}
	got["a"][0] = 'x'
	if again, _ := h.Store.GetMany(ctx, []string{"a"}); string(again["a"]) != "1" {
		t.Fatalf("a value returned by GetMany is the store's: %q", again["a"])
	}
	if none, err := h.Store.GetMany(ctx, nil); err != nil || len(none) != 0 {
		t.Fatalf("GetMany of no keys = %q, %v", none, err)
	}
}

// loadsOf is a load of GetOrLoadMany that records the keys it is given and
// returns the values it has of them.
type loadsOf struct {
	mu     sync.Mutex
	calls  [][]string
	values map[string]int
}

func (l *loadsOf) load(_ context.Context, missing []string) (map[string]int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, missing)
	out := map[string]int{"never asked": 1}
	for _, k := range missing {
		if v, ok := l.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (l *loadsOf) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

func (l *loadsOf) last() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.calls) == 0 {
		return nil
	}
	return l.calls[len(l.calls)-1]
}

func loadManyMissing(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "many", time.Minute)
	mustDo(t, c.Set(ctx, "1", 10))
	l := &loadsOf{values: map[string]int{"2": 20, "3": 30}}

	got, err := c.GetOrLoadMany(ctx, []string{"1", "2", "4", "3", "2"}, l.load)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"1": 10, "2": 20, "3": 30}; !reflect.DeepEqual(got, want) {
		t.Fatalf("GetOrLoadMany = %v; want %v (a key load leaves out is absent)", got, want)
	}
	if want := [][]string{{"2", "4", "3"}}; !reflect.DeepEqual(l.calls, want) {
		t.Fatalf("load was called with %v; want %v: the missing keys, each once, in order", l.calls, want)
	}
	if s := c.Stats(); s.Hits != 1 || s.Misses != 3 || s.Loads != 1 {
		t.Fatalf("Stats = %+v; want 1 hit, 3 misses, 1 load", s)
	}
	if _, ok, _ := c.Get(ctx, "never asked"); ok {
		t.Fatal("a value for a key load was not given was stored")
	}

	// What was loaded is stored; a key without a value is loaded again.
	got, err = c.GetOrLoadMany(ctx, []string{"3", "2", "4"}, l.load)
	if err != nil || len(got) != 2 || got["2"] != 20 || got["3"] != 30 {
		t.Fatalf("second GetOrLoadMany = %v, %v", got, err)
	}
	if l.count() != 2 || !reflect.DeepEqual(l.last(), []string{"4"}) {
		t.Fatalf("loads %v; want the second with [4] only", l.calls)
	}

	// Every key held: no load. No keys: nothing.
	if _, err := c.GetOrLoadMany(ctx, []string{"1", "2"}, l.load); err != nil || l.count() != 2 {
		t.Fatalf("a load ran although every key was held: %v, %v", l.calls, err)
	}
	if got, err := c.GetOrLoadMany(ctx, nil, l.load); err != nil || len(got) != 0 {
		t.Fatalf("no keys: %v, %v", got, err)
	}

	// Values are copies.
	lists := cache.Of[[]int](h.Store, "many.lists", time.Minute)
	load := func(context.Context, []string) (map[string][]int, error) {
		return map[string][]int{"a": {1}}, nil
	}
	first, _ := lists.GetOrLoadMany(ctx, []string{"a"}, load)
	first["a"][0] = 99
	if second, _ := lists.GetOrLoadMany(ctx, []string{"a"}, load); second["a"][0] != 1 {
		t.Fatalf("two calls share a value: %v", second)
	}
}

func loadManyNotFound(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "many.notfound", time.Minute, cache.WithNotFound(errNotFound, ttl))
	l := &loadsOf{values: map[string]int{"1": 10}}
	for range 2 {
		got, err := c.GetOrLoadMany(ctx, []string{"1", "9"}, l.load)
		if err != nil || !reflect.DeepEqual(got, map[string]int{"1": 10}) {
			t.Fatalf("GetOrLoadMany = %v, %v; want only 1", got, err)
		}
	}
	if l.count() != 1 {
		t.Fatalf("loads %v; the absence of 9 must be remembered", l.calls)
	}
	if _, err := c.GetOrLoad(ctx, "9", func(context.Context) (int, error) { return 9, nil }); !errors.Is(err, errNotFound) {
		t.Fatalf("GetOrLoad of a key remembered absent = %v; want the not-found error", err)
	}
	h.Wait(ttl + ttl/4)
	if _, err := c.GetOrLoadMany(ctx, []string{"9"}, l.load); err != nil || l.count() != 2 {
		t.Fatalf("after its time to live: loads %v, %v; want a new load", l.calls, err)
	}
}

// A load that gives the keys without a row their zero value — the count of
// a list without members — has it stored like any value, without
// WithNotFound: it is the documented way to cache "nothing" that is an
// answer.
func loadManyZero(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "many.zero", ttl)
	loads := 0
	count := func(_ context.Context, missing []string) (map[string]int, error) {
		loads++
		counts := map[string]int{"full": 3} // what a GROUP BY returns
		for _, key := range missing {
			if _, ok := counts[key]; !ok {
				counts[key] = 0
			}
		}
		return counts, nil
	}
	for range 2 {
		got, err := c.GetOrLoadMany(ctx, []string{"full", "empty"}, count)
		if err != nil || !reflect.DeepEqual(got, map[string]int{"full": 3, "empty": 0}) {
			t.Fatalf("GetOrLoadMany = %v, %v; want full 3 and empty 0", got, err)
		}
	}
	if loads != 1 {
		t.Fatalf("%d loads; a zero the load gives must be stored like any value", loads)
	}
	if v, ok, err := c.Get(ctx, "empty"); err != nil || !ok || v != 0 {
		t.Fatalf("Get of the stored zero = %d, %v, %v; want 0, true", v, ok, err)
	}
	h.Wait(ttl + ttl/4)
	if _, err := c.GetOrLoadMany(ctx, []string{"empty"}, count); err != nil || loads != 2 {
		t.Fatalf("after the time to live of the view: %d loads, %v; want a new load", loads, err)
	}
}

func loadManyError(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "many.errors", time.Minute)
	failing := func(context.Context, []string) (map[string]int, error) { return map[string]int{"1": 1}, errSource }
	for range 2 {
		if got, err := c.GetOrLoadMany(ctx, []string{"1", "2"}, failing); !errors.Is(err, errSource) {
			t.Fatalf("GetOrLoadMany = %v, %v; want the error of load", got, err)
		}
	}
	if s := c.Stats(); s.Loads != 2 || s.LoadErrors != 2 {
		t.Fatalf("Stats = %+v; a failed load must not be stored", s)
	}
	panicking := func(context.Context, []string) (map[string]int, error) { panic("boom") }
	if _, err := c.GetOrLoadMany(ctx, []string{"1"}, panicking); err == nil {
		t.Fatal("a panic in load must be returned as an error")
	}
}

func loadManyJoins(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "many.joins", time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	single := make(chan int, 1)
	go func() {
		v, err := c.GetOrLoad(ctx, "1", func(context.Context) (int, error) {
			close(started)
			<-release
			return 10, nil
		})
		if err != nil {
			t.Error(err)
		}
		single <- v
	}()
	<-started

	l := &loadsOf{values: map[string]int{"1": -1, "2": 20}}
	done := make(chan map[string]int, 1)
	go func() {
		got, err := c.GetOrLoadMany(ctx, []string{"1", "2"}, l.load)
		if err != nil {
			t.Error(err)
		}
		done <- got
	}()
	waitFor(t, func() bool { return l.count() == 1 })
	if !reflect.DeepEqual(l.last(), []string{"2"}) {
		t.Fatalf("load got %v; a key being loaded by GetOrLoad must not be loaded again", l.last())
	}
	select {
	case got := <-done:
		t.Fatalf("GetOrLoadMany returned %v before the load it waits for", got)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if got := <-done; !reflect.DeepEqual(got, map[string]int{"1": 10, "2": 20}) {
		t.Fatalf("GetOrLoadMany = %v; want 1 from the load it joined", got)
	}
	<-single
}

func loadManyJoined(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[int](h.Store, "many.joined", time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	loads := 0
	load := func(context.Context, []string) (map[string]int, error) {
		mu.Lock()
		loads++
		mu.Unlock()
		once.Do(func() { close(started) })
		<-release
		return map[string]int{"1": 10}, nil // "2" left out
	}
	first := make(chan map[string]int, 1)
	go func() {
		got, err := c.GetOrLoadMany(ctx, []string{"1", "2"}, load)
		if err != nil {
			t.Error(err)
		}
		first <- got
	}()
	<-started

	const callers = 20
	var wg sync.WaitGroup
	results := make([]map[string]int, callers)
	for i := range callers {
		wg.Go(func() {
			got, err := c.GetOrLoadMany(ctx, []string{"2", "1"}, load)
			if err != nil {
				t.Error(err)
			}
			results[i] = got
		})
	}
	// A GetOrLoad of a key that the batch then leaves out loads it itself.
	alone := make(chan int, 1)
	wg.Go(func() {
		v, err := c.GetOrLoad(ctx, "2", func(context.Context) (int, error) { return 20, nil })
		if err != nil {
			t.Error(err)
		}
		alone <- v
	})
	waitFor(t, func() bool { return c.Stats().Misses == 2+2*callers+1 }) // every caller is past its lookup
	time.Sleep(10 * time.Millisecond)                                    // and has joined the load
	close(release)
	wg.Wait()
	<-first
	mu.Lock()
	defer mu.Unlock()
	if loads != 1 {
		t.Fatalf("%d concurrent callers ran %d loads of the batch; want 1", callers+1, loads)
	}
	for i, r := range results {
		if !reflect.DeepEqual(r, map[string]int{"1": 10}) {
			t.Fatalf("caller %d got %v", i, r)
		}
	}
	if v := <-alone; v != 20 {
		t.Fatalf("GetOrLoad of a key the batch left out = %d; want its own load", v)
	}
}

func loadManyCancelled(t *testing.T, h Harness) {
	c := cache.Of[int](h.Store, "many.gone", time.Minute)
	started := make(chan struct{})
	cancelled := make(chan error, 1)
	load := func(ctx context.Context, _ []string) (map[string]int, error) {
		close(started)
		<-ctx.Done()
		cancelled <- ctx.Err()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.GetOrLoadMany(ctx, []string{"1", "2"}, load)
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("GetOrLoadMany = %v; want context.Canceled", err)
	}
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("load saw %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the load was not cancelled when its only caller gave up")
	}
	got, err := c.GetOrLoadMany(t.Context(), []string{"1"}, func(context.Context, []string) (map[string]int, error) {
		return map[string]int{"1": 1}, nil
	})
	if err != nil || got["1"] != 1 {
		t.Fatalf("GetOrLoadMany after an abandoned load = %v, %v", got, err)
	}
}

func deleteDuringLoadMany(t *testing.T, h Harness) {
	ctx := t.Context()
	c := cache.Of[string](h.Store, "many.race", time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	got := make(chan map[string]string, 1)
	go func() {
		v, err := c.GetOrLoadMany(ctx, []string{"a", "b"}, func(context.Context, []string) (map[string]string, error) {
			close(started)
			<-release
			return map[string]string{"a": "read before the write", "b": "b"}, nil
		})
		if err != nil {
			t.Error(err)
		}
		got <- v
	}()
	<-started
	// The source of a changes and its key is deleted while the load runs.
	mustDo(t, c.Delete(ctx, "a"))
	close(release)
	<-got
	if v, ok, err := c.Get(ctx, "a"); err != nil || ok {
		t.Fatalf("a load that ran across a Delete stored %q", v)
	}
	if v, ok, err := c.Get(ctx, "b"); err != nil || !ok || v != "b" {
		t.Fatalf("the other key of the load was not stored: %q, %v, %v", v, ok, err)
	}
}
