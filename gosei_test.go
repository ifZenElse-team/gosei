package gosei_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
)

// journal records lifecycle events from several goroutines.
type journal struct {
	mu     sync.Mutex
	events []string
}

func (j *journal) add(event string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, event)
}

func (j *journal) list() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.events...)
}

// mod is a module implementing every lifecycle interface.
type mod struct {
	name string
	j    *journal

	initErr, startErr, stopErr error
	run                        func(ctx context.Context) error
}

func (m *mod) Name() string { return m.name }

func (m *mod) Init(*gosei.App) error {
	m.j.add("init " + m.name)
	return m.initErr
}

func (m *mod) Start(context.Context) error {
	m.j.add("start " + m.name)
	return m.startErr
}

func (m *mod) Run(ctx context.Context) error {
	if m.run != nil {
		return m.run(ctx)
	}
	<-ctx.Done()
	m.j.add("run-exit " + m.name)
	return ctx.Err()
}

func (m *mod) Stop(context.Context) error {
	m.j.add("stop " + m.name)
	return m.stopErr
}

func newApp(timeout time.Duration) *gosei.App {
	return gosei.New(
		gosei.Config{Name: "test", ShutdownTimeout: timeout},
		gosei.WithLogger(logger.Discard()),
	)
}

// runApp runs the app in the background and returns a function that waits
// for the result.
func runApp(t *testing.T, app *gosei.App, ctx context.Context) func() error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- app.Run(ctx) }()
	return func() error {
		t.Helper()
		select {
		case err := <-result:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return")
			return nil
		}
	}
}

func waitFor(t *testing.T, j *journal, event string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range j.list() {
			if e == event {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("event %q never happened; journal: %v", event, j.list())
}

func TestLifecycleOrder(t *testing.T) {
	j := &journal{}
	app := newApp(time.Second)
	app.Use(&mod{name: "db", j: j}, &mod{name: "http", j: j})
	app.OnStart("warmup", func(context.Context) error { j.add("start warmup"); return nil })
	app.OnStop("flush", func(context.Context) error { j.add("stop flush"); return nil })

	ctx, cancel := context.WithCancel(context.Background())
	wait := runApp(t, app, ctx)
	waitFor(t, j, "start warmup")
	cancel()
	if err := wait(); err != nil {
		t.Fatalf("clean shutdown must return nil, got %v", err)
	}

	got := j.list()
	// The two runners exit concurrently; everything else is strictly ordered.
	var ordered []string
	exits := 0
	for _, e := range got {
		if strings.HasPrefix(e, "run-exit") {
			exits++
			continue
		}
		ordered = append(ordered, e)
	}
	want := []string{
		"init db", "init http",
		"start db", "start http", "start warmup",
		"stop flush", "stop http", "stop db",
	}
	if !reflect.DeepEqual(ordered, want) || exits != 2 {
		t.Fatalf("got %v", got)
	}
	// Runners must have returned before the first Stop.
	if !strings.HasPrefix(got[len(got)-3], "stop") || strings.HasPrefix(got[len(got)-4], "stop") {
		t.Fatalf("runners must exit before Stop hooks: %v", got)
	}
}

func TestStartFailureStopsOnlyWhatStarted(t *testing.T) {
	j := &journal{}
	boom := errors.New("no connection")
	app := newApp(time.Second)
	app.Use(
		&mod{name: "a", j: j},
		&mod{name: "b", j: j, startErr: boom},
		&mod{name: "c", j: j},
	)

	err := runApp(t, app, context.Background())()
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "start b") {
		t.Fatalf("got %v", err)
	}
	want := []string{"init a", "init b", "init c", "start a", "start b", "stop a"}
	if got := j.list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestInitFailureStartsNothing(t *testing.T) {
	j := &journal{}
	boom := errors.New("bad wiring")
	app := newApp(time.Second)
	app.Use(&mod{name: "a", j: j}, &mod{name: "b", j: j, initErr: boom})

	err := app.Run(context.Background())
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "init b") {
		t.Fatalf("got %v", err)
	}
	if got := j.list(); !reflect.DeepEqual(got, []string{"init a", "init b"}) {
		t.Fatalf("got %v", got)
	}
}

func TestRunnerFailureShutsDownTheApp(t *testing.T) {
	j := &journal{}
	boom := errors.New("listener died")
	app := newApp(time.Second)
	app.Use(&mod{name: "db", j: j})
	app.Go("server", func(context.Context) error { return boom })

	err := runApp(t, app, context.Background())()
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "run server") {
		t.Fatalf("got %v", err)
	}
	got := j.list()
	if got[len(got)-1] != "stop db" {
		t.Fatalf("other modules must still be stopped: %v", got)
	}
}

func TestRunnerFinishingEarlyKeepsTheAppRunning(t *testing.T) {
	j := &journal{}
	app := newApp(time.Second)
	app.Go("migrate", func(context.Context) error { j.add("migrated"); return nil })
	app.Use(&mod{name: "http", j: j})

	ctx, cancel := context.WithCancel(context.Background())
	wait := runApp(t, app, ctx)
	waitFor(t, j, "migrated")
	time.Sleep(20 * time.Millisecond)
	for _, e := range j.list() {
		if e == "stop http" {
			t.Fatal("a runner returning nil must not stop the app")
		}
	}
	cancel()
	if err := wait(); err != nil {
		t.Fatal(err)
	}
}

