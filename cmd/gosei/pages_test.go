package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewWithServerRenderedPages(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	e, out := r.env(dir)
	if err := run(ctx, []string{"new", "shop", "--frontend", "templates", "--db", "pgx", "--first-module", "orders", "--resource", "--port", "9400", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")

	// The shell of the site.
	has(t, root, "internal/site/site.go", "//go:embed static", "view.New(cfg, templates.Files(), view.WithStatic(static))", `"shop/templates"`,
		`r.Fiber().Get("/", m.home)`, "func Views(cfg view.Config) *view.Engine")
	has(t, root, "templates/templates.go", "package templates", "//go:embed *", "func Files() fs.FS")
	has(t, root, "templates/layout.html", `{{asset "htmx.min.js"}}`, `{{block "content" .}}`, "{{range nav}}", "{{liveReload}}")
	home := has(t, root, "templates/home.html", "<h1>{{appName}}</h1>", "<code>templates/home.html</code>")
	for _, demo := range []string{"logo", "Try it", `hx-get="/status"`, "{{range nav}}", "connected"} {
		if strings.Contains(home, demo) {
			t.Errorf("the start page has %q:\n%s", demo, home)
		}
	}
	has(t, root, "templates/error.html", "{{.Status}}", "{{.Detail}}", "{{with .Errors}}")
	if exists(filepath.Join(root, "internal/site/templates")) {
		t.Error("the templates of the shell are in templates/, not in internal/site")
	}
	for _, file := range []string{"internal/site/static/htmx.min.js", "internal/site/static/app.css", "internal/site/static/gosei.svg", "internal/site/static/favicon.svg"} {
		if info, err := os.Stat(filepath.Join(root, file)); err != nil || info.Size() == 0 {
			t.Errorf("%s: %v", file, err)
		}
	}

	// The handlers of the pages of the module, next to its API; their
	// templates in its directory of templates/.
	if module := has(t, root, "internal/orders/module.go", "func (m *Module) Nav() []view.Link",
		`r.Fiber().Get("/orders", m.handler.page)`, `r.Fiber().Post("/orders", m.handler.submit)`,
		`huma.Get(api, "", m.handler.list,`); strings.Contains(module, "embed") || strings.Contains(module, "Templates()") { // the API is still there
		t.Errorf("a module of the layout of one directory of templates embeds none:\n%s", module)
	}
	has(t, root, "migrations/00001_create_orders.sql", "CREATE TABLE orders")
	has(t, root, "internal/orders/pages.go", `view.Fragment(c, "orders/index", "panel")`, "view.Submit(c, func(in *createInput)", "web.Bind(c, &in)", "h.service.create")
	if exists(filepath.Join(root, "internal/orders/templates")) {
		t.Error("the page of the module is in templates/orders/")
	}
	page := has(t, root, "templates/orders/index.html", `{{define "panel"}}`, `hx-post="/orders"`, `method="post" action="/orders"`, `hx-target="#orders-panel"`,
		`{{.Form.Value "name"}}`, `{{range .Form.Errors "name"}}`, `{{link "page" .}}`)
	if strings.Contains(page, "Try it") || strings.Contains(page, "<%") {
		t.Errorf("the page of a module:\n%s", page)
	}
	has(t, root, "internal/orders/pages_test.go", "site.Views(view.Config{})", "web.WithViews(engine)")
	has(t, root, "internal/orders/handler_test.go", "datatest.DB(t, migrations.Files())", `"shop/migrations"`)
	has(t, root, "templates/layout.html", "{{range nav}}", `<meta name="htmx-config"`, `"409|422"`)

	// The wiring.
	main := has(t, root, "main.go", `"shop/internal/site"`,
		"pages := site.Views(cfg.View)", "app.Use(pages)", "site.New(),", "orders.New(db),", "web.WithViews(pages),")
	if strings.Contains(main, "WithFrontend") {
		t.Errorf("server-rendered pages are not a single-page frontend:\n%s", main)
	}
	has(t, root, "config.go", "view.Config")
	has(t, root, ".env", "VIEW__LIVE_RELOAD=true")
	has(t, root, "README.md", "Go templates + htmx", "the site, and the API")
	has(t, root, "AGENTS.md", "`pages.md`", "internal/site", "templates/       the pages", "**Forms carry no token**")
	has(t, root, "main_test.go", `c.Get("/").RequireStatus(http.StatusOK)`)

	// No Node.js anywhere.
	for _, file := range []string{"frontend", "internal/frontend"} {
		if _, err := os.Stat(filepath.Join(root, file)); err == nil {
			t.Errorf("%s must not exist with server-rendered pages", file)
		}
	}
	if ignore := read(t, filepath.Join(root, ".gitignore")); strings.Contains(ignore, "node_modules") {
		t.Errorf(".gitignore:\n%s", ignore)
	}
	r.ran(t, "[shop] go mod tidy")
	for _, want := range []string{"Site           http://127.0.0.1:9400  (Go templates + htmx", "start PostgreSQL, run the site; restart on changes"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// A module added later has pages too.
	project, _ := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "notes", "--db", "none"}, project); err != nil {
		t.Fatal(err)
	}
	has(t, root, "templates/notes/index.html", `hx-post="/notes"`)
	has(t, root, "internal/notes/pages.go", `"notes/index"`)
	has(t, root, "main.go", "notes.New(),")

	// --no-page leaves the pages out on the server too.
	if err := run(ctx, []string{"gen", "module", "--resource", "audits", "--no-page", "--db", "none"}, project); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"internal/audits/pages.go", "internal/audits/pages_test.go", "internal/audits/templates", "templates/audits"} {
		if exists(filepath.Join(root, file)) {
			t.Errorf("--no-page wrote %s", file)
		}
	}
	if module := read(t, filepath.Join(root, "internal/audits/module.go")); strings.Contains(module, "Templates()") || strings.Contains(module, "m.handler.page") {
		t.Errorf("module.go of --no-page:\n%s", module)
	}

	// A first module is bare unless --resource: no storage, no pages.
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "bare", "--frontend", "templates", "--db", "pgx", "--first-module", "issues", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	has(t, dir, "bare/internal/issues/module.go", "func New() *Module")
	has(t, dir, "bare/main.go", "issues.New(),")
	for _, file := range []string{"bare/internal/issues/templates", "bare/templates/issues", "bare/internal/issues/repository.go", "bare/internal/issues/module_test.go", "bare/migrations/00001_create_issues.sql"} {
		if exists(filepath.Join(dir, file)) {
			t.Errorf("a bare first module has %s", file)
		}
	}

	// A project without pages gets none in its modules.
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "api", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"internal/site", "internal/hello/pages.go", "internal/hello/pages_test.go", "internal/hello/templates"} {
		if _, err := os.Stat(filepath.Join(dir, "api", file)); err == nil {
			t.Errorf("%s must not exist in a project without pages", file)
		}
	}
	if module := read(t, filepath.Join(dir, "api", "internal/hello/module.go")); strings.Contains(module, "view") || strings.Contains(module, "embed") {
		t.Errorf("module.go of a project without pages and a database:\n%s", module)
	}
}

