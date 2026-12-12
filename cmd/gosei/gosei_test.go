package main

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testEnv(dir string) (env, *bytes.Buffer) {
	var out bytes.Buffer
	return env{dir: dir, stdout: &out, stderr: &out}, &out
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const mainGo = `package main

import (
	"github.com/ifzenelse-team/gosei"
)

func main() {
	app := gosei.New(gosei.Config{})
	app.Use(
	// gosei:modules — new modules go above this line
	)
	app.Main()
}
`

func TestGenModuleCreatesFilesAndRegistersTheModule(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n\ngo 1.27\n")
	write(t, filepath.Join(dir, "main.go"), mainGo)
	e, out := testEnv(dir)

	if err := run(context.Background(), []string{"gen", "module", "--resource", "orders"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := run(context.Background(), []string{"gen", "module", "--resource", "--entity", "person", "people"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	// The module: one package — its assembly, its contract, the rest.
	var tree []string
	_ = filepath.WalkDir(filepath.Join(dir, "internal", "orders"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(dir, "internal", "orders"), p)
			tree = append(tree, filepath.ToSlash(rel))
		}
		return nil
	})
	if want := []string{"api.go", "dto.go", "handler.go", "handler_test.go",
		"module.go", "repository.go", "service.go"}; !slices.Equal(tree, want) {
		t.Errorf("internal/orders: %v, want %v", tree, want)
	}
	core := filepath.Join(dir, "internal", "orders")
	service := read(t, filepath.Join(core, "service.go"))
	if !strings.Contains(service, "package orders") || !strings.Contains(service, "type order struct") || strings.Contains(service, "<%") {
		t.Errorf("service.go:\n%s", service)
	}
	if people := read(t, filepath.Join(dir, "internal", "people", "service.go")); !strings.Contains(people, `"person_not_found"`) {
		t.Errorf("-entity is not applied:\n%s", people)
	}
	// The API types live in dto.go, and only there.
	dto := read(t, filepath.Join(core, "dto.go"))
	for _, want := range []string{"type OrderResponse struct", "type CreateOrderRequest struct", "func toResponse(", "type listInput struct", "Body CreateOrderRequest"} {
		if !strings.Contains(dto, want) {
			t.Errorf("dto.go lacks %q:\n%s", want, dto)
		}
	}
	if handler := read(t, filepath.Join(core, "handler.go")); strings.Count(handler, "struct {") != 1 || !strings.Contains(handler, "type handler struct {") {
		t.Errorf("handler.go must declare the handler alone:\n%s", handler)
	}
	if test := read(t, filepath.Join(core, "handler_test.go")); !strings.Contains(test, `"example.com/shop/internal/orders"`) ||
		!strings.Contains(test, "package orders_test") || !strings.Contains(test, "orders.OrderResponse") {
		t.Errorf("handler_test.go must assemble the module by its New, from outside the package:\n%s", test)
	}
	// The assembly builds the unexported parts; the contract starts
	// empty, saying what goes there.
	module := read(t, filepath.Join(dir, "internal", "orders", "module.go"))
	for _, want := range []string{"package orders", "newService(newRepository())", "newHandler(service)", "m.handler.list",
		`huma.Patch(api, "/{id}", m.handler.update`, `"orders-update"`, "web.Errors(errBlankName, errNotFound, errNoChanges)",
		`huma.Delete(api, "/{id}", m.handler.delete`, `"orders-delete"`, "op.DefaultStatus = http.StatusNoContent"} {
		if !strings.Contains(module, want) {
			t.Errorf("module.go lacks %q:\n%s", want, module)
		}
	}
	api := read(t, filepath.Join(dir, "internal", "orders", "api.go"))
	if !strings.HasPrefix(api, "package orders\n") || !strings.Contains(api, "The contract of the module") || !strings.Contains(api, "docs/modules.md") {
		t.Errorf("api.go:\n%s", api)
	}
	for _, line := range strings.Split(api, "\n")[1:] {
		if line != "" && !strings.HasPrefix(line, "//") {
			t.Errorf("a fresh api.go declares nothing: %q", line)
		}
	}

	// An entity of several words: identifiers keep their case, the error
	// code is snake_case, and sentences have words.
	if err := run(context.Background(), []string{"gen", "module", "--resource", "formtypes", "--entity", "FormType"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	formtypes := filepath.Join(dir, "internal", "formtypes")
	for file, wants := range map[string][]string{
		"handler.go":      {"[]FormTypeResponse"},
		"handler_test.go": {`"form_type_not_found"`, "formtypes.FormTypeResponse"},
		"service.go":      {`problem.NotFound("form_type_not_found", "no such form type")`, "type formType struct"},
		"dto.go":          {`doc:"Name of the form type"`, "type CreateFormTypeRequest struct"},
	} {
		got := read(t, filepath.Join(formtypes, file))
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("formtypes %s lacks %s:\n%s", file, want, got)
			}
		}
		if file == "handler_test.go" && strings.Contains(got, "formType") {
			t.Errorf("formtypes %s writes the entity as formType:\n%s", file, got)
		}
	}
	if module := read(t, filepath.Join(dir, "internal", "formtypes", "module.go")); !strings.Contains(module, `"formtypes-get"`) || !strings.Contains(module, `"/v1/formtypes"`) {
		t.Errorf("formtypes module.go:\n%s", module)
	}

	want := `package main

import (
	"github.com/ifzenelse-team/gosei"

	"example.com/shop/internal/formtypes"
	"example.com/shop/internal/orders"
	"example.com/shop/internal/people"
)

func main() {
	app := gosei.New(gosei.Config{})
	app.Use(
		orders.New(),
		people.New(),
		formtypes.New(),
		// gosei:modules — new modules go above this line
	)
	app.Main()
}
`
	if got := read(t, filepath.Join(dir, "main.go")); got != want {
		t.Errorf("main.go:\n%s", got)
	}
}

func TestGenModuleRefusals(t *testing.T) {
	dir := t.TempDir()
	e, out := testEnv(dir)
	ctx := context.Background()

	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err == nil || !strings.Contains(err.Error(), "not a Go project") {
		t.Errorf("outside a project: %v", err)
	}

	write(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n")
	for _, name := range []string{"Orders", "my-module", "1st", "func", "a b", "order_lines", "_orders"} {
		if err := run(ctx, []string{"gen", "module", "--resource", name}, e); err == nil || !strings.Contains(err.Error(), "must be lower-case letters and digits, starting with a letter, without underscores") {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if err := run(ctx, []string{"gen", "module"}, e); err == nil {
		t.Error("a missing name must be an error")
	}
	if err := run(ctx, []string{"gen", "thing", "x"}, e); err == nil {
		t.Error("only modules can be generated")
	}

	// Without main.go (or its marker) the module is still created and the
	// user is told how to register it.
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Add the module by hand") || !strings.Contains(out.String(), "app.Use(orders.New())") {
		t.Errorf("no instructions in:\n%s", out)
	}
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("an existing module must not be overwritten: %v", err)
	}
}

func TestNewRefusesNonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "shop", "notes.txt"), "mine")
	e, _ := testEnv(dir)

	err := run(context.Background(), []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy"}, e)
	if err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("got %v", err)
	}
	if read(t, filepath.Join(dir, "shop", "notes.txt")) != "mine" {
		t.Fatal("the existing file was touched")
	}
}

// TestNewProjectBuildsAndPassesItsTests is the end-to-end check of the
// scaffold: the generated project must compile, pass its own tests and
// answer the commands of the application binary.
func TestNewProjectBuildsAndPassesItsTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project; skipped with -short")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	e, out := testEnv(dir)
	ctx := context.Background()

	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--local", repo, "--port", "9191"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	project, _ := testEnv(filepath.Join(dir, "shop"))
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, project); err != nil {
		t.Fatal(err)
	}

	if target, err := os.Readlink(filepath.Join(dir, "shop", "CLAUDE.md")); err != nil || target != "AGENTS.md" {
		t.Errorf("CLAUDE.md must be a symlink to AGENTS.md: %q, %v", target, err)
	}
	// Without a kind, the defaults are those of before: an application
	// without a database, sign-in, frontend, gRPC or broker. The project
	// records them.
	has(t, filepath.Join(dir, "shop"), "AGENTS.md", "| Kind | app — a full application |", "| Database | none: the modules keep their data in memory |",
		"| Authentication | none |", "| Frontend | none: the API only |", "| gRPC | no |", "| Broker | none |", "<!-- gosei:generated format=2 kind=app ")
	if !strings.Contains(out.String(), "Defaulted, not given as flags: --kind app, --db none, --auth none, --frontend none, --grpc=false.") {
		t.Errorf("the defaulted choices are not listed:\n%s", out)
	}
	if agents := read(t, filepath.Join(dir, "shop", "AGENTS.md")); strings.Contains(agents, "<%") || strings.Contains(agents, "migrations") || !strings.Contains(agents, "http://127.0.0.1:9191") {
		t.Errorf("AGENTS.md of a project without a database:\n%s", agents)
	}
	for _, file := range []string{".env", ".env.example", ".gitignore", "README.md", "AGENTS.md", "GEMINI.md", "go.mod", "main.go", "config.go", "internal/hello/module.go"} {
		if _, err := os.Stat(filepath.Join(dir, "shop", file)); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "shop", "internal", "access")); err == nil {
		t.Error("a project where nobody signs in has internal/access")
	}
	if env := read(t, filepath.Join(dir, "shop", ".env")); !strings.Contains(env, "APP__NAME=shop") || !strings.Contains(env, "WEB__PORT=9191") {
		t.Errorf(".env:\n%s", env)
	}
	if !strings.Contains(out.String(), "http://127.0.0.1:9191/docs") {
		t.Errorf("the summary must point at the chosen port:\n%s", out)
	}
	if _, err := exec.LookPath("git"); err == nil {
		if _, err := os.Stat(filepath.Join(dir, "shop", ".git")); err != nil {
			t.Errorf("git repository was not initialized: %v", err)
		}
	}

	goCmd := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = filepath.Join(dir, "shop")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return string(output)
	}
	goCmd("vet", "./...")
	goCmd("test", "./...")
	if result := goCmd("test", "-count=1", "-v", "-run", "TestArchitecture", "."); !strings.Contains(result, "--- PASS: TestArchitecture") {
		t.Errorf("the architecture test of a project without a database:\n%s", result)
	}
	// Fiber v2 is deprecated, and nothing here uses it: it must not come
	// along as an indirect dependency either.
	if gomod := read(t, filepath.Join(dir, "shop", "go.mod")); strings.Contains(gomod, "gofiber/fiber/v2") {
		t.Errorf("the project depends on the deprecated fiber/v2:\n%s", gomod)
	}
	if unformatted := strings.TrimSpace(goCmd("fmt", "./...")); unformatted != "" {
		t.Errorf("generated files are not gofmt-ed: %s", unformatted)
	}

	// AGENTS.md sends an agent to the guide inside the Go module and to
	// "go doc". Both must work from the project directory.
	guide := filepath.Join(strings.TrimSpace(goCmd("list", "-m", "-f", "{{.Dir}}", "github.com/ifzenelse-team/gosei")), "docs")
	agents := read(t, filepath.Join(dir, "shop", "AGENTS.md"))
	for _, page := range []string{"README.md", "application.md", "modules.md", "configuration.md", "http.md", "httpclient.md", "data.md", "testing.md", "frontend.md", "pages.md", "cli.md"} {
		if !strings.Contains(agents, "`"+page+"`") {
			t.Errorf("AGENTS.md does not list %s", page)
		}
		if _, err := os.Stat(filepath.Join(guide, page)); err != nil {
			t.Errorf("the guide page AGENTS.md points at is missing: %v", err)
		}
	}
	if doc := goCmd("doc", "github.com/ifzenelse-team/gosei/web.Problem"); !strings.Contains(doc, "errorCode") {
		t.Errorf("go doc does not work from the project:\n%s", doc)
	}

	routes, _ := testEnv(filepath.Join(dir, "shop"))
	var routesOut bytes.Buffer
	routes.stdout = &routesOut
	if err := run(ctx, []string{"routes"}, routes); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/v1/hello/{id}", "/v1/orders", "[orders]"} {
		if !strings.Contains(routesOut.String(), want) {
			t.Errorf("routes lack %q:\n%s", want, routesOut.String())
		}
	}
}

