package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recorder stands in for the outside tools: it records what would be run
// and answers the way the test tells it to.
type recorder struct {
	calls   []string
	missing map[string]bool       // tools that are "not installed"
	fail    map[string]string     // command prefix → output of a failing run
	onRun   func(c command) error // extra behaviour, e.g. creating files
}

func (r *recorder) env(dir string) (env, *bytes.Buffer) {
	e, out := testEnv(dir)
	e.run = func(_ context.Context, c command) error {
		rel, err := filepath.Rel(dir, c.dir)
		if err != nil || rel == "." {
			rel = ""
		}
		line := c.String()
		if rel != "" {
			line = "[" + filepath.ToSlash(rel) + "] " + line
		}
		r.calls = append(r.calls, line)
		for prefix, output := range r.fail {
			if strings.HasPrefix(c.String(), prefix) {
				if c.stderr != nil {
					fmt.Fprint(c.stderr, output)
				}
				return errors.New(c.String() + ": exit status 1")
			}
		}
		if r.onRun != nil {
			return r.onRun(c)
		}
		return nil
	}
	e.lookPath = func(name string) (string, error) {
		if r.missing[name] {
			return "", errors.New(name + ": not found")
		}
		return "/usr/bin/" + name, nil
	}
	return e, out
}

// ran checks what was run. Questions put to Docker — is there a volume, is
// there a container — change nothing and are left out; a test that cares
// about them looks at r.calls.
func (r *recorder) ran(t *testing.T, want ...string) {
	t.Helper()
	var acted []string
	for _, call := range r.calls {
		if !strings.Contains(call, "docker volume ls") && !strings.Contains(call, "docker ps") {
			acted = append(acted, call)
		}
	}
	if strings.Join(acted, "\n") != strings.Join(want, "\n") {
		t.Errorf("ran:\n  %s\nwant:\n  %s", strings.Join(acted, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestPackageManagerFollowsTheLockFile(t *testing.T) {
	for lock, want := range map[string]string{
		"":                  "npm",
		"package-lock.json": "npm",
		"bun.lock":          "bun",
		"bun.lockb":         "bun",
		"pnpm-lock.yaml":    "pnpm",
		"yarn.lock":         "yarn",
	} {
		dir := t.TempDir()
		if lock != "" {
			write(t, filepath.Join(dir, lock), "")
		}
		if got := packageManager(dir); got != want {
			t.Errorf("with %q: %s, want %s", lock, got, want)
		}
	}
}

func TestProjectEnvAndDatabaseAddr(t *testing.T) {
	dir := t.TempDir()
	if got := databaseAddr(dir); got != "" {
		t.Errorf("a project without a database has no address, got %q", got)
	}

	write(t, filepath.Join(dir, ".env"), `# local settings
APP__NAME=shop
export DATABASE__HOST="10.0.0.5"
DATABASE__PORT=5544 # the port of compose.yaml
DATABASE__USER=shop
DATABASE__NAME='shop'
`)
	get := projectEnv(dir)
	if get("DATABASE__HOST") != "10.0.0.5" || get("DATABASE__PORT") != "5544" || get("DATABASE__NAME") != "shop" || get("NOPE") != "" {
		t.Errorf("parsed: host %q, port %q, name %q", get("DATABASE__HOST"), get("DATABASE__PORT"), get("DATABASE__NAME"))
	}
	if got := databaseAddr(dir); got != "10.0.0.5:5544" {
		t.Errorf("got %q", got)
	}

	// .env.local overrides .env; the process environment overrides both.
	write(t, filepath.Join(dir, ".env.local"), "DATABASE__PORT=6000\n")
	if got := databaseAddr(dir); got != "10.0.0.5:6000" {
		t.Errorf(".env.local must win: %q", got)
	}
	t.Setenv("DATABASE__HOST", "db.internal")
	if got := databaseAddr(dir); got != "db.internal:6000" {
		t.Errorf("the process environment must win: %q", got)
	}

	// A URL describes the connection on its own.
	t.Setenv("DATABASE__URL", "postgres://u:p@pg.example.com/shop")
	if got := databaseAddr(dir); got != "pg.example.com:5432" {
		t.Errorf("got %q", got)
	}
}

// ports returns the port of something that accepts connections (and hangs
// up: it is no PostgreSQL), and of something that does not.
func ports(t *testing.T) (open, closed string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closed, _ = net.SplitHostPort(gone.Addr().String())
	_ = gone.Close()
	_, open, _ = net.SplitHostPort(ln.Addr().String())
	return open, closed
}

func projectWithDatabase(t *testing.T, port string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n")
	write(t, filepath.Join(dir, composeFile), "services: {}\n")
	write(t, filepath.Join(dir, ".env"), "DATABASE__HOST=127.0.0.1\nDATABASE__PORT="+port+"\nDATABASE__USER=shop\nDATABASE__NAME=shop_db\n")
	return dir
}

func TestEnsureDatabaseStartsItOnlyWhenNeeded(t *testing.T) {
	open, closed := ports(t)
	ctx := context.Background()

	// The database does not answer: the services are started.
	r := &recorder{}
	e, out := r.env(projectWithDatabase(t, closed))
	if err := ensureDatabase(ctx, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose up --detach --wait")
	if !strings.Contains(out.String(), "✔ Started the database · 127.0.0.1:"+closed) {
		t.Errorf("the step must be reported:\n%s", out)
	}

	// It answers already — started earlier, or not run by compose at all.
	r = &recorder{}
	e, out = r.env(projectWithDatabase(t, open))
	if err := ensureDatabase(ctx, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	r.ran(t)
	if out.Len() != 0 {
		t.Errorf("nothing to say when nothing was done:\n%s", out)
	}

	// No compose.yaml: the database is somebody else's business.
	r = &recorder{}
	dir := projectWithDatabase(t, closed)
	if err := os.Remove(filepath.Join(dir, composeFile)); err != nil {
		t.Fatal(err)
	}
	e, _ = r.env(dir)
	if err := ensureDatabase(ctx, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	r.ran(t)

	// No Docker: say so and carry on; the application will report the rest.
	r = &recorder{missing: map[string]bool{"docker": true}}
	e, out = r.env(projectWithDatabase(t, closed))
	if err := ensureDatabase(ctx, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	r.ran(t)
	if !strings.Contains(out.String(), "Docker is not installed") || !strings.Contains(out.String(), "127.0.0.1:"+closed) {
		t.Errorf("the user must be told:\n%s", out)
	}

	// Docker fails: its output is the explanation.
	r = &recorder{fail: map[string]string{"docker compose up": "Cannot connect to the Docker daemon"}}
	e, out = r.env(projectWithDatabase(t, closed))
	err := ensureDatabase(ctx, e, newUI(e))
	if err == nil || !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") || !strings.HasSuffix(err.Error(), "Docker is not running, or does not answer here. Start it, then run the command again.") {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(out.String(), "✖ Starting the database") {
		t.Errorf("the failed step must be shown:\n%s", out)
	}
}

func TestDBCommands(t *testing.T) {
	_, closed := ports(t)
	ctx := context.Background()

	r := &recorder{}
	e, out := r.env(projectWithDatabase(t, closed))
	for _, args := range [][]string{{"db", "up"}, {"db", "down"}, {"db", "status"}, {"db", "psql"}, {"db", "psql", "--", "-c", "select 1"}} {
		if err := run(ctx, args, e); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	r.ran(t,
		"docker compose up --detach --wait",
		"docker compose down",
		"docker compose ps",
		"docker compose exec postgres psql --username shop --dbname shop_db",
		"docker compose exec postgres psql --username shop --dbname shop_db -c select 1",
	)
	if !strings.Contains(out.String(), "✔ Started the database") || !strings.Contains(out.String(), "✔ Stopped the database; the data is kept") {
		t.Errorf("got:\n%s", out)
	}

	// reset destroys data: without a terminal it needs --yes.
	r = &recorder{}
	e, _ = r.env(projectWithDatabase(t, closed))
	if err := run(ctx, []string{"db", "reset"}, e); err == nil || !strings.Contains(err.Error(), "pass --yes to confirm") {
		t.Errorf("got %v", err)
	}
	r.ran(t)
	if err := run(ctx, []string{"db", "reset", "--yes"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose down --volumes", "docker compose up --detach --wait")

	// In a terminal it asks, and "no" changes nothing.
	r = &recorder{}
	e, out = r.env(projectWithDatabase(t, closed))
	e.interactive, e.accessible, e.stdin = true, true, &lines{rest: []string{"n"}}
	if err := run(ctx, []string{"db", "reset"}, e); err == nil || err.Error() != "cancelled" {
		t.Errorf("got %v", err)
	}
	r.ran(t)
	if !strings.Contains(out.String(), "Delete the database with all its data?") {
		t.Errorf("the question must name the consequence:\n%s", out)
	}
	e.stdin = &lines{rest: []string{"y"}}
	if err := run(ctx, []string{"db", "reset"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose down --volumes", "docker compose up --detach --wait")

	// Outside such a project, and without Docker, the commands explain themselves.
	r = &recorder{}
	e, _ = r.env(t.TempDir())
	if err := run(ctx, []string{"db", "up"}, e); err == nil || !strings.Contains(err.Error(), "there is no compose.yaml here") {
		t.Errorf("got %v", err)
	}
	r = &recorder{missing: map[string]bool{"docker": true}}
	e, _ = r.env(projectWithDatabase(t, closed))
	if err := run(ctx, []string{"db", "up"}, e); err == nil || !strings.Contains(err.Error(), "docker is not installed") {
		t.Errorf("got %v", err)
	}
	if err := run(ctx, []string{"db", "sideways"}, e); err == nil {
		t.Error("an unknown subcommand must be an error")
	}
}

// A database that answers where .env points and is not run by compose.yaml
// — the person's own server — is not gosei's: db reset, down and psql say
// so before they do anything, with what to run instead; db up has nothing
// to start.
func TestDBCommandsLeaveADatabaseOfOneselfAlone(t *testing.T) {
	open, _ := ports(t)
	ctx := context.Background()
	for _, args := range [][]string{{"db", "down"}, {"db", "psql"}} {
		r := &recorder{}
		e, _ := r.env(projectWithDatabase(t, open))
		err := run(ctx, args, e)
		if err == nil || !strings.Contains(err.Error(), "127.0.0.1:"+open+" answers, and it is not the one of compose.yaml") ||
			!strings.Contains(err.Error(), "psql --host 127.0.0.1 --port "+open+" --username shop --dbname shop_db") {
			t.Errorf("%v: got %v", args, err)
		}
		r.ran(t, "docker compose ps --all --quiet") // nothing else
	}
	r := &recorder{}
	e, out := r.env(projectWithDatabase(t, open))
	if err := run(ctx, []string{"db", "up"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose ps --all --quiet")
	if !strings.Contains(out.String(), "answers already, and it is not the one of compose.yaml: nothing to start") {
		t.Errorf("got:\n%s", out)
	}

	// db reset cannot delete such a database: it empties it through the
	// application, which lists what goes, and only after a yes.
	listing := "Database shop_db at 127.0.0.1:" + open + ". Dropped, with every row in them:\n  schema public: gosei_migrations, orders\nThen every migration is applied again.\n"
	app := func(c command) error {
		if c.String() == "go run . migrate reset" {
			fmt.Fprint(c.stdout, listing)
			fmt.Fprint(c.stderr, "error: migrate reset: nothing was dropped; pass --yes to drop it\nexit status 1\n")
			return errors.New("exit status 1")
		}
		return nil
	}
	r = &recorder{onRun: app}
	e, out = r.env(projectWithDatabase(t, open))
	if err := run(ctx, []string{"db", "reset"}, e); err == nil || !strings.Contains(err.Error(), "drops everything listed above; pass --yes to confirm") {
		t.Errorf("got %v", err)
	}
	r.ran(t, "docker compose ps --all --quiet", "go run . migrate reset")
	if !strings.Contains(out.String(), "schema public: gosei_migrations, orders") || !strings.Contains(out.String(), "gosei did not start it, so it empties it") {
		t.Errorf("what goes must be stated:\n%s", out)
	}
	// In a terminal "no" changes nothing; "yes" empties it.
	r = &recorder{onRun: app}
	e, out = r.env(projectWithDatabase(t, open))
	e.interactive, e.accessible, e.stdin = true, true, &lines{rest: []string{"n"}}
	if err := run(ctx, []string{"db", "reset"}, e); err == nil || err.Error() != "cancelled" {
		t.Errorf("got %v", err)
	}
	r.ran(t, "docker compose ps --all --quiet", "go run . migrate reset")
	if !strings.Contains(out.String(), "Drop everything listed above?") {
		t.Errorf("got:\n%s", out)
	}
	e.stdin = &lines{rest: []string{"y"}}
	r.calls = nil
	if err := run(ctx, []string{"db", "reset"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose ps --all --quiet", "go run . migrate reset", "go run . migrate reset --yes")
	r = &recorder{onRun: app}
	e, _ = r.env(projectWithDatabase(t, open))
	if err := run(ctx, []string{"db", "reset", "--yes"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose ps --all --quiet", "go run . migrate reset", "go run . migrate reset --yes")
	// The application refuses outside development: its message is shown,
	// and nothing but the refused listing runs.
	r = &recorder{onRun: func(c command) error {
		if c.name == "go" {
			fmt.Fprint(c.stderr, "error: migrate reset: refused: it destroys data, so it runs only on a development database — DATABASE__DEVELOPMENT=true (it is false), …\nexit status 1\n")
			return errors.New("exit status 1")
		}
		return nil
	}}
	e, _ = r.env(projectWithDatabase(t, open))
	if err := run(ctx, []string{"db", "reset", "--yes"}, e); err == nil || !strings.Contains(err.Error(), "refuses to empty it: migrate reset: refused") || !strings.Contains(err.Error(), "DATABASE__DEVELOPMENT=true") {
		t.Errorf("got %v", err)
	}
	r.ran(t, "docker compose ps --all --quiet", "go run . migrate reset")

	// A project on a framework without "migrate reset" is told how to get it.
	r = &recorder{onRun: func(c command) error {
		if c.name == "go" {
			fmt.Fprint(c.stderr, "migrate: unknown action \"reset\"\n")
			return errors.New("exit status 1")
		}
		return nil
	}}
	e, _ = r.env(projectWithDatabase(t, open))
	if err := run(ctx, []string{"db", "reset", "--yes"}, e); err == nil || !strings.Contains(err.Error(), "go get github.com/ifzenelse-team/gosei/data@latest") ||
		!strings.Contains(err.Error(), "psql --host 127.0.0.1") {
		t.Errorf("got %v", err)
	}

	// The compose database, running: the commands are run.
	r = &recorder{onRun: func(c command) error {
		if c.String() == "docker compose ps --all --quiet" {
			fmt.Fprintln(c.stdout, "4f2a9c")
		}
		return nil
	}}
	e, _ = r.env(projectWithDatabase(t, open))
	if err := run(ctx, []string{"db", "reset", "--yes"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "docker compose ps --all --quiet", "docker compose down --volumes", "docker compose up --detach --wait")
}

func TestBuild(t *testing.T) {
	ctx := context.Background()
	project := func(frontend bool) string {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "go.mod"), "module example.com/acme/shop\n")
		if frontend {
			write(t, filepath.Join(dir, frontendDir, "package.json"), "{}")
		}
		return dir
	}

	// Backend only: one step.
	r := &recorder{}
	e, out := r.env(project(false))
	if err := run(ctx, []string{"build"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "go build -trimpath -tags timetzdata -o "+filepath.Join("bin", "shop")+" .")
	if !strings.Contains(out.String(), "✔ Built "+filepath.Join("bin", "shop")) {
		t.Errorf("got:\n%s", out)
	}

	// With a frontend: dependencies when missing, the frontend, the binary.
	r = &recorder{}
	dir := project(true)
	e, _ = r.env(dir)
	if err := run(ctx, []string{"build", "-o", "out/app"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "[frontend] npm install", "[frontend] npm run build", "go build -trimpath -tags timetzdata -o out/app .")

	// Installed dependencies are not installed again; the lock file picks the tool.
	r = &recorder{}
	write(t, filepath.Join(dir, frontendDir, "node_modules", ".keep"), "")
	write(t, filepath.Join(dir, frontendDir, "pnpm-lock.yaml"), "")
	e, _ = r.env(dir)
	if err := run(ctx, []string{"build"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "[frontend] pnpm run build", "go build -trimpath -tags timetzdata -o "+filepath.Join("bin", "shop")+" .")

	// A failing step stops the build and shows what the tool said.
	r = &recorder{fail: map[string]string{"pnpm run build": "src/App.tsx(3,1): error TS2304: Cannot find name 'x'."}}
	e, out = r.env(dir)
	err := run(ctx, []string{"build"}, e)
	if err == nil || !strings.Contains(err.Error(), "error TS2304") {
		t.Fatalf("got %v", err)
	}
	r.ran(t, "[frontend] pnpm run build")
	if !strings.Contains(out.String(), "✖ Building the frontend") || strings.Contains(out.String(), "TS2304") {
		t.Errorf("the progress shows the step, the error carries the output:\n%s", out)
	}

	// Without the package manager there is nothing to build the frontend with.
	r = &recorder{missing: map[string]bool{"pnpm": true}}
	e, _ = r.env(dir)
	if err := run(ctx, []string{"build"}, e); err == nil || !strings.Contains(err.Error(), "pnpm is not installed") {
		t.Errorf("got %v", err)
	}
}
