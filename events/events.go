// Package events lets the modules of an application react to what happens
// in other modules without the publisher knowing who reacts.
//
// An event is a fact in the past tense, declared as a Go value type in the
// contract (api.go) of the module that publishes it, with a stable name:
//
//	// Created is published when an order is placed.
//	type Created struct {
//		ID   int64
//		Name string
//	}
//
//	func (Created) EventName() string { return "orders.created" }
//
// A module publishes through a Publisher given to its constructor. A module
// that reacts implements Subscriber and registers typed handlers with On:
//
//	func (m *Module) Subscribe(s *events.Subscriptions) {
//		events.On(s, m.service.OrderCreated) // func(ctx, orders.Created) error
//	}
//
// main.go chooses the Publisher. Bus, in this package, delivers in the
// process, asynchronously, at most once: what is queued when the process
// dies is lost. The outbox of the data module (package
// github.com/ifzenelse-team/gosei/data/outbox) stores the event in the
// transaction of the publisher and delivers it at least once. A module
// cannot tell which one it has; its handlers must be idempotent either way.
//
// Events also cross the boundary of the application through a Broker: the
// outbox relays the events main.go makes public, in an Envelope, and
// stores the events of other services that modules subscribe to with
// OnExternal before delivering them like its own. MemoryBroker is a broker
// in memory; the module github.com/ifzenelse-team/gosei/events/nats is the
// one on NATS JetStream.
package events

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/ifzenelse-team/gosei"
)

// Event is a fact that happened in the module that publishes it. The type is
// declared in the contract of that module (api.go), is serialisable to
// JSON, and only ever gains fields: a stored event is decoded by the code of
// a later version.
//
// EventName returns the stable name of the event, e.g. "orders.created":
// lower-case words separated by dots, conventionally the module name first.
// The name is what is stored and matched, not the Go type, so renaming the
// type is safe and renaming the event is not. It must not depend on the
// value: it is called on the zero value.
type Event interface {
	EventName() string
}

// Publisher publishes events. A module takes it in its constructor and
// cannot tell which implementation it has. Publish returns once the events
// are handed over — queued (Bus) or written (the outbox) — not when they are
// handled. An event no module subscribes to is not an error.
type Publisher interface {
	Publish(ctx context.Context, events ...Event) error
}

// Subscriber is implemented by modules that react to events of other
// modules. Subscribe is called once, in the Init phase of the application,
// and registers the handlers with On.
type Subscriber interface {
	Subscribe(s *Subscriptions)
}

// Subscriptions collects the handlers of one module. It is given to
// Subscriber.Subscribe; register handlers on it with On.
type Subscriptions struct {
	module string
	list   []*Subscription
	err    error
}

// On registers handle as the handler of the module for events of type E.
// E must be a value type (orders.Created, not *orders.Created). A module
// handles an event in at most one handler; a second registration for the
// same event name fails the start of the application.
//
// A handler runs with a context of its own, not the one of the publisher
// (that may be the context of a finished request); it carries the request,
// trace and user IDs for logs and the Delivery (see DeliveryFrom). Its work
// is its own transaction. It may be called more than once for one event, so
// it must be idempotent: DeliveryFrom(ctx).ID identifies the event.
//
// E is an event of this application, published by one of its modules. For
// an event another service publishes through a broker, use OnExternal.
func On[E Event](s *Subscriptions, handle func(ctx context.Context, e E) error) {
	subscribe(s, handle, false)
}

