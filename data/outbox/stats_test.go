package outbox_test

import (
	"context"
	"errors"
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
	wait(t, box) // billing parked, mail delivered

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
