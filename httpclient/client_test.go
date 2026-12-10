package httpclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/httpclient/httpclienttest"
	"github.com/ifzenelse-team/gosei/logger"
)

const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"

// logBuffer collects the JSON records of a logger written from several
// goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// records returns the records whose message starts with prefix.
func (b *logBuffer) records(t *testing.T, prefix string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("a log line is not JSON: %v\n%s", err, line)
		}
		if msg, _ := rec["msg"].(string); strings.HasPrefix(msg, prefix) {
			out = append(out, rec)
		}
	}
	return out
}

// run registers the client in an application named "shop" that logs into
// the returned buffer, and runs it for the test.
func run(t *testing.T, client *httpclient.Client, modules ...gosei.Module) *logBuffer {
	t.Helper()
	logs := &logBuffer{}
	app := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Service: "shop", Level: slog.LevelDebug, Output: logs})))
	app.Use(client)
	app.Use(modules...)
	goseitest.Run(t, app)
	return logs
}

func get(t *testing.T, ctx context.Context, c *httpclient.Client, target string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res
}

func TestForwardsTheIDsOfTheContextAndLogsTheCall(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /orders/{id}", httpclienttest.JSON(http.StatusOK, map[string]any{"id": 7}))
	client := httpclient.New("orders", remote.Config())
	logs := run(t, client)

	ctx := logger.WithRequestID(context.Background(), "req-12345678")
	ctx = logger.WithTraceID(ctx, traceID)
	ctx = logger.WithUserID(ctx, "user-1")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/orders/7?token=s3cr3t", nil)
	req.Header.Set("Authorization", "Bearer s3cr3t")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	sent := remote.Requests()
	if len(sent) != 1 {
		t.Fatalf("%d requests, want 1", len(sent))
	}
	h := sent[0].Header
	if got := h.Get("X-Request-Id"); got != "req-12345678" {
		t.Errorf("X-Request-Id = %q", got)
	}
	if got, ok := logger.TraceIDFromTraceparent(h.Get("traceparent")); !ok || got != traceID {
		t.Errorf("traceparent = %q, want one with the trace ID of the context", h.Get("traceparent"))
	}
	if got := h.Get("User-Agent"); got != "shop (gosei)" {
		t.Errorf("User-Agent = %q, want the name of the application", got)
	}
	if sent[0].Path != "/orders/7" || sent[0].Query != "token=s3cr3t" {
		t.Errorf("sent %s?%s", sent[0].Path, sent[0].Query)
	}

	recs := logs.records(t, "http.client.")
	if len(recs) != 1 {
		t.Fatalf("%d records of the call, want 1:\n%s", len(recs), logs)
	}
	rec := recs[0]
	want := map[string]any{
		"msg": "http.client.completed", "level": "INFO", "client": "orders", "method": "GET",
		"host": strings.TrimPrefix(remote.URL, "http://"), "path": "/orders/7", "status": float64(200),
		"attempt": float64(1), "request_id": "req-12345678", "trace_id": traceID, "user_id": "user-1",
		"service": "shop",
	}
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("%s = %v, want %v; record: %v", k, rec[k], v, rec)
		}
	}
	if _, ok := rec["latency_ms"].(float64); !ok {
		t.Errorf("latency_ms missing: %v", rec)
	}
	if strings.Contains(logs.String(), "s3cr3t") {
		t.Errorf("the query and the headers of a call must not be logged:\n%s", logs)
	}
}

func TestHeadersOfTheCallerWin(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /")
	client := httpclient.New("remote", remote.Config())

	ctx := logger.WithRequestID(context.Background(), "from-the-context")
	ctx = logger.WithTraceID(ctx, "not-a-w3c-trace-id")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "set-by-the-caller")
	req.Header.Set("User-Agent", "sdk/1.0")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	h := remote.Requests()[0].Header
	if h.Get("X-Request-Id") != "set-by-the-caller" || h.Get("User-Agent") != "sdk/1.0" {
		t.Errorf("headers set by the caller were replaced: %v", h)
	}
	if h.Get("traceparent") != "" {
		t.Errorf("a trace ID that is not a W3C one is not sent, got traceparent %q", h.Get("traceparent"))
	}
	if req.Header.Get("traceparent") != "" || len(req.Header) != 2 {
		t.Errorf("the request of the caller was modified: %v", req.Header)
	}
}

