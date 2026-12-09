package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// GetOrLoadMany returns the values under keys: what the store holds, and
// for the rest what one call of load returns, which it stores. It is
// GetOrLoad for a page of keys — twenty counts in one query instead of
// twenty:
//
//	counts, err := s.counts.GetOrLoadMany(ctx, ids, func(ctx context.Context, missing []string) (map[string]int, error) {
//		counts, err := s.repo.CountMembers(ctx, missing) // one GROUP BY
//		if err != nil {
//			return nil, err
//		}
//		for _, id := range missing {
//			if _, ok := counts[id]; !ok {
//				counts[id] = 0 // no row: zero members is the answer, stored like any
//			}
//		}
//		return counts, nil
//	})
//
// The store is asked once for every key (one MGET with Redis). load gets
// the keys that were not found, each once, in the order of keys, and
// returns their values by key. A value — a zero too — is stored for the
// time to live of the view. Leaving a key out says that the source has
// nothing for it, as the error of WithNotFound does for GetOrLoad:
//
//   - a key that load leaves out is absent from the result and is not
//     stored, or — with WithNotFound — its absence is stored for the time
//     of WithNotFound, and until it expires the key is absent from the
//     result without a load. (WithNotFound's error is never returned by
//     GetOrLoadMany: an absent key is a key without an entry in the map.)
//     So where "nothing" is an answer (a count, an empty list), load puts
//     the zero into the map, as above; where it means "no such thing",
//     load leaves the key out.
//   - a value load returns for a key it was not given is ignored.
//
// The result holds every key that has a value, each a copy of its own,
// decoded from its JSON as with GetOrLoad. Duplicate keys count once.
//
// Concurrent loads are shared per key, as with GetOrLoad: a key that a
// GetOrLoad or another GetOrLoadMany of the view is loading in this
// process is not loaded again — the call waits for that load — and the
// keys this call loads are joined by the other calls that need them while
// it runs. So a hundred requests for one cold page make one load of it;
// pages that overlap share the keys they have in common. load runs in a
// goroutine of its own, with the values of ctx but not its cancellation,
// and is cancelled when every caller waiting for one of its keys has
// given up. A GetOrLoad that waited for a key that load then left out
// loads the key itself.
//
// An error of load — or of a load this call waited for — is returned and
// nothing of that load is stored. A failing store is not an error: every
// key is loaded. An empty or too long key is loaded and not stored, like
// with GetOrLoad. As with GetOrLoad, never call it inside a transaction.
func (c *Cache[T]) GetOrLoadMany(ctx context.Context, keys []string, load func(ctx context.Context, missing []string) (map[string]T, error)) (map[string]T, error) {
	values := make(map[string]T, len(keys))
	var valid, invalid []string
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if err := c.checkKey(key); err != nil {
			c.mon.misuse(ctx, c.stats, c.namespace, "get", err)
			invalid = append(invalid, key)
			continue
		}
		valid = append(valid, key)
	}

	misses := valid
	if len(valid) > 0 && !c.mon.usable() {
		c.stats.errors.Add(1)
	} else if len(valid) > 0 {
		full := make([]string, len(valid))
		for i, key := range valid {
			full[i] = c.prefix + key
		}
		raws, err := c.store.GetMany(ctx, full)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			c.mon.storeFailed(ctx, c.stats, c.namespace, "get", err)
		} else {
			c.mon.storeWorked(ctx)
			misses = nil
			for _, key := range valid {
				raw, ok := raws[c.prefix+key]
				switch {
				case !ok:
				case len(raw) == 0:
					if c.notFound != nil {
						c.stats.hits.Add(1)
						continue
					}
				default:
					v, err := decode[T](raw)
					if err == nil {
						c.stats.hits.Add(1)
						values[key] = v
						continue
					}
					c.mon.misuse(ctx, c.stats, c.namespace, "decode", err)
				}
				misses = append(misses, key)
			}
		}
	}
	c.stats.misses.Add(uint64(len(misses)))
	if len(misses) == 0 && len(invalid) == 0 {
		return values, nil
	}
	return values, c.loadMany(ctx, values, misses, invalid, load)
}

// waiting is a flight a call of GetOrLoadMany waits for.
type waiting[T any] struct {
	key string
	f   *flight[T]
}

