// Package gosei is the core of the gosei framework: an application assembled
// from modules, with one lifecycle for all of them.
//
// A module is any value with a name. What it takes part in is decided by the
// optional interfaces it implements:
//
//	Initializer  Init(app)   wiring: look up other modules, register hooks
//	Starter      Start(ctx)  acquire resources; must return
//	Runner       Run(ctx)    long-running work: a server, a consumer, a worker
//	Stopper      Stop(ctx)   release resources
//
// Two more optional interfaces are not phases: HealthChecker reports
// readiness and CommandProvider adds command-line commands.
//
// Run drives them in four phases. Init and Start go in registration order;
// then every Runner runs concurrently until the context is cancelled or one
// of them fails; then Stop goes in reverse order. A module therefore stops
// before the modules registered ahead of it — register the database first and
// it is closed last, after the HTTP server has drained.
//
// Dependencies between modules are plain Go: construct modules in main and
// pass what they need to their constructors. For open-ended extension points
// ("every module that has routes") use Find.
package gosei

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ifzenelse-team/gosei/logger"
)

// Module is a named part of the application. See the package documentation
// for the optional lifecycle interfaces.
type Module interface {
	// Name identifies the module in logs and errors. It must be unique within
	// an application and non-empty.
	Name() string
}

// Initializer is implemented by modules that need the application before
// anything is started: to find other modules or to register hooks.
type Initializer interface {
	Init(app *App) error
}

// Starter is implemented by modules that acquire resources at startup.
// Start must return once the module is ready; long-running work belongs in
// Runner. The context is cancelled when the application is asked to stop.
type Starter interface {
	Start(ctx context.Context) error
}

// Runner is implemented by modules with long-running work. Run must return
// when ctx is cancelled. Returning an error stops the whole application;
// returning nil just means the work is finished.
type Runner interface {
	Run(ctx context.Context) error
}

// Stopper is implemented by modules that release resources at shutdown.
// The context carries the shutdown deadline.
type Stopper interface {
	Stop(ctx context.Context) error
}

// Config is the part of the configuration the core needs. Embed it as a
// section of the application config to have it loaded by the config package:
//
//	type Config struct {
//		App gosei.Config // APP__NAME, APP__ENV, APP__LOG_LEVEL, …
//	}
type Config struct {
	Name string `required:"true" doc:"application name, added to every log record"`
	Env  string `default:"local" doc:"environment name, added to every log record"`

	LogLevel  slog.Level    `default:"info" doc:"debug, info, warn or error"`
	LogFormat logger.Format `default:"json" doc:"json or text"`

	ShutdownTimeout time.Duration `default:"15s" doc:"time given to runners and Stop hooks to finish"`
}

// DefaultShutdownTimeout is used when Config.ShutdownTimeout is not set.
const DefaultShutdownTimeout = 15 * time.Second

// Option customises an App.
type Option func(*App)

// WithLogger replaces the logger the App would build from Config.
func WithLogger(log *slog.Logger) Option {
	return func(a *App) { a.log = log }
}

// WithStdout replaces os.Stdout as the output of commands (see Execute).
func WithStdout(w io.Writer) Option {
	return func(a *App) { a.stdout = w }
}

// WithStderr replaces os.Stderr as the destination of the log while a
// command runs (see Execute) and of the error Main prints.
func WithStderr(w io.Writer) Option {
	return func(a *App) { a.stderr = w }
}

// WithStdin replaces os.Stdin as the input of commands, which Confirm
// reads; interactive says whether a person answers there, as at a
// terminal. Without it, the input is os.Stdin, interactive when it is a
// terminal.
func WithStdin(r io.Reader, interactive bool) Option {
	return func(a *App) { a.stdin, a.interactive = r, interactive }
}

// App is an application: a set of modules sharing one lifecycle.
type App struct {
	cfg    Config
	log    *slog.Logger
	stdout io.Writer
	stderr io.Writer
	stdin  io.Reader
	// interactive: a person answers on stdin (WithStdin, or a terminal).
	interactive bool
	logOut      *switchWriter // nil when the logger was supplied by WithLogger

	config    any   // the configuration of WithConfig, nil without it
	configErr error // the error of loading it

	mu          sync.Mutex
	components  []*component
	modules     []Module
	initialized bool // the Init phase has begun
	sealed      bool // the Init phase is over: nothing can be registered
}

// component is one participant of the lifecycle: a module or a hook.
type component struct {
	name  string
	init  func(*App) error
	start func(context.Context) error
	run   func(context.Context) error
	stop  func(context.Context) error
}

