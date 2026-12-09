package rpc

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"

	"github.com/ifzenelse-team/gosei"
)

// MetricsRegisterer is implemented by a module that serves Prometheus
// metrics: the HTTP server of the web module, whose /metrics then carries
// the metrics of the gRPC server too. The gRPC server finds it among the
// modules of the application, so that it needs no import of web.
type MetricsRegisterer interface {
	Registerer() prometheus.Registerer
}

type metrics struct {
	server          *Server
	requestsTotal   *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
	inFlight        prometheus.Gauge
	panics          prometheus.Counter
}

func newMetrics(service string) *metrics {
	labels := prometheus.Labels{}
	if service != "" {
		labels["service"] = service
	}
	return &metrics{
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Subsystem:   "grpc",
			Name:        "requests_total",
			Help:        "gRPC calls handled, by service, method and status code.",
			ConstLabels: labels,
		}, []string{"grpc_service", "grpc_method", "code"}),
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Subsystem:   "grpc",
			Name:        "request_duration_seconds",
			Help:        "gRPC call latency in seconds, by service and method.",
			Buckets:     prometheus.DefBuckets,
			ConstLabels: labels,
		}, []string{"grpc_service", "grpc_method"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Subsystem:   "grpc",
			Name:        "requests_in_flight",
			Help:        "gRPC calls currently being handled.",
			ConstLabels: labels,
		}),
		panics: prometheus.NewCounter(prometheus.CounterOpts{
			Subsystem:   "grpc",
			Name:        "panics_recovered_total",
			Help:        "Panics in gRPC handlers recovered and answered with INTERNAL.",
			ConstLabels: labels,
		}),
	}
}

// registerMetrics registers the collectors with the registry of the module
// that serves metrics, when there is one. It runs in Start, when every
// module has been initialised and the registry of the HTTP server exists.
// Without such a module the metrics are kept but not served.
func (s *Server) registerMetrics(ctx context.Context) {
	m := s.metrics
	for _, r := range gosei.Find[MetricsRegisterer](s.app) {
		reg := r.Registerer()
		if reg == nil {
			continue
		}
		for _, c := range []prometheus.Collector{m.requestsTotal, m.requestDuration, m.inFlight, m.panics} {
			if err := reg.Register(c); err != nil {
				var already prometheus.AlreadyRegisteredError
				if !errors.As(err, &already) {
					s.log.WarnContext(ctx, "grpc.metrics.not_registered", "err", err)
				}
			}
		}
		return
	}
	s.log.DebugContext(ctx, "grpc.metrics.not_served", "hint", "no module serves Prometheus metrics; the HTTP server of the web module does")
}

func (m *metrics) observe(s *Server, ctx context.Context, fullMethod string, err error, start time.Time) {
	service, method := splitMethod(fullMethod)
	m.requestsTotal.WithLabelValues(service, method, s.statusFor(ctx, err).Code().String()).Inc()
	m.requestDuration.WithLabelValues(service, method).Observe(time.Since(start).Seconds())
}

func (m *metrics) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	m.inFlight.Inc()
	defer m.inFlight.Dec()
	start := time.Now()
	resp, err := handler(ctx, req)
	m.observe(m.server, ctx, info.FullMethod, err, start)
	return resp, err
}

func (m *metrics) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	m.inFlight.Inc()
	defer m.inFlight.Dec()
	start := time.Now()
	err := handler(srv, ss)
	m.observe(m.server, ss.Context(), info.FullMethod, err, start)
	return err
}