func TestSingular(t *testing.T) {
	for name, want := range map[string]string{
		"orders":     "order",
		"users":      "user",
		"categories": "category",
		"boxes":      "box",
		"addresses":  "address",
		"branches":   "branch",
		"access":     "access",
		"hello":      "hello",
		"news":       "new", // a wrong guess; this is what -entity is for
	} {
		if got := singular(name); got != want {
			t.Errorf("singular(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestWatchedFiles(t *testing.T) {
	for name, want := range map[string]bool{
		"main.go":       true,
		"go.mod":        true,
		"go.sum":        true,
		".env":          true,
		".env.local":    true,
		".env.example":  false,
		"main_test.go":  false,
		"README.md":     false,
		"openapi.yaml":  false,
		"handler.go.bk": false,
		".!271!main.go": false,
		".main.go.swp":  false,
		"main.go~":      false,
	} {
		if got := watched(name); got != want {
			t.Errorf("watched(%q) = %v", name, got)
		}
	}
}

// The watcher reports the files that matter for the build, in
// directories created after it started too. Bursts are the debouncer's
// (TestDebounce…): every change here is a single write, so the test does
// not depend on how fast events arrive (#113).
func TestWatchReportsRelevantChanges(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "main.go"), "package main")
	write(t, filepath.Join(dir, "internal", "a", "a.go"), "package a")
	write(t, filepath.Join(dir, "node_modules", "x", "x.go"), "package x")

	w, err := newWatcher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	changes := make(chan string, 64)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- w.run(ctx, changes) }()
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("watch: %v", err)
		}
	}()

	// expect waits for want; other reports of watched files before it are
	// the late events of an earlier write, which the debouncer absorbs.
	expect := func(want string, others ...string) {
		t.Helper()
		timeout := time.After(10 * time.Second)
		for {
			select {
			case got := <-changes:
				if got == want {
					return
				}
				if !slices.Contains(others, got) {
					t.Fatalf("changed file = %q, want %q", got, want)
				}
			case <-timeout:
				t.Fatalf("no change reported for %q", want)
			}
		}
	}

	a := filepath.Join("internal", "a", "a.go")
	write(t, filepath.Join(dir, "internal", "a", "a.go"), "package a // changed")
	expect(a)

	// Ignored files, then one that is not: only the last is reported.
	write(t, filepath.Join(dir, "README.md"), "docs")
	write(t, filepath.Join(dir, "internal", "a", "a_test.go"), "package a")
	write(t, filepath.Join(dir, "node_modules", "x", "x.go"), "package x // changed")
	write(t, filepath.Join(dir, ".env"), "APP__NAME=x")
	expect(".env", a)

	// A directory created after the start is watched too, and what was
	// written into it before the watcher saw it counts.
	write(t, filepath.Join(dir, "internal", "b", "b.go"), "package b")
	expect(filepath.Join("internal", "b", "b.go"), a, ".env")
	write(t, filepath.Join(dir, "internal", "b", "c.go"), "package b")
	expect(filepath.Join("internal", "b", "c.go"), a, ".env", filepath.Join("internal", "b", "b.go"))

	if err := os.Remove(filepath.Join(dir, "main.go")); err != nil {
		t.Fatal(err)
	}
	expect("main.go", a, ".env", filepath.Join("internal", "b", "b.go"), filepath.Join("internal", "b", "c.go"))
}

