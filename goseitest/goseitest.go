// Package goseitest runs a gosei application for the duration of a test.
//
// The log of an application made by New is kept in memory and stays out of
// the way of a passing test. When the test fails, Run prints it through
// t.Log, so that the cause of an unexpected answer — the error behind a 500
// — is in the output of the failing test without wiring a logger.
package goseitest

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
)

// New returns an application for tests: it is named "test", gives its
// shutdown 30 seconds — a passing test must not fail because a busy
// machine stops it slowly — and keeps its log in memory, at level debug, in the text format of package logger
// (sensitive attributes masked, the request ID of a record included). Logs
// returns it; Run prints it when the test fails.
func New() *gosei.App {
	out := &memoryLog{}
	log := logger.New(logger.Config{Level: slog.LevelDebug, Format: logger.FormatText, Output: out})
	return gosei.New(
		gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 30 * time.Second},
		gosei.WithLogger(slog.New(&memoryHandler{Handler: log.Handler(), out: out})),
	)
}

// memoryLog is the log of an application of New: the records as lines of
// text.
type memoryLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (m *memoryLog) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.Write(p)
}

func (m *memoryLog) lines() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Split(strings.TrimSuffix(m.buf.String(), "\n"), "\n")
}

// memoryHandler marks the root handler of an application of New, so that
// Logs and Run find its log.
type memoryHandler struct {
	slog.Handler
	out *memoryLog
}

// Logs returns the records the application has logged so far, one line of
// text each, oldest first; with a request ID, only the records of that
// request. It returns nil for an application not made by New, whose log is
// its own.
func Logs(app *gosei.App, requestID string) []string {
	h, ok := app.Logger().Handler().(*memoryHandler)
	if !ok {
		return nil
	}
	var out []string
	for _, line := range h.out.lines() {
		if line == "" || requestID != "" && !strings.Contains(line, " request_id="+requestID) {
			continue
		}
		out = append(out, line)
	}
	return out
}

// Run starts the application and returns once every module has started.
// The application is stopped when the test ends. A failure to start, or an
// error on shutdown, fails the test. When the test has failed, the log of
// an application made by New — from its start to its shutdown — is printed
// through t.Log after it stopped; a passing test prints nothing.
//
// Before stopping it, Run closes the idle connections of
// http.DefaultTransport, so that the shutdown does not wait for
// connections the test opened with http.DefaultClient and left idle. A
// test with a transport of its own closes them itself
// (Transport.CloseIdleConnections) — or the shutdown may take seconds.
func Run(t testing.TB, app *gosei.App) {
	t.Helper()

	started := make(chan struct{})
	if !onStart(app, func(context.Context) error {
		close(started)
		return nil
	}) {
		t.Fatalf("goseitest: the application already runs — started by rpctest.New, webtest.New or goseitest.Run; " +
			"connect to it instead: webtest.Connect(t, app, server) for its HTTP server, rpctest.Dial(t, server.Addr()) for its gRPC server")
	}

	// Registered first, so that it runs last: after the shutdown below,
	// whose records belong to the log too.
	if h, ok := app.Logger().Handler().(*memoryHandler); ok {
		t.Cleanup(func() { printLog(t, h.out) })
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(ctx) }()

	select {
	case <-started:
	case err := <-stopped:
		cancel()
		t.Fatalf("application did not start: %v", err)
	case <-time.After(60 * time.Second):
		cancel()
		t.Fatal("application did not start within 60s")
	}

	t.Cleanup(func() {
		// What the test sent with http.DefaultClient — webtest does —
		// leaves idle connections in its transport, some of them never
		// used: the transport may dial a connection for a request that
		// another one, freed meanwhile, then takes. A server waits for a
		// connection that has sent nothing yet, for seconds, before it
		// counts it as idle and closes it; closed by the client, it ends
		// at once. httptest.Server.Close does the same.
		if transport, ok := http.DefaultTransport.(interface{ CloseIdleConnections() }); ok {
			transport.CloseIdleConnections()
		}
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("application shutdown: %v", err)
		}
	})
}

// printLog prints what the application logged when the test failed.
func printLog(t testing.TB, out *memoryLog) {
	if !t.Failed() {
		return
	}
	if lines := out.lines(); len(lines) > 0 && lines[0] != "" {
		t.Logf("the log of the application:\n%s", strings.Join(lines, "\n"))
	}
}

// onStart registers the hook of Run, and reports false when the
// application was run already: registering after Run panics.
func onStart(app *gosei.App, fn func(context.Context) error) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	app.OnStart("goseitest.started", fn)
	return true
}
