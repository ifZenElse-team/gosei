package events

import (
	"context"
	"time"
)

// Monitored is implemented by a module that keeps events to deliver in a
// store of its own — the outbox of package data/outbox, with what it
// receives from a broker. The web module finds the registered modules that
// do and serves their statistics as metrics, read when /metrics is
// scraped; the core has no Prometheus dependency.
type Monitored interface {
	// DeliveryStats returns the statistics of every subscriber that has
	// deliveries in the store or is subscribed in this application, in
	// the order of their names.
	DeliveryStats(ctx context.Context) ([]DeliveryStats, error)
}

// DeliveryStats are the deliveries of one subscriber
// ("notifications:orders.created", "broker:orders.created").
//
// The counts of the store are the same whichever instance reads them;
// the outcomes are those this instance recorded since it started.
type DeliveryStats struct {
	Subscriber string

	// In the store: pending — no attempt failed yet: waiting for the
	// first, or in it —, retrying — a failed attempt recorded: waiting to
	// be tried again, or in a later attempt —, and parked — failed for
	// good, until somebody retries or discards them.
	Pending, Retrying, Parked int64
	// Oldest is how long the oldest delivery that is pending or retrying
	// has waited since its event was published; 0 for none.
	Oldest time.Duration

	// Recorded by this instance: delivered, to be tried again, parked.
	Delivered, Retried, ParkedHere uint64
}
