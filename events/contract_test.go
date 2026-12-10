package events_test

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/events"
)

// id is a UUID as uuid.UUID is: a [16]byte with MarshalText.
type id [16]byte

func (i id) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(i[:])), nil }
func (i *id) UnmarshalText(b []byte) error {
	_, err := hex.Decode(i[:], b)
	return err
}

type Money struct {
	Cents    int64  `json:"cents"`
	Currency string `json:"currency"`
}

type Audit struct {
	By string `json:"by"`
}

// captured is what billing publishes.
type captured struct {
	Audit
	OrderID    id                `json:"orderId"`
	Amount     Money             `json:"amount"`
	Lines      []Money           `json:"lines"`
	CapturedAt time.Time         `json:"capturedAt"`
	Note       *string           `json:"note,omitempty"`
	Tags       map[string]string `json:"tags,omitempty"`
	Count      int               `json:"count,string"`
	Internal   string            `json:"-"`
	hidden     string
}

func (captured) EventName() string { return "payments.captured" }

type failed struct {
	OrderID id     `json:"orderId"`
	Reason  string `json:"reason"`
}

func (failed) EventName() string { return "payments.failed" }

const wantContract = `{
  "$comment": "The public events of this service and the JSON Schema of their data: its contract with the services that consume them. Generated from the Go types by ` + "`gosei events contract --write`" + `; an event only gains fields — a change of another kind is a new event name.",
  "source": "billing",
  "events": {
    "payments.captured": {
      "type": "object",
      "properties": {
        "amount": {
          "type": "object",
          "properties": {
            "cents": {
              "type": "integer"
            },
            "currency": {
              "type": "string"
            }
          },
          "required": [
            "cents",
            "currency"
          ]
        },
        "by": {
          "type": "string"
        },
        "capturedAt": {
          "type": "string",
          "format": "date-time"
        },
        "count": {
          "type": "string"
        },
        "lines": {
          "type": "array",
          "items": {
            "type": "object",
            "properties": {
              "cents": {
                "type": "integer"
              },
              "currency": {
                "type": "string"
              }
            },
            "required": [
              "cents",
              "currency"
            ]
          }
        },
        "note": {
          "type": "string"
        },
        "orderId": {
          "type": "string",
          "format": "uuid"
        },
        "tags": {
          "type": "object",
          "additionalProperties": {
            "type": "string"
          }
        }
      },
      "required": [
        "amount",
        "by",
        "capturedAt",
        "count",
        "lines",
        "orderId"
      ]
    },
    "payments.failed": {
      "type": "object",
      "properties": {
        "orderId": {
          "type": "string",
          "format": "uuid"
        },
        "reason": {
          "type": "string"
        }
      },
      "required": [
        "orderId",
        "reason"
      ]
    }
  }
}
`

func TestTheContractIsTheSchemaOfTheTypes(t *testing.T) {
	got, err := events.Contract("billing", failed{}, captured{})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != wantContract {
		t.Fatalf("contract:\n%s", got)
	}
	if _, err := events.Contract("billing", failed{}, failed{}); err == nil {
		t.Fatal("an event twice")
	}
}

// What orders reads of billing's events: its own types.
type (
	readsCaptured struct {
		OrderID id `json:"orderId"`
		Amount  struct {
			Cents int64 `json:"cents"`
		} `json:"amount"`
	}
	readsCapturedRenamed struct {
		OrderID id `json:"order_id"`
	}
	readsCapturedAsNumber struct {
		OrderID int64 `json:"orderId"`
	}
	readsNoteAsRequired struct {
		Note string `json:"note"`
	}
	readsNoteAsOptional struct {
		Note *string `json:"note"`
	}
	readsCentsAsFloat struct {
		Amount struct {
			Cents float64 `json:"cents"`
		} `json:"amount"`
	}
	readsShipped struct{}
)

func (readsCaptured) EventName() string         { return "payments.captured" }
func (readsCapturedRenamed) EventName() string  { return "payments.captured" }
func (readsCapturedAsNumber) EventName() string { return "payments.captured" }
func (readsNoteAsRequired) EventName() string   { return "payments.captured" }
func (readsNoteAsOptional) EventName() string   { return "payments.captured" }
func (readsCentsAsFloat) EventName() string     { return "payments.captured" }
func (readsShipped) EventName() string          { return "payments.shipped" }

