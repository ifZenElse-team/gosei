package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"
)

const (
	// debounce groups the burst of events one save produces (editors write
	// a temporary file, rename it, touch the directory) into one restart.
	debounce    = 150 * time.Millisecond
	stopTimeout = 20 * time.Second
)

func newDevCommand(e env) *cobra.Command {
	noServices := false
	cmd := &cobra.Command{
		Use:   "dev [-- args]",
		Short: "Run the project and restart it on changes",
		Long: `Run everything the project needs in development:

  - the database: when the project has a compose.yaml and its database does
    not answer, the services are started with Docker and left running;
  - the application: built, run and — whenever a Go source, go.mod or a
    .env file changes — rebuilt and restarted. A build that fails leaves the
    previous process running, so a typo does not take the application down;
  - the frontend: when the project has one, its dev server runs next to the
    application, with the API proxied to it; after every build of the
    application the TypeScript types of the API are regenerated
    (frontend/src/api/schema.d.ts), the file written only when it changes.

Arguments after "--" are passed to the application.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			err := dev(cmd.Context(), args, e, noServices)
			if err != nil && cmd.Context().Err() != nil {
				// Ctrl+C is how the command ends, also in the middle of
				// starting: what it interrupted — docker, npm — fails, and
				// that is what the person asked for.
				return nil
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&noServices, "no-services", false, "do not start the database and other services of compose.yaml")
	return cmd
}

func dev(ctx context.Context, args []string, e env, noServices bool) error {
	state, err := inspectProject(e.dir)
	if err != nil {
		return err
	}
	u := newUI(e)
	u.intro("dev · " + state.app)
	remember(e, e.dir)
	// Once per run: the documents for agents follow the framework only when
	// asked to.
	if behind := docsBehind(e.dir); len(behind) > 0 {
		u.note(joinAnd(frontendNames(behind)) + ` behind what this gosei writes for the project: run "gosei docs"`)
	}

	if !noServices {
		if err := ensureDatabase(ctx, e, u); err != nil {
			return err
		}
	}

	// The dev server of the frontend lives as long as this command.
	frontend, frontendURL, err := startFrontend(ctx, e, u)
	if err != nil {
		return err
	}
	defer frontend.stop()

	tmp, err := os.MkdirTemp("", "gosei-dev-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	binary := filepath.Join(tmp, "app")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	// The banner waits for the application to say where it listens; its
	// output is held back until then (appLog).
	log := newAppLog(func(l listening) { devBanner(u, e.dir, state, frontendURL, l) })
	app := e
	app.stdout, app.stderr = log.writer(e.stdout), log.writer(e.stderr)

	var proc *process
	defer func() { proc.stop() }()

	// run swaps the running application for a freshly built one.
	run := func() {
		proc.stop()
		if err := os.Rename(binary+".next", binary); err != nil {
			fmt.Fprintln(e.stderr, "gosei:", err)
			return
		}
		if proc, err = start(binary, args, app); err != nil {
			fmt.Fprintln(e.stderr, "gosei:", err)
			return
		}
		go awaitListening(ctx, u, log, proc)
	}

	// The first build is a step of the startup: what it prints is shown
	// only if it fails.
	var buildOutput bytes.Buffer
	quiet := e
	quiet.stdout, quiet.stderr = &buildOutput, &buildOutput
	built := u.step("Building the application", "Built the application", func() (string, error) {
		return "", goTool(ctx, quiet, "build", "-o", binary+".next", ".")
	})
	if ctx.Err() != nil {
		return nil
	}

	// The API types of the frontend follow every build of the application.
	types := &devAPITypes{e: e}

	if built != nil {
		fmt.Fprintf(e.stderr, "%s\n\ngosei: the build failed; fix it and save — the application starts as soon as it compiles\n", strings.TrimSpace(buildOutput.String()))
	} else {
		run()
		types.refresh(ctx, binary)
	}

	// A save restarts an application that is not running even when it
	// changed nothing.
	return watch(ctx, e.dir, func() bool { return !proc.running() }, func(file string) {
		fmt.Fprintf(e.stderr, "gosei: %s changed; restarting\n", file)
		if err := goTool(ctx, e, "build", "-o", binary+".next", "."); err != nil {
			if ctx.Err() == nil {
				fmt.Fprintln(e.stderr, "gosei: build failed; waiting for changes")
			}
			return
		}
		run()
		types.refresh(ctx, binary)
	})
}

// listenTimeout is how long the output of a started application is held
// back while it has not logged where it listens.
const listenTimeout = 15 * time.Second

// awaitListening waits until the application p has logged where it listens,
// and lets its output through when it does not: when it exits first — what
// it printed is the explanation — or keeps running without saying so. Then
// it waits for p to end: an application that exits on its own — it
// panicked, called os.Exit, was killed — is reported with how it ended.
// It is not started again at once: a crash at the start would loop, and
// what it printed would scroll away; the next change of a watched file
// starts it, like after a failed build, and a save without a change does
// too while it is not running.
func awaitListening(ctx context.Context, u *ui, log *appLog, p *process) {
	timer := time.NewTimer(listenTimeout)
	defer timer.Stop()
	listened := true
	select {
	case <-log.found:
	case <-p.done:
		listened = false
		log.release()
	case <-timer.C:
		log.giveUp()
	case <-ctx.Done():
		return
	}
	select {
	case <-p.done:
	case <-ctx.Done():
		return
	}
	if p.stopping.Load() || ctx.Err() != nil {
		// Replaced by a new build, which is awaited in turn, or stopped
		// with gosei dev.
		return
	}
	if !listened {
		u.note(fmt.Sprintf("The application stopped before it listened (%s); fix it and save — it restarts on every change.", p.exit))
		return
	}
	u.note(fmt.Sprintf("The application exited on its own (%s); it starts again at the next save of a watched file.", p.exit))
}

// watch calls onChange — with the path of a changed file relative to dir —
// after watched files under dir are created, written, renamed or removed.
// A burst of events results in one call (debounced). It returns when ctx
// is cancelled.
//
// A burst whose files have the content they had at the last call is
// dropped, unless always returns true.
func watch(ctx context.Context, dir string, always func() bool, onChange func(file string)) error {
	w, err := newWatcher(dir)
	if err != nil {
		return err
	}
	defer w.close()
	changes := make(chan string)
	errs := make(chan error, 1)
	go func() { errs <- w.run(ctx, changes) }()
	debounced(ctx, changes, time.After, fileFingerprint(dir), always, onChange)
	return <-errs
}

// watcher turns the events of fsnotify under a directory into the paths
// of changed files that matter for the build, relative to the directory.
type watcher struct {
	dir string
	w   *fsnotify.Watcher
}

// newWatcher watches dir and its subdirectories; once it returns, every
// change under them is seen.
func newWatcher(dir string) (*watcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if err := addDirs(w, dir); err != nil {
		_ = w.Close()
		return nil, err
	}
	return &watcher{dir: dir, w: w}, nil
}

func (w *watcher) close() { _ = w.w.Close() }

// run sends the changed files to changes until ctx ends (then it returns
// nil) or the watcher fails; then it closes changes.
func (w *watcher) run(ctx context.Context, changes chan<- string) error {
	defer close(changes)
	send := func(path string) bool {
		rel, err := filepath.Rel(w.dir, path)
		if err != nil {
			rel = path
		}
		select {
		case changes <- rel:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil

		case ev, ok := <-w.w.Events:
			if !ok {
				return nil
			}
			name := filepath.Base(ev.Name)
			// fsnotify does not watch recursively: a directory created
			// later has to be added, and what was written into it before
			// it was added is a change too (a package copied in).
			if ev.Has(fsnotify.Create) {
				if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
					if !skippedDir(name) {
						_ = addDirs(w.w, ev.Name)
						for _, f := range watchedFiles(ev.Name) {
							if !send(f) {
								return nil
							}
						}
					}
					continue
				}
			}
			// A bare chmod is not a change of content: indexers and
			// backup tools produce plenty of those.
			if ev.Op == fsnotify.Chmod || !watched(name) {
				continue
			}
			if !send(ev.Name) {
				return nil
			}

		case err, ok := <-w.w.Errors:
			if !ok {
				return nil
			}
			return err
		}
	}
}

// watchedFiles returns the watched files under root, skipping what addDirs
// skips.
func watchedFiles(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case d.IsDir() && p != root && skippedDir(d.Name()):
			return filepath.SkipDir
		case !d.IsDir() && watched(d.Name()):
			out = append(out, p)
		}
		return nil
	})
	return out
}

// debounced calls onChange once the changes stop coming for debounce:
// after(debounce) is the clock (time.After). It reports the last changed
// file, and only when one of the files changed since the last call has
// another content than at that call (fingerprint) — the events of one
// save that arrive late, after the call, or a file saved again unchanged,
// do not rebuild the application a second time — unless always returns
// true. It returns when ctx ends or changes is closed.
func debounced(ctx context.Context, changes <-chan string, after func(time.Duration) <-chan time.Time,
	fingerprint func(file string) string, always func() bool, onChange func(file string)) {
	var (
		fire    <-chan time.Time
		pending = map[string]bool{}
		last    string
		seen    = map[string]string{} // the fingerprint of a file at the last call
	)
	for {
		select {
		case <-ctx.Done():
			return
		case file, ok := <-changes:
			if !ok {
				return
			}
			pending[file], last = true, file
			fire = after(debounce)
		case <-fire:
			fire = nil
			news := false
			for file := range pending {
				fp := fingerprint(file)
				if old, ok := seen[file]; !ok || old != fp {
					news = true
				}
				seen[file] = fp
			}
			clear(pending)
			if news || always() {
				onChange(last)
			}
		}
	}
}

// fileFingerprint returns the fingerprint of the content of a file under
// dir: its SHA-256, or "" when it cannot be read (removed).
func fileFingerprint(dir string) func(file string) string {
	return func(file string) string {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return ""
		}
		sum := sha256.Sum256(data)
		return string(sum[:])
	}
}

// addDirs adds root and its subdirectories to the watcher, skipping the
// ones that hold no sources of the application.
func addDirs(w *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// A directory removed while being walked is not an error.
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != root && skippedDir(d.Name()) {
			return filepath.SkipDir
		}
		return w.Add(p)
	})
}

func skippedDir(name string) bool {
	switch name {
	case "node_modules", "vendor", "dist", "bin", "tmp", "testdata",
		// The sources of a JavaScript frontend: its dev server watches
		// them itself, and nothing there is part of the Go build.
		frontendDir:
		return true
	}
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// watched reports whether a change of the file should restart the
// application: Go sources, the module files and the .env files.
func watched(name string) bool {
	switch {
	case name == ".env", strings.HasPrefix(name, ".env."):
		return name != ".env.example"
	case strings.HasPrefix(name, "."), strings.HasSuffix(name, "~"):
		// Temporary files editors write next to the real one.
		return false
	case strings.HasSuffix(name, "_test.go"):
		return false
	case strings.HasSuffix(name, ".go"), name == "go.mod", name == "go.sum":
		return true
	}
	// Templates and static files are embedded into the binary, so a change
	// of one needs a rebuild like a change of the code does.
	switch filepath.Ext(name) {
	case ".html", ".css", ".js", ".svg", ".sql":
		return true
	}
	return false
}

// startFrontend runs the dev server of the frontend, if the project has
// one, installing its dependencies first when they are missing. It returns
// the address the dev server reports — it picks another port when the usual
// one is taken — or nil and "" when there is nothing to run.
func startFrontend(ctx context.Context, e env, u *ui) (*process, string, error) {
	if !hasFrontend(e.dir) {
		return nil, "", nil
	}
	dir := filepath.Join(e.dir, frontendDir)
	manager := packageManager(dir)
	if !e.has(manager) {
		u.skipped("Frontend", manager+" is not installed; install Node.js to run the frontend in "+frontendDir+"/")
		return nil, "", nil
	}
	if !exists(filepath.Join(dir, "node_modules")) {
		var output bytes.Buffer
		err := u.step("Installing frontend dependencies", "Installed frontend dependencies", func() (string, error) {
			return "", e.exec(ctx, command{dir: dir, name: manager, args: []string{"install"}, stdout: &output, stderr: &output})
		})
		if err != nil {
			return nil, "", fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
		}
	}
	path, err := exec.LookPath(manager)
	if err != nil {
		return nil, "", err
	}

	// The dev server announces itself with a banner of its own. It is held
	// back until the address is read from it; this command then says where
	// everything is in one place.
	announced := newAnnouncement(e.stdout)
	frontend := e
	frontend.dir = dir
	frontend.stdout, frontend.stderr = announced, announced

	var proc *process
	err = u.step("Starting the frontend dev server", "Started the frontend dev server", func() (string, error) {
		// Astro runs its dev server in the background, detached, when it
		// thinks an AI agent started it. Here this command owns the dev
		// server and stops it with itself; 0 is Astro's documented opt-out.
		// Other dev servers ignore the variable.
		if proc, err = start(path, []string{"run", "dev"}, frontend, "ASTRO_DEV_BACKGROUND=0"); err != nil {
			return "", err
		}
		select {
		case <-announced.found:
			return "", nil
		case <-proc.done:
			return "", errors.New("the dev server exited")
		case <-time.After(30 * time.Second):
			return "", errors.New("the dev server did not report its address within 30s")
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if err != nil {
		// Whatever it printed is the explanation.
		announced.release()
		if ctx.Err() != nil {
			return proc, "", nil
		}
		u.note("The application is started without it; run \"" + manager + " run dev\" in " + frontendDir + "/ to see what is wrong.")
		return proc, "", nil
	}
	return proc, announced.url, nil
}

// announcement is the output of a dev server, held back until the server
// has said where it listens. From then on the output passes through.
type announcement struct {
	out   io.Writer
	found chan struct{}

	mu       sync.Mutex
	held     bytes.Buffer
	url      string
	passing  bool
	quietTil time.Time
}

func newAnnouncement(out io.Writer) *announcement {
	return &announcement{out: out, found: make(chan struct{})}
}

var (
	ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	// localURL finds the address in the banner of a dev server: Vite says
	// "➜  Local:   http://localhost:5173/", Astro "┃ Local    http://localhost:4321/".
	localURL = regexp.MustCompile(`\bLocal:?\s+(https?://[^\s/]+)`)
)

func (a *announcement) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.passing {
		// The rest of the banner arrives right behind the address.
		if time.Now().Before(a.quietTil) {
			return len(p), nil
		}
		return a.out.Write(p)
	}
	a.held.Write(p)
	if m := localURL.FindSubmatch(ansi.ReplaceAll(a.held.Bytes(), nil)); m != nil {
		a.url = string(m[1])
		a.passing, a.quietTil = true, time.Now().Add(400*time.Millisecond)
		a.held.Reset()
		close(a.found)
	}
	return len(p), nil
}

// release prints what was held back and lets the rest through: used when
// the address never came, and what the server printed instead matters.
func (a *announcement) release() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.passing {
		a.passing = true
		_, _ = a.out.Write(a.held.Bytes())
		a.held.Reset()
	}
}

