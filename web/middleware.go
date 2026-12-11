package web

import (
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/problem"
)

// requestID takes X-Request-Id from the client when it looks sane
// (logger.ValidRequestID) and generates one otherwise. The id is put into
// the request context (the logger picks it up), the request headers (a
// proxy forwards it upstream) and the response headers (the client can
// quote it to support). The first ID a server replaces is logged, with the
// reason and without the value, so that a client whose IDs are lost can
// be told why; the response always carries the ID in use.
//
// The trace ID of a valid W3C traceparent goes into the context too, so
// that the records of the request carry trace_id and the calls it makes
// through package httpclient carry the trace on. Without one, the request
// has no trace ID: the server does not start traces.
func (s *Server) requestID() fiber.Handler {
	return func(c fiber.Ctx) error {
		id := c.Get(HeaderRequestID)
		replaced, sent := id != "" && !logger.ValidRequestID(id), len(id)
		if !logger.ValidRequestID(id) {
			id = uuid.NewString()
		}
		c.Request().Header.Set(HeaderRequestID, id)
		c.Set(HeaderRequestID, id)
		ctx := logger.WithRequestID(c.Context(), id)
		if trace, ok := logger.TraceIDFromTraceparent(c.Get(logger.HeaderTraceparent)); ok {
			ctx = logger.WithTraceID(ctx, trace)
		}
		c.SetContext(ctx)
		if replaced {
			s.replacedID.Do(func() {
				reason := "longer than " + strconv.Itoa(logger.MaxRequestIDLength) + " characters"
				if sent <= logger.MaxRequestIDLength {
					reason = "characters other than ASCII letters, digits, - and _"
				}
				s.log.WarnContext(ctx, "http.request_id.replaced", "header", HeaderRequestID, "reason", reason,
					"detail", "a request ID the server does not keep is replaced by a generated one, in the response too; only the first is logged")
			})
		}
		return c.Next()
	}
}

// accessLog writes one record per served request.
//
// An error returned by a later handler is answered here, by the error
// handler, rather than after the chain unwinds: the record then carries the
// status and the size of the response the client gets. The error is still
// logged, and nothing outside the access log (the request id) acts on it.
//
// A streamed response (stream.go) is logged when its stream ends: its
// latency is the whole of it, its bytes those sent, and the error that cut
// it short, if one did — not when the handler returns, before a byte of
// the body is written.
func (s *Server) accessLog() fiber.Handler {
	return func(c fiber.Ctx) error {
		if isBuiltinPath(c.Path()) {
			return c.Next()
		}
		start := time.Now()
		err := c.Next()
		var answerErr error
		if err != nil {
			answerErr = s.errorHandler(c, err)
		}
		status := c.Response().StatusCode()
		if answerErr != nil {
			// Fiber answers what the error handler could not.
			status = responseStatus(c, answerErr)
		}

		ctx := c.Context()
		attrs := []slog.Attr{
			slog.String("method", c.Method()),
			slog.String("path", c.Path()),
			slog.Int("status", status),
		}
		tail := []slog.Attr{
			slog.String("ip", s.clientIP(c)),
			slog.String("user_agent", c.Get(fiber.HeaderUserAgent)),
		}
		if err != nil {
			text := err.Error()
			if unreadableRequest(err) {
				text = errUnreadableRequest.Error()
			}
			tail = append(tail, slog.String("error", text))
		}
		record := func(dur time.Duration, bytes int64, more ...slog.Attr) {
			attrs := append(attrs, slog.Int64("latency_ms", dur.Milliseconds()), slog.Int64("bytes", bytes))
			attrs = append(append(attrs, tail...), more...)
			if s.cfg.SlowThreshold > 0 && dur >= s.cfg.SlowThreshold {
				attrs = append(attrs, slog.Bool("slow", true))
			}
			// 4xx are the client's problem and normal under load; only 5xx are errors.
			level := slog.LevelInfo
			if status >= fiber.StatusInternalServerError {
				level = slog.LevelError
			}
			s.log.LogAttrs(ctx, level, "http.request.completed", attrs...)
		}
		if stream := streamOf(c); stream != nil {
			stream.whenDone(func(n int64, werr error) {
				more := []slog.Attr{slog.Bool("streamed", true)}
				if werr != nil {
					more = append(more, slog.String("stream_error", werr.Error()))
				}
				record(time.Since(start), n, more...)
			})
			return answerErr
		}
		record(time.Since(start), int64(bodySize(c)))
		return answerErr
	}
}