// OnExternal registers handle as the handler of the module for events of
// type E published by another service and received through a broker (see
// Broker). The module cannot import the Go package of that service, so it
// declares E itself — usually in its internal/core package — with the
// stable name of the event and the fields it reads:
//
//	// OrderCreated is published by the orders service.
//	type OrderCreated struct {
//		ID    string `json:"id"`
//		Total int64  `json:"total"`
//	}
//
//	func (OrderCreated) EventName() string { return "orders.created" }
//
//	events.OnExternal(s, m.service.OrderCreated)
//
// Everything said about On holds: one handler per event and module, a
// context of its own, at least once. The difference is where the event
// comes from: only from the broker, never from a module of this
// application. A publisher that cannot receive from a broker — the Bus, or
// the outbox without one — refuses to start when a module subscribes with
// OnExternal, and so does an application in which one module subscribes to
// an event with On and another to the same event with OnExternal, so that a
// wiring mistake fails at start instead of silently delivering nothing.
// DeliveryFrom(ctx).Source names the service that published the event.
func OnExternal[E Event](s *Subscriptions, handle func(ctx context.Context, e E) error) {
	subscribe(s, handle, true)
}

func subscribe[E Event](s *Subscriptions, handle func(ctx context.Context, e E) error, external bool) {
	if s.err != nil {
		return
	}
	t := reflect.TypeFor[E]()
	switch t.Kind() {
	case reflect.Pointer:
		s.err = fmt.Errorf("events: module %q subscribes to %v; subscribe to the value type of the event, %v", s.module, t, t.Elem())
		return
	case reflect.Interface:
		s.err = fmt.Errorf("events: module %q subscribes to the interface %v; subscribe to the type of one event", s.module, t)
		return
	}
	if handle == nil {
		s.err = fmt.Errorf("events: module %q subscribes to %v with a nil handler", s.module, t)
		return
	}
	var zero E
	name := zero.EventName()
	if err := checkName(t, name); err != nil {
		s.err = fmt.Errorf("events: module %q subscribes to %v: %w", s.module, t, err)
		return
	}
	for _, sub := range s.list {
		if sub.Event == name {
			s.err = fmt.Errorf("events: module %q subscribes to %q twice; a module handles an event in one handler — merge the two", s.module, name)
			return
		}
	}
	// The handler of an event of another service reads what it requires:
	// a member it does not find is a contract broken by the publisher, not
	// a zero value to act upon.
	var reads *schema
	if external {
		reads = schemaOf(t, true)
	}
	s.list = append(s.list, &Subscription{
		Name:     s.module + ":" + name,
		Module:   s.module,
		Event:    name,
		External: external,
		handle: func(ctx context.Context, payload []byte) error {
			var e E
			if err := json.Unmarshal(payload, &e); err != nil {
				return &undecodable{fmt.Sprintf("events: %s%s does not decode into %v: %v", name, publishedBy(ctx), t, err)}
			}
			if missing := absent(reads, payload, ""); len(missing) > 0 {
				return &undecodable{fmt.Sprintf("events: %s%s carries no %s, which %v requires: the publisher renamed or removed it; check this service against its contract (eventstest.CheckContract), mark the field optional (a pointer, or omitempty) if it may be absent, then events retry",
					name, publishedBy(ctx), quoted(missing), t)}
			}
			return handle(ctx, e)
		},
	})
}

// publishedBy names the publisher of the event a handler runs for.
func publishedBy(ctx context.Context) string {
	if d, ok := DeliveryFrom(ctx); ok && d.Source != "" {
		return " from " + d.Source
	}
	return ""
}

