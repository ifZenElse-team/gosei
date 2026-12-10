package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/logger"
)

// Broker is the connection of an application to a message broker, through
// which events cross the boundary of the process: the outbox of the data
// module relays the events an application makes public to it, and stores
// the events other services publish to it before its modules handle them
// (see the package outbox). Modules never use a Broker; main.go wires one.
//
// The interface is the smallest that NATS JetStream, Kafka, RabbitMQ and
// Redis Streams can all implement, and its semantics are the ones they
// share:
//
//   - Publish is at least once: it returns nil only when the broker has
//     stored the message durably, and the caller publishes again after an
//     error. The message ID is the key of the broker's own de-duplication
//     where it has one (the Nats-Msg-Id of JetStream); where it has none,
//     the receiving side's de-duplication by event ID absorbs the copy.
//   - A consumer is a durable, named group: (Group, Subject). Every group
//     receives every message published to its subject after the group was
//     first declared, including while none of its members is connected;
//     the members of one group — the instances of one application — share
//     the messages, each delivered to one member at a time.
//   - Delivery is at least once with an explicit outcome: a handler that
//     returns nil acknowledges the message; one that returns an error, or
//     does not return because its process died, has it delivered again —
//     after BrokerConsumer.RetryDelay, or after the broker's
//     acknowledgement timeout.
//   - Order is the order of the broker's log for one subject, as far as a
//     consumer processes one message at a time; there is no order across
//     subjects and none after a redelivery.
//
// The package has MemoryBroker, for tests and for several applications in
// one process; the module github.com/ifzenelse-team/gosei/events/nats is the
// adapter of NATS JetStream. eventstest.RunBrokerTests is the behaviour every
// implementation must have.
type Broker interface {
	// Subject returns the subject (topic, routing key, stream key) the
	// events of the given name are published to: by the rule of the
	// framework, the prefix of BrokerConfig, a dot and the event name —
	// "events.orders.created".
	Subject(event string) string

	// Publish stores m on the broker under m.Subject. It returns nil once
	// the broker has stored it, or a duplicate of it (the same m.ID) it
	// recognised. An error wrapping ErrBrokerRejected means the broker
	// refuses this message for good (say, it is larger than the broker
	// accepts); any other error is a failure to try again later.
	Publish(ctx context.Context, m BrokerMessage) error

	// Declare makes sure the consumer group c exists on the broker, so that
	// from its return on every message published to c.Subject is kept for
	// the group. It is idempotent; Consume declares too.
	Declare(ctx context.Context, c BrokerConsumer) error

	// Consume receives the messages of c, as one member of the group, and
	// calls handle for each, one at a time, until ctx ends; then it returns
	// nil. It returns an error when it cannot receive — the broker is
	// unreachable, the group cannot be declared —, and the caller calls it
	// again later.
	//
	// handle gets a context with the values of ctx that the end of ctx does
	// not cancel: when ctx ends — the application stops — the message in
	// hand is finished, and acknowledged or handed back by the outcome of
	// handle, which bounds its own work. The messages Consume received
	// from the broker and has not passed to handle are handed back at once
	// (a negative acknowledgement without delay), so that another member of
	// the group gets them without waiting for the acknowledgement timeout.
	// Consume returns when the message in hand is settled.
	Consume(ctx context.Context, c BrokerConsumer, handle func(ctx context.Context, m BrokerMessage) error) error
}

// BrokerMessage is a message on a broker.
type BrokerMessage struct {
	// ID identifies the message for the broker's de-duplication: the event
	// ID. Empty in a received message whose broker did not carry it.
	ID string
	// Subject is where the message is published (Broker.Subject).
	Subject string
	// Data is the body: an Envelope encoded to JSON.
	Data []byte
}

// BrokerConsumer names a durable consumer group of a broker.
type BrokerConsumer struct {
	// Group is the name of the group: the outbox uses the name of the
	// application (APP__NAME), so that its instances share the messages and
	// every other application gets its own copy.
	Group string
	// Subject is the subject the group receives.
	Subject string
	// RetryDelay is the wait before a message whose handler failed is
	// delivered again.
	RetryDelay time.Duration
}

// ErrBrokerRejected is wrapped by the error of Broker.Publish when the
// broker refuses a message for good. The outbox parks such an event
// instead of trying it again and again before the others.
var ErrBrokerRejected = errors.New("the broker rejected the message")

// BrokerConfig is the part of the configuration of a broker that does not
// depend on which broker it is: an adapter embeds it in its Config, so that
// the variable names survive a move to another broker (BROKER__PREFIX). The
// zero value is usable.
type BrokerConfig struct {
	Prefix string `default:"events" doc:"first part of every subject: <prefix>.<event name>; set one per environment when environments share a broker" example:"prod.events"`
}

// DefaultPrefix is the prefix of the subjects when BrokerConfig.Prefix is
// empty.
const DefaultPrefix = "events"

var validPrefix = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// Validate implements config.Validator: the shape of the prefix.
func (c *BrokerConfig) Validate() error {
	if c.Prefix != "" && !validPrefix.MatchString(c.Prefix) {
		return config.Invalid("Prefix", fmt.Sprintf("%q must be lower-case words separated by dots", c.Prefix))
	}
	return nil
}

// Subject returns the subject of the event of the given name:
// "<prefix>.<event>".
func (c BrokerConfig) Subject(event string) string {
	return c.SubjectPrefix() + "." + event
}