func TestUnregisteredClientWorksAndNamesGosei(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /")
	client := httpclient.New("remote", remote.Config())
	get(t, context.Background(), client, "/")
	if ua := remote.Requests()[0].Header.Get("User-Agent"); ua != "gosei" {
		t.Errorf("User-Agent = %q", ua)
	}
}

// reporter calls the remote service from a handler of orders.created.
type reporter struct {
	client *httpclient.Client
	done   chan error
}

type orderCreated struct {
	ID int `json:"id"`
}

func (orderCreated) EventName() string { return "orders.created" }

func (*reporter) Name() string { return "reporter" }

func (r *reporter) Subscribe(s *events.Subscriptions) {
	events.On(s, func(ctx context.Context, e orderCreated) error {
		d, _ := events.DeliveryFrom(ctx)
		req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/reports", e)
		if err != nil {
			return err
		}
		req.Header.Set(httpclient.HeaderIdempotencyKey, d.ID)
		err = r.client.DoJSON(req, nil)
		r.done <- err
		return err
	})
}

func TestForwardsTheIDsFromAnEventHandler(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("POST /reports", httpclienttest.Status(http.StatusServiceUnavailable), httpclienttest.Status(http.StatusAccepted))
	client := httpclient.New("reports", remote.Config())
	bus := events.NewBus(events.BusConfig{})
	rep := &reporter{client: client, done: make(chan error, 1)}
	logs := run(t, client, rep, bus)

	ctx := logger.WithRequestID(context.Background(), "req-of-the-publisher")
	ctx = logger.WithTraceID(ctx, traceID)
	if err := bus.Publish(ctx, orderCreated{ID: 7}); err != nil {
		t.Fatal(err)
	}
	if err := <-rep.done; err != nil {
		t.Fatalf("the handler failed: %v", err)
	}

	sent := remote.Wait(t, 2)
	if len(sent) != 2 {
		t.Fatalf("%d requests, want 2: the POST with an idempotency key is retried", len(sent))
	}
	for i, r := range sent {
		if r.Header.Get("X-Request-Id") != "req-of-the-publisher" {
			t.Errorf("request %d: X-Request-Id = %q", i+1, r.Header.Get("X-Request-Id"))
		}
		if got, _ := logger.TraceIDFromTraceparent(r.Header.Get("traceparent")); got != traceID {
			t.Errorf("request %d: traceparent = %q", i+1, r.Header.Get("traceparent"))
		}
		if len(r.Header.Get("Idempotency-Key")) != 36 || r.Header.Get("Idempotency-Key") != sent[0].Header.Get("Idempotency-Key") {
			t.Errorf("request %d: Idempotency-Key = %q, want the event ID", i+1, r.Header.Get("Idempotency-Key"))
		}
		var body orderCreated
		r.JSON(t, &body)
		if body.ID != 7 || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request %d: body %s, Content-Type %q", i+1, r.Body, r.Header.Get("Content-Type"))
		}
	}
	for _, rec := range logs.records(t, "http.client.") {
		if rec["request_id"] != "req-of-the-publisher" || rec["trace_id"] != traceID {
			t.Errorf("a record of the call misses the IDs of the handler: %v", rec)
		}
	}
}

func TestBaseURL(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /api/v1/items")

	client := httpclient.New("remote", httpclient.Config{BaseURL: remote.URL + "/api/"})
	get(t, context.Background(), client, "/v1/items?page=2")
	if r := remote.Requests()[0]; r.Path != "/api/v1/items" || r.Query != "page=2" {
		t.Errorf("sent %s?%s, want the path appended to the one of the base URL", r.Path, r.Query)
	}

	// An absolute URL is not touched.
	other := httpclienttest.New(t)
	other.On("GET /elsewhere")
	get(t, context.Background(), client, other.URL+"/elsewhere")
	if len(other.Requests()) != 1 {
		t.Error("an absolute URL must go where it says")
	}

	_, err := httpclient.New("remote", httpclient.Config{}).Get("/v1/items")
	if err == nil || !strings.Contains(err.Error(), "BASE_URL") {
		t.Errorf("a path without a base URL: %v, want an error naming BASE_URL", err)
	}
}