func quoted(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

// Subscription is one handler of one module for one event. The publishers
// of this package and of the outbox use it; a module never does.
type Subscription struct {
	// Name identifies the subscription in storage, logs and commands:
	// "<module>:<event>", e.g. "notifications:orders.created". It is stable
	// as long as the module name and the event name are.
	Name string
	// Module is the name of the subscribing module.
	Module string
	// Event is the name of the event.
	Event string
	// External is true for a subscription registered with OnExternal: to
	// an event of another service, received through a broker.
	External bool

	handle func(ctx context.Context, payload []byte) error
}

// Deliver decodes payload and runs the handler with ctx, which carries d
// (see DeliveryFrom). A panic in the handler is returned as a
// *gosei.PanicError.
func (s *Subscription) Deliver(ctx context.Context, d Delivery, payload []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &gosei.PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return s.handle(context.WithValue(ctx, deliveryKey{}, d), payload)
}

// Collect returns the subscriptions of the modules that implement
// Subscriber, in module order. It fails when a module subscribes wrongly or
// twice to one event, and when one event is subscribed to both with On (an
// event of this application) and with OnExternal (an event of another
// service). Publishers call it in their Init.
func Collect(modules ...gosei.Module) ([]*Subscription, error) {
	var out []*Subscription
	for _, m := range modules {
		sub, ok := m.(Subscriber)
		if !ok {
			continue
		}
		s := &Subscriptions{module: m.Name()}
		sub.Subscribe(s)
		if s.err != nil {
			return nil, s.err
		}
		out = append(out, s.list...)
	}
	seen := map[string]bool{}
	for _, s := range out {
		if seen[s.Name] {
			return nil, fmt.Errorf("events: subscription %q is registered twice: two modules are named %q", s.Name, s.Module)
		}
		seen[s.Name] = true
	}
	kind := map[string]*Subscription{} // the first subscription of every event
	for _, s := range out {
		first, ok := kind[s.Event]
		if !ok {
			kind[s.Event] = s
			continue
		}
		if first.External != s.External {
			local, external := first, s
			if first.External {
				local, external = s, first
			}
			return nil, fmt.Errorf("events: module %q subscribes to %q as an event of this application (events.On) and module %q as an event of another service (events.OnExternal); "+
				"an event comes from one place — use the same call in both", local.Module, s.Event, external.Module)
		}
	}
	return out, nil
}

// External returns the names of the events subscribed to with OnExternal,
// sorted, each once.
func External(subs []*Subscription) []string {
	var out []string
	for _, s := range subs {
		if s.External && !slices.Contains(out, s.Event) {
			out = append(out, s.Event)
		}
	}
	slices.Sort(out)
	return out
}

// Delivery describes the delivery a handler runs for.
type Delivery struct {
	// ID is the unique ID of the event: the same in every delivery of it, to
	// every subscriber and on every attempt. Use it to recognise an event
	// already handled.
	ID string
	// Event is the name of the event.
	Event string
	// Subscriber is the name of the subscription ("<module>:<event>").
	Subscriber string
	// Attempt is 1 for the first delivery and grows with every retry.
	Attempt int
	// PublishedAt is when the event was published.
	PublishedAt time.Time
	// Source is the application that published the event (the name of
	// another service, APP__NAME there) for an event received through a
	// broker; empty for an event of this application.
	Source string
}

type deliveryKey struct{}

// DeliveryFrom returns the delivery the context of a handler carries. ok is
// false outside a handler.
func DeliveryFrom(ctx context.Context) (d Delivery, ok bool) {
	d, ok = ctx.Value(deliveryKey{}).(Delivery)
	return d, ok
}

// Message is an event ready for delivery: what a publisher queues or stores.
type Message struct {
	ID          string
	Name        string
	Payload     []byte // JSON
	PublishedAt time.Time
}

// NewMessage encodes e and gives it a new ID. It fails when e has an
// invalid name or does not encode to JSON.
func NewMessage(e Event) (Message, error) {
	if e == nil {
		return Message{}, errors.New("events: Publish was given a nil event")
	}
	name := e.EventName()
	if err := checkName(reflect.TypeOf(e), name); err != nil {
		return Message{}, err
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return Message{}, fmt.Errorf("events: %q (%T) does not encode to JSON: %w", name, e, err)
	}
	return Message{ID: NewID(), Name: name, Payload: payload, PublishedAt: time.Now().UTC()}, nil
}

var validName = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

func checkName(t reflect.Type, name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("events: %v has the name %q; an event name is lower-case words separated by dots, e.g. \"orders.created\"", t, name)
	}
	return nil
}

// NewID returns a random UUID (version 4), the ID of an event.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ByEvent groups subscriptions by the name of their event.
func ByEvent(subs []*Subscription) map[string][]*Subscription {
	out := map[string][]*Subscription{}
	for _, s := range subs {
		out[s.Event] = append(out[s.Event], s)
	}
	return out
}