// The debouncer is driven by a clock of the test: a burst is one call
// however its events are spaced before the clock fires, and events of a
// burst arriving after the call do not make a second one when the content
// is the same (#113).
func TestDebounceReportsABurstOnce(t *testing.T) {
	changes := make(chan string)
	fires := make(chan chan time.Time, 16)
	after := func(time.Duration) <-chan time.Time {
		c := make(chan time.Time) // a fire returns once the debouncer took it
		fires <- c
		return c
	}
	content := map[string]string{"a.go": "1", "b.go": "1"}
	var mu sync.Mutex
	fingerprint := func(f string) string { mu.Lock(); defer mu.Unlock(); return content[f] }
	calls := make(chan string, 16)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var stopped atomic.Bool // the application is not running
	go func() {
		debounced(ctx, changes, after, fingerprint, stopped.Load, func(f string) { calls <- f })
		close(done)
	}()
	defer func() { cancel(); <-done }()

	// Every change sets the timer anew: send returns the latest one.
	var timer chan time.Time
	send := func(f string) {
		changes <- f
		timer = <-fires
	}
	fire := func() { timer <- time.Time{} }
	none := func(why string) {
		t.Helper()
		// The fire before was taken; once the debouncer takes the next
		// change, it has finished with that fire.
		send("sync.go")
		select {
		case f := <-calls:
			t.Fatalf("%s: called for %q", why, f)
		default:
		}
		mu.Lock()
		content["sync.go"] = "x"
		mu.Unlock()
		fire()
		if f := <-calls; f != "sync.go" {
			t.Fatalf("called for %q", f)
		}
	}

	// Five events, then the clock: one call, for the last file.
	for _, f := range []string{"a.go", "a.go", "b.go", "a.go", "a.go"} {
		send(f)
	}
	fire()
	if f := <-calls; f != "a.go" {
		t.Fatalf("called for %q, want a.go", f)
	}
	// A late event of the same save: same content, no second call.
	send("a.go")
	fire()
	none("a late event of a burst")

	// A real change after the call is one.
	mu.Lock()
	content["a.go"] = "2"
	mu.Unlock()
	send("a.go")
	fire()
	if f := <-calls; f != "a.go" {
		t.Fatalf("called for %q, want a.go", f)
	}
	// The same content again restarts an application that is not running.
	stopped.Store(true)
	send("a.go")
	fire()
	if f := <-calls; f != "a.go" {
		t.Fatalf("called for %q, want a.go", f)
	}
	stopped.Store(false)

	// A removed file is a change.
	mu.Lock()
	delete(content, "b.go")
	mu.Unlock()
	send("b.go")
	fire()
	if f := <-calls; f != "b.go" {
		t.Fatalf("called for %q, want b.go", f)
	}
}

func TestHelpAndUnknownCommands(t *testing.T) {
	e, out := testEnv(t.TempDir())
	ctx := context.Background()

	if err := run(ctx, nil, e); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"new", "gen", "dev", "openapi", "routes", "completion"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help does not list %q:\n%s", want, out)
		}
	}
	if err := run(ctx, []string{"deploy"}, e); err == nil || !strings.Contains(err.Error(), `unknown command "deploy"`) {
		t.Errorf("got %v", err)
	}
	if err := run(ctx, []string{"routes"}, e); err == nil || !strings.Contains(err.Error(), "not a Go project") {
		t.Errorf("outside a project: %v", err)
	}
}

// The commands of the application binary run in the project with go run,
// their arguments passed on as they are.
func TestCommandsOfTheApplicationPassThrough(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n")
	e, _ := testEnv(dir)
	var ran []string
	e.run = func(_ context.Context, c command) error {
		ran = append(ran, c.dir+": "+c.String())
		return nil
	}
	for _, args := range [][]string{{"events", "status"}, {"events", "retry", "notifications"}, {"migrate", "down", "billing"}, {"jobs", "cancel", "42"}, {"jobs", "pause", "--group", "campaigns.mailing:42"}} {
		if err := run(context.Background(), args, e); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		dir + ": go run . events status",
		dir + ": go run . events retry notifications",
		dir + ": go run . migrate down billing",
		dir + ": go run . jobs cancel 42",
		dir + ": go run . jobs pause --group campaigns.mailing:42",
	}
	if strings.Join(ran, "\n") != strings.Join(want, "\n") {
		t.Errorf("ran:\n%s", strings.Join(ran, "\n"))
	}
}

// lines feeds the wizard one answer per read, the way a terminal does.
type lines struct{ rest []string }

func (l *lines) Read(p []byte) (int, error) {
	if len(l.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p, l.rest[0]+"\n")
	l.rest = l.rest[1:]
	return n, nil
}

func wizardEnv(dir string, answers ...string) (env, *bytes.Buffer) {
	e, out := testEnv(dir)
	e.stdin = &lines{rest: answers}
	e.interactive = true
	e.accessible = true // plain prompts: no terminal in a test
	return e, out
}