func TestInvalidBaseURLFailsTheStartWithoutTheSecret(t *testing.T) {
	for _, base := range []string{"ftp://user:s3cr3t@host", "notifier:8080", "http://user:s3cr3t@host/?x=1", "http://user:s3cr3t@host:bad port"} {
		client := httpclient.New("notifier", httpclient.Config{BaseURL: base})
		app := goseitest.New()
		app.Use(client)
		err := app.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), `"notifier"`) || !strings.Contains(err.Error(), "BASE_URL") && !strings.Contains(err.Error(), "query") {
			t.Errorf("%s: %v, want an error naming the client and what to do", base, err)
			continue
		}
		if strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("the error leaks the password: %v", err)
		}
		if _, err := client.Get("/x"); err == nil || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("a request with an invalid base URL: %v", err)
		}
	}
}

func TestConfigNamesTheVariableAndCanBeRequired(t *testing.T) {
	var cfg struct {
		Notifier httpclient.Config `required:"BASE_URL"`
	}
	lookup := func(vars map[string]string) config.Option {
		return config.WithLookup(func(k string) (string, bool) { v, ok := vars[k]; return v, ok })
	}

	err := config.Load(&cfg, config.WithFiles(), lookup(nil))
	if err == nil || err.Error() != "NOTIFIER__BASE_URL is required" {
		t.Errorf("without a base URL: %v", err)
	}
	err = config.Load(&cfg, config.WithFiles(), lookup(map[string]string{"NOTIFIER__BASE_URL": "http://user:s3cr3t@notifier:8080?x=1"}))
	if err == nil || !strings.HasPrefix(err.Error(), "NOTIFIER__BASE_URL (") || !strings.Contains(err.Error(), "has a query") || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("with a query: %v", err)
	}
	err = config.Load(&cfg, config.WithFiles(), lookup(map[string]string{"NOTIFIER__BASE_URL": "notaurl"}))
	if err == nil || !strings.HasPrefix(err.Error(), "NOTIFIER__BASE_URL (notaurl) is not an absolute http or https URL") {
		t.Errorf("not a URL: %v", err)
	}
	if err := config.Load(&cfg, config.WithFiles(), lookup(map[string]string{"NOTIFIER__BASE_URL": "http://notifier:8080"})); err != nil {
		t.Errorf("a valid one: %v", err)
	}

	// The example of a problem is the application's, of its own section:
	// never the notifier of another one.
	var two struct {
		Notifier httpclient.Config `required:"BASE_URL"`
		Tracking httpclient.Config `example.BASE_URL:"http://analytics:8080"`
	}
	err = config.Load(&two, config.WithFiles(), lookup(map[string]string{"TRACKING__BASE_URL": "off"}))
	if err == nil || !strings.Contains(err.Error(), "NOTIFIER__BASE_URL is required") ||
		!strings.Contains(err.Error(), "TRACKING__BASE_URL (off) is not an absolute http or https URL; give the scheme, the host and at most a path; e.g. http://analytics:8080") ||
		strings.Contains(err.Error(), "notifier:8080") {
		t.Errorf("a sentinel of the application: %v", err)
	}
}

func TestNewPanicsWithoutAName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New with an empty name must panic")
		}
	}()
	httpclient.New("", httpclient.Config{})
}

// The deadline of the caller's context ends the call in the transport,
// before http.Client's own timer: the error is a timeout all the same.
func TestADeadlineOfTheContextIsATimeout(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /slow", httpclienttest.Response{Delay: 5 * time.Second})
	client := httpclient.New("remote", httpclient.Config{BaseURL: remote.URL, Timeout: 30 * time.Second})
	run(t, client)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/slow", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Do(req)
	var nerr net.Error
	if !errors.As(err, &nerr) || !nerr.Timeout() {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "calling "+remote.URL+"/slow") {
		t.Errorf("err = %v, want the deadline and where the call went", err)
	}
}

func TestTimeout(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /slow", httpclienttest.Response{Delay: 5 * time.Second})
	client := httpclient.New("remote", httpclient.Config{BaseURL: remote.URL, Timeout: 200 * time.Millisecond})
	logs := run(t, client)

	started := time.Now()
	_, err := client.Get("/slow")
	var nerr net.Error
	if !errors.As(err, &nerr) || !nerr.Timeout() {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("the call took %v with a timeout of 200ms", took)
	}
	recs := logs.records(t, "http.client.failed")
	if len(recs) != 1 || recs[0]["level"] != "ERROR" || recs[0]["error"] == nil {
		t.Errorf("a timed-out call is one error record: %v", recs)
	}
}