func TestAddServerRenderedPages(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "frontend", "templates"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	has(t, root, "internal/site/site.go", "templates.Files()")
	has(t, root, "templates/templates.go", "func Files() fs.FS")
	has(t, root, "templates/layout.html", "{{range nav}}")
	has(t, root, "internal/site/static/htmx.min.js")
	has(t, root, "main.go", `"example.com/acme/shop/internal/site"`,
		"pages := site.Views(cfg.View)", "app.Use(pages)", "app.Use(site.New())",
		`web.New(cfg.Web, web.WithVersion("0.1.0"), web.WithViews(pages))`)
	has(t, root, "config.go", "view.Config")
	for _, file := range []string{".env", ".env.example"} {
		if env := has(t, root, file, "VIEW__LIVE_RELOAD=true"); strings.Count(env, "VIEW__LIVE_RELOAD") != 1 {
			t.Errorf("%s: the setting must be added once:\n%s", file, env)
		}
	}
	has(t, root, "AGENTS.md", "`pages.md`", "**Forms carry no token**")
	r.ran(t)
	for _, want := range []string{"✔ Wrote the site", "✔ Wired it into main.go and config.go", "Without pages  hello — existing modules are not rewritten", "creates them with pages"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// The project now has a frontend, of this kind; modules created from
	// now on have pages.
	if got := projectFrontend(root); got != feTemplates {
		t.Errorf("projectFrontend = %q", got)
	}
	if err := run(ctx, []string{"add", "frontend", "react"}, e); err == nil || !strings.Contains(err.Error(), "already has a frontend (Go templates + htmx") {
		t.Errorf("got %v", err)
	}
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
		t.Fatal(err)
	}
	has(t, root, "internal/orders/pages.go", `"orders/index"`)
	has(t, root, "templates/orders/index.html", `hx-post="/orders"`)
	if exists(filepath.Join(root, "internal/hello/pages.go")) {
		t.Error("an existing module must not be rewritten")
	}

	// A main.go the command does not recognise is left alone, with both files.
	root, r = plainProject(t)
	main := read(t, filepath.Join(root, "main.go"))
	taken := strings.Replace(main, "app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))", "app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))\n\tpages := 1\n\t_ = pages", 1)
	write(t, filepath.Join(root, "main.go"), taken)
	config := read(t, filepath.Join(root, "config.go"))
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "frontend", "templates"}, e); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(root, "main.go")) != taken || read(t, filepath.Join(root, "config.go")) != config {
		t.Error("both files must be left untouched")
	}
	if !strings.Contains(out.String(), `already declares a variable named "pages"`) || !strings.Contains(out.String(), "web.WithViews(pages)") {
		t.Errorf("got:\n%s", out)
	}
}

