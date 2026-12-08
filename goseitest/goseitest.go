// Package goseitest runs a gosei application for the duration of a test.
package goseitest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
)

// New returns an application for tests: it is named "test" and logs
// nothing.
func New() *gosei.App {
	return gosei.New(
		gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.Discard()),
	)
}

// Run starts the application and returns once every module has started.
// The application is stopped when the test ends. A failure to start, or an
// error on shutdown, fails the test.
//
// Before stopping it, Run closes the idle connections of
// http.DefaultTransport, so that the shutdown does not wait for
// connections the test opened with http.DefaultClient and left idle. A
// test with a transport of its own closes them itself
// (Transport.CloseIdleConnections) — or the shutdown may take seconds.
func Run(t testing.TB, app *gosei.App) {
	t.Helper()

	started := make(chan struct{})
	app.OnStart("goseitest.started", func(context.Context) error {
		close(started)
		return nil
	})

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
