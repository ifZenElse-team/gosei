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

	for _, file := range []string{"module.go", "dto.go", "handler.go", "service.go", "repository.go", "handler_test.go"} {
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
	// The API types live in dto.go, and only there.
	dto := read(t, filepath.Join(dir, "internal", "orders", "dto.go"))
	for _, want := range []string{"type OrderResponse struct", "type CreateOrderRequest struct", "func toResponse(", "type listInput struct", "Body CreateOrderRequest"} {
		if !strings.Contains(dto, want) {
			t.Errorf("dto.go lacks %q:\n%s", want, dto)
		}
	}
	if handler := read(t, filepath.Join(dir, "internal", "orders", "handler.go")); strings.Contains(handler, "struct {") {
		t.Errorf("handler.go must not declare types:\n%s", handler)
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

	if target, err := os.Readlink(filepath.Join(dir, "shop", "CLAUDE.md")); err != nil || target != "AGENTS.md" {
		t.Errorf("CLAUDE.md must be a symlink to AGENTS.md: %q, %v", target, err)
	}
	if agents := read(t, filepath.Join(dir, "shop", "AGENTS.md")); strings.Contains(agents, "<%") || strings.Contains(agents, "migrations") || !strings.Contains(agents, "http://127.0.0.1:9191") {
		t.Errorf("AGENTS.md of a project without a database:\n%s", agents)
	}
	for _, file := range []string{".env", ".env.example", ".gitignore", "README.md", "AGENTS.md", "GEMINI.md", "go.mod", "main.go", "config.go", "internal/hello/module.go"} {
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

	// AGENTS.md sends an agent to the guide inside the Go module and to
	// "go doc". Both must work from the project directory.
	guide := filepath.Join(strings.TrimSpace(goCmd("list", "-m", "-f", "{{.Dir}}", "github.com/ifzenelse-team/gosei")), "docs")
	agents := read(t, filepath.Join(dir, "shop", "AGENTS.md"))
	for _, page := range []string{"README.md", "application.md", "configuration.md", "http.md", "data.md", "testing.md", "cli.md"} {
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
		"7", "2",                // database: there is no seventh option; the second is pgx
		"Orders", "orders", // first module: the first one is not a package name
		"99999", "9300", // port: the first one is out of range
		"n", // git
		"",  // create: the default is yes
	)
	o := newOptions{FirstModule: "hello", Port: 8080, DB: dbNone, Git: true}
	if err := wizard(&o, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := newOptions{Dir: "shop", Module: "example.com/acme/shop", FirstModule: "orders", Port: 9300, DB: dbPgx, Git: false}
	if o != want {
		t.Errorf("got  %+v\nwant %+v", o, want)
	}
	for _, question := range []string{"Project directory", "Go module path", "Database", "PostgreSQL with GORM", "First module", "HTTP port", "git repository", "Create the project?"} {
		if !strings.Contains(out.String(), question) {
			t.Errorf("the wizard did not ask %q:\n%s", question, out)
		}
	}
	if !strings.Contains(out.String(), "not empty") || !strings.Contains(out.String(), "between 1 and 65535") {
		t.Errorf("invalid answers must be explained:\n%s", out)
	}

	// Empty answers keep what the flags suggested.
	e, _ = wizardEnv(dir, "", "", "", "", "", "", "")
	o = newOptions{Dir: "api", Module: "example.com/api", FirstModule: "users", Port: 7000, DB: dbGorm, Git: true}
	if err := wizard(&o, e); err != nil {
		t.Fatal(err)
	}
	if o != (newOptions{Dir: "api", Module: "example.com/api", FirstModule: "users", Port: 7000, DB: dbGorm, Git: true}) {
		t.Errorf("suggestions were not kept: %+v", o)
	}

	// Declining the last question creates nothing.
	e, _ = wizardEnv(dir, "shop", "", "", "", "", "", "n")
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
	e, out := wizardEnv(dir, "blank", "example.com/blank", "", "-", "", "8123", "n", "y")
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

func TestNewWithADatabase(t *testing.T) {
	for db, want := range map[string]struct{ main, repository, test []string }{
		dbPgx: {
			main:       []string{"db := data.New(cfg.Database)", "app.Use(db)", "hello.New(db),"},
			repository: []string{`"github.com/jackc/pgx/v5"`, "r.db.Conn(ctx)", "FROM hello"},
			test:       []string{"data.New(datatest.Config(t))", "hello.New(db)"},
		},
		dbGorm: {
			main:       []string{"db := data.New(cfg.Database)", "orm := gormdb.New(db)", "app.Use(orm)", "hello.New(orm),"},
			repository: []string{`"gorm.io/gorm"`, "r.orm.Conn(ctx)", `return "hello"`},
			test:       []string{"gormdb.New(db)", "hello.New(orm)"},
		},
	} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			if err := run(ctx, []string{"new", "my-shop", "--db", db, "--db-port", "5544", "--no-tidy", "--git=false"}, e); err != nil {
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
			contains("main.go", want.main)
			contains("config.go", []string{"Database data.Config"})
			contains("internal/hello/repository.go", want.repository)
			contains("internal/hello/handler_test.go", want.test)
			contains("internal/hello/module.go", []string{"//go:embed migrations/*.sql", "func (m *Module) Migrations() fs.FS"})
			contains("internal/hello/migrations/00001_create_hello.sql", []string{"-- +goose Up", "CREATE TABLE hello", "-- +goose Down"})
			// The application name is not a valid identifier; the database name is.
			contains(".env", []string{"DATABASE__PORT=5544", "DATABASE__NAME=my_shop", "DATABASE__USER=my_shop"})
			contains("compose.yaml", []string{"image: postgres:18", "${DATABASE__PORT:-5544}:5432", "POSTGRES_DB: ${DATABASE__NAME:-my_shop}"})
			contains("README.md", []string{"docker compose up -d", "GOSEI_TEST_DATABASE_URL", "gosei migrate status"})
			contains("AGENTS.md", []string{"docker compose up -d", "migrations/", "Never edit a migration", constructorArg(db) + ".Conn(ctx)", constructorArg(db) + ".Tx(ctx"})
			if !strings.Contains(out.String(), "docker compose up -d") {
				t.Errorf("the summary must mention the database:\n%s", out)
			}

			// A module added later uses the storage of the project.
			project, _ := testEnv(root)
			if err := run(ctx, []string{"gen", "module", "orders"}, project); err != nil {
				t.Fatal(err)
			}
			contains("internal/orders/repository.go", want.repository[:2])
			contains("internal/orders/migrations/00001_create_orders.sql", []string{"CREATE TABLE orders"})
			contains("main.go", []string{"orders.New(" + constructorArg(db) + "),"})

			// …unless told otherwise.
			if err := run(ctx, []string{"gen", "module", "cache", "--db", "none"}, project); err != nil {
				t.Fatal(err)
			}
			contains("internal/cache/repository.go", []string{"keeps the module's data in memory"})
			contains("main.go", []string{"cache.New(),"})
			if _, err := os.Stat(filepath.Join(root, "internal", "cache", "migrations")); err == nil {
				t.Error("a module without a database has no migrations")
			}
		})
	}

	// Without a database there is nothing about one.
	dir := t.TempDir()
	e, _ := testEnv(dir)
	if err := run(context.Background(), []string{"new", "plain", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"compose.yaml", "internal/hello/migrations"} {
		if _, err := os.Stat(filepath.Join(dir, "plain", file)); err == nil {
			t.Errorf("%s must not exist in a project without a database", file)
		}
	}
	for _, file := range []string{"main.go", "config.go", ".env", "README.md", "internal/hello/module.go"} {
		content := read(t, filepath.Join(dir, "plain", file))
		if strings.Contains(strings.ToLower(content), "database") || strings.Contains(content, "gosei/data") {
			t.Errorf("%s mentions a database:\n%s", file, content)
		}
	}

	// A module with a database cannot be registered where main.go has none.
	project, out := testEnv(filepath.Join(dir, "plain"))
	if err := run(context.Background(), []string{"gen", "module", "orders", "--db", "pgx"}, project); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `declares no "db" variable`) || !strings.Contains(out.String(), "app.Use(orders.New(db))") {
		t.Errorf("the user must be told what to add by hand:\n%s", out)
	}
	if err := run(context.Background(), []string{"new", "bad", "--db", "mysql", "--no-tidy"}, e); err == nil || !strings.Contains(err.Error(), "want none, pgx or gorm") {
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
			if err := run(ctx, []string{"new", "shop", "--db", db, "--module", "example.com/acme/shop", "--local", repo, "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			project, _ := testEnv(filepath.Join(dir, "shop"))
			if err := run(ctx, []string{"gen", "module", "orders"}, project); err != nil {
				t.Fatal(err)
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
			goCmd("mod", "tidy") // the second module added imports
			goCmd("vet", "./...")
			if unformatted := strings.TrimSpace(goCmd("fmt", "./...")); unformatted != "" {
				t.Errorf("generated files are not gofmt-ed: %s", unformatted)
			}
			// -v shows whether the tests ran or were skipped for lack of a database.
			if result := goCmd("test", "-count=1", "-v", "./..."); strings.Contains(result, "SKIP") || strings.Count(result, "--- PASS") < 4 {
				t.Errorf("the tests of the generated project did not all run:\n%s", result)
			}
		})
	}
}

func TestFrameworkPins(t *testing.T) {
	const core, web, data, gorm = "github.com/ifzenelse-team/gosei", "github.com/ifzenelse-team/gosei/web",
		"github.com/ifzenelse-team/gosei/data", "github.com/ifzenelse-team/gosei/data/gormdb"
	for _, tc := range []struct {
		version, db string
		want        []string
	}{
		{"v0.1.0", dbNone, []string{core + "@v0.1.0", web + "@v0.1.0"}},
		{"v1.2.3", dbPgx, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3"}},
		{"v1.2.3", dbGorm, []string{core + "@v1.2.3", web + "@v1.2.3", data + "@v1.2.3", gorm + "@v1.2.3"}},
		// Development builds and pseudo-versions pin nothing.
		{"(devel)", dbPgx, nil},
		{"v0.0.0-20261202012044-6ac6591b07aa", dbNone, nil},
		{"v0.2.0-rc.1", dbNone, nil},
		{"", dbNone, nil},
	} {
		got := frameworkPins(tc.version, tc.db)
		if strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("frameworkPins(%q, %q) = %v, want %v", tc.version, tc.db, got, tc.want)
		}
	}
}