func TestWizardCollectsTheAnswers(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "taken", "file.txt"), "x")
	defaults := defaultNewOptions

	// An invalid answer is asked again; an empty one keeps the suggestion.
	// The kind of project is the first question; an application asks
	// what the wizard asked before there were kinds, in the same order,
	// and the port of gRPC once gRPC is chosen.
	e, out := wizardEnv(dir,
		"3", "1", // kind: there is no third option; the first is an application
		"taken", "shop", // directory: the first one is not empty
		"example.com/acme/shop",
		"7", "2", // database: there is no seventh option; the second is pgx
		"0", "5544", // its port, asked because a database was chosen
		"4", "3", // authentication: there is no fourth option; the third, own accounts, is there with a database
		"3",      // frontend: the third option is Vue
		"2",      // its layout, asked for a single-page frontend: Feature-Sliced Design
		"3", "2", // gRPC: there is no third option; the second is yes
		"0", "9400", // its port, asked because gRPC was chosen
		"Orders", "orders", // first module: the first one is not a package name
		"2",             // what it starts as: a resource
		"99999", "9300", // HTTP port: the first one is out of range
		"n", // git
		"",  // create: the default
	)
	o := defaults()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := newOptions{Kind: kindApp, Dir: "shop", Module: "example.com/acme/shop", FirstModule: "orders", Resource: true, Port: 9300, DB: dbPgx, DBPort: 5544, Auth: authSession, Frontend: feVue, FSD: true, GRPC: true, GRPCPort: 9400, Broker: brokerNone, Git: false}
	if o != want {
		t.Errorf("got  %+v\nwant %+v", o, want)
	}
	for _, shown := range []string{
		"gosei", "new project",
		// the questions, counted; a database adds one, so do a
		// single-page frontend and gRPC
		"Kind of project [Application]  (1/10)", "1. Application — an API with a frontend or pages for its users", "2. Microservice — an API for other services, behind a gateway",
		"Project directory  (2/10)", "Go module path", "Database [None]  (4/10)", "PostgreSQL with GORM",
		"PostgreSQL port", "(5/11)", "Authentication [None]  (6/11)", "3. Own accounts — e-mail and password, a session cookie",
		"Frontend [None]  (7/11)", "Svelte",
		"Frontend layout [Flat]  (8/12)", "1. Flat — one App component", "2. Feature-Sliced Design — layers: app, pages, features, entities, shared",
		"Serve gRPC? [No]  (9/12)", "1. No — the HTTP API only (also for a service that only calls gRPC)", "2. Yes — serve gRPC next to the HTTP API",
		"gRPC port", "(10/13)", "First module", "(11/13)", "What the first module starts as [Bare]  (12/14)", "HTTP port",
		"git repository?  (14/14)", "Create the project?",
		// every answer stays on screen as a line
		"✔ Kind           Application", "✔ Directory      shop", "✔ Module path    example.com/acme/shop", "✔ Database       PostgreSQL · pgx",
		"✔ Database port  5544", "✔ Authentication Own accounts · sessions", "✔ Frontend       Vue", "✔ Layout         Feature-Sliced Design", "✔ gRPC server    yes", "✔ gRPC port      9400", "✔ First module   orders", "✔ Starts as      a resource", "✔ HTTP port      9300",
		"✔ Git            no",
		// invalid answers are explained
		"not empty", "between 1 and 65535",
	} {
		if !strings.Contains(out.String(), shown) {
			t.Errorf("the wizard did not show %q:\n%s", shown, out)
		}
	}

	// Empty answers keep what the flags suggested, and the plain prompts
	// say what that is.
	// Fourteen of them: thirteen questions and the last step.
	e, out = wizardEnv(dir, "", "", "", "", "", "", "", "", "", "", "", "", "", "")
	o = newOptions{Kind: kindApp, Dir: "api", Module: "example.com/api", FirstModule: "users", Port: 7000, DB: dbGorm, DBPort: 6000, Auth: authGateway, Frontend: feSvelte, FSD: true, GRPC: true, GRPCPort: 9191, Broker: brokerNone, Git: true}
	kept := o
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	if o != kept {
		t.Errorf("suggestions were not kept: %+v", o)
	}
	for _, hint := range []string{"Project directory [api]", "Go module path [example.com/api]", "PostgreSQL port [6000]", "gRPC port [9191]", "First module [users]", "HTTP port [7000]"} {
		if !strings.Contains(out.String(), hint) {
			t.Errorf("the prompt must show the suggestion %q:\n%s", hint, out)
		}
	}

	// Without a database its port is not asked, and the module path is
	// suggested from the directory.
	// Nor are own accounts offered: there is nowhere to keep them.
	// An empty answer to the kind keeps the suggestion, an application.
	e, out = wizardEnv(dir, "", "blog", "", "1", "", "", "", "", "", "", "")
	o = defaults()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	if o.Kind != kindApp || o.Module != "blog" || o.DB != dbNone || o.Auth != authNone || o.Frontend != feNone || strings.Contains(out.String(), "PostgreSQL port") || !strings.Contains(out.String(), "Go module path [blog]") ||
		strings.Contains(out.String(), "3. Own accounts") || !strings.Contains(out.String(), "2. Gateway headers") {
		t.Errorf("got %+v\n%s", o, out)
	}
	// An answer of a previous round that is no longer possible is dropped:
	// own accounts suggested, then no database.
	e, out = wizardEnv(dir, "1", "blog", "", "1", "", "", "", "", "", "", "")
	o = defaults()
	o.DB, o.Auth = dbPgx, authSession
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatal(err)
	}
	if o.DB != dbNone || o.Auth != authNone {
		t.Errorf("got %+v\n%s", o, out)
	}

	// "Change the answers" goes through the questions again, keeping what
	// was answered.
	e, out = wizardEnv(dir,
		"1", "first", "", "1", "", "2", "", "", "", "", "", "2", // an application with React, flat; then the second option: change
		"", "second", "", "", "", "", "", "", "", "", "", // only the directory is retyped
	)
	o = defaults()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Dir != "second" || o.Module != "first" || o.Frontend != feReact || strings.Count(out.String(), "Project directory") != 2 {
		t.Errorf("got %+v\n%s", o, out)
	}

	// Astro is the fifth frontend, between Svelte and the server-rendered
	// pages.
	e, out = wizardEnv(dir, "1", "site", "", "1", "", "5", "", "", "", "n", "")
	o = defaults()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Frontend != feAstro || !strings.Contains(out.String(), "✔ Frontend       Astro") {
		t.Errorf("got %+v\n%s", o, out)
	}
	// Astro has no choice of layout.
	if strings.Contains(out.String(), "Frontend layout") || strings.Contains(out.String(), "(11/11)") || !strings.Contains(out.String(), "(10/10)") {
		t.Errorf("the layout must not be asked for Astro:\n%s", out)
	}
	for _, option := range []string{"4. Svelte", "5. Astro", "6. Go templates + htmx"} {
		if !strings.Contains(out.String(), option) {
			t.Errorf("the frontend question lacks %q:\n%s", option, out)
		}
	}

	// Cancelling at the last question creates nothing.
	e, _ = wizardEnv(dir, "", "shop", "", "", "", "", "", "", "", "", "3")
	if err := run(context.Background(), []string{"new", "--no-tidy"}, e); err == nil || err.Error() != "cancelled" {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "shop")); err == nil {
		t.Error("a cancelled wizard must not create the project")
	}
}

