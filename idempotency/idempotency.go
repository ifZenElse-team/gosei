// Package idempotency is the store behind the Idempotency-Key of an
// operation: it runs an operation once per key and caller, keeps its first
// answer, and gives that answer again to a repeat.
//
// The HTTP server of package web uses it for the operations declared
// web.Idempotent; an application does not call it. It finds the store
// among the modules of the application — a module implementing Store: the
// one on PostgreSQL (github.com/ifzenelse-team/gosei/data/idemstore), which
// records with the operation's own writes that they were applied —
// and, without one, uses a Memory of its own, which logs that it is per
// instance.
package idempotency

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// Request is one use of a key.
type Request struct {
	// Key identifies the effect: a hash of the operation, the caller and
	// the key the caller sent, so that two callers, or two operations,
	// never share an answer.
	Key string
	// Fingerprint is a hash of what the request asks: its method, its
	// path and query, its body. A repeat with another fingerprint is
	// refused with ErrMismatch.
	Fingerprint string
	// TTL is how long the answer is kept.
	TTL time.Duration
}

// Response is an answer as it is kept and given again.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// The refusals of a Store.
var (
	// ErrInProgress: the key is in use by a request that has not ended.
	ErrInProgress = errors.New("idempotency: a request with this key is in progress")
	// ErrMismatch: the key was used for another request.
	ErrMismatch = errors.New("idempotency: the key was used for another request")
	// ErrAnswerLost: the request with the key was applied, but the instance
	// that ran it stopped before it recorded the answer. It is not run
	// again.
	ErrAnswerLost = errors.New("idempotency: the request with this key was applied, its answer is lost")
)

// Store runs an operation once per key.
//
// Once runs fn unless an answer is kept for r.Key: then it returns that
// answer and true, without running fn — or ErrMismatch when the kept
// answer is of a request with another fingerprint. fn returns the answer
// and whether to keep it; it writes with the context it is given. An answer
// not kept leaves nothing behind, and a repeat runs fn again — but a store
// that sees that something fn wrote is committed (the one on PostgreSQL)
// keeps the answer whatever fn says, and refuses a repeat with
// ErrAnswerLost when that answer was never recorded: what is committed is
// not written twice. Two requests with one key never run at once: the
// second gets ErrInProgress. An answer is forgotten after r.TTL.
type Store interface {
	Once(ctx context.Context, r Request, fn func(ctx context.Context) (Response, bool)) (Response, bool, error)
}

// Memory is a Store in the memory of the process: for an application
// without a database, and tests. What it keeps is per instance and lost
// with the process, and it records an answer after fn, not with its
// effects.
type Memory struct {
	now func() time.Time

	mu      sync.Mutex
	kept    map[string]memoryEntry
	running map[string]bool
}

type memoryEntry struct {
	fingerprint string
	response    Response
	until       time.Time
}

// NewMemory returns an empty store. now is its clock; nil is time.Now.
func NewMemory(now func() time.Time) *Memory {
	if now == nil {
		now = time.Now
	}
	return &Memory{now: now, kept: map[string]memoryEntry{}, running: map[string]bool{}}
}

// Once implements Store.
func (m *Memory) Once(ctx context.Context, r Request, fn func(ctx context.Context) (Response, bool)) (Response, bool, error) {
	m.mu.Lock()
	now := m.now()
	for k, e := range m.kept {
		if !now.Before(e.until) {
			delete(m.kept, k)
		}
	}
	if e, ok := m.kept[r.Key]; ok {
		m.mu.Unlock()
		if e.fingerprint != r.Fingerprint {
			return Response{}, false, ErrMismatch
		}
		return clone(e.response), true, nil
	}
	if m.running[r.Key] {
		m.mu.Unlock()
		return Response{}, false, ErrInProgress
	}
	m.running[r.Key] = true
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.running, r.Key)
		m.mu.Unlock()
	}()
	res, keep := fn(ctx)
	if keep {
		m.mu.Lock()
		m.kept[r.Key] = memoryEntry{fingerprint: r.Fingerprint, response: clone(res), until: m.now().Add(r.TTL)}
		m.mu.Unlock()
	}
	return res, false, nil
}

func clone(r Response) Response {
	return Response{Status: r.Status, Header: r.Header.Clone(), Body: append([]byte(nil), r.Body...)}
}
