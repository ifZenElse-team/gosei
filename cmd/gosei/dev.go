package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
    application, with the API proxied to it.

Arguments after "--" are passed to the application.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return dev(cmd.Context(), args, e, noServices)
		},
	}
	cmd.Flags().BoolVar(&noServices, "no-services", false, "do not start the database and other services of compose.yaml")
	return cmd
}

func dev(ctx context.Context, args []string, e env, noServices bool) error {
	if _, err := projectModulePath(e.dir); err != nil {
		return err
	}
	u := newUI(e)

	if !noServices {
		if err := ensureDatabase(ctx, e, u); err != nil {
			return err
		}
	}

	// The dev server of the frontend lives as long as this command.
	frontend, err := startFrontend(ctx, e, u)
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

	var proc *process
	defer func() { proc.stop() }()

	restart := func() {
		if err := goTool(ctx, e, "build", "-o", binary+".next", "."); err != nil {
			if ctx.Err() == nil {
				fmt.Fprintln(e.stderr, "gosei: build failed; waiting for changes")
			}
			return
		}
		proc.stop()
		if err := os.Rename(binary+".next", binary); err != nil {
			fmt.Fprintln(e.stderr, "gosei:", err)
			return
		}
		if proc, err = start(binary, args, e); err != nil {
			fmt.Fprintln(e.stderr, "gosei:", err)
		}
	}

	restart()
	return watch(ctx, e.dir, func(file string) {
		fmt.Fprintf(e.stderr, "gosei: %s changed; restarting\n", file)
		restart()
	})
}

// watch calls onChange — with the path of a changed file relative to dir —
// after watched files under dir are created, written, renamed or removed.
// A burst of events results in one call. It returns when ctx is cancelled.
func watch(ctx context.Context, dir string, onChange func(file string)) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	if err := addDirs(w, dir); err != nil {
		return err
	}

	var (
		changed string
		timer   = time.NewTimer(time.Hour)
	)
	timer.Stop()
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil

		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			name := filepath.Base(ev.Name)
			// fsnotify does not watch recursively: a directory created
			// later has to be added, with whatever is already inside it.
			if ev.Has(fsnotify.Create) {
				if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
					if !skippedDir(name) {
						_ = addDirs(w, ev.Name)
					}
					continue
				}
			}
			// A bare chmod is not a change of content: indexers and
			// backup tools produce plenty of those.
			if ev.Op == fsnotify.Chmod || !watched(name) {
				continue
			}
			if rel, err := filepath.Rel(dir, ev.Name); err == nil {
				changed = rel
			} else {
				changed = ev.Name
			}
			timer.Reset(debounce)

		case <-timer.C:
			onChange(changed)

		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			return err
		}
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
	case "node_modules", "vendor", "dist", "bin", "tmp", "testdata":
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
	return false
}

// startFrontend runs the dev server of the frontend, if the project has
// one, installing its dependencies first when they are missing. It returns
// nil when there is nothing to run.
func startFrontend(ctx context.Context, e env, u *ui) (*process, error) {
	if !hasFrontend(e.dir) {
		return nil, nil
	}
	dir := filepath.Join(e.dir, frontendDir)
	manager := packageManager(dir)
	if !e.has(manager) {
		u.note(manager + " is not installed: the frontend in " + frontendDir + "/ is not started. Install Node.js to run it.")
		return nil, nil
	}
	if !exists(filepath.Join(dir, "node_modules")) {
		var output bytes.Buffer
		err := u.step("Installing frontend dependencies", "Installed frontend dependencies", func() (string, error) {
			return "", e.exec(ctx, command{dir: dir, name: manager, args: []string{"install"}, stdout: &output, stderr: &output})
		})
		if err != nil {
			return nil, fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
		}
	}
	path, err := exec.LookPath(manager)
	if err != nil {
		return nil, err
	}
	frontend := e
	frontend.dir = dir
	return start(path, []string{"run", "dev"}, frontend)
}

type process struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func start(binary string, args []string, e env) (*process, error) {
	cmd := exec.Command(binary, args...)
	cmd.Dir = e.dir
	cmd.Stdout = e.stdout
	cmd.Stderr = e.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &process{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// stop asks the process to shut down gracefully and kills it if it does not.
func (p *process) stop() {
	if p == nil {
		return
	}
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
