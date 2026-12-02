package web_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
)

// records keeps every log record, for a test to look at.
type records struct {
	mu   sync.Mutex
	list []slog.Record
}

func (r *records) Enabled(context.Context, slog.Level) bool { return true }

func (r *records) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, rec.Clone())
	return nil
}

func (r *records) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *records) WithGroup(string) slog.Handler      { return r }

// accessRecord returns the access-log record of the request to path.
func (r *records) accessRecord(t *testing.T, path string) slog.Record {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.list {
		if rec.Message != "http.request.completed" {
			continue
		}
		found := false
		rec.Attrs(func(a slog.Attr) bool {
			found = a.Key == "path" && a.Value.String() == path
			return !found
		})
		if found {
			return rec
		}
	}
	t.Fatalf("no access-log record for %s", path)
	return slog.Record{}
}

func attrInt(rec slog.Record, key string) int64 {
	var v int64 = -1
	rec.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			v = a.Value.Int64()
			return false
		}
		return true
	})
	return v
}

// goneError carries a status the way Huma's errors do, without being a
// web.Problem.
type goneError struct{}

func (goneError) Error() string  { return "the order was archived" }
func (goneError) GetStatus() int { return http.StatusGone }

// failing is a module whose plain routes and pages end with every kind of
// error a handler outside Huma can return.
type failing struct{}

func (failing) Name() string { return "failing" }

var handlerErrors = map[string]error{
	"not-found":  web.NotFound("order_not_found", "no such order"),
	"conflict":   web.Conflict("order_taken", "the order is taken"),
	"status":     goneError{},
	"fiber":      fiber.NewError(http.StatusTeapot, "short and stout"),
	"plain":      errors.New("pq: connection refused"),
	"wrapped":    fmt.Errorf("load order: %w", web.NotFound("order_not_found", "no such order")),
	"canceled":   fmt.Errorf("load order: %w", context.Canceled),
	"server-err": web.Error(http.StatusServiceUnavailable, "", "the store is down"),
}

func (failing) Routes(r *web.Router) {
	for name, err := range handlerErrors {
		r.Fiber().Get("/plain/"+name, func(fiber.Ctx) error { return err })
		// A page fails like a plain route; what differs is that the error
		// is answered with the error page of the views.
		r.Fiber().Get("/page/"+name, func(fiber.Ctx) error { return err })
	}
	r.Fiber().Get("/boom", func(fiber.Ctx) error { panic("nil pointer in handler") })
}

// TestResponseLogAndMetricsAgreeOnTheStatus guards that the status the
// client gets is the one the access log and the metrics record, for every
// kind of error a plain route or a page can return.
func TestResponseLogAndMetricsAgreeOnTheStatus(t *testing.T) {
	logs := &records{}
	pages := view.New(view.Config{}, fstest.MapFS{
		"templates/layout.html": &fstest.MapFile{Data: []byte(`{{block "content" .}}{{end}}`)},
		"templates/home.html":   &fstest.MapFile{Data: []byte(`{{define "content"}}home{{end}}`)},
		"templates/error.html":  &fstest.MapFile{Data: []byte(`{{define "content"}}{{.Status}} {{.Code}}{{end}}`)},
	})
	server := web.New(web.Config{Host: "127.0.0.1"}, web.WithViews(pages))
	app := gosei.New(gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(slog.New(logs)))
	app.Use(pages, failing{}).Use(server)
	goseitest.Run(t, app)
	base := "http://" + server.Addr()

	get := func(path, accept string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode, res.Header.Get("Content-Type")
	}

	wantStatus := map[string]int{
		"not-found":  http.StatusNotFound,
		"conflict":   http.StatusConflict,
		"status":     http.StatusGone,
		"fiber":      http.StatusTeapot,
		"plain":      http.StatusInternalServerError,
		"wrapped":    http.StatusNotFound,
		"canceled":   499,
		"server-err": http.StatusServiceUnavailable,
	}

	type request struct {
		path, route, accept string
		status              int
		// uncounted: a panic unwinds past the metrics middleware, which
		// sits inside recovery, so it is not in http_requests_total.
		uncounted bool
	}
	var requests []request
	for name, status := range wantStatus {
		requests = append(requests,
			request{path: "/plain/" + name, route: "/plain/" + name, status: status},
			// A page is opened by a browser: the error comes back as a page.
			request{path: "/page/" + name, route: "/page/" + name, accept: "text/html", status: status},
		)
	}
	requests = append(requests,
		request{path: "/boom", route: "/boom", status: http.StatusInternalServerError, uncounted: true},
		request{path: "/no/such/route", route: "unknown", status: http.StatusNotFound},
		request{path: "/no/such/page", route: "unknown", accept: "text/html", status: http.StatusNotFound},
	)

	for _, r := range requests {
		got, contentType := get(r.path, r.accept)
		if got != r.status {
			t.Errorf("%s: response status %d, want %d", r.path, got, r.status)
		}
		if wantHTML := r.accept != ""; wantHTML != strings.HasPrefix(contentType, "text/html") {
			t.Errorf("%s: Content-Type %q, want the error page only for a browser", r.path, contentType)
		}
	}

	metricsReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+web.PathMetrics, nil)
	res, err := http.DefaultClient.Do(metricsReq)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	metrics := string(body)

	for _, r := range requests {
		rec := logs.accessRecord(t, r.path)
		if got := attrInt(rec, "status"); got != int64(r.status) {
			t.Errorf("%s: access log status=%d, want %d", r.path, got, r.status)
		}
		// 4xx are the client's problem: only 5xx are logged as errors.
		wantLevel := slog.LevelInfo
		if r.status >= http.StatusInternalServerError {
			wantLevel = slog.LevelError
		}
		if rec.Level != wantLevel {
			t.Errorf("%s: access log level %s, want %s", r.path, rec.Level, wantLevel)
		}
		if r.uncounted {
			continue
		}
		metric := fmt.Sprintf(`http_requests_total{method="GET",path=%q,service="test",status="%d"}`, r.route, r.status)
		if !strings.Contains(metrics, metric) {
			t.Errorf("%s: metrics lack %s", r.path, metric)
		}
	}
	if t.Failed() {
		t.Logf("metrics:\n%s", metrics)
	}
}
