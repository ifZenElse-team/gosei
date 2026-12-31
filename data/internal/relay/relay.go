// Package relay holds what the outbox of events and the queue of jobs
// share: waking workers when a transaction commits work for them, and the
// small helpers of their loops.
package relay

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ifzenelse-team/gosei"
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

// The stop of a relay.
//
// A relay stops taking work at once and lets the work in hand finish until
// the deadline of the shutdown. At the deadline it cuts what still runs —
// its handlers are abandoned, their goroutines left to return on their
// own — and then releases what the instance holds: the rows it claimed and
// recorded no outcome of. The release does not race the deadline: it runs
// after it, on a context of its own, bounded by CutGrace (for the loops,
// which return at once once cut) and ReleaseTimeout (for the statement), and
// Stop returns only then — before the database module, stopped after the
// relay, closes the pool. A stop that cuts work therefore takes at most
// CutGrace + ReleaseTimeout past the deadline.
const (
	// CutGrace is how long a stop waits, past its deadline, for its loops
	// to return once their work is cut.
	CutGrace = time.Second
	// ReleaseTimeout bounds the statement that releases what an instance
	// holds.
	ReleaseTimeout = 2 * time.Second
)

// Held is the work an instance holds: rows it claimed and recorded no
// outcome of, by row ID. It is safe for concurrent use.
type Held[T any] struct {
	mu   sync.Mutex
	rows map[int64]T
}

// Hold records that the instance holds row id.
func (h *Held[T]) Hold(id int64, v T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rows == nil {
		h.rows = map[int64]T{}
	}
	h.rows[id] = v
}

// Drop records that the outcome of row id is the database's now.
func (h *Held[T]) Drop(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.rows, id)
}

// IDs returns the IDs of the rows held, for a claim to leave alone: an
// instance never takes back a row it holds — its handler runs, or has
// returned and its outcome is being recorded —, however long that takes.
func (h *Held[T]) IDs() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]int64, 0, len(h.rows))
	for id := range h.rows {
		ids = append(ids, id)
	}
	return ids
}

// Values returns what is held.
func (h *Held[T]) Values() []T {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]T, 0, len(h.rows))
	for _, v := range h.rows {
		out = append(out, v)
	}
	return out
}

// Take returns what is held and forgets it.
func (h *Held[T]) Take() []T {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]T, 0, len(h.rows))
	for _, v := range h.rows {
		out = append(out, v)
	}
	h.rows = nil
	return out
}

// The lease of a row an instance holds.
//
// A claim gives a row to an instance for Lease, and the instance renews
// the lease of what it holds every Beat: a dead instance's rows are free
// for another one at most Lease after it died, however long their handlers
// may take. A row is not renewed past twice the timeout of its handler: a
// handler that ignores its cancelled context forever does not keep it
// forever. So a lease is never longer than it was before there were
// beats — twice the timeout from the claim on — and an instance of a version
// without them works on the same tables: it claims for the longer lease,
// and sees the rows of the others free once nobody renews them.
//
// An instance that finds at a beat that a row is no longer the attempt it
// claimed — it could not renew in time, and another one took it — cancels
// the handler: its outcome would not be recorded any more.
const (
	// Lease is how long a row belongs to its instance without a beat.
	Lease = 30 * time.Second
	// Beat is how often an instance renews its leases: one beat may fail,
	// or come late, without a lease running out.
	Beat = 10 * time.Second
)

// LeaseFor is the lease of a claim whose handler has timeout.
func LeaseFor(timeout time.Duration) time.Duration { return min(Lease, LongestLease(timeout)) }

// LongestLease is how long after its claim a row whose handler has timeout
// is renewed at most.
func LongestLease(timeout time.Duration) time.Duration { return 2 * timeout }

// ErrLeaseLost is the cause of the cancelled context of a handler whose
// work another instance has taken back.
var ErrLeaseLost = errors.New("the lease of this attempt ran out and another instance took the work back")

// Renew runs sql, which renews leases and returns the IDs of the rows no
// longer held, on a connection of its own: a pool whose connections are all
// taken — by requests that hang, say — must not cost an instance its work.
func Renew(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) (lost []int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, Beat)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		return nil, err
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), CutGrace)
		defer cancel()
		_ = conn.Close(closing)
	}()
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// Run runs fn — a handler — and returns its error with finished true,
// unless cut is done first: then it returns finished false and leaves fn to
// return on its own, its result unread. A result already there when cut is
// done wins.
func Run(cut context.Context, fn func() error) (finished bool, err error) {
	res := make(chan error, 1)
	go func() { res <- fn() }()
	select {
	case err := <-res:
		return true, err
	case <-cut.Done():
		select {
		case err := <-res:
			return true, err
		default:
			return false, nil
		}
	}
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

// LastError is err as the tables keep it, short: a panic carries its stack
// in the lines after the first, which go to the log only. A permanent
// failure says so first, so that the status of the queue tells work parked
// for good at its first attempt. What a text of PostgreSQL cannot hold is
// left out: the error may quote the answer of another service.
func LastError(err error) string {
	s, _, _ := strings.Cut(err.Error(), "\n")
	if gosei.IsPermanent(err) {
		s = "permanent: " + s
	}
	if len(s) > 1000 {
		s = s[:1000]
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}

// MostParked is how many parked rows Parked names.
const MostParked = 5

// Parked runs sql, which selects what is parked — what it is, its attempts,
// its last error and how many there are in all, at most MostParked rows —,
// and returns parked naming them, or nil when there is none.
func Parked(ctx context.Context, pool *pgxpool.Pool, parked error, sql string, args ...any) error {
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	var (
		list                   strings.Builder
		what, lastError        string
		attempts, named, total int
	)
	_, err = pgx.ForEachRow(rows, []any{&what, &attempts, &lastError, &total}, func() error {
		named++
		fmt.Fprintf(&list, "\n  %s, attempt %d: %s", what, attempts, lastError)
		return nil
	})
	if err != nil {
		return err
	}
	if named == 0 {
		return nil
	}
	if total > named {
		fmt.Fprintf(&list, "\n  and %d more", total-named)
	}
	return fmt.Errorf("%w:%s", parked, list.String())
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

// Outcomes counts the outcomes an instance recorded, by name (a subscriber,
// a kind) and outcome. It is safe for concurrent use.
type Outcomes struct {
	mu sync.Mutex
	n  map[[2]string]uint64
}

// Add counts one outcome of name.
func (o *Outcomes) Add(name, outcome string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == nil {
		o.n = map[[2]string]uint64{}
	}
	o.n[[2]string{name, outcome}]++
}

// Get returns the count of one outcome of name.
func (o *Outcomes) Get(name, outcome string) uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n[[2]string{name, outcome}]
}

// Names returns the names that have an outcome.
func (o *Outcomes) Names() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var names []string
	seen := map[string]bool{}
	for k := range o.n {
		if !seen[k[0]] {
			seen[k[0]] = true
			names = append(names, k[0])
		}
	}
	return names
}
