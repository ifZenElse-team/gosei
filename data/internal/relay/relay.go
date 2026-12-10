// Package relay holds what the outbox of events and the queue of jobs
// share: waking workers when a transaction commits work for them, and the
// small helpers of their loops.
package relay

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Signal wakes every goroutine waiting on it.
type Signal struct {
	mu sync.Mutex
	ch chan struct{}
}

// NewSignal returns a signal nobody has broadcast yet.
func NewSignal() *Signal { return &Signal{ch: make(chan struct{})} }

// Wait returns a channel closed at the next Broadcast. Take it before
// looking for work, so that no wake-up is missed.
func (s *Signal) Wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ch
}

// Broadcast wakes every goroutine waiting.
func (s *Signal) Broadcast() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.ch)
	s.ch = make(chan struct{})
}

// Sleep waits for d or until ctx ends; it reports whether ctx is still on.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Cut returns a context that ends a moment before ctx, the context of a
// shutdown: at its deadline less a fifth of the time left, at most a
// second. Work still running then is cut, and the moment left is for
// releasing what it held — a claimed delivery or job given back — before
// the deadline, after which the database closes. Without a deadline it
// ends with ctx.
func Cut(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-min(time.Until(deadline)/5, time.Second)))
}

// Bound returns a context with the values of ctx that ends when work —
// the context of the work in hand, cancelled at the cut of a shutdown —
// ends, or after timeout; not when ctx ends. What a loop took before it
// was asked to stop is finished with it.
func Bound(ctx, work context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	stop := context.AfterFunc(work, cancel)
	return ctx, func() { stop(); cancel() }
}

// FirstLine keeps an error short for a table: a panic carries its stack in
// the following lines, which go to the log only.
func FirstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 1000 {
		s = s[:1000]
	}
	return s
}

// Listen listens on channel with a connection of its own, outside the
// pool, and calls wake for every notification — the commit of a
// transaction that called pg_notify — and once whenever it starts
// listening, for what was notified while nobody listened. When it cannot
// listen it calls failed and tries again after retry; the workers keep
// polling meanwhile. It returns when ctx ends.
func Listen(ctx context.Context, pool *pgxpool.Pool, channel string, wake func(), failed func(error), retry time.Duration) {
	for ctx.Err() == nil {
		conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
		if err == nil {
			_, err = conn.Exec(ctx, "LISTEN "+channel)
		}
		if err != nil {
			if conn != nil {
				_ = conn.Close(context.Background())
			}
			if ctx.Err() == nil {
				failed(err)
			}
			Sleep(ctx, retry)
			continue
		}
		wake()
		for {
			if _, err := conn.WaitForNotification(ctx); err != nil {
				break
			}
			wake()
		}
		_ = conn.Close(context.Background())
	}
}
