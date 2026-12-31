package web

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/httpclient"
)

// clientCollector serves the statistics of the calls to other services
// (modules implementing httpclient.Monitored), read when /metrics is
// scraped: the core has no Prometheus dependency. The labels are the names
// of the clients — of the code — and the outcomes, so the number of series
// is bounded.
type clientCollector struct {
	clients []httpclient.Monitored

	requests, retries, duration *prometheus.Desc
}

func newClientCollector(app *gosei.App, labels prometheus.Labels) *clientCollector {
	clients := gosei.Find[httpclient.Monitored](app)
	if len(clients) == 0 {
		return nil
	}
	desc := func(name, help string, vars ...string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName("", "http_client", name), help, vars, labels)
	}
	return &clientCollector{
		clients:  clients,
		requests: desc("requests_total", "Calls to other services, by client and outcome: 2xx, 3xx, 4xx, 5xx, timeout, cancelled, unreachable. A call is one, however many attempts it took.", "client", "outcome"),
		retries:  desc("retries_total", "Attempts of calls to other services after the first, by client.", "client"),
		duration: desc("request_duration_seconds", "Duration of the calls to other services until their answer, retries and the waits between them included, by client.", "client"),
	}
}

// Describe implements prometheus.Collector.
func (c *clientCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.requests
	ch <- c.retries
	ch <- c.duration
}

// Collect implements prometheus.Collector.
func (c *clientCollector) Collect(ch chan<- prometheus.Metric) {
	for _, client := range c.clients {
		s := client.CallStats()
		for outcome, n := range s.Outcomes {
			ch <- prometheus.MustNewConstMetric(c.requests, prometheus.CounterValue, float64(n), s.Client, outcome)
		}
		ch <- prometheus.MustNewConstMetric(c.retries, prometheus.CounterValue, float64(s.Retries), s.Client)
		ch <- prometheus.MustNewConstHistogram(c.duration, s.Count, s.Sum.Seconds(), s.Buckets, s.Client)
	}
}