// bodySize is the size of the body of the response as it is sent. A
// stream the server does not track (set on fasthttp's response directly)
// is not read — that would hold the stream back until it ends — and its
// size is its Content-Length, -1 when that is not known in advance.
func bodySize(c fiber.Ctx) int {
	res := c.Response()
	if res.IsBodyStream() {
		return res.Header.ContentLength()
	}
	return len(res.Body())
}

// recovery turns a panic in a handler into a logged 500.
func (s *Server) recovery() fiber.Handler {
	return func(c fiber.Ctx) (err error) {
		defer func() {
			if r := recover(); r != nil {
				s.log.LogAttrs(c.Context(), slog.LevelError, "http.panic.recovered",
					slog.String("panic", fmt.Sprint(r)),
					slog.String("method", c.Method()),
					slog.String("path", c.Path()),
					slog.String("stack", string(debug.Stack())),
				)
				err = fiber.ErrInternalServerError
			}
		}()
		return c.Next()
	}
}

// statusClientClosedRequest is the status of a request whose client went
// away before the answer (the nginx convention).
const statusClientClosedRequest = problem.StatusClientClosedRequest

// responseStatus is the final status of a request as seen from a
// middleware. Fiber hands a returned error to the error handler only after
// the middleware chain unwinds, so the status of the error takes precedence
// over the response; problemFor resolves it exactly as the error handler
// does.
func responseStatus(c fiber.Ctx, err error) int {
	if err == nil {
		return c.Response().StatusCode()
	}
	return problemFor(err).Status
}

// routePattern is the pattern of the matched route ("/users/:id"), or
// "unknown" when no route matched — so that scanners probing random URLs
// do not blow up the cardinality of the metrics.
func routePattern(c fiber.Ctx) string {
	route := c.Route()
	if !c.Matched() || route == nil || route.Path == "" {
		return "unknown"
	}
	return route.Path
}

func isBuiltinPath(p string) bool {
	return p == PathLive || p == PathReady || p == PathMetrics
}

type metrics struct {
	registry        *prometheus.Registry
	requestsTotal   *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
	inFlight        prometheus.Gauge
}

// serviceLabels are the constant labels of every metric of the server.
func serviceLabels(service string) prometheus.Labels {
	labels := prometheus.Labels{}
	if service != "" {
		labels["service"] = service
	}
	return labels
}

func newMetrics(service string) *metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	labels := serviceLabels(service)
	m := &metrics{
		registry: reg,
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Subsystem:   "http",
			Name:        "requests_total",
			Help:        "HTTP requests processed, by method, route pattern and status code.",
			ConstLabels: labels,
		}, []string{"method", "path", "status"}),
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Subsystem:   "http",
			Name:        "request_duration_seconds",
			Help:        "HTTP request latency in seconds, by method and route pattern.",
			Buckets:     prometheus.DefBuckets,
			ConstLabels: labels,
		}, []string{"method", "path"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Subsystem:   "http",
			Name:        "requests_in_flight",
			Help:        "HTTP requests currently being served.",
			ConstLabels: labels,
		}),
	}
	reg.MustRegister(m.requestsTotal, m.requestDuration, m.inFlight)
	return m
}

func (m *metrics) middleware() fiber.Handler {
	return func(c fiber.Ctx) error {
		if isBuiltinPath(c.Path()) {
			return c.Next()
		}
		m.inFlight.Inc()
		start := time.Now()
		err := c.Next()

		method, path, status := c.Method(), routePattern(c), strconv.Itoa(responseStatus(c, err))
		done := func() {
			m.requestsTotal.WithLabelValues(method, path, status).Inc()
			m.requestDuration.WithLabelValues(method, path).Observe(time.Since(start).Seconds())
			m.inFlight.Dec()
		}
		// A streamed response is in flight until its stream ends.
		if stream := streamOf(c); stream != nil && err == nil {
			stream.whenDone(func(int64, error) { done() })
			return nil
		}
		done()
		return err
	}
}

func (m *metrics) handler() fiber.Handler {
	return adaptor.HTTPHandler(promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{
		Registry:          m.registry,
		EnableOpenMetrics: true,
	}))
}