func TestPanicsBecomeErrorsAndShutdownContinues(t *testing.T) {
	j := &journal{}
	app := newApp(time.Second)
	app.Use(&mod{name: "db", j: j})
	app.Go("worker", func(context.Context) error { panic("nil map") })
	app.OnStop("broken", func(context.Context) error { panic("double close") })

	err := runApp(t, app, context.Background())()
	var pe *gosei.PanicError
	if !errors.As(err, &pe) || pe.Value != "nil map" || len(pe.Stack) == 0 {
		t.Fatalf("want a PanicError with a stack, got %v", err)
	}
	if !strings.Contains(err.Error(), "stop broken") {
		t.Fatalf("the Stop panic must be reported too: %v", err)
	}
	got := j.list()
	if got[len(got)-1] != "stop db" {
		t.Fatalf("a panicking Stop must not skip the remaining ones: %v", got)
	}
}

func TestShutdownTimeout(t *testing.T) {
	j := &journal{}
	release := make(chan struct{})
	defer close(release)

	app := newApp(50 * time.Millisecond)
	app.Use(&mod{name: "db", j: j, run: func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}})
	app.Go("stuck", func(context.Context) error { <-release; return nil })

	ctx, cancel := context.WithCancel(context.Background())
	wait := runApp(t, app, ctx)
	waitFor(t, j, "start db")
	cancel()

	err := wait()
	if err == nil || !strings.Contains(err.Error(), "runners did not return within 50ms") {
		t.Fatalf("got %v", err)
	}
	got := j.list()
	if got[len(got)-1] != "stop db" {
		t.Fatalf("Stop hooks must run even when a runner is stuck: %v", got)
	}
}

