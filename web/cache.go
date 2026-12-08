package web

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
)

// cacheCollector serves the statistics of the cache stores of the
// application (modules implementing cache.Monitored), read when /metrics is
// scraped: the core keeps plain counters and has no Prometheus dependency.
type cacheCollector struct {
	stores []monitoredStore

	hits, misses, loads, loadErrors, errors, available *prometheus.Desc
}

type monitoredStore struct {
	name    string
	monitor *cache.Monitor
}

func newCacheCollector(app *gosei.App, labels prometheus.Labels) *cacheCollector {
	var stores []monitoredStore
	for _, m := range app.Modules() {
		if mon, ok := m.(cache.Monitored); ok && mon.Monitor() != nil {
			stores = append(stores, monitoredStore{name: m.Name(), monitor: mon.Monitor()})
		}
	}
	if len(stores) == 0 {
		return nil
	}
	desc := func(name, help string, vars ...string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName("", "cache", name), help, vars, labels)
	}
	byNamespace := []string{"store", "namespace"}
	return &cacheCollector{
		stores:     stores,
		hits:       desc("hits_total", "Cache lookups answered from the store, by namespace.", byNamespace...),
		misses:     desc("misses_total", "Cache lookups that found nothing usable, by namespace.", byNamespace...),
		loads:      desc("loads_total", "Loads from the source after a miss, by namespace; concurrent callers sharing one load count once.", byNamespace...),
		loadErrors: desc("load_errors_total", "Loads from the source that failed, by namespace.", byNamespace...),
		errors:     desc("errors_total", "Failures of the cache store, operations skipped while it was down, values that did not encode or decode, by namespace.", byNamespace...),
		available:  desc("available", "1 while the cache store works, 0 from a failure until it works again.", "store"),
	}
}

// Describe implements prometheus.Collector.
func (c *cacheCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.hits, c.misses, c.loads, c.loadErrors, c.errors, c.available} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *cacheCollector) Collect(ch chan<- prometheus.Metric) {
	for _, s := range c.stores {
		up := 0.0
		if s.monitor.Available() {
			up = 1
		}
		ch <- prometheus.MustNewConstMetric(c.available, prometheus.GaugeValue, up, s.name)
		for _, st := range s.monitor.Stats() {
			for _, m := range []struct {
				desc  *prometheus.Desc
				value uint64
			}{
				{c.hits, st.Hits}, {c.misses, st.Misses}, {c.loads, st.Loads},
				{c.loadErrors, st.LoadErrors}, {c.errors, st.Errors},
			} {
				ch <- prometheus.MustNewConstMetric(m.desc, prometheus.CounterValue, float64(m.value), s.name, st.Namespace)
			}
		}
	}
}