func TestNewFromWizardAndFromFlags(t *testing.T) {
	dir := t.TempDir()

	// Through the wizard, without an example module.
	e, out := wizardEnv(dir, "", "blank", "example.com/blank", "", "", "", "", "-", "", "8123", "n", "")
	// "-" is not a module name: the wizard asks again, the empty line that
	// follows then keeps the suggestion, which the flag set to none.
	if err := run(context.Background(), []string{"new", "--no-tidy", "--first-module", ""}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "blank", "internal")); err == nil {
		t.Error("no module was asked for, yet internal/ exists")
	}
	if main := read(t, filepath.Join(dir, "blank", "main.go")); !strings.Contains(main, modulesMarker) {
		t.Errorf("main.go lost the marker:\n%s", main)
	}
	if env := read(t, filepath.Join(dir, "blank", ".env")); !strings.Contains(env, "WEB__PORT=8123") {
		t.Errorf(".env:\n%s", env)
	}
	if gomod := read(t, filepath.Join(dir, "blank", "go.mod")); gomod != "module example.com/blank\n\ngo 1.27\n\ntoolchain go1.27.5\n" {
		t.Errorf("go.mod:\n%s", gomod)
	}
	if _, err := os.Stat(filepath.Join(dir, "blank", ".git")); err == nil {
		t.Error("git was declined, yet .git exists")
	}

	// Without a terminal nothing is asked, and the directory is required.
	plain, _ := testEnv(dir)
	if err := run(context.Background(), []string{"new", "--no-tidy"}, plain); err == nil || !strings.Contains(err.Error(), "directory is required") {
		t.Errorf("got %v", err)
	}
	if err := run(context.Background(), []string{"init", "flags", "--no-tidy", "--git=false", "--port", "70000"}, plain); err == nil || !strings.Contains(err.Error(), "between 1 and 65535") {
		t.Errorf("got %v", err)
	}
	if err := run(context.Background(), []string{"init", "flags", "--no-tidy", "--git=false", "--first-module", "users", "--resource"}, plain); err != nil {
		t.Fatal(err)
	}
	if main := read(t, filepath.Join(dir, "flags", "main.go")); !strings.Contains(main, "users.New(),") || !strings.Contains(main, `"flags/internal/users"`) {
		t.Errorf("main.go:\n%s", main)
	}

	// --yes silences the wizard even in a terminal.
	e, out = wizardEnv(dir)
	if err := run(context.Background(), []string{"new", "--first-module", "hello", "--resource", "quiet", "--yes", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out.String(), "Project directory") {
		t.Errorf("--yes must not ask:\n%s", out)
	}
}

func TestNewWithADatabase(t *testing.T) {
	for db, want := range map[string]struct{ main, repository, test []string }{
		dbPgx: {
			main:       []string{"db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))", `"my-shop/migrations"`, "app.Use(db)", "hello.New(db),"},
			repository: []string{`"github.com/jackc/pgx/v5"`, "r.db.Conn(ctx)", "FROM hello"},
			test:       []string{"datatest.DB(t, migrations.Files())", `"my-shop/migrations"`, "hello.New(db)"},
		},
		dbGorm: {
			main:       []string{"db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))", "orm := gormdb.New(db)", "app.Use(orm)", "hello.New(orm),"},
			repository: []string{`"gorm.io/gorm"`, "r.orm.Conn(ctx)", `return "hello"`},
			test:       []string{"datatest.DB(t, migrations.Files())", "gormdb.New(db)", "hello.New(orm)"},
		},
	} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "my-shop", "--db", db, "--db-port", "5544", "--no-tidy", "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "my-shop")

			contains := func(file string, wants []string) {
				t.Helper()
				content := read(t, filepath.Join(root, file))
				for _, w := range wants {
					if !strings.Contains(content, w) {
						t.Errorf("%s lacks %q:\n%s", file, w, content)
					}
				}
				if strings.Contains(content, "<%") || strings.Contains(content, "%>") {
					t.Errorf("%s has unrendered template markers", file)
				}
			}
			lacks := func(file string, unwanted ...string) {
				t.Helper()
				content := read(t, filepath.Join(root, file))
				for _, u := range unwanted {
					if strings.Contains(content, u) {
						t.Errorf("%s has %q:\n%s", file, u, content)
					}
				}
			}
			contains("main.go", want.main)
			contains("config.go", []string{"Database data.Config"})
			contains("internal/hello/repository.go", want.repository)
			contains("internal/hello/handler_test.go", want.test)
			// The migrations live in one directory of the project, not in the module.
			contains("migrations/migrations.go", []string{"package migrations", "//go:embed *", "func Files() fs.FS"})
			contains("migrations/00001_create_hello.sql", []string{"-- +goose Up", "CREATE TABLE hello", "-- +goose Down"})
			lacks("internal/hello/module.go", "migrations", "Migrations()", "embed")
			lacks("internal/hello/handler_test.go", "data.New(")
			if exists(filepath.Join(root, "internal", "hello", "migrations")) {
				t.Error("a module of a new project carries no migrations of its own")
			}
			// The application name is not a valid identifier; the database name is.
			contains(".env", []string{"DATABASE__PORT=5544", "DATABASE__NAME=my_shop", "DATABASE__USER=my_shop"})
			contains("compose.yaml", []string{"image: postgres:18", "${DATABASE__PORT:-5544}:5432", "POSTGRES_DB: ${DATABASE__NAME:-my_shop}"})
			contains("README.md", []string{"PostgreSQL (from `compose.yaml`", "GOSEI_TEST_DATABASE_URL", "gosei gen migration add_status_to_orders"})
			contains("AGENTS.md", []string{"gosei db psql", "migrations/      the SQL migrations of the whole project", "gosei gen migration <name>", "Never edit a migration", "GOSEI_TEST_DATABASE_URL"})
			lacks("AGENTS.md", "SQL migrations of the tables this module owns")
			contains("main_test.go", []string{"cfg.Database = datatest.Config(t)"})
			if !strings.Contains(out.String(), "start PostgreSQL, run the API; restart on changes") {
				t.Errorf("the summary must say what gosei dev starts:\n%s", out)
			}

			// A module added later uses the storage of the project.
			project, _ := testEnv(root)
			if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, project); err != nil {
				t.Fatal(err)
			}
			contains("internal/orders/repository.go", want.repository[:2])
			contains("migrations/00002_create_orders.sql", []string{"CREATE TABLE orders"})
			contains("main.go", []string{"orders.New(" + constructorArg(db) + "),"})

			// …unless told otherwise.
			if err := run(ctx, []string{"gen", "module", "--resource", "cache", "--db", "none"}, project); err != nil {
				t.Fatal(err)
			}
			contains("internal/cache/repository.go", []string{"keeps the module's data in memory"})
			contains("main.go", []string{"cache.New(),"})
			if _, err := os.Stat(filepath.Join(root, "internal", "cache", "migrations")); err == nil {
				t.Error("a module without a database has no migrations")
			}
			if entries, _ := os.ReadDir(filepath.Join(root, "migrations")); len(entries) != 3 {
				t.Errorf("a module without a database adds no migration: %v", entries)
			}
		})
	}

	// Without a database there is nothing about one.
	dir := t.TempDir()
	e, _ := testEnv(dir)
	if err := run(context.Background(), []string{"new", "--first-module", "hello", "--resource", "plain", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"compose.yaml", "migrations", "internal/hello/migrations"} {
		if _, err := os.Stat(filepath.Join(dir, "plain", file)); err == nil {
			t.Errorf("%s must not exist in a project without a database", file)
		}
	}
	for _, file := range []string{"main.go", "config.go", ".env", "internal/hello/module.go"} {
		content := read(t, filepath.Join(dir, "plain", file))
		if strings.Contains(strings.ToLower(content), "database") || strings.Contains(content, "gosei/data") {
			t.Errorf("%s mentions a database:\n%s", file, content)
		}
	}

	// A module with a database cannot be registered where main.go has none.
	project, out := testEnv(filepath.Join(dir, "plain"))
	if err := run(context.Background(), []string{"gen", "module", "--resource", "orders", "--db", "pgx"}, project); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `declares no "db" variable`) || !strings.Contains(out.String(), "app.Use(orders.New(db))") {
		t.Errorf("the user must be told what to add by hand:\n%s", out)
	}
	if err := run(context.Background(), []string{"new", "--first-module", "hello", "--resource", "bad", "--db", "mysql", "--no-tidy"}, e); err == nil || !strings.Contains(err.Error(), "want none, pgx or gorm") {
		t.Errorf("got %v", err)
	}
}