func TestContextOfTheCaller(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /slow", httpclienttest.Response{Delay: 5 * time.Second})
	client := httpclient.New("remote", remote.Config())
	logs := run(t, client)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/slow", nil)
	if _, err := client.Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline of the context", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "/slow", nil)
	if _, err := client.Do(req); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation of the context", err)
	}
	recs := logs.records(t, "http.client.failed")
	if len(recs) != 2 || recs[0]["level"] != "ERROR" || recs[1]["level"] != "WARN" {
		t.Errorf("a deadline is an error, a cancellation by the caller a warning: %v", recs)
	}
	if len(remote.Requests()) != 2 {
		t.Errorf("a call that ran out of time is not retried: %d requests", len(remote.Requests()))
	}
}

func TestRetriesAnIdempotentRequest(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			remote := httpclienttest.New(t)
			remote.On("PUT /items/1", httpclienttest.Status(status), httpclienttest.Status(status), httpclienttest.Status(http.StatusNoContent))
			client := httpclient.New("remote", remote.Config())
			logs := run(t, client)

			req, _ := httpclient.NewJSONRequest(context.Background(), http.MethodPut, "/items/1", map[string]string{"name": "lamp"})
			if err := client.DoJSON(req, nil); err != nil {
				t.Fatal(err)
			}
			sent := remote.Requests()
			if len(sent) != 3 {
				t.Fatalf("%d requests, want 3", len(sent))
			}
			for _, r := range sent {
				if string(r.Body) != `{"name":"lamp"}` {
					t.Errorf("a retry sent the body %q", r.Body)
				}
			}
			recs := logs.records(t, "http.client.")
			if len(recs) != 3 {
				t.Fatalf("one record per attempt, got %v", recs)
			}
			for i, rec := range recs[:2] {
				if rec["level"] != "WARN" || rec["attempt"] != float64(i+1) || rec["status"] != float64(status) || rec["retry_in_ms"] == nil {
					t.Errorf("attempt %d: %v", i+1, rec)
				}
			}
			if recs[2]["level"] != "INFO" || recs[2]["attempt"] != float64(3) {
				t.Errorf("last attempt: %v", recs[2])
			}
		})
	}
}

func TestDoesNotRetryWhatIsNotSafe(t *testing.T) {
	cases := []struct {
		name   string
		status int
		cfg    httpclient.Config
		req    func(url string) *http.Request
	}{
		{"POST without an idempotency key", http.StatusServiceUnavailable, httpclient.Config{}, func(u string) *http.Request {
			r, _ := httpclient.NewJSONRequest(context.Background(), http.MethodPost, u, map[string]int{"n": 1})
			return r
		}},
		{"a body that cannot be sent again", http.StatusServiceUnavailable, httpclient.Config{}, func(u string) *http.Request {
			r, _ := http.NewRequest(http.MethodPut, u, io.MultiReader(strings.NewReader("once")))
			return r
		}},
		{"500", http.StatusInternalServerError, httpclient.Config{}, func(u string) *http.Request {
			r, _ := http.NewRequest(http.MethodGet, u, nil)
			return r
		}},
		{"400", http.StatusBadRequest, httpclient.Config{}, func(u string) *http.Request {
			r, _ := http.NewRequest(http.MethodGet, u, nil)
			return r
		}},
		{"retries turned off", http.StatusServiceUnavailable, httpclient.Config{MaxAttempts: 1}, func(u string) *http.Request {
			r, _ := http.NewRequest(http.MethodGet, u, nil)
			return r
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := httpclienttest.New(t)
			remote.On("/x", httpclienttest.Status(tc.status), httpclienttest.Status(http.StatusOK))
			tc.cfg.BaseURL = remote.URL
			client := httpclient.New("remote", tc.cfg)
			logs := run(t, client)

			res, err := client.Do(tc.req(remote.URL + "/x"))
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != tc.status || len(remote.Requests()) != 1 {
				t.Errorf("status %d after %d requests, want %d after 1", res.StatusCode, len(remote.Requests()), tc.status)
			}
			recs := logs.records(t, "http.client.")
			wantLevel := "INFO"
			if tc.status >= 500 {
				wantLevel = "ERROR"
			}
			if len(recs) != 1 || recs[0]["level"] != wantLevel {
				t.Errorf("records %v, want one at %s", recs, wantLevel)
			}
		})
	}
}

