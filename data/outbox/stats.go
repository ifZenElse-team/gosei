package outbox

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ifzenelse-team/gosei/events"
)

var _ events.Monitored = (*Outbox)(nil)

// DeliveryStats implements events.Monitored: the deliveries in the tables
// by subscriber — those of this application, and any other the tables
// hold — and the outcomes this instance recorded. The web module serves
// them as metrics (events_deliveries, events_deliveries_oldest_seconds,
// events_outcomes_total).
//
// A delivery is retrying once a failed attempt is recorded (last_error,
// which only a delivery clears), not once it is claimed: the claim counts
// the attempt, so a delivery in hand on its first attempt is still
// pending. The tables cannot tell a delivery in hand from one waiting:
// the claim and the backoff both move next_attempt_at.
func (o *Outbox) DeliveryStats(ctx context.Context) ([]events.DeliveryStats, error) {
	rows, err := o.db.Pool().Query(ctx, `SELECT d.subscriber,
		count(*) FILTER (WHERE d.state = 'pending' AND d.last_error IS NULL),
		count(*) FILTER (WHERE d.state = 'pending' AND d.last_error IS NOT NULL),
		count(*) FILTER (WHERE d.state = 'failed'),
		coalesce(EXTRACT(EPOCH FROM now() - min(e.published_at) FILTER (WHERE d.state = 'pending')), 0)::float8
		FROM gosei_outbox_deliveries d JOIN gosei_outbox_events e ON e.id = d.event_id
		WHERE d.state IN ('pending', 'failed') GROUP BY d.subscriber`)
	if err != nil {
		return nil, wrap("read the deliveries", err)
	}
	defer rows.Close()
	bySub := map[string]*events.DeliveryStats{}
	stat := func(name string) *events.DeliveryStats {
		if bySub[name] == nil {
			bySub[name] = &events.DeliveryStats{Subscriber: name}
		}
		return bySub[name]
	}
	for rows.Next() {
		var name string
		var pending, retrying, parked int64
		var oldest float64
		if err := rows.Scan(&name, &pending, &retrying, &parked, &oldest); err != nil {
			return nil, wrap("read the deliveries", err)
		}
		s := stat(name)
		s.Pending, s.Retrying, s.Parked = pending, retrying, parked
		s.Oldest = max(time.Duration(oldest*float64(time.Second)), 0)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("read the deliveries", err)
	}
	for _, name := range append(append(append([]string(nil), o.names...), o.toBroker...), o.counted.Names()...) {
		stat(name)
	}
	out := make([]events.DeliveryStats, 0, len(bySub))
	for name, s := range bySub {
		s.Delivered = o.counted.Get(name, "events.delivered")
		s.Retried = o.counted.Get(name, "events.retry")
		s.ParkedHere = o.counted.Get(name, "events.parked")
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b events.DeliveryStats) int { return strings.Compare(a.Subscriber, b.Subscriber) })
	return out, nil
}
