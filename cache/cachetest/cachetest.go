// Package cachetest helps testing code that caches.
//
// The in-memory store is the store of tests. New returns one with a Clock,
// so that a test moves time on instead of sleeping:
//
//	store, clock := cachetest.New()
//	svc := core.NewService(repo, store)
//	svc.Count(ctx, "s-1")                 // loads
//	svc.Count(ctx, "s-1")                 // from the cache
//	clock.Advance(11 * time.Minute)       // past the time to live
//	svc.Count(ctx, "s-1")                 // loads again
//
// The statistics of a view (Cache.Stats) count hits, misses and loads;
// Failing is a store that always fails, to test that application code
// survives a cache that is down. RunStoreTests checks that a Store
// implementation behaves as the framework expects.
package cachetest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ifzenelse-team/gosei/cache"
)

// Clock is a clock a test moves on by hand. It is safe for concurrent use.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a clock set to 2026-01-01 00:00 UTC.
func NewClock() *Clock {
	return &Clock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

// Now returns the time of the clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock on by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// New returns an in-memory store with the default bounds whose time to live
// runs on the returned clock.
func New() (*cache.Memory, *Clock) {
	clock := NewClock()
	return cache.NewMemory(cache.MemoryConfig{}, cache.WithClock(clock.Now)), clock
}

// ErrFailing is the error of the store returned by Failing(nil).
var ErrFailing = errors.New("cachetest: the store is failing")

// Failing returns a store whose every operation fails with err (ErrFailing
// when err is nil), like a Redis server that is down. GetOrLoad over it
// loads from the source every time; Get, Set, Delete and Increment return
// the error.
func Failing(err error) cache.Store {
	if err == nil {
		err = ErrFailing
	}
	return failing{err}
}

type failing struct{ err error }

func (f failing) Get(context.Context, string) ([]byte, bool, error) { return nil, false, f.err }

func (f failing) GetMany(context.Context, []string) (map[string][]byte, error) { return nil, f.err }

func (f failing) Set(context.Context, string, []byte, time.Duration) error { return f.err }

func (f failing) Delete(context.Context, ...string) error { return f.err }

func (f failing) Increment(context.Context, string, time.Duration) (int64, error) { return 0, f.err }