func TestDatabaseName(t *testing.T) {
	for app, want := range map[string]string{
		"shop": "shop", "my-shop": "my_shop", "My.Shop": "my_shop", "2fast": "app_2fast", "---": "app", "api_v2": "api_v2",
	} {
		if got := databaseName(app); got != want {
			t.Errorf("databaseName(%q) = %q, want %q", app, got, want)
		}
	}
}

// TestNewProjectWithADatabasePassesItsTests is the end-to-end check of both
// database variants against a real PostgreSQL.
func TestNewProjectWithADatabasePassesItsTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{dbPgx, dbGorm} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", db, "--module", "example.com/acme/shop", "--local", repo, "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			project, _ := testEnv(root)

			goCmd := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("go", args...)
				cmd.Dir = root
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
				}
				return string(output)
			}
			check := func(passes int) {
				t.Helper()
				goCmd("mod", "tidy") // a module added imports
				goCmd("vet", "./...")
				if unformatted := strings.TrimSpace(goCmd("fmt", "./...")); unformatted != "" {
					t.Errorf("generated files are not gofmt-ed: %s", unformatted)
				}
				// -v shows whether the tests ran or were skipped for lack of a database.
				if result := goCmd("test", "-count=1", "-v", "./..."); strings.Contains(result, "SKIP") || strings.Count(result, "--- PASS") < passes ||
					!strings.Contains(result, "--- PASS: TestArchitecture") {
					t.Errorf("the tests of the generated project did not all run:\n%s", result)
				}
			}

			// The first module, with the migration of its table in migrations/.
			check(2)

			// A second module: its migration is the next in the sequence.
			if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, project); err != nil {
				t.Fatal(err)
			}
			if got := migrationFiles(t, root); !slices.Equal(got, []string{"00001_create_hello.sql", "00002_create_orders.sql", "migrations.go"}) {
				t.Errorf("migrations/: %v", got)
			}
			check(4)

			// A migration of one's own, which the tests then run against.
			var printed bytes.Buffer
			project.stdout = &printed
			if err := run(ctx, []string{"gen", "migration", "add_note_to_orders"}, project); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, strings.TrimSpace(printed.String()))
			write(t, file, "-- +goose Up\nALTER TABLE orders ADD COLUMN note text NOT NULL DEFAULT '';\n\n-- +goose Down\nALTER TABLE orders DROP COLUMN note;\n")
			if filepath.Base(file) != "00003_add_note_to_orders.sql" {
				t.Errorf("gen migration wrote %s", file)
			}
			check(4)

			// A broken migration fails the tests: they really apply them.
			write(t, file, "-- +goose Up\nALTER TABLE no_such_table ADD COLUMN note text;\n")
			cmd := exec.Command("go", "test", "-count=1", "./internal/orders/...")
			cmd.Dir = root
			if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), "no_such_table") {
				t.Errorf("a broken migration must fail the tests: %v\n%s", err, output)
			}
		})
	}
}

// TestNewProjectWithADatabaseAndNoModuleBuilds checks the migrations
// directory before it holds a migration: the package that embeds it must
// compile. That data starts on such a set is tested in data.
func TestNewProjectWithADatabaseAndNoModuleBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{dbPgx, dbGorm} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			if err := run(context.Background(), []string{"new", "shop", "--db", db, "--first-module", "", "--local", repo, "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, args := range [][]string{{"vet", "./..."}, {"build", "./..."}, {"test", "./..."}} {
				cmd := exec.Command("go", args...)
				cmd.Dir = filepath.Join(dir, "shop")
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
				}
			}
		})
	}
}

// TestReleasedProjectStillWorks is the proof of compatibility: a project
// generated by v0.4.0, whose modules carry their own migrations, builds and
// passes its tests — migrations applied — on the current framework, before
// and after a module is added to it.
func TestReleasedProjectStillWorks(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{dbPgx, dbGorm} {
		t.Run(db, func(t *testing.T) {
			root := releasedProject(t, db)
			project, out := testEnv(root)
			ctx := context.Background()
			if err := resolveDependencies(ctx, project, newOptions{Local: repo, DB: db}); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			goCmd := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("go", args...)
				cmd.Dir = root
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
				}
				return string(output)
			}
			check := func(passes int) {
				t.Helper()
				goCmd("vet", "./...")
				if result := goCmd("test", "-count=1", "-v", "./..."); strings.Contains(result, "SKIP") || strings.Count(result, "--- PASS") < passes {
					t.Errorf("the tests of the released project did not all run:\n%s", result)
				}
			}
			check(2)

			if err := run(ctx, []string{"gen", "module", "--resource", "customers"}, project); err != nil {
				t.Fatal(err)
			}
			goCmd("mod", "tidy")
			check(4)

			// The new module has the current shape, next to the flat one
			// of v0.4.0; the check reads the migrations each carries.
			var listing bytes.Buffer
			modules := project
			modules.stdout = &listing
			if err := run(ctx, []string{"modules", "--check"}, modules); err != nil {
				t.Errorf("gosei modules --check: %v\n%s", err, listing.String())
			}
			listing.Reset()
			if err := run(ctx, []string{"modules"}, modules); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"customers  (contract in api.go, the rest closed in internal/)\n  depends on  —\n  tables      customers",
				"orders  (flat: everything it exports is reachable)\n  depends on  —\n  tables      orders"} {
				if !strings.Contains(listing.String(), want) {
					t.Errorf("gosei modules lacks %q:\n%s", want, listing.String())
				}
			}
		})
	}
}