// New creates an application.
func New(cfg Config, opts ...Option) *App {
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = DefaultShutdownTimeout
	}
	a := &App{cfg: cfg, stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, interactive: isTerminal(os.Stdin)}
	for _, opt := range opts {
		opt(a)
	}
	if a.log == nil {
		a.logOut = &switchWriter{}
		a.logOut.set(os.Stdout)
		a.log = logger.New(logger.Config{
			Service: cfg.Name,
			Env:     cfg.Env,
			Level:   cfg.LogLevel,
			Format:  cfg.LogFormat,
			Output:  a.logOut,
		})
	}
	return a
}

// switchWriter is a writer whose destination can be changed while loggers
// built on it are in use.
type switchWriter struct {
	w atomic.Pointer[io.Writer]
}

func (s *switchWriter) set(w io.Writer) { s.w.Store(&w) }

func (s *switchWriter) Write(p []byte) (int, error) { return (*s.w.Load()).Write(p) }

// Config returns the configuration the application was created with.
func (a *App) Config() Config { return a.cfg }

// Logger returns the application logger.
func (a *App) Logger() *slog.Logger { return a.log }

// Use registers modules. Order matters: it is the order of Init and Start and
// the reverse of the order of Stop. Use panics once Run has been called.
func (a *App) Use(modules ...Module) *App {
	for _, m := range modules {
		if m == nil {
			panic("gosei: Use called with a nil module")
		}
		c := &component{name: m.Name()}
		if v, ok := m.(Initializer); ok {
			c.init = v.Init
		}
		if v, ok := m.(Starter); ok {
			c.start = v.Start
		}
		if v, ok := m.(Runner); ok {
			c.run = v.Run
		}
		if v, ok := m.(Stopper); ok {
			c.stop = v.Stop
		}
		a.add(c, m)
	}
	return a
}

// OnStart registers a function called in the Start phase, in registration
// order along with modules.
func (a *App) OnStart(name string, fn func(ctx context.Context) error) {
	a.add(&component{name: name, start: fn}, nil)
}

// OnStop registers a function called in the Stop phase, in reverse
// registration order along with modules.
func (a *App) OnStop(name string, fn func(ctx context.Context) error) {
	a.add(&component{name: name, stop: fn}, nil)
}

// Go registers long-running work, like a Runner: fn runs after the Start
// phase and must return when ctx is cancelled.
func (a *App) Go(name string, fn func(ctx context.Context) error) {
	a.add(&component{name: name, run: fn}, nil)
}

func (a *App) add(c *component, m Module) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sealed {
		panic(fmt.Sprintf("gosei: %q registered after Run; register modules and hooks before Run or in Init", c.name))
	}
	a.components = append(a.components, c)
	if m != nil {
		a.modules = append(a.modules, m)
	}
}

// Modules returns the registered modules in registration order.
func (a *App) Modules() []Module {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Module(nil), a.modules...)
}