func TestTemplatesAndStaticFilesRestartTheApplication(t *testing.T) {
	for name, want := range map[string]bool{
		"layout.html":   true,
		"app.css":       true,
		"htmx.min.js":   true,
		"logo.svg":      true,
		"00002_add.sql": true,
		"notes.md":      false,
		"photo.png":     false,
	} {
		if got := watched(name); got != want {
			t.Errorf("watched(%q) = %v", name, got)
		}
	}
	// The sources of a single-page frontend are its dev server's business.
	if !skippedDir("frontend") || skippedDir("internal") || skippedDir("templates") || skippedDir("static") {
		t.Error("skippedDir")
	}
}

// TestServerRenderedProjectPassesItsTests creates projects with pages — with
// each kind of storage — and runs their own tests, which render real pages
// through a real server.
func TestServerRenderedProjectPassesItsTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{dbNone, dbPgx, dbGorm} {
		t.Run("db="+db, func(t *testing.T) {
			if db != dbNone && os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
				t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
			}
			t.Parallel()
			dir := t.TempDir()
			ctx := context.Background()
			e, out := testEnv(dir)
			if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--frontend", "templates", "--db", db, "--module", "example.com/acme/shop", "--local", repo, "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			project, _ := testEnv(filepath.Join(dir, "shop"))
			if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, project); err != nil {
				t.Fatal(err)
			}
			tool := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("go", args...)
				cmd.Dir = filepath.Join(dir, "shop")
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
				}
				return string(output)
			}
			// The error page of the site: a way back after a refused form.
			write(t, filepath.Join(dir, "shop", "errorpage_test.go"), `package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestTheErrorPage(t *testing.T) {
	c := run(t).With("Accept", "text/html")
	page := string(c.Get("/nowhere").RequireStatus(http.StatusNotFound).Body)
	if !strings.Contains(page, "Back to the start page") || strings.Contains(page, "Back to the page") {
		t.Errorf("404:\n%s", page)
	}
}
`)
			tool("mod", "tidy")
			tool("vet", "./...")
			if unformatted := strings.TrimSpace(tool("fmt", "./...")); unformatted != "" {
				t.Errorf("generated files are not gofmt-ed: %s", unformatted)
			}
			// The tests of the pages of both modules must have run.
			result := tool("test", "-count=1", "-v", "./...")
			if strings.Contains(result, "SKIP") || strings.Count(result, "--- PASS: TestPage") < 4 || !strings.Contains(result, "--- PASS: TestArchitecture") || !strings.Contains(result, "--- PASS: TestTheErrorPage") {
				t.Errorf("the page tests of the generated project did not all run:\n%s", result)
			}
		})
	}
}