func TestFrameworkPins(t *testing.T) {
	const core, web, data, gorm = "github.com/ifzenelse-team/gosei", "github.com/ifzenelse-team/gosei/web",
		"github.com/ifzenelse-team/gosei/data", "github.com/ifzenelse-team/gosei/data/gormdb"
	const session = "github.com/ifzenelse-team/gosei/auth/session"
	for _, tc := range []struct {
		version, db, auth string
		grpc              bool
		want              []string
		broker            string
	}{
		{"v0.1.0", dbNone, authNone, false, []string{core + "@v0.1.0", web + "@v0.1.0"}, ""},
		{"v1.2.3", dbPgx, authNone, false, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3"}, ""},
		{"v1.2.3", dbGorm, authNone, false, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3", gorm + "@v1.2.3"}, ""},
		{"v1.2.3", dbPgx, authNone, true, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3", core + "/rpc@v1.2.3"}, ""},
		// The gateway is in the core; own accounts are a module of their own.
		{"v1.2.3", dbNone, authGateway, false, []string{core + "@v1.2.3", web + "@v1.2.3"}, ""},
		{"v1.2.3", dbGorm, authSession, true, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3", gorm + "@v1.2.3", session + "@v1.2.3", core + "/rpc@v1.2.3"}, ""},
		// NATS is a module of its own; the outbox is in data.
		{"v1.2.3", dbPgx, authGateway, true, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3", core + "/rpc@v1.2.3", core + "/events/nats@v1.2.3"}, brokerNATS},
		{"v1.2.3", dbPgx, authNone, false, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3"}, brokerNone},
		// Development builds and pseudo-versions pin nothing.
		{"(devel)", dbPgx, authSession, true, nil, ""},
		{"v0.0.0-20261202012044-6ac6591b07aa", dbNone, authNone, false, nil, ""},
		{"v0.2.0-rc.1", dbNone, authNone, false, nil, ""},
		{"", dbNone, authNone, false, nil, ""},
	} {
		got := frameworkPins(tc.version, tc.db, tc.auth, tc.grpc, tc.broker)
		if strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("frameworkPins(%q, %q, %q, %v, %q) = %v, want %v", tc.version, tc.db, tc.auth, tc.grpc, tc.broker, got, tc.want)
		}
	}
}

func TestNewReportsItsStepsInPlainText(t *testing.T) {
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(context.Background(), []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--port", "9000", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"gosei", "new project",
		"✔ Wrote the project · ", " files",
		"– Dependencies · --no-tidy",
		"✔ shop is ready",
		"Next steps",
		"cd shop",
		"gosei dev   start PostgreSQL, run the API; restart on changes",
		"API docs       http://127.0.0.1:9000/docs",
		"For AI agents  AGENTS.md",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// Nobody is watching a terminal: no colours, no cursor control, no spinner.
	if strings.Contains(out.String(), "\x1b") || strings.Contains(out.String(), "\r") {
		t.Errorf("the output of a non-interactive run must be plain text:\n%q", out.String())
	}

	// In the current directory there is nowhere to cd to.
	here := filepath.Join(dir, "here")
	if err := os.Mkdir(here, 0o755); err != nil {
		t.Fatal(err)
	}
	e, out = testEnv(here)
	if err := run(context.Background(), []string{"init", ".", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "cd .") || !strings.Contains(out.String(), "✔ here is ready") {
		t.Errorf("got:\n%s", out)
	}
}

func TestNewShowsToolOutputOnlyOnFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go command; skipped with -short")
	}
	dir := t.TempDir()
	e, out := testEnv(dir)
	// A checkout that does not exist makes "go mod tidy" fail.
	err := run(context.Background(), []string{"new", "--first-module", "hello", "--resource", "shop", "--local", filepath.Join(dir, "no-such-checkout"), "--git=false"}, e)
	if err == nil {
		t.Fatalf("want an error\n%s", out)
	}
	for _, want := range []string{"go mod", "the project is written", `run "go mod tidy" in shop`, "no-such-checkout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q:\n%v", want, err)
		}
	}
	if !strings.Contains(out.String(), "✔ Wrote the project") || !strings.Contains(out.String(), "✖ Resolving dependencies") || strings.Contains(out.String(), "is ready") {
		t.Errorf("the steps must show where it failed:\n%s", out)
	}
	if strings.Contains(out.String(), "no-such-checkout") {
		t.Errorf("tool output belongs to the error, not to the progress:\n%s", out)
	}
}

// gosei new makes the first commit of the generated project, under the
// identity the user gave git — and without one, no commit at all.
func TestNewMakesTheFirstCommit(t *testing.T) {
	ctx := context.Background()
	identity := map[string]string{"git config --get user.name": "Ada Lovelace", "git config --get user.email": "ada@example.com"}

	// With an identity: init, then everything that was written, committed.
	r := &recorder{onRun: func(c command) error {
		if v, ok := identity[c.String()]; ok {
			_, _ = io.WriteString(c.stdout, v+"\n")
		}
		return nil
	}}
	dir := t.TempDir()
	e, out := r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t,
		"[shop] git rev-parse --is-inside-work-tree",
		"[shop] git init --quiet",
		"[shop] git config --get user.name",
		"[shop] git config --get user.email",
		"[shop] git add --all",
		"[shop] git commit --quiet --message Initial commit",
	)
	if !strings.Contains(out.String(), "✔ Initialized a git repository") || !strings.Contains(out.String(), "✔ Made the first commit · Initial commit") {
		t.Errorf("got:\n%s", out)
	}

	// Without one: the repository, no commit, and a note on how to make it.
	r = &recorder{}
	dir = t.TempDir()
	e, out = r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t,
		"[shop] git rev-parse --is-inside-work-tree",
		"[shop] git init --quiet",
		"[shop] git config --get user.name",
		"[shop] git config --get user.email",
	)
	if !strings.Contains(out.String(), "No first commit: git has no user.name and user.email configured.") || strings.Contains(out.String(), "first commit ·") {
		t.Errorf("got:\n%s", out)
	}

	// A commit that fails does not fail the command.
	r = &recorder{onRun: r.onRun, fail: map[string]string{"git commit": "error: gpg failed to sign the data"}}
	r.onRun = func(c command) error {
		if v, ok := identity[c.String()]; ok {
			_, _ = io.WriteString(c.stdout, v+"\n")
		}
		return nil
	}
	dir = t.TempDir()
	e, out = r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy"}, e); err != nil {
		t.Fatalf("a failed commit must not fail the command: %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "the repository has no commit yet") || !strings.Contains(out.String(), "gpg failed to sign") {
		t.Errorf("got:\n%s", out)
	}

	// Inside a repository: nothing is run but the question.
	r = &recorder{onRun: func(c command) error {
		if c.String() == "git rev-parse --is-inside-work-tree" {
			_, _ = io.WriteString(c.stdout, "true\n")
		}
		return nil
	}}
	e, out = r.env(t.TempDir())
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "[shop] git rev-parse --is-inside-work-tree")
	if !strings.Contains(out.String(), "Git repository · the directory is already inside a repository") {
		t.Errorf("got:\n%s", out)
	}
}