// devBanner says where everything is and what to do next, once, before the
// log of the application takes over the terminal. The addresses of the API
// and of the database are the ones the application logged (l), so they hold
// whatever its configuration calls them.
func devBanner(u *ui, dir string, state projectState, frontendURL string, l listening) {
	api := l.api

	var where [][3]string
	if frontendURL != "" {
		entry := startPage(dir, state.frontend, state.fsd)
		hint := "open this one in the browser"
		// Named while it is there: an application replaces the start page
		// of the template sooner or later.
		if entry != "" && exists(filepath.Join(dir, frontendDir, entry)) {
			hint += "; the page is " + frontendDir + "/" + entry
		}
		where = append(where, [3]string{"Frontend", frontendURL, hint})
	}
	switch {
	case api == "":
	case state.frontend == feTemplates:
		where = append(where, [3]string{"Site", api, "open this one in the browser; pages are in internal/*/templates"})
		where = append(where, [3]string{"API", api + "/v1/…", ""})
	default:
		where = append(where, [3]string{"API", api, ""})
	}
	if api != "" && l.docs {
		where = append(where, [3]string{"API docs", api + "/docs", "try the operations from the browser"})
	}
	if l.grpc != "" {
		hint := "gosei grpc-methods lists the methods"
		if l.reflection {
			hint = "grpcurl -plaintext " + l.grpc + " list"
		}
		where = append(where, [3]string{"gRPC", l.grpc, hint})
	}
	if l.db != "" {
		hint := ""
		if exists(filepath.Join(dir, composeFile)) {
			hint = "gosei db psql opens it"
		}
		where = append(where, [3]string{"Database", "PostgreSQL · " + l.db, hint})
	}

	next := []string{"gosei gen module <name>  # add a module: routes, handlers, service, tests", "gosei routes  # list the API operations"}
	if state.grpc {
		next = append(next, "gosei grpc-methods  # list the gRPC methods")
	}
	if state.db != dbNone {
		next = append(next, "gosei migrate status  # the migrations and their state")
		if state.migrations {
			next = append(next, "gosei gen migration <name>  # add the next migration to migrations/")
		}
	}
	if parts := missingParts(state); len(parts) > 0 {
		next = append(next, "gosei add  # add "+strings.Join(parts, " or "))
	}
	switch {
	case state.frontend == feTemplates:
		next = append(next, "gosei build  # one binary with the pages and static files inside")
	case state.frontend != feNone:
		next = append(next, "gosei build  # one binary with the frontend inside")
	}

	saving := "Saving a .go or .env file rebuilds and restarts the API."
	if frontendURL != "" {
		saving += " The frontend updates in place."
	}
	if state.frontend == feTemplates {
		saving = "Saving a .go, .html, .css or .env file rebuilds and restarts the application; the page in the browser reloads."
	}
	stopping := "Ctrl+C stops it all."
	if state.db != dbNone && exists(filepath.Join(dir, composeFile)) {
		stopping = "Ctrl+C stops it all except the database, which keeps running (gosei db down)."
	}

	if len(where) > 0 {
		u.places(where)
	}
	if api == "" {
		u.note("The application has not logged web.listening within " + listenTimeout.String() + ", so its address is not known;")
		u.note("with a log level above info it never does. The log below says the rest.")
	}
	u.commands("In another terminal", next)
	u.note(saving)
	u.note(stopping)
	u.rule("log")
}

