package web_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
)

// slow is a module whose route takes its time: a request in flight when
// the application is asked to stop.
type slow struct {
	delay   time.Duration
	started chan struct{} // receives when a slow request has arrived; may be nil
}

func (slow) Name() string { return "slow" }

func (m slow) Routes(r *web.Router) {
	r.Fiber().Get("/slow", func(c fiber.Ctx) error {
		if m.started != nil {
			m.started <- struct{}{}
		}
		time.Sleep(m.delay)
		return c.SendString("done")
	})
	r.Fiber().Get("/fast", func(c fiber.Ctx) error { return c.SendString("fast") })
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// startApp runs an application with the server and the slow module until
// the returned function is called, which stops it and returns the error
// of Run.
func startApp(t *testing.T, cfg web.Config, shutdown time.Duration, module slow) (base string, stop func() error) {
	t.Helper()
	app := gosei.New(gosei.Config{Name: "test", Env: "test", ShutdownTimeout: shutdown},
		gosei.WithStdout(io.Discard), gosei.WithStderr(io.Discard))
	app.Use(module, web.New(cfg))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	base = "http://127.0.0.1:" + strconv.Itoa(cfg.Port)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if res, err := http.Get(base + web.PathReady); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("the server did not get ready: %v", <-done)
		}
	}
	stopped := false
	stop = func() error {
		if !stopped {
			stopped = true
			cancel()
		}
		return <-done
	}
	t.Cleanup(func() {
		if !stopped {
			cancel()
			<-done
		}
	})
	return base, stop
}

// Asked to stop, the server first drains: /readyz answers 503 at once, the
// liveness probe and new requests are still served — each closing its
// connection — and a request in flight finishes. After the drain delay no
// connection is accepted, and Run returns nil.
func TestTheServerDrainsBeforeItStops(t *testing.T) {
	cfg := web.Config{Host: "127.0.0.1", Port: freePort(t), DrainDelay: 700 * time.Millisecond}
	started := make(chan struct{}, 1)
	base, stop := startApp(t, cfg, 5*time.Second, slow{delay: 1200 * time.Millisecond, started: started})

	inFlight := make(chan string, 1)
	go func() {
		res, err := http.Get(base + "/slow")
		if err != nil {
			inFlight <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		inFlight <- strconv.Itoa(res.StatusCode) + " " + string(body)
	}()
	<-started

	stopped := make(chan error, 1)
	asked := time.Now()
	go func() { stopped <- stop() }()

	// Readiness goes down as soon as the server sees the request to stop.
	for {
		res, err := http.Get(base + web.PathReady)
		if err != nil {
			t.Fatalf("readiness during the drain: %v", err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode == http.StatusServiceUnavailable {
			if !strings.Contains(string(body), "shutting down") {
				t.Errorf("readiness during the drain: %s, want shutting down", body)
			}
			break
		}
		if time.Since(asked) > cfg.DrainDelay/2 {
			t.Fatalf("readiness still answers %d %s %s after the request to stop", res.StatusCode, body, time.Since(asked))
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, path := range []string{web.PathLive, "/fast"} {
		res, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("%s during the drain: %v", path, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || !res.Close {
			t.Errorf("%s during the drain: %d, closing the connection %v; want 200 and closed", path, res.StatusCode, res.Close)
		}
	}

	if got := <-inFlight; got != "200 done" {
		t.Errorf("the request in flight: %s, want 200 done", got)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Run after the drain: %v", err)
	}
	if took := time.Since(asked); took < cfg.DrainDelay {
		t.Errorf("the server stopped %s after it was asked, before the drain delay of %s", took, cfg.DrainDelay)
	}
	if _, err := http.Get(base + web.PathLive); err == nil {
		t.Error("the server still accepts connections after it stopped")
	}
}

// Without a drain delay the server stops accepting at once, as it always
// did, and still finishes the request in flight.
func TestWithoutADrainDelayTheServerStopsAtOnce(t *testing.T) {
	cfg := web.Config{Host: "127.0.0.1", Port: freePort(t)}
	started := make(chan struct{}, 1)
	base, stop := startApp(t, cfg, 5*time.Second, slow{delay: 500 * time.Millisecond, started: started})
	inFlight := make(chan int, 1)
	go func() {
		res, err := http.Get(base + "/slow")
		if err != nil {
			inFlight <- 0
			return
		}
		_ = res.Body.Close()
		inFlight <- res.StatusCode
	}()
	<-started
	// The connections of the readiness polls: fasthttp, like net/http,
	// waits for one that sent nothing until it counts as idle.
	http.DefaultClient.CloseIdleConnections()
	asked := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if status := <-inFlight; status != http.StatusOK {
		t.Errorf("the request in flight: %d, want 200", status)
	}
	if took := time.Since(asked); took > 2*time.Second {
		t.Errorf("stopping took %s", took)
	}
}

// A drain delay that leaves nothing of the shutdown timeout refuses to
// start, naming both.
func TestADrainDelayLongerThanTheShutdownIsRefused(t *testing.T) {
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 2 * time.Second},
		gosei.WithStdout(io.Discard), gosei.WithStderr(io.Discard))
	app.Use(web.New(web.Config{Host: "127.0.0.1", DrainDelay: 2 * time.Second}))
	err := app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "drain delay (2s) must be shorter than the shutdown timeout of the application (2s)") {
		t.Errorf("Run: %v", err)
	}
}

// The health command asks the server of the same configuration, running in
// another process, for its probes: what a container's HEALTHCHECK runs.
func TestTheHealthCommandAsksTheRunningServer(t *testing.T) {
	port := freePort(t)
	health := func(args ...string) (string, error) {
		var out bytes.Buffer
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(&out), gosei.WithStderr(io.Discard))
		// The server listens on every address; the command asks the loopback.
		app.Use(web.New(web.Config{Host: "0.0.0.0", Port: port}))
		err := app.Execute(context.Background(), append([]string{"health"}, args...))
		return out.String(), err
	}

	if _, err := health(); err == nil || !strings.Contains(err.Error(), "/healthz") {
		t.Errorf("health without a server: %v, want an error naming /healthz", err)
	}

	_, stop := startApp(t, web.Config{Host: "0.0.0.0", Port: port}, 5*time.Second, slow{})
	for _, args := range [][]string{nil, {"--ready"}} {
		out, err := health(args...)
		if err != nil || !strings.Contains(out, `"status":"up"`) {
			t.Errorf("health %v: %q, %v", args, out, err)
		}
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithStdout(io.Discard), gosei.WithStderr(io.Discard))
	app.Use(web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"health"}); err == nil || !strings.Contains(err.Error(), "port of the server is 0") {
		t.Errorf("health with port 0: %v", err)
	}
}
