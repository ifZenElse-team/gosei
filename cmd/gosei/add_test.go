package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// plainProject creates a project without a database and a frontend, with
// the outside tools recorded instead of run.
func plainProject(t *testing.T, extra ...string) (root string, r *recorder) {
	t.Helper()
	dir := t.TempDir()
	r = &recorder{}
	e, out := r.env(dir)
	args := append([]string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--port", "9200"}, extra...)
	if err := run(context.Background(), args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.calls = nil
	return filepath.Join(dir, "shop"), r
}

func has(t *testing.T, root, file string, wants ...string) string {
	t.Helper()
	content := read(t, filepath.Join(root, file))
	for _, w := range wants {
		if !strings.Contains(content, w) {
			t.Errorf("%s lacks %q:\n%s", file, w, content)
		}
	}
	return content
}

func TestAddOffersWhatTheProjectLacks(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)

	// Without a terminal: say what there is, and how to ask for the rest.
	e, out := r.env(root)
	err := run(ctx, []string{"add"}, e)
	if err == nil || !strings.Contains(err.Error(), `"gosei add frontend react|vue|svelte|astro|templates" or "gosei add db pgx|gorm" or "gosei add auth gateway|session"`) {
		t.Fatalf("got %v", err)
	}
	for _, want := range []string{"add to shop", "· Database       none", "· Frontend       none"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	r.ran(t)

	// In a terminal, with both missing: what, then which.
	e, out = r.env(root)
	e.interactive, e.accessible = true, true
	e.stdin = &lines{rest: []string{"2", "1"}} // a database; pgx
	if err := run(ctx, []string{"add", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"What to add?", "A frontend — React, Vue, Svelte, Astro or Go templates", "A database — PostgreSQL", "PostgreSQL with pgx", "✔ The database is added"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	has(t, root, "main.go", "db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))")

	// Now the frontend and authentication are missing.
	e, out = r.env(root)
	e.interactive, e.accessible = true, true
	e.stdin = &lines{rest: []string{"1", "3", "1"}} // a frontend; Svelte, flat
	if err := run(ctx, []string{"add", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "Authentication — gateway headers or own accounts") || strings.Contains(out.String(), "A database — PostgreSQL") || !strings.Contains(out.String(), "· Database       PostgreSQL · pgx") || !strings.Contains(out.String(), "✔ Frontend       Svelte") ||
		!strings.Contains(out.String(), "Frontend layout") || !strings.Contains(out.String(), "✔ Layout         Flat") {
		t.Errorf("got:\n%s", out)
	}
	has(t, root, "frontend/package.json", "svelte")

	// Only authentication is missing: the first question is not asked, and
	// own accounts are offered, as there is a database.
	e, out = r.env(root)
	e.interactive, e.accessible = true, true
	e.stdin = &lines{rest: []string{"1"}} // gateway headers
	if err := run(ctx, []string{"add", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out.String(), "What to add?") || !strings.Contains(out.String(), "2. Own accounts · sessions") || !strings.Contains(out.String(), "✔ Authentication Gateway headers") {
		t.Errorf("got:\n%s", out)
	}

	// Nothing left.
	e, out = r.env(root)
	if err := run(ctx, []string{"add"}, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "there is nothing to add") || !strings.Contains(out.String(), "· Frontend       Svelte") || !strings.Contains(out.String(), "· Authentication Gateway headers") {
		t.Errorf("got:\n%s", out)
	}

	// Asking again for what is there changes nothing and says why.
	before := read(t, filepath.Join(root, "main.go"))
	for args, want := range map[string]string{
		"add frontend react": "already has a frontend (Svelte, in frontend/)",
		"add db gorm":        "already has a database (PostgreSQL · pgx)",
		"add cache":          `cannot add "cache": want frontend, db, auth, grpc, broker or docker`,
		"add auth session":   "already signs users in (Gateway headers)",
	} {
		e, _ = r.env(root)
		if err := run(ctx, strings.Fields(args), e); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", args, err)
		}
	}
	if read(t, filepath.Join(root, "main.go")) != before {
		t.Error("main.go changed")
	}
}

func TestAddFrontend(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "frontend", "react"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	has(t, root, "frontend/package.json", `"name": "shop-frontend"`, "@vitejs/plugin-react")
	has(t, root, "frontend/vite.config.ts", "'9200'") // the port of the project
	has(t, root, "internal/frontend/embed.go", "//go:embed all:dist")
	if _, err := os.Stat(filepath.Join(root, "internal/frontend/dist/.gitkeep")); err != nil {
		t.Error(err)
	}
	has(t, root, "main.go", `"example.com/acme/shop/internal/frontend"`, `web.New(cfg.Web, web.WithVersion("0.1.0"), web.WithFrontend(frontend.Dist()))`)
	ignore := has(t, root, ".gitignore", "node_modules/", "!/internal/frontend/dist/.gitkeep")
	if strings.Count(ignore, "# Editors and OS") != 1 {
		t.Errorf("only the frontend section is appended to .gitignore:\n%s", ignore)
	}
	// The module the project has gets its API and its page; the start
	// page says whether the backend answers, and nothing of a database the
	// project does not have.
	page := has(t, root, "frontend/src/pages/HomePage.tsx", "readiness()", "<h1>shop</h1>")
	has(t, root, "frontend/src/pages/HelloPage.tsx", "helloQueries.page")
	has(t, root, "frontend/src/routes.ts", "path: '/hello'")
	if strings.Contains(page, "Database") {
		t.Errorf("a project without a database:\n%s", page)
	}
	// The documents the generator wrote are regenerated for the new shape.
	has(t, root, "README.md", "the frontend", "gosei build")
	has(t, root, "AGENTS.md", "frontend/src/api/", "schema.d.ts", "gosei gen api", "npm run check")

	r.ran(t, "[frontend] npm install")
	for _, want := range []string{"✔ Wrote the frontend", "✔ Wired it into main.go", "✔ Updated README.md and AGENTS.md", "✔ Installed frontend dependencies", "the API of hello in the frontend, and its page"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// A variant is required without a terminal, and must be a known one.
	root, r = plainProject(t)
	e, _ = r.env(root)
	if err := run(ctx, []string{"add", "frontend"}, e); err == nil || !strings.Contains(err.Error(), "gosei add frontend react|vue|svelte|astro|templates") {
		t.Errorf("got %v", err)
	}
	if err := run(ctx, []string{"add", "frontend", "angular"}, e); err == nil || !strings.Contains(err.Error(), "want react, vue, svelte, astro, templates") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "frontend")); err == nil {
		t.Error("nothing must be written for a refused request")
	}
}

func TestAddAstroFrontend(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)
	before := read(t, filepath.Join(root, "README.md"))
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "frontend", "astro"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	has(t, root, "frontend/package.json", `"name": "shop-frontend"`, `"astro":`, `"check": "astro check"`)
	has(t, root, "frontend/astro.config.mjs", "'9200'", "outDir: '../internal/frontend/dist'") // the port of the project
	if _, err := os.Stat(filepath.Join(root, "frontend/vite.config.ts")); err == nil {
		t.Error("an Astro frontend has no vite.config.ts")
	}
	has(t, root, "internal/frontend/embed.go", "//go:embed all:dist")
	if _, err := os.Stat(filepath.Join(root, "internal/frontend/dist/.gitkeep")); err != nil {
		t.Error(err)
	}
	has(t, root, "main.go", `"example.com/acme/shop/internal/frontend"`, "web.WithFrontend(frontend.Dist())")
	has(t, root, ".gitignore", "node_modules/", "!/internal/frontend/dist/.gitkeep")
	// The module the project has gets its calls; the start page says
	// whether the backend answers.
	has(t, root, "frontend/src/api/hello.ts", "createHello")
	page := has(t, root, "frontend/src/pages/index.astro", "readiness()")
	if strings.Contains(page, "Database") {
		t.Errorf("a project without a database:\n%s", page)
	}
	// The documents are regenerated for an Astro project.
	if readme := has(t, root, "README.md", "http://localhost:4321", "gosei build"); readme == before || strings.Contains(readme, "5173") {
		t.Errorf("README.md:\n%s", readme)
	}
	has(t, root, "AGENTS.md", "http://localhost:4321", "npm run check")

	r.ran(t, "[frontend] npm install")
	for _, want := range []string{"✔ Wrote the frontend", "✔ Wired it into main.go", "✔ Updated README.md and AGENTS.md", "Frontend       http://localhost:4321  (Astro, in frontend/)", "the API of hello in the frontend"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// From now on the project is known to have it.
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "frontend", "react"}, e); err == nil || !strings.Contains(err.Error(), "already has a frontend (Astro, in frontend/)") {
		t.Errorf("got %v\n%s", err, out)
	}
}

func TestProjectFrontendIsReadFromPackageJSON(t *testing.T) {
	for want, pkg := range map[string]string{
		feReact:  `{"dependencies": {"react": "^19", "react-dom": "^19"}, "devDependencies": {"@vitejs/plugin-react": "^6"}}`,
		feVue:    `{"dependencies": {"vue": "^3"}, "devDependencies": {"@vitejs/plugin-vue": "^6", "vue-tsc": "^3"}}`,
		feSvelte: `{"devDependencies": {"svelte": "^5", "@sveltejs/vite-plugin-svelte": "^7"}}`,
		feAstro:  `{"dependencies": {"@astrojs/check": "^0.9", "astro": "^7", "typescript": "^6"}}`,
		// An Astro site with components of another framework is an Astro site.
		feAstro + " with React": `{"dependencies": {"@astrojs/react": "^5", "astro": "^7", "react": "^19"}}`,
		"other":                 `{"dependencies": {"solid-js": "^1"}}`,
	} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "frontend", "package.json"), pkg)
		if got := projectFrontend(dir); got != strings.Fields(want)[0] {
			t.Errorf("%s: projectFrontend = %q", pkg, got)
		}
	}
	if got := projectFrontend(t.TempDir()); got != feNone {
		t.Errorf("no frontend/: projectFrontend = %q", got)
	}
}

