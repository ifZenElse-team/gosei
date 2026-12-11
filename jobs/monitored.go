package jobs

import (
	"context"
	"time"
)

// Monitored is implemented by a module that keeps jobs in a store of its
// own — the queue of package data/jobqueue. The web module finds the
// registered modules that do and serves their statistics as metrics, read
// when /metrics is scraped; the core has no Prometheus dependency.
type Monitored interface {
	// KindStats returns the statistics of every kind that has jobs in the
	// store or is handled in this application, in the order of their
	// names.
	KindStats(ctx context.Context) ([]KindStats, error)
}

// KindStats are the jobs of one kind ("campaigns.send").
//
// The counts of the store are the same whichever instance reads them;
// the outcomes are those this instance recorded since it started.
type KindStats struct {
	Kind string

	// In the store: waiting for their first attempt, running, waiting to
	// be tried again, and parked — failed for good, until somebody retries
	// or cancels them.
	Pending, Running, Retrying, Parked int64
	// Late is how long the job that is due the longest — pending or
	// retrying, its time come — has waited past its time; 0 for none.
	Late time.Duration

	// Recorded by this instance: done, to be tried again, parked.
	Done, Retried, ParkedHere uint64
}