func missingParts(state projectState) []string {
	var parts []string
	if state.db == dbNone {
		parts = append(parts, "a database")
	}
	// A service has no frontend: it is not suggested there.
	if state.frontend == feNone && state.kind != kindService {
		parts = append(parts, "a frontend")
	}
	return parts
}

type process struct {
	cmd  *exec.Cmd
	done chan struct{}
	// stopping is set when stop is called: the process ends on purpose.
	stopping atomic.Bool
	// exit is how the process ended — "exit status 2", "signal: killed" —,
	// set before done is closed.
	exit string
}

// running reports whether p was started and has not ended.
func (p *process) running() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// start runs binary in the background, in the working directory of e and
// with its output, adding environ to the environment it inherits.
func start(binary string, args []string, e env, environ ...string) (*process, error) {
	cmd := exec.Command(binary, args...)
	cmd.Dir = e.dir
	if len(environ) > 0 {
		cmd.Env = append(os.Environ(), environ...)
	}
	cmd.Stdout = e.stdout
	cmd.Stderr = e.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &process{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.exit = "exit status 0"
		if err := cmd.Wait(); err != nil {
			p.exit = err.Error()
		}
		close(p.done)
	}()
	return p, nil
}

// stop asks the process to shut down gracefully and kills it if it does not.
func (p *process) stop() {
	if p == nil {
		return
	}
	p.stopping.Store(true)
	select {
	case <-p.done:
		return
	default:
	}
	// Windows has no interrupt signal for a child process.
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		_ = p.cmd.Process.Kill()
	}
	select {
	case <-p.done:
	case <-time.After(stopTimeout):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}
