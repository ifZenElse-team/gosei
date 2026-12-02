// Package eventstest helps test the modules that publish and subscribe to
// events.
//
// A test of a publisher gives it a Recorder and asserts what was published:
//
//	rec := &eventstest.Recorder{}
//	service := core.NewService(repo, rec)
//	…
//	created := eventstest.Published[orders.Created](rec)
//
// A test of a subscriber runs its handler synchronously, as a publisher
// would, with Deliver:
//
//	err := eventstest.Deliver(ctx, notifications.New(db), orders.Created{ID: 7})
package eventstest

import (
	"context"
	"fmt"
	"sync"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/events"
)

// Recorder is an events.Publisher that records the events it is given and
// delivers none. It checks them as a real publisher does — a valid name, an
// encoding to JSON — so a test catches an event that could not be published.
// The zero value is ready to use; it is safe for concurrent use.
type Recorder struct {
	mu     sync.Mutex
	events []events.Event
}

var _ events.Publisher = (*Recorder)(nil)

// Publish records the events. Like a real publisher it records none of them
// when one is invalid.
func (r *Recorder) Publish(_ context.Context, evs ...events.Event) error {
	for _, e := range evs {
		if _, err := events.NewMessage(e); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, evs...)
	return nil
}

// Events returns the events published so far, in order.
func (r *Recorder) Events() []events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]events.Event(nil), r.events...)
}

// Reset forgets the events published so far.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = nil
}

// Published returns the events of type E published so far, in order.
func Published[E events.Event](r *Recorder) []E {
	var out []E
	for _, e := range r.Events() {
		if v, ok := e.(E); ok {
			out = append(out, v)
		}
	}
	return out
}

// Deliver runs the handler module registered for e, synchronously, the way
// a publisher would: e goes through JSON, and the context carries a
// Delivery with a new event ID and attempt 1. It returns the error of the
// handler, a panic of the handler as a *gosei.PanicError, and an error when
// the module does not subscribe to e.
//
// To deliver the same event twice — to test that the handler is
// idempotent — use DeliverMessage with one message.
func Deliver(ctx context.Context, module gosei.Module, e events.Event) error {
	msg, err := events.NewMessage(e)
	if err != nil {
		return err
	}
	return DeliverMessage(ctx, module, msg, 1)
}

// DeliverMessage runs the handler module registered for the event of msg,
// synchronously, as attempt number attempt. Delivering one message twice
// is what a retry of the outbox does.
func DeliverMessage(ctx context.Context, module gosei.Module, msg events.Message, attempt int) error {
	subs, err := events.Collect(module)
	if err != nil {
		return err
	}
	for _, s := range subs {
		if s.Event != msg.Name {
			continue
		}
		d := events.Delivery{ID: msg.ID, Event: msg.Name, Subscriber: s.Name, Attempt: attempt, PublishedAt: msg.PublishedAt}
		return s.Deliver(ctx, d, msg.Payload)
	}
	return fmt.Errorf("eventstest: module %q does not subscribe to %q", module.Name(), msg.Name)
}