func TestStopReceivesLiveContextWithDeadline(t *testing.T) {
	app := newApp(time.Minute)
	var stopErr error
	var hasDeadline bool
	app.OnStop("check", func(ctx context.Context) error {
		stopErr = ctx.Err()
		_, hasDeadline = ctx.Deadline()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := app.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if stopErr != nil || !hasDeadline {
		t.Fatalf("Stop must get a context that is not cancelled and has a deadline (err=%v, deadline=%v)", stopErr, hasDeadline)
	}
}

type router interface{ Routes() string }

type routed struct{ name string }

func (r routed) Name() string   { return r.name }
func (r routed) Routes() string { return "/" + r.name }

// collector discovers the other modules in Init and registers a hook.
type collector struct {
	found []string
	j     *journal
}

func (c *collector) Name() string { return "collector" }

func (c *collector) Init(app *gosei.App) error {
	for _, r := range gosei.Find[router](app) {
		c.found = append(c.found, r.Routes())
	}
	app.OnStop("collector.hook", func(context.Context) error { c.j.add("hook"); return nil })
	return nil
}

func TestFindAndHooksRegisteredInInit(t *testing.T) {
	j := &journal{}
	c := &collector{j: j}
	app := newApp(time.Second)
	app.Use(c, routed{"users"}, &mod{name: "plain", j: j}, routed{"orders"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := app.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.found, []string{"/users", "/orders"}) {
		t.Fatalf("got %v", c.found)
	}
	if got := j.list(); got[len(got)-2] != "hook" {
		t.Fatalf("a hook registered in Init must run, last registered first: %v", got)
	}
	if len(app.Modules()) != 4 {
		t.Fatalf("hooks are not modules: %d", len(app.Modules()))
	}
}

func TestNameValidationAndSingleRun(t *testing.T) {
	j := &journal{}
	app := newApp(time.Second)
	app.Use(&mod{name: "a", j: j}, &mod{name: "a", j: j})
	if err := app.Run(context.Background()); err == nil || !strings.Contains(err.Error(), `"a" is registered twice`) {
		t.Fatalf("got %v", err)
	}
	if len(j.list()) != 0 {
		t.Fatalf("nothing must run when names are invalid: %v", j.list())
	}

	app = newApp(time.Second)
	app.OnStart("", func(context.Context) error { return nil })
	if err := app.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "empty name") {
		t.Fatalf("got %v", err)
	}

	app = newApp(time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := app.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(ctx); !errors.Is(err, gosei.ErrAlreadyRun) {
		t.Fatalf("got %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("registering after Run must panic")
		}
	}()
	app.Use(&mod{name: "late", j: j})
}

type withCommands struct {
	name     string
	j        *journal
	commands []gosei.Command
}

func (m *withCommands) Name() string                { return m.name }
func (m *withCommands) Init(*gosei.App) error       { m.j.add("init " + m.name); return nil }
func (m *withCommands) Start(context.Context) error { m.j.add("start " + m.name); return nil }
func (m *withCommands) Commands() []gosei.Command   { return m.commands }

func TestExecuteRunsCommandsAfterInitWithoutStart(t *testing.T) {
	j := &journal{}
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(&withCommands{name: "api", j: j, commands: []gosei.Command{{
		Name:    "openapi",
		Summary: "print the API specification",
		Run: func(_ context.Context, w io.Writer, args []string) error {
			j.add("command " + strings.Join(args, ","))
			_, err := io.WriteString(w, "spec")
			return err
		},
	}}})

	if err := app.Execute(context.Background(), []string{"openapi", "-o", "x"}); err != nil {
		t.Fatal(err)
	}
	if got := j.list(); !reflect.DeepEqual(got, []string{"init api", "command -o,x"}) {
		t.Fatalf("got %v", got)
	}
	if out.String() != "spec" {
		t.Fatalf("got %q", out.String())
	}
}

func TestExecuteHelpUnknownAndDuplicates(t *testing.T) {
	newApp := func(out io.Writer, mods ...gosei.Module) *gosei.App {
		app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(out))
		return app.Use(mods...)
	}
	noop := func(context.Context, io.Writer, []string) error { return nil }
	j := &journal{}
	api := func(name string) *withCommands {
		return &withCommands{name: name, j: j, commands: []gosei.Command{{Name: "openapi", Summary: "print the spec", Run: noop}}}
	}

	var out strings.Builder
	if err := newApp(&out, api("api")).Execute(context.Background(), []string{"help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Usage: shop [command]", "serve", "openapi  print the spec"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help does not mention %q:\n%s", want, out.String())
		}
	}

	err := newApp(io.Discard, api("api")).Execute(context.Background(), []string{"nope"})
	if err == nil || !strings.Contains(err.Error(), `unknown command "nope"`) {
		t.Fatalf("got %v", err)
	}

	err = newApp(io.Discard, api("a"), api("b")).Execute(context.Background(), []string{"openapi"})
	if err == nil || !strings.Contains(err.Error(), `"openapi" is provided twice`) {
		t.Fatalf("got %v", err)
	}

	// "serve" and no arguments both run the application.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	j = &journal{}
	if err := newApp(io.Discard, &withCommands{name: "m", j: j}).Execute(ctx, []string{"serve"}); err != nil {
		t.Fatal(err)
	}
	if got := j.list(); !reflect.DeepEqual(got, []string{"init m", "start m"}) {
		t.Fatalf("got %v", got)
	}
}

// chatty logs from Init and from its command.
type chatty struct{ app *gosei.App }

func (c *chatty) Name() string { return "chatty" }

func (c *chatty) Init(app *gosei.App) error {
	c.app = app
	app.Logger().Info("chatty.init")
	return nil
}

func (c *chatty) Commands() []gosei.Command {
	return []gosei.Command{{Name: "dump", Summary: "print a result", Run: func(_ context.Context, w io.Writer, _ []string) error {
		c.app.Logger().Info("chatty.dump")
		_, err := io.WriteString(w, "result\n")
		return err
	}}}
}

func TestCommandOutputIsNotMixedWithTheLog(t *testing.T) {
	var stdout, stderr strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithStdout(&stdout), gosei.WithStderr(&stderr))
	app.Use(&chatty{})

	if err := app.Execute(context.Background(), []string{"dump"}); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "result\n" {
		t.Errorf("the standard output must carry only the result, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "chatty.init") || !strings.Contains(stderr.String(), "chatty.dump") {
		t.Errorf("the log must go to the standard error, got %q", stderr.String())
	}
}

// asker is a module whose command asks before it does anything.
type asker struct{ answered *bool }

func (asker) Name() string { return "asker" }

func (a asker) Commands() []gosei.Command {
	return []gosei.Command{{Name: "drop", Run: func(ctx context.Context, w io.Writer, _ []string) error {
		ok, err := gosei.Confirm(ctx, w, "Drop it?")
		*a.answered = ok
		return err
	}}}
}

func TestConfirmAsksOnlyWhereAPersonAnswers(t *testing.T) {
	for _, tc := range []struct {
		name        string
		input       string
		interactive bool
		want        bool
		err         error
	}{
		{"yes", "yes\n", true, true, nil},
		{"y", "Y\n", true, true, nil},
		{"no", "no\n", true, false, nil},
		{"anything else", "sure\n", true, false, nil},
		{"the end of the input", "", true, false, nil},
		{"no terminal", "yes\n", false, false, gosei.ErrNotConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			var answered bool
			app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithStdout(&out), gosei.WithStderr(io.Discard),
				gosei.WithStdin(strings.NewReader(tc.input), tc.interactive))
			app.Use(asker{answered: &answered})
			err := app.Execute(context.Background(), []string{"drop"})
			if !errors.Is(err, tc.err) || answered != tc.want {
				t.Fatalf("answered %v, %v; want %v, %v", answered, err, tc.want, tc.err)
			}
			if asked := strings.Contains(out.String(), "Drop it? [y/N]"); asked != tc.interactive {
				t.Fatalf("asked: %v: %q", asked, out.String())
			}
		})
	}
	if _, err := gosei.Confirm(context.Background(), io.Discard, "outside a command"); !errors.Is(err, gosei.ErrNotConfirmed) {
		t.Fatal(err)
	}
}
