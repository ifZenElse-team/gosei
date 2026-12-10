package rpc

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
)

// clientMetrics are the metrics of one Client: the calls, by method and
// final code, and their duration, every attempt and wait included. The
// client is a constant label, so that the clients of an application are
// series of the same metrics.
type clientMetrics struct {
	requestsTotal   *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
}

func newClientMetrics(client string) *clientMetrics {
	labels := prometheus.Labels{"client": client}
	return &clientMetrics{
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Subsystem:   "grpc_client",
			Name:        "requests_total",
			Help:        "gRPC calls made to another service, by client, service, method and final status code.",
			ConstLabels: labels,
		}, []string{"grpc_service", "grpc_method", "code"}),
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Subsystem:   "grpc_client",
			Name:        "request_duration_seconds",
			Help:        "Duration of gRPC calls made to another service in seconds, every attempt included, by client, service and method.",
			Buckets:     prometheus.DefBuckets,
			ConstLabels: labels,
		}, []string{"grpc_service", "grpc_method"}),
	}
}

// register registers the collectors with the registry of the module that
// serves metrics, as the server does (see MetricsRegisterer).
func (m *clientMetrics) register(ctx context.Context, app *gosei.App, log *slog.Logger) {
	if app == nil {
		return
	}
	for _, r := range gosei.Find[MetricsRegisterer](app) {
		reg := r.Registerer()
		if reg == nil {
			continue
		}
		for _, c := range []prometheus.Collector{m.requestsTotal, m.requestDuration} {
			if err := reg.Register(c); err != nil {
				var already prometheus.AlreadyRegisteredError
				if !errors.As(err, &already) {
					log.WarnContext(ctx, "grpc.client.metrics.not_registered", "err", err)
				}
			}
		}
		return
	}
}

func (m *clientMetrics) observe(fullMethod string, err error, d time.Duration) {
	service, method := splitMethod(fullMethod)
	m.requestsTotal.WithLabelValues(service, method, status.Code(err).String()).Inc()
	m.requestDuration.WithLabelValues(service, method).Observe(d.Seconds())
}
