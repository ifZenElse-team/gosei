package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// flight is one call of load shared by the callers of GetOrLoad for one key.
type flight[T any] struct {
	done   chan struct{}
	cancel context.CancelFunc
	prev   *flight[T] // an abandoned flight of the same key, still running

	// Guarded by Cache.mu.
	waiters   int
	abandoned bool // every caller gave up: new callers start another flight

	// mu orders storing the result against Set and Delete of the key.
	mu    sync.Mutex
	stale bool // Set or Delete of the key was called: do not store

	// Written before done is closed.
	value  T
	data   []byte // value as JSON; nil when it does not encode
	err    error
	absent bool // the load of a batch returned nothing for the key
}

// load runs load once for all concurrent callers of the key.
func (c *Cache[T]) load(ctx context.Context, key string, load func(ctx context.Context) (T, error)) (T, error) {
	for {
		c.mu.Lock()
		f, ok := c.flights[key]
		if !ok || f.abandoned {
			lctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			nf := &flight[T]{done: make(chan struct{}), cancel: cancel}
			if ok {
				nf.prev = f
			}
			f = nf
			c.flights[key] = f
			go c.run(lctx, key, f, load)
		}
		f.waiters++
		c.mu.Unlock()

		select {
		case <-f.done:
			if f.absent {
				// The flight was a batch's whose load returned nothing
				// for the key: load it alone.
				continue
			}
			return c.result(f)
		case <-ctx.Done():
			c.leave(f)
			var zero T
			return zero, ctx.Err()
		}
	}
}

// leave withdraws a caller that gave up from the flights it waited for:
// the load of a flight nobody waits for any more is cancelled.
func (c *Cache[T]) leave(flights ...*flight[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range flights {
		f.waiters--
		if f.waiters == 0 {
			f.abandoned = true
			f.cancel()
		}
	}
}

// result is what one caller gets from a finished flight: its own copy of
// the value.
func (c *Cache[T]) result(f *flight[T]) (T, error) {
	if f.err != nil {
		var zero T
		return zero, f.err
	}
	if f.data != nil {
		if v, err := decode[T](f.data); err == nil {
			return v, nil
		}
	}
	return f.value, nil
}

func (c *Cache[T]) run(ctx context.Context, key string, f *flight[T], load func(ctx context.Context) (T, error)) {
	defer f.cancel()
	v, err := guardLoad(ctx, c.namespace, load)
	c.stats.loads.Add(1)
	// Storing must not depend on the callers still waiting.
	sctx := context.WithoutCancel(ctx)
	switch {
	case err == nil:
		f.value = v
		data, encErr := json.Marshal(v)
		if encErr != nil {
			c.mon.misuse(ctx, c.stats, c.namespace, "encode",
				fmt.Errorf("cache: a value of %q does not encode to JSON and is not cached: %w", c.namespace, encErr))
			break
		}
		f.data = data
		c.storeResult(sctx, key, f, data, c.ttl)
	case c.notFound != nil && errors.Is(err, c.notFound):
		f.err = err
		c.storeResult(sctx, key, f, []byte{}, c.notFoundTTL)
	default:
		c.stats.loadErrors.Add(1)
		f.err = err
	}
	c.mu.Lock()
	if c.flights[key] == f {
		delete(c.flights, key)
	}
	c.mu.Unlock()
	close(f.done)
}

// storeResult stores the result of a flight unless the key was set or
// deleted while it ran.
func (c *Cache[T]) storeResult(ctx context.Context, key string, f *flight[T], data []byte, ttl time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stale || !c.mon.usable() {
		return
	}
	if err := c.store.Set(ctx, c.prefix+key, data, jitter(ttl)); err != nil {
		c.mon.storeFailed(ctx, c.stats, c.namespace, "set", err)
		return
	}
	c.mon.storeWorked(ctx)
}

// invalidate keeps the loads of key running now from storing their result.
// It returns once none of them is storing, so that what the caller writes
// to the store next lands after them.
func (c *Cache[T]) invalidate(key string) {
	c.mu.Lock()
	f := c.flights[key]
	delete(c.flights, key)
	c.mu.Unlock()
	for ; f != nil; f = f.prev {
		f.mu.Lock()
		f.stale = true
		f.mu.Unlock()
	}
}

// guardLoad calls load and turns a panic into an error: load runs in a
// goroutine of its own, where a panic would end the process.
func guardLoad[T any](ctx context.Context, namespace string, load func(ctx context.Context) (T, error)) (v T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("cache: the load of a key of %q panicked: %v", namespace, r)
		}
	}()
	return load(ctx)
}
