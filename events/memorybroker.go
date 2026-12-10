package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ifzenelse-team/gosei/logger"
)

// MemoryBroker is a Broker in the memory of the process: the sibling of
// the in-memory store of the cache and the runner of jobs. It serves tests
// — a test of an application that announces events asserts what it
// published (Published), a test of one that reacts publishes a message to
// it (Publish) — and several applications in one test process, each with
// its own outbox on the same MemoryBroker.
//
// It has the semantics of the interface: a consumer group gets the
// messages published after it was declared; its members share them; a
// message whose handler fails is delivered again after the RetryDelay of
// the consumer, one whose handler does not return within AckWait to
// another member. It de-duplicates by message ID for its whole life. What
// it holds is lost with the process. It is safe for concurrent use.
type MemoryBroker struct {
	cfg     BrokerConfig
	ackWait time.Duration

	mu        sync.Mutex
	changed   chan struct{} // closed and replaced at every change
	subjects  map[string][]BrokerMessage
	published []BrokerMessage
	ids       map[string]bool
	groups    map[memoryKey]*memoryGroup
	down      error
}

type memoryKey struct{ group, subject string }

type memoryGroup struct {
	next     int               // the first message of the subject never delivered
	inFlight map[int]inFlight  // delivered, not yet acknowledged
	retry    map[int]time.Time // to deliver again: from when
	attempts int               // deliveries so far, the token of an in-flight one
}

type inFlight struct {
	until time.Time // when it is delivered to another member
	token int
}

// MemoryBrokerOption customises a MemoryBroker.
type MemoryBrokerOption func(*MemoryBroker)

// WithAckWait sets how long a delivered message waits for its handler
// before it is delivered to another member: 30 seconds by default.
func WithAckWait(d time.Duration) MemoryBrokerOption {
	return func(b *MemoryBroker) {
		if d > 0 {
			b.ackWait = d
		}
	}
}

var _ Broker = (*MemoryBroker)(nil)

// NewMemoryBroker returns an empty broker whose subjects follow cfg.
func NewMemoryBroker(cfg BrokerConfig, opts ...MemoryBrokerOption) *MemoryBroker {
	b := &MemoryBroker{
		cfg:      cfg,
		ackWait:  30 * time.Second,
		changed:  make(chan struct{}),
		subjects: map[string][]BrokerMessage{},
		ids:      map[string]bool{},
		groups:   map[memoryKey]*memoryGroup{},
	}
	for _, opt := range opts {
		opt(b)
	}
	return b
}

// Subject implements Broker.
func (b *MemoryBroker) Subject(event string) string { return b.cfg.Subject(event) }

// Publish implements Broker. A message with the ID of one published before
// is accepted and dropped; one without an ID is never a duplicate.
func (b *MemoryBroker) Publish(ctx context.Context, m BrokerMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.Subject == "" {
		return fmt.Errorf("events: a message without a subject: %w", ErrBrokerRejected)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down != nil {
		return b.down
	}
	if m.ID != "" {
		if b.ids[m.ID] {
			return nil
		}
		b.ids[m.ID] = true
	}
	m.Data = append([]byte(nil), m.Data...)
	b.subjects[m.Subject] = append(b.subjects[m.Subject], m)
	b.published = append(b.published, m)
	b.broadcast()
	return nil
}

// Declare implements Broker.
func (b *MemoryBroker) Declare(ctx context.Context, c BrokerConsumer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.Group == "" || c.Subject == "" {
		return errors.New("events: a consumer needs a group and a subject")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down != nil {
		return b.down
	}
	b.group(c)
	return nil
}

// group returns the group of c, created at the end of its subject. b.mu is
// held.
func (b *MemoryBroker) group(c BrokerConsumer) *memoryGroup {
	k := memoryKey{c.Group, c.Subject}
	g, ok := b.groups[k]
	if !ok {
		g = &memoryGroup{next: len(b.subjects[c.Subject]), inFlight: map[int]inFlight{}, retry: map[int]time.Time{}}
		b.groups[k] = g
	}
	return g
}

// Consume implements Broker.
func (b *MemoryBroker) Consume(ctx context.Context, c BrokerConsumer, handle func(context.Context, BrokerMessage) error) error {
	if err := b.Declare(ctx, c); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	for {
		b.mu.Lock()
		if b.down != nil {
			err := b.down
			b.mu.Unlock()
			return err
		}
		g := b.group(c)
		idx, wait := b.take(g, c.Subject)
		changed := b.changed
		var msg BrokerMessage
		var token int
		if idx >= 0 {
			msg = b.subjects[c.Subject][idx]
			g.attempts++
			token = g.attempts
			g.inFlight[idx] = inFlight{until: time.Now().Add(b.ackWait), token: token}
		}
		b.mu.Unlock()

		if idx < 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-changed:
			case <-timer.C:
			}
			timer.Stop()
			continue
		}

		msg.Data = append([]byte(nil), msg.Data...)
		// The message in hand is finished when ctx ends (see Broker).
		err := handle(context.WithoutCancel(ctx), msg)
		b.mu.Lock()
		if f, ok := g.inFlight[idx]; ok && f.token == token {
			delete(g.inFlight, idx)
			if err != nil {
				g.retry[idx] = time.Now().Add(c.RetryDelay)
			}
		}
		b.broadcast()
		b.mu.Unlock()
		if ctx.Err() != nil {
			return nil
		}
	}
}