func TestHonoursRetryAfter(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /x",
		httpclienttest.Response{Status: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"1"}}},
		httpclienttest.Status(http.StatusOK))
	client := httpclient.New("remote", remote.Config())

	started := time.Now()
	if res := get(t, context.Background(), client, "/x"); res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	if took := time.Since(started); took < time.Second {
		t.Errorf("retried after %v, want after Retry-After: 1", took)
	}

	// A Retry-After past the deadline gives up at once with the answer.
	remote.On("GET /x", httpclienttest.Response{Status: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"30"}}})
	short := httpclient.New("remote", httpclient.Config{BaseURL: remote.URL, Timeout: time.Second})
	started = time.Now()
	if res := get(t, context.Background(), short, "/x"); res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d, want the 503", res.StatusCode)
	}
	if took := time.Since(started); took > 500*time.Millisecond || len(remote.Requests()) != 3 {
		t.Errorf("took %v and %d requests in all, want the answer at once", took, len(remote.Requests()))
	}
}

func TestStopsRetryingAtTheDeadline(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /x", httpclienttest.Status(http.StatusServiceUnavailable))
	client := httpclient.New("remote", httpclient.Config{BaseURL: remote.URL, Timeout: 400 * time.Millisecond, MaxAttempts: 100})

	started := time.Now()
	res := get(t, context.Background(), client, "/x")
	took := time.Since(started)
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d, want the last answer", res.StatusCode)
	}
	if took >= 400*time.Millisecond {
		t.Errorf("took %v: a retry must not wait past the deadline", took)
	}
	if n := len(remote.Requests()); n < 2 || n > 5 {
		t.Errorf("%d attempts within 400ms with backoff from 100ms", n)
	}

	// The deadline of the context counts the same.
	remote2 := httpclienttest.New(t)
	remote2.On("GET /x", httpclienttest.Status(http.StatusServiceUnavailable))
	client = httpclient.New("remote", httpclient.Config{BaseURL: remote2.URL, MaxAttempts: 100})
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	started = time.Now()
	get(t, ctx, client, "/x")
	if took := time.Since(started); took >= 400*time.Millisecond || len(remote2.Requests()) > 5 {
		t.Errorf("took %v, %d attempts", took, len(remote2.Requests()))
	}
}