func TestAddLeavesReworkedFilesAlone(t *testing.T) {
	ctx := context.Background()

	// main.go without the call to extend, a README somebody rewrote, and a
	// module whose API is not the generated one any more.
	root, r := plainProject(t)
	main := read(t, filepath.Join(root, "main.go"))
	reworked := strings.Replace(main, `app.Use(web.New(cfg.Web, web.WithVersion("0.1.0")))`, "app.Use(newServer(cfg))", 1)
	if reworked == main {
		t.Fatal("the template changed; update the test")
	}
	write(t, filepath.Join(root, "main.go"), reworked)
	write(t, filepath.Join(root, "README.md"), "# Our shop\n")
	write(t, filepath.Join(root, "internal/hello/dto.go"), "package hello\n")

	e, out := r.env(root)
	if err := run(ctx, []string{"add", "frontend", "vue", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(t, filepath.Join(root, "main.go")) != reworked {
		t.Error("a main.go the command does not recognise must be left untouched")
	}
	if read(t, filepath.Join(root, "README.md")) != "# Our shop\n" {
		t.Error("an edited README must be left untouched")
	}
	for _, want := range []string{
		"! main.go was not changed (no call of web.New). Add by hand:",
		`import "example.com/acme/shop/internal/frontend"`,
		"web.New(cfg.Web, web.WithFrontend(frontend.Dist()))",
		"– README.md · edited by hand, left as it is",
		"✔ Updated AGENTS.md",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// The frontend itself is written all the same, without the module.
	has(t, root, "frontend/src/pages/HomePage.vue", "readiness()")
	if exists(filepath.Join(root, "frontend/src/api/hello.ts")) || strings.Contains(out.String(), "the API of hello") {
		t.Errorf("a module whose API is not the generated one is left out of the frontend:\n%s", out)
	}

	// For the database: a variable named db already taken.
	root, r = plainProject(t)
	main = read(t, filepath.Join(root, "main.go"))
	taken := strings.Replace(main, "app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))", "app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))\n\tdb := 1\n\t_ = db", 1)
	write(t, filepath.Join(root, "main.go"), taken)
	config := read(t, filepath.Join(root, "config.go"))
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "db", "gorm", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(t, filepath.Join(root, "main.go")) != taken || read(t, filepath.Join(root, "config.go")) != config {
		t.Error("both files must be left untouched when one cannot be changed")
	}
	for _, want := range []string{`already declares a variable named "db"`, "Database data.Config", `"example.com/acme/shop/migrations"`, "db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))", "orm := gormdb.New(db)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// The settings are still written: they do not depend on the Go files.
	has(t, root, ".env", "DATABASE__NAME=shop")
}

func TestAddDatabase(t *testing.T) {
	ctx := context.Background()
	for variant, want := range map[string]struct{ main, moduleArg string }{
		dbPgx:  {"db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))\n\tapp.Use(db)\n", "orders.New(db),"},
		dbGorm: {"orm := gormdb.New(db)\n\tapp.Use(orm)\n", "orders.New(orm),"},
	} {
		t.Run(variant, func(t *testing.T) {
			root, r := plainProject(t)
			write(t, filepath.Join(root, ".env.local"), "WEB__PORT=9300\n") // somebody's own settings
			e, out := r.env(root)
			if err := run(ctx, []string{"add", "db", variant, "--db-port", "5599"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}

			main := has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/data"`, `"example.com/acme/shop/migrations"`, "db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))", want.main)
			if strings.Index(main, "db := data.New") > strings.Index(main, "hello.New()") {
				t.Errorf("the database must be registered ahead of the modules:\n%s", main)
			}
			has(t, root, "config.go", `"github.com/ifzenelse-team/gosei/data"`, "Database data.Config")
			for _, file := range []string{".env", ".env.example"} {
				env := has(t, root, file, "APP__NAME=shop", "DATABASE__PORT=5599", "DATABASE__NAME=shop", "DATABASE__MIGRATE=true")
				if strings.Count(env, "DATABASE__HOST") != 1 {
					t.Errorf("%s: the section must be added once:\n%s", file, env)
				}
			}
			if read(t, filepath.Join(root, ".env.local")) != "WEB__PORT=9300\n" {
				t.Error(".env.local is the user's and must not be touched")
			}
			has(t, root, "compose.yaml", "image: postgres:18", "${DATABASE__PORT:-5599}:5432")
			has(t, root, "README.md", "PostgreSQL", "GOSEI_TEST_DATABASE_URL")
			has(t, root, "AGENTS.md", "migrations/      the SQL migrations of the whole project", "gosei gen migration <name>", "gosei db psql")
			// The application of the tests of main_test.go gets a database of
			// its own.
			has(t, root, "main_test.go", `"github.com/ifzenelse-team/gosei/data/datatest"`, "\tcfg.Database = datatest.Config(t)\n\tassemble(app, cfg)")
			has(t, root, "README.md", "gosei gen migration")
			has(t, root, "migrations/migrations.go", "package migrations", "//go:embed *", "func Files() fs.FS")
			has(t, root, ".env", "DATABASE__DEVELOPMENT=true")
			has(t, root, ".env.example", "DATABASE__DEVELOPMENT=true")

			r.ran(t, "go mod tidy")
			for _, w := range []string{"✔ Wrote compose.yaml and the settings in .env", "✔ Wired it into main.go and config.go", "✔ Resolved dependencies", "✔ Wrote migrations/, the migrations of the project", "✔ Updated README.md and AGENTS.md", "In memory      hello — existing modules are not rewritten", "its constructor then takes " + constructorArg(variant)} {
				if !strings.Contains(out.String(), w) {
					t.Errorf("the output lacks %q:\n%s", w, out)
				}
			}

			// The existing module is not rewritten; a new one uses the database.
			has(t, root, "internal/hello/repository.go", "keeps the module's data in memory")
			has(t, root, "main.go", "hello.New(),")
			e, _ = r.env(root)
			if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
				t.Fatal(err)
			}
			has(t, root, "main.go", want.moduleArg)
			// Its migration goes to the directory of the project.
			has(t, root, "migrations/00001_create_orders.sql", "CREATE TABLE orders")
			if exists(filepath.Join(root, "internal", "orders", "migrations")) {
				t.Error("after add db the modules carry no migrations of their own")
			}
			has(t, root, "internal/orders/handler_test.go", "datatest.DB(t, migrations.Files())")
		})
	}

	root, r := plainProject(t)
	e, _ := r.env(root)
	if err := run(ctx, []string{"add", "db", "pgx", "--db-port", "0"}, e); err == nil || !strings.Contains(err.Error(), "--db-port") {
		t.Errorf("got %v", err)
	}
	if err := run(ctx, []string{"add", "db", "mysql"}, e); err == nil || !strings.Contains(err.Error(), "want pgx, gorm") {
		t.Errorf("got %v", err)
	}
	e, _ = r.env(t.TempDir())
	if err := run(ctx, []string{"add"}, e); err == nil || !strings.Contains(err.Error(), "not a Go project") {
		t.Errorf("outside a project: %v", err)
	}
}

func TestSourceEdits(t *testing.T) {
	const src = `package main

import (
	"fmt"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App gosei.Config
}

func main() {
	app := gosei.New(cfg.App)
	app.Use(web.New(cfg.Web))
	fmt.Println(app)
}
`
	check := func(name string, got []byte, err error, wants ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := formatted(got)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, got)
		}
		for _, w := range wants {
			if !strings.Contains(string(out), w) {
				t.Errorf("%s: lacks %q:\n%s", name, w, out)
			}
		}
	}

	got, err := addImport([]byte(src), "github.com/ifzenelse-team/gosei/data", "github.com/ifzenelse-team/gosei")
	check("import into its group", got, err, "\t\"github.com/ifzenelse-team/gosei\"\n\t\"github.com/ifzenelse-team/gosei/data\"\n\t\"github.com/ifzenelse-team/gosei/web\"\n)")
	again, err := addImport(got, "github.com/ifzenelse-team/gosei/data", "github.com/ifzenelse-team/gosei")
	if err != nil || string(again) != string(got) {
		t.Errorf("an import that is there must not be added twice: %v", err)
	}
	got, err = addImport([]byte(src), "example.com/shop/internal/frontend", "example.com/shop/")
	check("import in a new group", got, err, "\t\"github.com/ifzenelse-team/gosei/web\"\n\n\t\"example.com/shop/internal/frontend\"\n)")

	got, err = addCallArgument([]byte(src), "web", "New", "web.WithFrontend(frontend.Dist())")
	check("argument of a one-line call", got, err, "web.New(cfg.Web, web.WithFrontend(frontend.Dist()))")

	multiline := strings.Replace(src, "web.New(cfg.Web)", "web.New(cfg.Web,\n\t\tweb.WithVersion(\"1\"),\n\t)", 1)
	got, err = addCallArgument([]byte(multiline), "web", "New", "web.WithFrontend(frontend.Dist())")
	check("argument of a multi-line call", got, err, "web.WithVersion(\"1\"),\n\t\tweb.WithFrontend(frontend.Dist()),\n\t))")

	empty := strings.Replace(src, "web.New(cfg.Web)", "web.New()", 1)
	got, err = addCallArgument([]byte(empty), "web", "New", "web.WithFrontend(x)")
	check("argument of a call without arguments", got, err, "web.New(web.WithFrontend(x))")

	assembling := src + "\nfunc assemble(app *gosei.App, cfg Config) {\n\tapp.Use(web.New(cfg.Web))\n}\n"
	got, err = addToAssembly([]byte(assembling), "\n\tdb := data.New(cfg.Database)\n\tapp.Use(db)")
	check("statements at the start of the assembly", got, err, "func assemble(app *gosei.App, cfg Config) {\n\tdb := data.New(cfg.Database)\n\tapp.Use(db)\n\tapp.Use(web.New(cfg.Web))\n}\n")

	got, err = addStructField([]byte(src), "Config", "\tDatabase data.Config")
	check("struct field", got, err, "\tApp      gosei.Config\n\tDatabase data.Config\n}")

	// What is not there is reported, not guessed.
	if _, err := addCallArgument([]byte(src), "http", "ListenAndServe", "x"); err == nil {
		t.Error("a missing call must be an error")
	}
	if _, err := addToAssembly([]byte(src), "x"); err == nil {
		t.Error("a missing func assemble must be an error")
	}
	if _, err := addStructField([]byte(src), "Settings", "x"); err == nil {
		t.Error("a missing struct must be an error")
	}
	if _, err := addImport([]byte("package main\n\nimport \"fmt\"\n"), "x/y", "x"); err == nil {
		t.Error("imports outside a parenthesised block must be an error")
	}
	if !declares([]byte(src), "app") || declares([]byte(src), "db") {
		t.Error("declares")
	}
}

