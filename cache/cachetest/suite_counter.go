package cachetest

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/cache"
)

func storeIncrement(t *testing.T, h Harness) {
	ctx := t.Context()
	for want := int64(1); want <= 3; want++ {
		n, err := h.Store.Increment(ctx, "hits", ttl)
		if err != nil || n != want {
			t.Fatalf("Increment #%d = %d, %v; want %d", want, n, err, want)
		}
	}
	if n, err := h.Store.Increment(ctx, "other", ttl); err != nil || n != 1 {
		t.Fatalf("Increment of another key = %d, %v; want 1: keys are counted apart", n, err)
	}
	mustDo(t, h.Store.Delete(ctx, "hits"))
	if n, err := h.Store.Increment(ctx, "hits", ttl); err != nil || n != 1 {
		t.Fatalf("Increment after Delete = %d, %v; want 1", n, err)
	}
}

// storeIncrementExpiry: a counter expires ttl after its first increment;
// later increments do not push its expiry on.
func storeIncrementExpiry(t *testing.T, h Harness) {
	ctx := t.Context()
	if n, err := h.Store.Increment(ctx, "k", ttl); err != nil || n != 1 {
		t.Fatalf("first Increment = %d, %v", n, err)
	}
	h.Wait(ttl / 2)
	if n, err := h.Store.Increment(ctx, "k", ttl); err != nil || n != 2 {
		t.Fatalf("Increment within the time to live = %d, %v; want 2", n, err)
	}
	h.Wait(ttl/2 + ttl/4)
	if n, err := h.Store.Increment(ctx, "k", ttl); err != nil || n != 1 {
		t.Fatalf("Increment after the time to live of the first one = %d, %v; want 1: an increment must not extend the expiry", n, err)
	}
}

func storeIncrementConcurrent(t *testing.T, h Harness) {
	ctx := t.Context()
	const workers, each = 16, 25
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		seen []int64
	)
	for range workers {
		wg.Go(func() {
			for range each {
				n, err := h.Store.Increment(ctx, "k", time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen = append(seen, n)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(seen)
	for i, n := range seen {
		if n != int64(i+1) {
			t.Fatalf("the counts of %d concurrent increments are not 1 to %d: %v", workers*each, workers*each, seen)
		}
	}
	mustDo(t, h.Store.Delete(ctx, "k"))
}

func storeIncrementNotACounter(t *testing.T, h Harness) {
	mustSet(t, h.Store, "k", "a value")
	if n, err := h.Store.Increment(t.Context(), "k", ttl); !errors.Is(err, cache.ErrNotACounter) {
		t.Fatalf("Increment of a value = %d, %v; want cache.ErrNotACounter", n, err)
	}
}

func counterNamespaces(t *testing.T, h Harness) {
	ctx := t.Context()
	a := cache.CounterOf(h.Store, "a")
	b := cache.CounterOf(h.Store, "b")
	for i := range 3 {
		if n, err := a.Increment(ctx, "k", time.Minute); err != nil || n != int64(i+1) {
			t.Fatalf("a: Increment = %d, %v; want %d", n, err, i+1)
		}
	}
	if n, err := b.Increment(ctx, "k", time.Minute); err != nil || n != 1 {
		t.Fatalf("b: Increment = %d, %v; want 1: namespaces count apart", n, err)
	}
	for _, key := range []string{"", string(make([]byte, cache.MaxKeyLen+1))} {
		if _, err := a.Increment(ctx, key, time.Minute); err == nil {
			t.Errorf("Increment of a key of %d bytes succeeded", len(key))
		}
	}
	if _, err := a.Increment(ctx, "k", 0); err == nil {
		t.Error("Increment with no window succeeded")
	}
	mustDo(t, h.Store.Delete(ctx, "a:k", "b:k"))
}