// flaky closes the connection without an answer for the first request and
// answers the following ones.
func flaky(t *testing.T) (*httptest.Server, func() int) {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func TestBrokenConnection(t *testing.T) {
	srv, count := flaky(t)
	client := httpclient.New("remote", httpclient.Config{BaseURL: srv.URL})
	if res := get(t, context.Background(), client, "/"); res.StatusCode != http.StatusOK || count() != 2 {
		t.Errorf("a GET whose connection broke: status %d after %d requests, want 200 after 2", res.StatusCode, count())
	}

	srv, count = flaky(t)
	client = httpclient.New("remote", httpclient.Config{BaseURL: srv.URL})
	req, _ := httpclient.NewJSONRequest(context.Background(), http.MethodPost, "/", map[string]int{"n": 1})
	if _, err := client.Do(req); err == nil || count() != 1 {
		t.Errorf("a POST whose connection broke may have been applied: err %v after %d requests, want an error after 1", err, count())
	}
}

func TestRequestThatCouldNotBeSentIsRetriedWhateverItsMethod(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens there any more

	client := httpclient.New("remote", httpclient.Config{BaseURL: "http://" + addr})
	logs := run(t, client)
	req, _ := httpclient.NewJSONRequest(context.Background(), http.MethodPost, "/", map[string]int{"n": 1})
	if _, err := client.Do(req); err == nil {
		t.Fatal("a call to a closed port succeeded")
	}
	recs := logs.records(t, "http.client.failed")
	if len(recs) != 3 {
		t.Fatalf("%d attempts, want 3: %v", len(recs), recs)
	}
	if recs[0]["level"] != "WARN" || recs[2]["level"] != "ERROR" || recs[2]["attempt"] != float64(3) {
		t.Errorf("retried attempts are warnings, the last one an error: %v", recs)
	}
}

func TestFailedCallNamesTheURLItWentTo(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	client := httpclient.New("notifier", httpclient.Config{BaseURL: "http://" + addr + "/api", MaxAttempts: 1})
	req, _ := httpclient.NewJSONRequest(context.Background(), http.MethodPost, "/notifications/send?x=1", map[string]int{"n": 1})
	_, err = client.Do(req)
	if err == nil {
		t.Fatal("a call to a closed port succeeded")
	}
	if want := "http://" + addr + "/api/notifications/send"; !strings.Contains(err.Error(), want) {
		t.Errorf("the error %q does not name %s", err, want)
	}
	var op *net.OpError
	if !errors.As(err, &op) {
		t.Errorf("the error %q no longer unwraps to the *net.OpError", err)
	}
}

func TestIdempotentContextMakesAnyRequestSafeToRetry(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("POST /notifications/send", httpclienttest.Status(http.StatusServiceUnavailable), httpclienttest.Status(http.StatusAccepted))
	client := httpclient.New("notifier", remote.Config())

	// The service takes its idempotency key in the body.
	ctx := httpclient.Idempotent(context.Background())
	req, _ := httpclient.NewJSONRequest(ctx, http.MethodPost, "/notifications/send", map[string]string{"idempotencyKey": "k-1"})
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusAccepted || len(remote.Requests()) != 2 {
		t.Errorf("status %d after %d requests, want 202 after 2", res.StatusCode, len(remote.Requests()))
	}
	if h := remote.Requests()[0].Header.Get(httpclient.HeaderIdempotencyKey); h != "" {
		t.Errorf("the client added %s: %q", httpclient.HeaderIdempotencyKey, h)
	}

	// A broken connection too.
	srv, count := flaky(t)
	client = httpclient.New("remote", httpclient.Config{BaseURL: srv.URL})
	req, _ = httpclient.NewJSONRequest(ctx, http.MethodPost, "/", map[string]int{"n": 1})
	if res, err := client.Do(req); err != nil || res.StatusCode != http.StatusOK || count() != 2 {
		t.Errorf("an idempotent POST whose connection broke: %v after %d requests, want 200 after 2", err, count())
	}
}

func TestFollowsNoRedirect(t *testing.T) {
	elsewhere := httpclienttest.New(t)
	elsewhere.On("GET /stolen")
	remote := httpclienttest.New(t)
	remote.On("GET /moved", httpclienttest.Response{Status: http.StatusFound, Header: http.Header{"Location": {elsewhere.URL + "/stolen"}}})
	client := httpclient.New("remote", remote.Config())

	ctx := logger.WithRequestID(context.Background(), "req-12345678")
	if res := get(t, ctx, client, "/moved"); res.StatusCode != http.StatusFound {
		t.Errorf("status %d, want the 302 itself", res.StatusCode)
	}
	if n := len(elsewhere.Requests()); n != 0 {
		t.Errorf("the redirect was followed to another host: %d requests there", n)
	}

	req, _ := httpclient.NewJSONRequest(ctx, http.MethodGet, "/moved", nil)
	var se *httpclient.StatusError
	if err := client.DoJSON(req, &struct{}{}); !errors.As(err, &se) || se.Status != http.StatusFound {
		t.Errorf("DoJSON of a redirect: %v, want a StatusError 302", err)
	}
}

func TestDoJSON(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /items/1", httpclienttest.JSON(http.StatusOK, map[string]any{"name": "lamp"}))
	remote.On("DELETE /items/1", httpclienttest.Status(http.StatusNoContent))
	remote.On("GET /items/2", httpclienttest.Response{Status: http.StatusUnprocessableEntity, Body: []byte(strings.Repeat("é", 600))})
	remote.On("GET /items/3", httpclienttest.Response{Body: []byte("<html>")})
	client := httpclient.New("remote", remote.Config())
	ctx := context.Background()

	var item struct{ Name string }
	req, _ := httpclient.NewJSONRequest(ctx, http.MethodGet, "/items/1", nil)
	if err := client.DoJSON(req, &item); err != nil || item.Name != "lamp" {
		t.Errorf("decoded %+v, %v", item, err)
	}
	if got := remote.Requests()[0].Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q", got)
	}

	req, _ = httpclient.NewJSONRequest(ctx, http.MethodDelete, "/items/1", nil)
	if err := client.DoJSON(req, &item); err != nil {
		t.Errorf("a 204 has nothing to decode: %v", err)
	}

	req, _ = httpclient.NewJSONRequest(ctx, http.MethodGet, "/items/2?token=s3cr3t", nil)
	err := client.DoJSON(req, &item)
	var se *httpclient.StatusError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a *StatusError", err)
	}
	if se.Status != http.StatusUnprocessableEntity || se.Method != http.MethodGet || se.URL != remote.URL+"/items/2" {
		t.Errorf("StatusError %+v", se)
	}
	if len(se.Body) > 512 || !strings.HasPrefix(se.Body, "éé") || strings.ContainsRune(se.Body, '�') {
		t.Errorf("the excerpt is %d bytes: %q", len(se.Body), se.Body)
	}
	if strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "422 Unprocessable Entity") {
		t.Errorf("Error() = %q", err)
	}

	req, _ = httpclient.NewJSONRequest(ctx, http.MethodGet, "/items/3", nil)
	if err := client.DoJSON(req, &item); err == nil || !strings.Contains(err.Error(), "does not decode") {
		t.Errorf("a body that is not JSON: %v", err)
	}

	if _, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/x", func() {}); err == nil {
		t.Error("a body that does not encode must be refused")
	}
}