// SubjectPrefix returns the prefix of the subjects, DefaultPrefix when
// Prefix is empty.
func (c BrokerConfig) SubjectPrefix() string {
	if c.Prefix == "" {
		return DefaultPrefix
	}
	return c.Prefix
}

// The constants of the envelope.
const (
	// EnvelopeContentType is the media type of an encoded Envelope: a
	// CloudEvents event in the structured JSON format. Adapters put it into
	// the content type header of the broker when it has one.
	EnvelopeContentType = "application/cloudevents+json"
	// SpecVersion is the version of CloudEvents the envelope follows.
	SpecVersion = "1.0"
	// DataContentType is the media type of the payload.
	DataContentType = "application/json"
)

// Envelope is the form of an event on a broker, the contract between the
// services that publish and consume it, whatever their language: a
// CloudEvents 1.0 event in the structured JSON format, the same on every
// broker. Encoded:
//
//	{
//	  "specversion": "1.0",
//	  "id": "7700cddf-a1cb-439b-82fc-23ee6f94d65e",
//	  "source": "orders",
//	  "type": "orders.created",
//	  "time": "2026-12-09T10:00:00.123456Z",
//	  "datacontenttype": "application/json",
//	  "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
//	  "requestid": "4f1c3a3e9b2d4c7a",
//	  "data": {"id": "…", "total": 4200}
//	}
//
// Attributes are only ever added; a consumer ignores the ones it does not
// know. The payload follows the rule of every event: it only gains fields,
// and a breaking change is a new event name.
type Envelope struct {
	// SpecVersion is SpecVersion, "1.0".
	SpecVersion string `json:"specversion"`
	// ID is the event ID, a UUID: the same in every copy of the event, the
	// key of de-duplication on both sides.
	ID string `json:"id"`
	// Source is the name of the application that published the event
	// (APP__NAME).
	Source string `json:"source"`
	// Type is the event name, "orders.created".
	Type string `json:"type"`
	// Time is when the event was published, in UTC.
	Time time.Time `json:"time"`
	// DataContentType is DataContentType, "application/json".
	DataContentType string `json:"datacontenttype"`
	// Traceparent is the W3C traceparent of the trace the event was
	// published in (logger.AttributeTraceparent); absent without a W3C
	// trace ID.
	Traceparent string `json:"traceparent,omitempty"`
	// RequestID is the ID of the request that published the event
	// (logger.AttributeRequestID); absent outside a request.
	RequestID string `json:"requestid,omitempty"`
	// Data is the event, encoded to JSON as Publish encodes it.
	Data json.RawMessage `json:"data"`
}

// NewEnvelope returns the envelope of m published by the application named
// source, with the request and trace IDs of the context it was published
// in. A trace ID that is not a W3C trace ID is left out.
func NewEnvelope(m Message, source, requestID, traceID string) Envelope {
	e := Envelope{
		SpecVersion:     SpecVersion,
		ID:              m.ID,
		Source:          source,
		Type:            m.Name,
		Time:            m.PublishedAt.UTC(),
		DataContentType: DataContentType,
		RequestID:       requestID,
		Data:            json.RawMessage(m.Payload),
	}
	if tp, ok := logger.Traceparent(traceID); ok {
		e.Traceparent = tp
	}
	return e
}

// Encode returns the envelope as JSON.
func (e Envelope) Encode() ([]byte, error) {
	return json.Marshal(e)
}

var validUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// DecodeEnvelope decodes data, a received message, and checks it: the
// version 1.0, an ID that is a UUID, a source, a valid event name, a time,
// JSON data. The error says what is wrong, without quoting the payload.
func DecodeEnvelope(data []byte) (Envelope, error) {
	var e Envelope
	if err := json.Unmarshal(data, &e); err != nil {
		return Envelope{}, fmt.Errorf("events: the message is not a CloudEvents JSON envelope: %w", err)
	}
	switch {
	case e.SpecVersion != SpecVersion:
		return Envelope{}, fmt.Errorf("events: the envelope has specversion %q; want %q", clip(e.SpecVersion), SpecVersion)
	case !validUUID.MatchString(e.ID):
		return Envelope{}, fmt.Errorf("events: the envelope has the id %q; an event ID is a UUID", clip(e.ID))
	case e.Source == "":
		return Envelope{}, errors.New("events: the envelope has no source")
	case e.Time.IsZero():
		return Envelope{}, errors.New("events: the envelope has no time")
	case e.DataContentType != "" && !strings.HasPrefix(e.DataContentType, DataContentType):
		return Envelope{}, fmt.Errorf("events: the envelope has datacontenttype %q; want %q", clip(e.DataContentType), DataContentType)
	case len(bytes.TrimSpace(e.Data)) == 0 || bytes.Equal(bytes.TrimSpace(e.Data), []byte("null")):
		return Envelope{}, errors.New("events: the envelope has no data")
	}
	if err := checkName(reflect.TypeFor[Envelope](), e.Type); err != nil {
		return Envelope{}, fmt.Errorf("events: the envelope has the type %q, which is not an event name", clip(e.Type))
	}
	e.ID = strings.ToLower(e.ID)
	return e, nil
}

func clip(s string) string {
	if len(s) > 64 {
		return s[:61] + "..."
	}
	return s
}

// TraceID returns the trace ID of the envelope's traceparent, or "".
func (e Envelope) TraceID() string {
	id, _ := logger.TraceIDFromTraceparent(e.Traceparent)
	return id
}

// Message returns the event of the envelope as a Message.
func (e Envelope) Message() Message {
	return Message{ID: e.ID, Name: e.Type, Payload: []byte(e.Data), PublishedAt: e.Time}
}
