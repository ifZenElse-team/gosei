package eventstest_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/events/eventstest"
)

type Created struct{ ID int64 }

func (Created) EventName() string { return "orders.created" }

type Shipped struct{ ID int64 }

func (Shipped) EventName() string { return "orders.shipped" }

type broken struct{ F func() }

func (broken) EventName() string { return "orders.broken" }

func TestRecorderRecordsWhatWasPublished(t *testing.T) {
	var rec eventstest.Recorder
	var p events.Publisher = &rec
	if err := p.Publish(context.Background(), Created{ID: 1}, Shipped{ID: 1}, Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	if got := eventstest.Published[Created](&rec); len(got) != 2 || got[0].ID != 1 || got[1].ID != 2 {
		t.Errorf("Published[Created] = %+v", got)
	}
	if got := rec.Events(); len(got) != 3 {
		t.Errorf("Events = %+v", got)
	}
	if err := p.Publish(context.Background(), Created{ID: 3}, broken{}); err == nil || !strings.Contains(err.Error(), "does not encode to JSON") {
		t.Errorf("an event a real publisher refuses: %v", err)
	}
	if got := rec.Events(); len(got) != 3 {
		t.Errorf("a refused call recorded something: %+v", got)
	}
	rec.Reset()
	if got := rec.Events(); len(got) != 0 {
		t.Errorf("after Reset: %+v", got)
	}
}

type notifications struct{ seen map[string]int }

func (m *notifications) Name() string { return "notifications" }

func (m *notifications) Subscribe(s *events.Subscriptions) {
	events.On(s, func(ctx context.Context, e Created) error {
		d, _ := events.DeliveryFrom(ctx)
		if e.ID == 0 {
			return errors.New("an order without an ID")
		}
		m.seen[d.ID]++
		return nil
	})
}

func TestDeliverRunsTheHandlerSynchronously(t *testing.T) {
	m := &notifications{seen: map[string]int{}}
	if err := eventstest.Deliver(context.Background(), m, Created{ID: 7}); err != nil {
		t.Fatal(err)
	}
	if len(m.seen) != 1 {
		t.Fatalf("handled: %v", m.seen)
	}
	if err := eventstest.Deliver(context.Background(), m, Created{}); err == nil || !strings.Contains(err.Error(), "without an ID") {
		t.Errorf("the error of the handler: %v", err)
	}
	if err := eventstest.Deliver(context.Background(), m, Shipped{ID: 1}); err == nil || !strings.Contains(err.Error(), `module "notifications" does not subscribe to "orders.shipped"`) {
		t.Errorf("an event the module does not handle: %v", err)
	}

	msg, err := events.NewMessage(Created{ID: 8})
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := eventstest.DeliverMessage(context.Background(), m, msg, attempt); err != nil {
			t.Fatal(err)
		}
	}
	if m.seen[msg.ID] != 2 {
		t.Errorf("one message delivered twice has one ID: %v", m.seen)
	}
}

type panicking struct{}

func (panicking) Name() string { return "panicking" }
func (panicking) Subscribe(s *events.Subscriptions) {
	events.On(s, func(context.Context, Created) error { panic("boom") })
}

func TestDeliverReturnsAPanic(t *testing.T) {
	var pe *gosei.PanicError
	if err := eventstest.Deliver(context.Background(), panicking{}, Created{ID: 1}); !errors.As(err, &pe) {
		t.Fatalf("Deliver: %v", err)
	}
}