// loadMany loads the keys that missed — joining the flights of the keys
// being loaded already, one flight per key for the others, run by one call
// of load — and puts their values into values.
func (c *Cache[T]) loadMany(ctx context.Context, values map[string]T, misses, invalid []string, load func(ctx context.Context, missing []string) (map[string]T, error)) error {
	lctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	live := 0 // flights of this load with a caller waiting; guarded by c.mu
	release := func() {
		live--
		if live == 0 {
			cancel()
		}
	}
	var waits []waiting[T]
	own := map[string]*flight[T]{}
	var ownKeys []string

	c.mu.Lock()
	for _, key := range misses {
		f, ok := c.flights[key]
		if ok && !f.abandoned {
			f.waiters++
			waits = append(waits, waiting[T]{key, f})
			continue
		}
		nf := &flight[T]{done: make(chan struct{}), cancel: release, waiters: 1}
		if ok {
			nf.prev = f
		}
		c.flights[key] = nf
		own[key] = nf
		ownKeys = append(ownKeys, key)
		waits = append(waits, waiting[T]{key, nf})
		live++
	}
	for _, key := range invalid {
		// Loaded, never stored: not a flight others can join.
		nf := &flight[T]{done: make(chan struct{}), cancel: release, waiters: 1}
		own[key] = nf
		ownKeys = append(ownKeys, key)
		waits = append(waits, waiting[T]{key, nf})
		live++
	}
	c.mu.Unlock()

	if len(ownKeys) > 0 {
		go c.runMany(lctx, cancel, own, ownKeys, len(invalid) > 0, load)
	} else {
		cancel()
	}

	for i, w := range waits {
		select {
		case <-w.f.done:
		case <-ctx.Done():
			rest := make([]*flight[T], 0, len(waits)-i)
			for _, r := range waits[i:] {
				rest = append(rest, r.f)
			}
			c.leave(rest...)
			return ctx.Err()
		}
		switch {
		case w.f.absent:
		case w.f.err != nil && c.notFound != nil && errors.Is(w.f.err, c.notFound):
		case w.f.err != nil:
			rest := make([]*flight[T], 0, len(waits)-i-1)
			for _, r := range waits[i+1:] {
				rest = append(rest, r.f)
			}
			c.leave(rest...)
			return w.f.err
		default:
			v, _ := c.result(w.f)
			values[w.key] = v
		}
	}
	return nil
}

// runMany calls load once for the flights of one GetOrLoadMany, stores
// the values and finishes the flights.
func (c *Cache[T]) runMany(ctx context.Context, cancel context.CancelFunc, own map[string]*flight[T], keys []string, hasInvalid bool, load func(ctx context.Context, missing []string) (map[string]T, error)) {
	defer cancel()
	loaded, err := guardLoad(ctx, c.namespace, func(ctx context.Context) (map[string]T, error) {
		return load(ctx, append([]string(nil), keys...))
	})
	c.stats.loads.Add(1)
	if err != nil {
		c.stats.loadErrors.Add(1)
	}
	// Storing must not depend on the callers still waiting.
	sctx := context.WithoutCancel(ctx)
	for _, key := range keys {
		f := own[key]
		stored := !hasInvalid || c.checkKey(key) == nil
		v, ok := loaded[key]
		switch {
		case err != nil:
			f.err = err
		case ok:
			f.value = v
			data, encErr := json.Marshal(v)
			if encErr != nil {
				c.mon.misuse(ctx, c.stats, c.namespace, "encode",
					fmt.Errorf("cache: a value of %q does not encode to JSON and is not cached: %w", c.namespace, encErr))
				break
			}
			f.data = data
			if stored {
				c.storeResult(sctx, key, f, data, c.ttl)
			}
		case c.notFound != nil:
			f.err = c.notFound
			if stored {
				c.storeResult(sctx, key, f, []byte{}, c.notFoundTTL)
			}
		default:
			f.absent = true
		}
	}
	c.mu.Lock()
	for _, key := range keys {
		if c.flights[key] == own[key] {
			delete(c.flights, key)
		}
	}
	c.mu.Unlock()
	for _, key := range keys {
		close(own[key].done)
	}
}