// The same with the real git: a clean working tree on top of one commit.
func TestNewMakesTheFirstCommitWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	ctx := context.Background()
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// An identity in the environment would stand in for the configured one.
	for _, v := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		if old, ok := os.LookupEnv(v); ok {
			t.Cleanup(func() { _ = os.Setenv(v, old) })
			_ = os.Unsetenv(v)
		}
	}

	write(t, config, "[user]\n\tname = Ada Lovelace\n\temail = ada@example.com\n[init]\n\tdefaultBranch = main\n")
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy", "--frontend", "vue", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	project := filepath.Join(dir, "shop")
	if log, err := git(project, "log", "--format=%s <%ae>"); err != nil || log != "Initial commit <ada@example.com>" {
		t.Errorf("git log: %q, %v", log, err)
	}
	if status, err := git(project, "status", "--porcelain", "--ignored=no"); err != nil || status != "" {
		t.Errorf("the working tree must be clean: %q, %v", status, err)
	}
	// .env is local configuration, not part of the commit.
	if files, _ := git(project, "ls-files"); strings.Contains(files, ".env\n") || !strings.Contains(files, ".env.example") || !strings.Contains(files, "main.go") {
		t.Errorf("committed:\n%s", files)
	}

	// No identity: a repository without a commit, and no identity made up.
	write(t, config, "[init]\n\tdefaultBranch = main\n")
	dir = t.TempDir()
	e, out = testEnv(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	project = filepath.Join(dir, "shop")
	if _, err := os.Stat(filepath.Join(project, ".git")); err != nil {
		t.Errorf("no repository: %v", err)
	}
	if head, err := git(project, "rev-parse", "--verify", "HEAD"); err == nil {
		t.Errorf("want no commit, got %s", head)
	}
	if !strings.Contains(out.String(), "No first commit") {
		t.Errorf("got:\n%s", out)
	}
}

// --local points exactly the framework modules the project uses at the
// checkout: an unused replace is noise in go.mod.
func TestLocalPointsTheModulesInUseAtTheCheckout(t *testing.T) {
	const core = "github.com/ifzenelse-team/gosei"
	for _, tc := range []struct {
		args           []string
		want, unwanted []string
	}{
		{[]string{"--db", "none"}, []string{core + "=/checkout", core + "/web=/checkout/web"},
			[]string{"/data", "/rpc", "/events/nats", "/auth/session"}},
		{[]string{"--db", "gorm", "--auth", "session"},
			[]string{core + "=/checkout", core + "/web=/checkout/web", core + "/data=/checkout/data", core + "/data/gormdb=/checkout/data/gormdb", core + "/auth/session=/checkout/auth/session"},
			[]string{"/rpc", "/events/nats"}},
	} {
		dir := t.TempDir()
		r := &recorder{}
		e, out := r.env(dir)
		args := append([]string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--frontend", "none", "--local", "/checkout"}, tc.args...)
		if err := run(context.Background(), args, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		edit := ""
		for _, call := range r.calls {
			if strings.Contains(call, "go mod edit") && strings.Contains(call, "-replace=") {
				edit = call
			}
		}
		for _, w := range tc.want {
			if !strings.Contains(edit, "-replace="+w) {
				t.Errorf("%v: no replace %s in %q", tc.args, w, edit)
			}
		}
		for _, u := range tc.unwanted {
			if strings.Contains(edit, core+u+"=") {
				t.Errorf("%v: a replace of %s, which the project does not use: %q", tc.args, u, edit)
			}
		}
	}
}

// gen module writes a bare module — no storage, no routes, no test of its
// own — which the project builds and tests; --resource is the full one, and
// the flags of a resource refuse a bare module.
func TestGenBareModule(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	e, out := testEnv(dir)
	ctx := context.Background()
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--db", "pgx", "--frontend", "none", "--local", repo, "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	project, out := testEnv(root)
	if err := run(ctx, []string{"gen", "module", "notifications"}, project); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var files []string
	_ = filepath.WalkDir(filepath.Join(root, "internal", "notifications"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	want := "internal/notifications/api.go internal/notifications/module.go internal/notifications/service.go"
	if strings.Join(files, " ") != want {
		t.Fatalf("files: %v", files)
	}
	has(t, root, "main.go", `"example.com/acme/shop/internal/notifications"`, "notifications.New(),")
	// No migration of its own: the first module's only, and migrations.go.
	if entries, _ := os.ReadDir(filepath.Join(root, "migrations")); len(entries) != 2 {
		t.Errorf("migrations/ has %d entries", len(entries))
	}

	for _, args := range [][]string{{"--db", "pgx"}, {"--grpc"}, {"--entity", "Note"}, {"--no-page"}} {
		if err := run(ctx, append([]string{"gen", "module", "other"}, args...), project); err == nil || !strings.Contains(err.Error(), "describe a resource: add --resource") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := run(ctx, []string{"gen", "module", "other", "--bare", "--resource"}, project); err == nil || !strings.Contains(err.Error(), "--bare and --resource exclude each other") {
		t.Errorf("--bare --resource: %v", err)
	}
	// --bare, what a module is anyway, is still taken.
	if err := run(ctx, []string{"gen", "module", "reminders", "--bare"}, project); err != nil {
		t.Errorf("--bare: %v", err)
	}
	if exists(filepath.Join(root, "internal", "other")) {
		t.Error("a refused gen module must write nothing")
	}

	if testing.Short() {
		return
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "-run", "TestTheApplicationStarts|TestArchitecture", "-v", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		if args[0] == "test" && (!strings.Contains(string(output), "--- PASS: TestTheApplicationStarts") || !strings.Contains(string(output), "--- PASS: TestArchitecture")) {
			t.Fatalf("the tests did not run:\n%s", output)
		}
	}
}

// The domain model of a module is the entity unexported, unless that name
// is taken in the package: by Go, or by what the module declares and
// imports.
func TestModelName(t *testing.T) {
	for entity, want := range map[string]string{
		"Order": "order", "FormType": "formType", "Person": "person",
		"Error": "errorModel", "Type": "typeModel", "String": "stringModel", "Map": "mapModel",
		"Service": "serviceModel", "Problem": "problemModel", "Name": "nameModel", "Item": "itemModel", "Time": "timeModel",
	} {
		if got := modelName(entity); got != want {
			t.Errorf("modelName(%q) = %q, want %q", entity, got, want)
		}
	}
}