// take picks the next message of g to deliver: a redelivery that is due,
// the oldest first, or the next new message. It returns -1 and how long to
// wait when there is none. b.mu is held.
func (b *MemoryBroker) take(g *memoryGroup, subject string) (int, time.Duration) {
	now := time.Now()
	best, wait := -1, time.Minute
	consider := func(idx int, at time.Time) {
		if !at.After(now) {
			if best < 0 || idx < best {
				best = idx
			}
			return
		}
		wait = min(wait, at.Sub(now))
	}
	for idx, at := range g.retry {
		consider(idx, at)
	}
	for idx, f := range g.inFlight {
		consider(idx, f.until)
	}
	if best >= 0 {
		delete(g.retry, best)
		delete(g.inFlight, best)
		return best, 0
	}
	if g.next < len(b.subjects[subject]) {
		g.next++
		return g.next - 1, 0
	}
	return -1, wait
}

func (b *MemoryBroker) broadcast() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// Published returns the messages the broker stored, in order, without the
// duplicates it dropped. Decode one with DecodeEnvelope.
func (b *MemoryBroker) Published() []BrokerMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BrokerMessage, len(b.published))
	for i, m := range b.published {
		m.Data = append([]byte(nil), m.Data...)
		out[i] = m
	}
	return out
}

// SetDown makes the broker unavailable while err is not nil: Publish,
// Declare and Consume fail with err, and the running Consume calls return
// it. SetDown(nil) makes it available again, with everything it held. It
// is how a test shows what an application does while its broker is down.
func (b *MemoryBroker) SetDown(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down = err
	b.broadcast()
}

// Announce publishes the events as the application source does through
// its outbox: each in its envelope (NewEnvelope), on its subject, with
// its ID as the ID of the message. It is how a test of an application that
// reacts to another service's events plays that service:
//
//	broker.Announce(ctx, "billing", core.PaymentCaptured{OrderID: id})
//	broker.Wait(ctx) // received and stored by the inbox
//	box.Wait(ctx)    // handled
func (b *MemoryBroker) Announce(ctx context.Context, source string, evs ...Event) error {
	for _, e := range evs {
		msg, err := NewMessage(e)
		if err != nil {
			return err
		}
		data, err := NewEnvelope(msg, source, logger.RequestID(ctx), logger.TraceID(ctx)).Encode()
		if err != nil {
			return err
		}
		if err := b.Publish(ctx, BrokerMessage{ID: msg.ID, Subject: b.Subject(msg.Name), Data: data}); err != nil {
			return err
		}
	}
	return nil
}

// Wait returns once every message published so far has been taken by
// every consumer group of its subject — handed to a handler that returned
// without an error —, or with the error of ctx. A message whose handler
// keeps failing is waited for until ctx ends. With the outbox, a message is
// taken once it is stored in the inbox: Wait of the outbox then waits for
// its handlers.
func (b *MemoryBroker) Wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		done := true
		for k, g := range b.groups {
			if g.next < len(b.subjects[k.subject]) || len(g.inFlight) > 0 || len(g.retry) > 0 {
				done = false
				break
			}
		}
		changed := b.changed
		b.mu.Unlock()
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