// earlierSite is internal/site/site.go as gosei v0.8.0 and before wrote it:
// the shell's templates and static files in the site, embedded together.
const earlierSite = `// Package site is the shell of the site.
package site

import (
	"embed"
	"io/fs"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
)

//go:embed templates static
var files embed.FS

// Files returns the templates and the static files of the shell.
func Files() fs.FS { return files }

// Views is the view engine of the site.
func Views(cfg view.Config) *view.Engine {
	return view.New(cfg, files)
}

// Module serves the start page.
type Module struct{}

// New creates the module.
func New() *Module { return &Module{} }

// Name implements gosei.Module.
func (m *Module) Name() string { return "site" }

// Routes implements web.RouteProvider.
func (m *Module) Routes(r *web.Router) {
	r.Fiber().Get("/", m.home)
}

func (m *Module) home(c fiber.Ctx) error {
	return c.Render("home", nil)
}
`

// TestPagesOfTheEarlierLayout: a site generated before the templates went
// to one directory — the shell's in internal/site/templates, each
// module's in its own templates/ — keeps that layout: a new module embeds
// its page, the pages of the accounts go next to the shell's, and the
// documents describe what the project has.
func TestPagesOfTheEarlierLayout(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	e, out := r.env(dir)
	if err := run(ctx, []string{"new", "shop", "--frontend", "templates", "--db", "pgx", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	// The layout of v0.8.0.
	for _, name := range []string{"layout.html", "home.html", "error.html"} {
		write(t, filepath.Join(root, "internal/site/templates", name), read(t, filepath.Join(root, "templates", name)))
	}
	if err := os.RemoveAll(filepath.Join(root, "templates")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "internal/site/site.go"), earlierSite)
	if rootTemplates(root) {
		t.Fatal("the earlier layout is not recognised")
	}

	project, out := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "notes"}, project); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/notes/templates/index.html", `hx-post="/notes"`)
	has(t, root, "internal/notes/module.go", "//go:embed templates/*.html", "func (m *Module) Templates() fs.FS { return templates }")
	has(t, root, "internal/notes/pages_test.go", "site.Views(view.Config{})")
	if exists(filepath.Join(root, "templates")) {
		t.Error("a module of the earlier layout wrote templates/ at the root")
	}

	// A site generated before site.Views: the page tests build the engine
	// as main.go there does.
	site := read(t, filepath.Join(root, "internal/site/site.go"))
	write(t, filepath.Join(root, "internal/site/site.go"), strings.Replace(site, "func Views(", "func views(", 1))
	if err := run(ctx, []string{"gen", "module", "--resource", "tags", "--db", "none"}, project); err != nil {
		t.Fatal(err)
	}
	has(t, root, "internal/tags/pages_test.go", "view.New(view.Config{}, site.Files())")
	write(t, filepath.Join(root, "internal/site/site.go"), site)

	// The pages of the accounts go next to the shell's.
	project, out = r.env(root)
	if err := run(ctx, []string{"add", "auth", "session"}, project); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/site/templates/sign-in.html", `action="/sign-in"`)
	if exists(filepath.Join(root, "templates")) {
		t.Error("add auth session wrote templates/ at the root of a site of the earlier layout")
	}
	agents := has(t, root, "AGENTS.md", "internal/site    the shell of the site: templates/ (layout, home, error), static/", "  templates/       its pages")
	if strings.Contains(agents, "templates/       the pages") || strings.Contains(agents, "renders only its own pages") {
		t.Errorf("AGENTS.md describes a layout the project does not have:\n%s", agents)
	}
}