func TestAConsumerIsCheckedAgainstTheContract(t *testing.T) {
	contract, err := events.Contract("billing", failed{}, captured{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []events.Event{readsCaptured{}, readsNoteAsOptional{}, readsCentsAsFloat{}, failed{}, captured{}} {
		if err := events.CheckContract(contract, ok); err != nil {
			t.Errorf("%T: %v", ok, err)
		}
	}
	for e, want := range map[events.Event]string{
		readsCapturedRenamed{}:  `"order_id" is read and not sent: renamed or removed by the publisher`,
		readsCapturedAsNumber{}: `orderId is integer, and the publisher sends string (uuid)`,
		readsNoteAsRequired{}:   `"note" is required and the publisher may leave it out`,
		readsShipped{}:          `billing does not publish payments.shipped (its contract has payments.captured, payments.failed)`,
	} {
		err := events.CheckContract(contract, e)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%T: %v, want %q", e, err, want)
		}
	}
}

type capturedV2 struct {
	OrderID id     `json:"order_id"`
	Amount  Money  `json:"amount"`
	Note    string `json:"note"`
}

func (capturedV2) EventName() string { return "payments.captured" }

type capturedMore struct {
	captured
	Fee int64 `json:"fee"`
}

func (capturedMore) EventName() string { return "payments.captured" }

func TestAChangeThatBreaksTheContractIsTold(t *testing.T) {
	old, _ := events.Contract("billing", failed{}, captured{})
	more, _ := events.Contract("billing", failed{}, capturedMore{})
	if err := events.CompareContracts(old, more); err != nil {
		t.Errorf("a field added: %v", err)
	}
	retired, _ := events.Contract("billing", captured{})
	if err := events.CompareContracts(old, retired); err != nil {
		t.Errorf("an event retired: %v", err)
	}
	broken, _ := events.Contract("billing", failed{}, capturedV2{})
	err := events.CompareContracts(old, broken)
	for _, want := range []string{`payments.captured: "orderId" is read and not sent`, `payments.captured: "lines" is read and not sent`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: no %q", err, want)
		}
	}
}

// TestAPayloadWithoutWhatTheHandlerRequiresIsUndecodable: a member the
// handler of an event of another service requires and the payload lacks is
// a broken contract, which no retry repairs — not a zero value to act upon.
func TestAPayloadWithoutWhatTheHandlerRequiresIsUndecodable(t *testing.T) {
	called := 0
	m := &subscriber{name: "orders", subscribe: func(s *events.Subscriptions) {
		events.OnExternal(s, func(context.Context, readsCaptured) error { called++; return nil })
	}}
	subs, err := events.Collect(m)
	if err != nil {
		t.Fatal(err)
	}
	d := events.Delivery{ID: events.NewID(), Event: "payments.captured", Subscriber: subs[0].Name, Attempt: 1, Source: "billing"}

	err = subs[0].Deliver(context.Background(), d, []byte(`{"order_id":"00112233445566778899aabbccddeeff","amount":{"cents":5}}`))
	if !errors.Is(err, events.ErrUndecodable) || !strings.Contains(err.Error(), `payments.captured from billing carries no "orderId"`) || called != 0 {
		t.Fatalf("a renamed member: %v (handler called %d)", err, called)
	}
	err = subs[0].Deliver(context.Background(), d, []byte(`{"orderId":"00112233445566778899aabbccddeeff","amount":{}}`))
	if !errors.Is(err, events.ErrUndecodable) || !strings.Contains(err.Error(), `"amount.cents"`) {
		t.Fatalf("a nested member: %v", err)
	}
	err = subs[0].Deliver(context.Background(), d, []byte(`{"orderId":5}`))
	if !errors.Is(err, events.ErrUndecodable) || !strings.Contains(err.Error(), "from billing") {
		t.Fatalf("a member of another type: %v", err)
	}
	if err := subs[0].Deliver(context.Background(), d, []byte(`{"orderId":"00112233445566778899aabbccddeeff","amount":{"cents":5},"more":1}`)); err != nil || called != 1 {
		t.Fatalf("what the handler reads, and more: %v", err)
	}
}
