package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

	if err := run(context.Background(), []string{"gen", "module", "orders"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := run(context.Background(), []string{"gen", "module", "--entity", "person", "people"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	for _, file := range []string{"module.go", "handler.go", "service.go", "handler_test.go"} {
		if _, err := os.Stat(filepath.Join(dir, "internal", "orders", file)); err != nil {
			t.Error(err)
		}
	}
	service := read(t, filepath.Join(dir, "internal", "orders", "service.go"))
	if !strings.Contains(service, "type Order struct") || strings.Contains(service, "<%") {
		t.Errorf("service.go:\n%s", service)
	}
	if people := read(t, filepath.Join(dir, "internal", "people", "handler.go")); !strings.Contains(people, `web.NotFound("person_not_found"`) {
		t.Errorf("-entity is not applied:\n%s", people)
	}
	if test := read(t, filepath.Join(dir, "internal", "orders", "handler_test.go")); !strings.Contains(test, `"example.com/shop/internal/orders"`) {
		t.Errorf("handler_test.go must import the module by the project path:\n%s", test)
	}

	want := `package main

import (
	"github.com/ifzenelse-team/gosei"

	"example.com/shop/internal/orders"
	"example.com/shop/internal/people"
)

func main() {
	app := gosei.New(gosei.Config{})
	app.Use(
		orders.New(),
		people.New(),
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

	if err := run(ctx, []string{"gen", "module", "orders"}, e); err == nil || !strings.Contains(err.Error(), "not a Go project") {
		t.Errorf("outside a project: %v", err)
	}

	write(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n")
	for _, name := range []string{"Orders", "my-module", "1st", "func", "a b"} {
		if err := run(ctx, []string{"gen", "module", name}, e); err == nil || !strings.Contains(err.Error(), "must be a lower-case Go package name") {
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
	if err := run(ctx, []string{"gen", "module", "orders"}, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Add the module by hand") || !strings.Contains(out.String(), "app.Use(orders.New())") {
		t.Errorf("no instructions in:\n%s", out)
	}
	if err := run(ctx, []string{"gen", "module", "orders"}, e); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("an existing module must not be overwritten: %v", err)
	}
}

func TestNewRefusesNonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "shop", "notes.txt"), "mine")
	e, _ := testEnv(dir)

	err := run(context.Background(), []string{"new", "shop", "--no-tidy"}, e)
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

	if err := run(ctx, []string{"new", "shop", "--module", "example.com/acme/shop", "--local", repo, "--port", "9191"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	project, _ := testEnv(filepath.Join(dir, "shop"))
	if err := run(ctx, []string{"gen", "module", "orders"}, project); err != nil {
		t.Fatal(err)
	}

	for _, file := range []string{".env", ".env.example", ".gitignore", "README.md", "go.mod", "main.go", "config.go", "internal/hello/module.go"} {
		if _, err := os.Stat(filepath.Join(dir, "shop", file)); err != nil {
			t.Error(err)
		}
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
	if unformatted := strings.TrimSpace(goCmd("fmt", "./...")); unformatted != "" {
		t.Errorf("generated files are not gofmt-ed: %s", unformatted)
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

func TestWatchReportsRelevantChangesOnce(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "main.go"), "package main")
	write(t, filepath.Join(dir, "internal", "a", "a.go"), "package a")
	write(t, filepath.Join(dir, "node_modules", "x", "x.go"), "package x")

	changes := make(chan string, 16)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- watch(ctx, dir, func(file string) { changes <- file }) }()
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("watch: %v", err)
		}
	}()
	time.Sleep(100 * time.Millisecond) // let the watcher register the directories

	expect := func(want string) {
		t.Helper()
		select {
		case got := <-changes:
			if got != want {
				t.Fatalf("changed file = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no change reported for %q", want)
		}
	}
	expectNothing := func(why string) {
		t.Helper()
		select {
		case got := <-changes:
			t.Fatalf("%s must not be reported, got %q", why, got)
		case <-time.After(3 * debounce):
		}
	}

	// Several quick writes to one file are one change.
	for i := range 5 {
		write(t, filepath.Join(dir, "internal", "a", "a.go"), "package a // "+strings.Repeat("x", i))
	}
	expect(filepath.Join("internal", "a", "a.go"))
	expectNothing("a burst of writes after the first report")

	write(t, filepath.Join(dir, "README.md"), "docs")
	write(t, filepath.Join(dir, "internal", "a", "a_test.go"), "package a")
	write(t, filepath.Join(dir, "node_modules", "x", "x.go"), "package x // changed")
	expectNothing("documentation, tests and skipped directories")

	// A directory created after the start is watched too.
	if err := os.MkdirAll(filepath.Join(dir, "internal", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	write(t, filepath.Join(dir, "internal", "b", "b.go"), "package b")
	expect(filepath.Join("internal", "b", "b.go"))

	write(t, filepath.Join(dir, ".env"), "APP__NAME=x")
	expect(".env")

	if err := os.Remove(filepath.Join(dir, "main.go")); err != nil {
		t.Fatal(err)
	}
	expect("main.go")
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

	// An invalid answer is asked again; an empty one keeps the suggestion.
	e, out := wizardEnv(dir,
		"taken", "shop", // directory: the first one is not empty
		"example.com/acme/shop", // module path
		"Orders", "orders",      // first module: the first one is not a package name
		"99999", "9300", // port: the first one is out of range
		"n", // git
		"",  // create: the default is yes
	)
	o := newOptions{FirstModule: "hello", Port: 8080, Git: true}
	if err := wizard(&o, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := newOptions{Dir: "shop", Module: "example.com/acme/shop", FirstModule: "orders", Port: 9300, Git: false}
	if o != want {
		t.Errorf("got  %+v\nwant %+v", o, want)
	}
	for _, question := range []string{"Project directory", "Go module path", "First module", "HTTP port", "git repository", "Create the project?"} {
		if !strings.Contains(out.String(), question) {
			t.Errorf("the wizard did not ask %q:\n%s", question, out)
		}
	}
	if !strings.Contains(out.String(), "not empty") || !strings.Contains(out.String(), "between 1 and 65535") {
		t.Errorf("invalid answers must be explained:\n%s", out)
	}

	// Empty answers keep what the flags suggested.
	e, _ = wizardEnv(dir, "", "", "", "", "", "")
	o = newOptions{Dir: "api", Module: "example.com/api", FirstModule: "users", Port: 7000, Git: true}
	if err := wizard(&o, e); err != nil {
		t.Fatal(err)
	}
	if o != (newOptions{Dir: "api", Module: "example.com/api", FirstModule: "users", Port: 7000, Git: true}) {
		t.Errorf("suggestions were not kept: %+v", o)
	}

	// Declining the last question creates nothing.
	e, _ = wizardEnv(dir, "shop", "", "", "", "", "n")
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
	e, out := wizardEnv(dir, "blank", "example.com/blank", "-", "", "8123", "n", "y")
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
	if gomod := read(t, filepath.Join(dir, "blank", "go.mod")); !strings.HasPrefix(gomod, "module example.com/blank\n") {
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
	if err := run(context.Background(), []string{"init", "flags", "--no-tidy", "--git=false", "--first-module", "users"}, plain); err != nil {
		t.Fatal(err)
	}
	if main := read(t, filepath.Join(dir, "flags", "main.go")); !strings.Contains(main, "users.New(),") || !strings.Contains(main, `"flags/internal/users"`) {
		t.Errorf("main.go:\n%s", main)
	}

	// --yes silences the wizard even in a terminal.
	e, out = wizardEnv(dir)
	if err := run(context.Background(), []string{"new", "quiet", "--yes", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out.String(), "Project directory") {
		t.Errorf("--yes must not ask:\n%s", out)
	}
}