// TestAddToARealProject adds a database and then a frontend to a project
// created without them, with the real tools, and checks that the result
// builds, passes its tests and type-checks.
func TestAddToARealProject(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project and installs npm packages; skipped with -short")
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed; skipping a test that builds a frontend")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ db, frontend string }{{dbPgx, feSvelte}, {dbGorm, feReact}, {dbPgx, feAstro}} {
		t.Run(tc.db+"+"+tc.frontend, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx := context.Background()
			e, out := testEnv(dir)
			if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--local", repo, "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			project, out := testEnv(filepath.Join(dir, "shop"))
			for _, args := range [][]string{
				{"add", "db", tc.db, "--local", repo},
				{"gen", "module", "--resource", "orders"},
				{"add", "frontend", tc.frontend},
				{"build"},
			} {
				if err := run(ctx, args, project); err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
			}
			tool := func(sub, name string, args ...string) {
				t.Helper()
				cmd := exec.Command(name, args...)
				cmd.Dir = filepath.Join(dir, "shop", sub)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
				}
			}
			tool("", "go", "mod", "tidy")
			tool("", "go", "vet", "./...")
			tool("", "go", "test", "./...")
			tool("", "gofmt", "-l", ".")
			tool("frontend", "npm", "run", "check")
			if _, err := os.Stat(filepath.Join(dir, "shop", "internal/frontend/dist/index.html")); err != nil {
				t.Error(err)
			}
			// The types of the frontend are generated from the whole API, both
			// modules, not from the template that knows only the first.
			if err := run(ctx, []string{"gen", "api", "--check"}, project); err != nil {
				t.Errorf("gen api --check: %v\n%s", err, out)
			}
			for _, path := range []string{`"/v1/hello/{id}"`, `"/v1/orders/{id}"`} {
				if types := read(t, filepath.Join(dir, "shop", apiTypesPath(false))); !strings.Contains(types, path) {
					t.Errorf("schema.d.ts lacks %s", path)
				}
			}
		})
	}
}