// Find returns the registered modules that implement T, in registration
// order. It is how one module offers an extension point to the others:
//
//	for _, r := range gosei.Find[interface{ Routes(Router) }](app) { … }
func Find[T any](a *App) []T {
	var out []T
	for _, m := range a.Modules() {
		if v, ok := m.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

// ErrAlreadyRun is returned by Run when it is called a second time.
var ErrAlreadyRun = errors.New("gosei: application has already been run")

// initialize runs the Init phase and seals registration. It returns the
// final list of components. Serving, it logs a failure (app.init.failed,
// with the module): a command does not, because its log goes to the
// standard error, where Main prints the error anyway.
func (a *App) initialize(serve bool) ([]*component, error) {
	a.mu.Lock()
	if a.initialized {
		a.mu.Unlock()
		return nil, ErrAlreadyRun
	}
	a.initialized = true
	err := validateNames(a.components)
	// Init may register more hooks, so the loop below reads a.components by
	// index and registration stays open until Init is over.
	a.mu.Unlock()
	if err != nil {
		if serve {
			a.log.Error("app.init.failed", "err", err)
		}
		return nil, err
	}

	for i := 0; i < a.count(); i++ {
		c := a.at(i)
		if c.init == nil {
			continue
		}
		if err := guard(func() error { return c.init(a) }); err != nil {
			if serve {
				a.log.Error("app.init.failed", "module", c.name, "err", err)
			}
			return nil, fmt.Errorf("init %s: %w", c.name, err)
		}
	}

	a.mu.Lock()
	a.sealed = true
	components := a.components
	err = validateNames(components)
	a.mu.Unlock()
	if err != nil && serve {
		a.log.Error("app.init.failed", "err", err)
	}
	return components, err
}

// Run runs the application until ctx is cancelled or a module fails, then
// shuts it down. It returns nil after a clean shutdown requested through ctx.
//
// Every failure is logged before Run returns it: a configuration that
// does not load (app.config.failed), an Init (app.init.failed), a Start
// (app.start.failed) or a Runner (app.run.failed) that fails, each with the
// module when there is one. Run prints nothing else; Main also prints the
// error, once, on the standard error.
//
// An App runs once.
func (a *App) Run(ctx context.Context) error {
	if err := a.checkConfig(true); err != nil {
		a.log.Error("app.config.failed", "err", a.configErr)
		return err
	}
	components, err := a.initialize(true)
	if err != nil {
		return err
	}

	a.log.Info("app.starting", "modules", names(components), "pid", os.Getpid())

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	started := 0
	var cause error
	for _, c := range components {
		if c.start != nil {
			if err := guard(func() error { return c.start(runCtx) }); err != nil {
				cause = fmt.Errorf("start %s: %w", c.name, err)
				a.log.Error("app.start.failed", "module", c.name, "err", err)
				break
			}
		}
		started++
	}

	var runners sync.WaitGroup
	failed := make(chan error, len(components))
	if cause == nil {
		for _, c := range components {
			if c.run == nil {
				continue
			}
			runners.Go(func() {
				err := guard(func() error { return c.run(runCtx) })
				// A runner reporting the cancellation it was asked for is not a failure.
				asked := runCtx.Err() != nil && errors.Is(err, context.Canceled)
				if err != nil && !asked {
					failed <- &runError{module: c.name, err: err}
				}
			})
		}
		a.log.Info("app.started")

		select {
		case <-ctx.Done():
			a.log.Info("app.stopping", "reason", "context cancelled")
		case cause = <-failed:
			a.log.Error("app.run.failed", "module", cause.(*runError).module, "err", cause.(*runError).err)
		}
	}

	// Shutdown: one deadline for runners to return and for every Stop hook.
	cancelRun()
	stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.ShutdownTimeout)
	defer cancelStop()

	errs := []error{cause}

	done := make(chan struct{})
	go func() { runners.Wait(); close(done) }()
	select {
	case <-done:
	case <-stopCtx.Done():
		errs = append(errs, fmt.Errorf("shutdown: runners did not return within %s", a.cfg.ShutdownTimeout))
	}
	for {
		select {
		case err := <-failed:
			errs = append(errs, err)
			continue
		default:
		}
		break
	}

	for i := started - 1; i >= 0; i-- {
		c := components[i]
		if c.stop == nil {
			continue
		}
		if err := guard(func() error { return c.stop(stopCtx) }); err != nil {
			a.log.Error("app.stop.failed", "module", c.name, "err", err)
			errs = append(errs, fmt.Errorf("stop %s: %w", c.name, err))
		}
	}

	if err := errors.Join(errs...); err != nil {
		a.log.Error("app.stopped", "err", err)
		return err
	}
	a.log.Info("app.stopped")
	return nil
}

// Main executes the command given on the command line (see Execute) until
// SIGINT or SIGTERM and exits the process with status 1 if it fails. Without
// arguments it runs the application. It is the usual last line of main.
//
// A failure is printed once on the standard error (see WithStderr), for a
// person: "error: init auth-gateway: …", or "configuration:" and every
// problem of it. Serving, the log has it too, in its own stream and shape
// (see Run); a command's log goes to the standard error itself, so the
// error is not logged again there.
func (a *App) Main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := a.Execute(ctx, os.Args[1:])
	stop()
	if err != nil {
		var cfgErr *ConfigError
		if errors.As(err, &cfgErr) {
			fmt.Fprintln(a.stderr, err)
		} else {
			fmt.Fprintln(a.stderr, "error:", err)
		}
		os.Exit(1)
	}
}

func (a *App) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.components)
}

func (a *App) at(i int) *component {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.components[i]
}

func validateNames(components []*component) error {
	seen := make(map[string]struct{}, len(components))
	for _, c := range components {
		if c.name == "" {
			return errors.New("gosei: a module or hook has an empty name")
		}
		if _, dup := seen[c.name]; dup {
			return fmt.Errorf("gosei: name %q is registered twice", c.name)
		}
		seen[c.name] = struct{}{}
	}
	return nil
}

func names(components []*component) []string {
	out := make([]string, len(components))
	for i, c := range components {
		out[i] = c.name
	}
	return out
}

// runError is the failure of a Runner: "run <module>: <error>".
type runError struct {
	module string
	err    error
}

func (e *runError) Error() string { return "run " + e.module + ": " + e.err.Error() }

func (e *runError) Unwrap() error { return e.err }

// PanicError is the error a panic in a module is turned into.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v\n%s", e.Value, e.Stack)
}

// guard runs fn and converts a panic into a *PanicError, so that one broken
// module cannot skip the shutdown of the others.
func guard(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return fn()
}