func TestStopClosesIdleConnections(t *testing.T) {
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)

	client := httpclient.New("remote", httpclient.Config{BaseURL: srv.URL})
	get(t, context.Background(), client, "/")
	select {
	case <-closed:
		t.Fatal("the connection was closed before Stop")
	case <-time.After(50 * time.Millisecond):
	}
	if err := client.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not close the idle connection")
	}
}

func TestConcurrentCallsCarryTheirOwnIDs(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /x")
	client := httpclient.New("remote", remote.Config())
	run(t, client)

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			ctx := logger.WithRequestID(context.Background(), fmt.Sprintf("request-%02d", i))
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("/x?n=%02d", i), nil)
			res, err := client.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			_ = res.Body.Close()
		})
	}
	wg.Wait()
	sent := remote.Requests()
	if len(sent) != 20 {
		t.Fatalf("%d requests", len(sent))
	}
	for _, r := range sent {
		if want := "request-" + strings.TrimPrefix(r.Query, "n="); r.Header.Get("X-Request-Id") != want {
			t.Errorf("the request %s carried %q, want %q", r.Query, r.Header.Get("X-Request-Id"), want)
		}
	}
}

// TestTheKeyGoesToItsServiceOnly: the key of the application at the remote
// service is sent to the base URL, never to another host a request names,
// and is in no log record.
func TestTheKeyGoesToItsServiceOnly(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef-orders"
	seen := make(chan string, 2)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen <- r.Header.Get("X-Service-Key") })
	billing := httptest.NewServer(handler)
	defer billing.Close()
	elsewhere := httptest.NewServer(handler)
	defer elsewhere.Close()

	logs := &logBuffer{}
	app := gosei.New(gosei.Config{Name: "orders"}, gosei.WithLogger(logger.New(logger.Config{Output: logs})))
	c := httpclient.New("billing", httpclient.Config{BaseURL: billing.URL, Key: key})
	app.Use(c)
	goseitest.Run(t, app)

	for url, want := range map[string]string{"/v1/quote": key, billing.URL + "/v1/quote": key, elsewhere.URL + "/v1/quote": ""} {
		res, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if got := <-seen; got != want {
			t.Errorf("%s got the key %q", url, got)
		}
	}
	if strings.Contains(logs.String(), key) {
		t.Fatalf("a log record holds the key: %s", logs.String())
	}

	bad := httpclient.New("billing", httpclient.Config{BaseURL: billing.URL, Key: "short-secret"})
	if err := bad.Init(goseitest.New()); err == nil || !strings.Contains(err.Error(), "KEY") || strings.Contains(err.Error(), "short-secret") {
		t.Fatalf("a malformed key: %v", err)
	}
}
