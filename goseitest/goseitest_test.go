package goseitest_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

func TestRunStartsAndStopsTheApplication(t *testing.T) {
	var events []string
	t.Run("lifetime of a test", func(t *testing.T) {
		app := goseitest.New()
		app.OnStart("resource.open", func(context.Context) error { events = append(events, "start"); return nil })
		app.OnStop("resource.close", func(context.Context) error { events = append(events, "stop"); return nil })

		goseitest.Run(t, app)
		if len(events) != 1 || events[0] != "start" {
			t.Fatalf("Run must return after the start phase: %v", events)
		}
	})
	if len(events) != 2 || events[1] != "stop" {
		t.Fatalf("the application must be stopped when the test ends: %v", events)
	}
}

// recorder is a test that a test runs itself: it records what Run asks of
// it and runs the cleanups when told.
type recorder struct {
	testing.TB
	failed   bool
	logs     []string
	cleanups []func()
}

func (r *recorder) Helper()                    {}
func (r *recorder) Failed() bool               { return r.failed }
func (r *recorder) Cleanup(fn func())          { r.cleanups = append(r.cleanups, fn) }
func (r *recorder) Logf(f string, args ...any) { r.logs = append(r.logs, fmt.Sprintf(f, args...)) }
func (r *recorder) Errorf(f string, args ...any) {
	r.failed = true
	r.logs = append(r.logs, fmt.Sprintf(f, args...))
}

func (r *recorder) end() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

func TestTheLogIsPrintedWhenTheTestFails(t *testing.T) {
	for _, failed := range []bool{false, true} {
		rec := &recorder{TB: t, failed: failed}
		app := goseitest.New()
		app.OnStart("orders.start", func(ctx context.Context) error {
			ctx = logger.WithRequestID(ctx, "req-1")
			app.Logger().ErrorContext(ctx, "orders.create.failed", "error", "insert: violates foreign key", "password", "hunter2")
			app.Logger().InfoContext(context.Background(), "orders.started")
			return nil
		})
		goseitest.Run(rec, app)

		if got := goseitest.Logs(app, "req-1"); len(got) != 1 || !strings.Contains(got[0], "orders.create.failed") ||
			!strings.Contains(got[0], "violates foreign key") || strings.Contains(got[0], "hunter2") {
			t.Fatalf("the records of the request: %q", got)
		}
		if got := goseitest.Logs(app, ""); len(got) < 2 {
			t.Fatalf("all records: %q", got)
		}
		if got := goseitest.Logs(app, "req-2"); len(got) != 0 {
			t.Fatalf("the records of another request: %q", got)
		}

		rec.end()
		printed := strings.Join(rec.logs, "\n")
		if !failed && printed != "" {
			t.Fatalf("a passing test must print nothing: %s", printed)
		}
		if failed && (!strings.Contains(printed, "violates foreign key") || !strings.Contains(printed, "orders.started")) {
			t.Fatalf("a failing test must print the log: %q", printed)
		}
	}
}

func TestLogsOfAnApplicationWithItsOwnLogger(t *testing.T) {
	app := gosei.New(gosei.Config{Name: "own"}, gosei.WithLogger(logger.Discard()))
	if got := goseitest.Logs(app, ""); got != nil {
		t.Fatalf("Logs = %q, want nil", got)
	}
}

// fatal is a test whose Fatal is recorded and ends the goroutine, as
// testing.T's does.
type fatal struct {
	testing.TB
	message string
}

func (f *fatal) Helper() {}
func (f *fatal) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// TestRunningAnApplicationTwiceSaysHowToConnect: an application started by
// one helper (rpctest.New) and handed to another (webtest.Run) fails the
// test with the way to reach it, not a panic of the registration.
func TestRunningAnApplicationTwiceSaysHowToConnect(t *testing.T) {
	app := goseitest.New()
	goseitest.Run(t, app)
	f := &fatal{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		goseitest.Run(f, app)
	}()
	<-done
	if !strings.Contains(f.message, "already") || !strings.Contains(f.message, "webtest.Connect") {
		t.Fatalf("%q", f.message)
	}
}
