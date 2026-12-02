package web_test

import (
	"bufio"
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
	r.Fiber().Get("/ok", func(c fiber.Ctx) error { return c.SendString("all is well") })
}

// TestResponseLogAndMetricsAgreeOnTheStatus guards that the status the
// client gets is the one the access log and the metrics record, for every
// kind of error a plain route or a page can return and for a panic, and
// that the size in the access log is the size of the body the client got.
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

	get := func(path, accept string) (int, string, int) {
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
		n, _ := io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode, res.Header.Get("Content-Type"), int(n)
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
		size                int // the size of the body the client got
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
		request{path: "/boom", route: "/boom", status: http.StatusInternalServerError},
		request{path: "/ok", route: "/ok", status: http.StatusOK},
		request{path: "/no/such/route", route: "unknown", status: http.StatusNotFound},
		request{path: "/no/such/page", route: "unknown", accept: "text/html", status: http.StatusNotFound},
	)

	for i, r := range requests {
		got, contentType, size := get(r.path, r.accept)
		requests[i].size = size
		if got != r.status {
			t.Errorf("%s: response status %d, want %d", r.path, got, r.status)
		}
		if size == 0 {
			t.Errorf("%s: the response has no body", r.path)
		}
		if r.status == http.StatusOK {
			continue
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
		// The size is the one of the body the client got, error pages and
		// problems written by the error handler included.
		if got := attrInt(rec, "bytes"); got != int64(r.size) {
			t.Errorf("%s: access log bytes=%d, the client got %d", r.path, got, r.size)
		}
		// A panic is counted as the 500 it is answered with.
		metric := fmt.Sprintf(`http_requests_total{method="GET",path=%q,service="test",status="%d"}`, r.route, r.status)
		if !strings.Contains(metrics, metric) {
			t.Errorf("%s: metrics lack %s", r.path, metric)
		}
	}
	// Every request has ended, the one that panicked included.
	if !strings.Contains(metrics, `http_requests_in_flight{service="test"} 0`) {
		t.Error("http_requests_in_flight is not back to 0")
	}
	if t.Failed() {
		t.Logf("metrics:\n%s", metrics)
	}
}

// streaming is a module with a route that streams its body.
type streaming struct{ release chan struct{} }

func (streaming) Name() string { return "streaming" }

func (s streaming) Routes(r *web.Router) {
	r.Fiber().Get("/stream", func(c fiber.Ctx) error {
		c.Response().SetBodyStreamWriter(func(w *bufio.Writer) {
			_, _ = w.WriteString("first\n")
			_ = w.Flush()
			<-s.release
			_, _ = w.WriteString("second\n")
		})
		return nil
	})
}

// TestAccessLogLeavesAStreamAlone guards that the access log does not read a
// streamed body to learn its size: that would hold the stream back until it
// ends, or forever.
func TestAccessLogLeavesAStreamAlone(t *testing.T) {
	logs := &records{}
	stream := streaming{release: make(chan struct{})}
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := gosei.New(gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(slog.New(logs)))
	app.Use(stream).Use(server)
	goseitest.Run(t, app)

	first := make(chan string, 1)
	go func() {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+server.Addr()+"/stream", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			first <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		line, _ := bufio.NewReader(res.Body).ReadString('\n')
		first <- line
		_, _ = io.Copy(io.Discard, res.Body)
	}()
	select {
	case line := <-first:
		if line != "first\n" {
			t.Errorf("got %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Error("the first chunk did not arrive while the stream was open")
	}
	close(stream.release)

	// The length of a stream is not known in advance: -1.
	logged := func() bool {
		logs.mu.Lock()
		defer logs.mu.Unlock()
		for _, rec := range logs.list {
			if rec.Message == "http.request.completed" {
				return true
			}
		}
		return false
	}
	for deadline := time.Now().Add(5 * time.Second); !logged() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := attrInt(logs.accessRecord(t, "/stream"), "bytes"); got != -1 {
		t.Errorf("bytes=%d, want -1 for a stream", got)
	}
}

// legacy is a module whose plain routes keep the error shape of an existing
// API: {"error": "…"}.
type legacy struct{}

func (legacy) Name() string { return "legacy" }

func (legacy) Routes(r *web.Router) {
	r.Fiber().Get("/feedback/:id", func(c fiber.Ctx) error {
		return fiber.NewError(http.StatusNotFound, "feedback not found")
	})
}

// legacyErrors answers every error in the shape of the existing API. It runs
// inside the access log and the metrics, so both record what it writes.
func legacyErrors(c fiber.Ctx) error {
	err := c.Next()
	if err == nil {
		return nil
	}
	status, message := http.StatusInternalServerError, "Internal Server Error"
	var fe *fiber.Error
	if errors.As(err, &fe) {
		status, message = fe.Code, fe.Message
	}
	return c.Status(status).JSON(fiber.Map{"error": message})
}

// TestAMiddlewareKeepsAnErrorShapeOfItsOwn guards what docs/http.md promises
// to an application that keeps an existing contract: a middleware of
// web.WithMiddleware answers the errors of plain routes, of unknown routes
// and of wrong methods in its own shape, and the access log and the metrics
// record the response it wrote.
func TestAMiddlewareKeepsAnErrorShapeOfItsOwn(t *testing.T) {
	logs := &records{}
	server := web.New(web.Config{Host: "127.0.0.1"}, web.WithMiddleware(legacyErrors))
	app := gosei.New(gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(slog.New(logs)))
	app.Use(legacy{}).Use(server)
	goseitest.Run(t, app)
	base := "http://" + server.Addr()

	for _, tc := range []struct {
		method, path string
		status       int
		body         string
	}{
		{http.MethodGet, "/feedback/7", http.StatusNotFound, `{"error":"feedback not found"}`},
		{http.MethodGet, "/nope", http.StatusNotFound, `{"error":"Not Found"}`},
		{http.MethodPost, web.PathLive, http.StatusMethodNotAllowed, `{"error":"Method Not Allowed"}`},
	} {
		req, _ := http.NewRequestWithContext(context.Background(), tc.method, base+tc.path, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != tc.status || string(body) != tc.body {
			t.Errorf("%s %s: %d %s, want %d %s", tc.method, tc.path, res.StatusCode, body, tc.status, tc.body)
		}
		if tc.path == web.PathLive {
			continue // the paths of the probes are left out of the access log
		}
		rec := logs.accessRecord(t, tc.path)
		if got := attrInt(rec, "status"); got != int64(tc.status) {
			t.Errorf("%s: access log status=%d", tc.path, got)
		}
		if got := attrInt(rec, "bytes"); got != int64(len(body)) {
			t.Errorf("%s: access log bytes=%d, the client got %d", tc.path, got, len(body))
		}
	}
}
