package web

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/jobs"
)

// queueCollector serves the statistics of the outbox and the queue of jobs
// of the application (modules implementing events.Monitored and
// jobs.Monitored), read from their store when /metrics is scraped: the
// core has no Prometheus dependency. The labels are the subscribers and
// the kinds of jobs — names of the code, not of the data —, so the number
// of series is bounded.
type queueCollector struct {
	outboxes []events.Monitored
	queues   []jobs.Monitored
	log      *slog.Logger

	deliveries, deliveriesOldest, deliveryOutcomes *prometheus.Desc
	jobs, jobsLate, jobOutcomes                    *prometheus.Desc
}

// queueReadTimeout bounds the reading of the statistics of one store.
const queueReadTimeout = 5 * time.Second

func newQueueCollector(app *gosei.App, labels prometheus.Labels) *queueCollector {
	c := &queueCollector{outboxes: gosei.Find[events.Monitored](app), queues: gosei.Find[jobs.Monitored](app), log: app.Logger()}
	if len(c.outboxes)+len(c.queues) == 0 {
		return nil
	}
	desc := func(name, help string, vars ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, vars, labels)
	}
	c.deliveries = desc("events_deliveries", "Deliveries of events in the store by subscriber and state: pending, retrying, parked. The same on every instance.", "subscriber", "state")
	c.deliveriesOldest = desc("events_deliveries_oldest_seconds", "Age of the event of the oldest delivery pending or retrying, by subscriber; 0 for none. The same on every instance.", "subscriber")
	c.deliveryOutcomes = desc("events_outcomes_total", "Outcomes of deliveries this instance recorded, by subscriber and outcome: delivered, retried, parked.", "subscriber", "outcome")
	c.jobs = desc("jobs_queued", "Jobs in the store by kind and state: pending, running, retrying, parked. The same on every instance.", "kind", "state")
	c.jobsLate = desc("jobs_late_seconds", "How long the job due the longest, pending or retrying, has waited past its time, by kind; 0 for none. The same on every instance.", "kind")
	c.jobOutcomes = desc("jobs_outcomes_total", "Outcomes of jobs this instance recorded, by kind and outcome: done, retried, parked.", "kind", "outcome")
	return c
}

// Describe implements prometheus.Collector.
func (c *queueCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.deliveries, c.deliveriesOldest, c.deliveryOutcomes, c.jobs, c.jobsLate, c.jobOutcomes} {
		ch <- d
	}
}

// Collect implements prometheus.Collector. A store that cannot be read
// gives no series this time, and a warning in the log.
func (c *queueCollector) Collect(ch chan<- prometheus.Metric) {
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	counter := func(d *prometheus.Desc, v uint64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), labels...)
	}
	for _, m := range c.outboxes {
		ctx, cancel := context.WithTimeout(context.Background(), queueReadTimeout)
		list, err := m.DeliveryStats(ctx)
		cancel()
		if err != nil {
			c.log.Warn("web.metrics.failed", "module", nameOf(m), "err", err)
			continue
		}
		for _, s := range list {
			gauge(c.deliveries, float64(s.Pending), s.Subscriber, "pending")
			gauge(c.deliveries, float64(s.Retrying), s.Subscriber, "retrying")
			gauge(c.deliveries, float64(s.Parked), s.Subscriber, "parked")
			gauge(c.deliveriesOldest, s.Oldest.Seconds(), s.Subscriber)
			counter(c.deliveryOutcomes, s.Delivered, s.Subscriber, "delivered")
			counter(c.deliveryOutcomes, s.Retried, s.Subscriber, "retried")
			counter(c.deliveryOutcomes, s.ParkedHere, s.Subscriber, "parked")
		}
	}
	for _, m := range c.queues {
		ctx, cancel := context.WithTimeout(context.Background(), queueReadTimeout)
		list, err := m.KindStats(ctx)
		cancel()
		if err != nil {
			c.log.Warn("web.metrics.failed", "module", nameOf(m), "err", err)
			continue
		}
		for _, s := range list {
			gauge(c.jobs, float64(s.Pending), s.Kind, "pending")
			gauge(c.jobs, float64(s.Running), s.Kind, "running")
			gauge(c.jobs, float64(s.Retrying), s.Kind, "retrying")
			gauge(c.jobs, float64(s.Parked), s.Kind, "parked")
			gauge(c.jobsLate, s.Late.Seconds(), s.Kind)
			counter(c.jobOutcomes, s.Done, s.Kind, "done")
			counter(c.jobOutcomes, s.Retried, s.Kind, "retried")
			counter(c.jobOutcomes, s.ParkedHere, s.Kind, "parked")
		}
	}
}

func nameOf(v any) string {
	if m, ok := v.(gosei.Module); ok {
		return m.Name()
	}
	return ""
}
