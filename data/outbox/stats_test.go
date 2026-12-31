package outbox_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
)

// failing is a subscriber whose every attempt fails with err.
func failing(name string, err error) *subscriber {
	return &subscriber{name, func(context.Context, Created) error { return err }}
}

func statsOf(t *testing.T, box *outbox.Outbox) map[string]events.DeliveryStats {
	t.Helper()
	list, err := box.DeliveryStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]events.DeliveryStats{}
	for _, s := range list {
		out[s.Subscriber] = s
	}
	return out
}

func TestTheDeliveriesAreCountedForMetrics(t *testing.T) {
	db, box := start(t, datatest.Config(t), fast, failing("billing", errors.New("down")), &subscriber{"mail", newLog().handle})
	var _ events.Monitored = box
	for id := range int64(2) {
		if err := box.Publish(context.Background(), Created{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	waitParked(t, box) // billing parked, mail delivered

	// A delivery of a subscriber this application does not have waits:
	// pending, published an hour ago.
	ctx := context.Background()
	if _, err := db.Pool().Exec(ctx, `WITH e AS (INSERT INTO gosei_outbox_events (id, name, payload, published_at)
		VALUES (gen_random_uuid(), 'orders.created', '{}', now() - interval '1 hour') RETURNING id)
		INSERT INTO gosei_outbox_deliveries (event_id, subscriber) SELECT id, 'gone:orders.created' FROM e`); err != nil {
		t.Fatal(err)
	}

	stats := statsOf(t, box)
	if s := stats["billing:orders.created"]; s.Parked != 2 || s.Pending != 0 || s.Retrying != 0 || s.ParkedHere != 2 || s.Retried != 4 || s.Delivered != 0 || s.Oldest != 0 {
		t.Errorf("billing: %+v", s)
	}
	if s := stats["mail:orders.created"]; s.Delivered != 2 || s.Parked != 0 || s.Retried != 0 {
		t.Errorf("mail: %+v", s)
	}
	if s := stats["gone:orders.created"]; s.Pending != 1 || s.Oldest < time.Hour || s.Oldest > 2*time.Hour {
		t.Errorf("a waiting delivery: %+v", s)
	}
}

// TestADeliveryInHandIsNotRetrying: the claim counts the attempt, but a
// delivery is retrying only once an attempt has failed — in the metric and
// in "events status" alike.
func TestADeliveryInHandIsNotRetrying(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	held := &subscriber{"billing", func(context.Context, Created) error {
		entered <- struct{}{}
		<-release
		return errors.New("the billing service is down")
	}}
	slow := outbox.Config{PollInterval: 200 * time.Millisecond, MinBackoff: time.Hour, MaxBackoff: time.Hour, MaxAttempts: 3}
	db, box := start(t, datatest.Config(t), slow, held)
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free) // before the application stops
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the handler was never called")
	}

	// In hand on its first attempt: claimed, attempts = 1, no outcome yet.
	if n := count(t, db, `SELECT attempts FROM gosei_outbox_deliveries`); n != 1 {
		t.Fatalf("attempts of the delivery in hand: %d", n)
	}
	if s := statsOf(t, box)["billing:orders.created"]; s.Pending != 1 || s.Retrying != 0 {
		t.Errorf("a delivery in hand on its first attempt: %+v", s)
	}
	status := statusRow(t, box, "billing:orders.created")
	if want := []string{"1", "0", "0", "0"}; !slices.Equal(status, want) {
		t.Errorf("events status, a delivery in hand: %v, want %v", status, want)
	}

	// The attempt fails: retrying, the next attempt an hour away.
	free()
	deadline := time.Now().Add(30 * time.Second)
	for count(t, db, `SELECT count(*) FROM gosei_outbox_deliveries WHERE last_error IS NOT NULL`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the failure was never recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := statsOf(t, box)["billing:orders.created"]; s.Pending != 0 || s.Retrying != 1 {
		t.Errorf("a delivery waiting after a failure: %+v", s)
	}
	status = statusRow(t, box, "billing:orders.created")
	if want := []string{"0", "1", "0", "0"}; !slices.Equal(status, want) {
		t.Errorf("events status, a delivery waiting after a failure: %v, want %v", status, want)
	}
}

// statusRow returns the counts "events status" prints for subscriber:
// pending, retrying, failed, delivered.
func statusRow(t *testing.T, box *outbox.Outbox, subscriber string) []string {
	t.Helper()
	out, err := command(t, box, "status")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) == 5 && f[0] == subscriber {
			return f[1:]
		}
	}
	t.Fatalf("no line of %s in:\n%s", subscriber, out)
	return nil
}
