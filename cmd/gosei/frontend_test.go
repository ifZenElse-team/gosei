package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewWithAFrontend(t *testing.T) {
	entry := map[string]string{feReact: "src/App.tsx", feVue: "src/App.vue", feSvelte: "src/App.svelte"}
	plugin := map[string]string{feReact: "@vitejs/plugin-react", feVue: "@vitejs/plugin-vue", feSvelte: "@sveltejs/vite-plugin-svelte"}

	for _, frontend := range []string{feReact, feVue, feSvelte} {
		t.Run(frontend, func(t *testing.T) {
			dir := t.TempDir()
			r := &recorder{}
			e, out := r.env(dir)
			args := []string{"new", "shop", "--frontend", frontend, "--db", "pgx", "--first-module", "orders", "--port", "9100", "--git=false"}
			if err := run(context.Background(), args, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			contains := func(file string, wants ...string) string {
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
				if strings.HasPrefix(content, "\n") {
					t.Errorf("%s starts with an empty line", file)
				}
				return content
			}

			// The frontend itself.
			contains("frontend/package.json", `"name": "shop-frontend"`, plugin[frontend], `"check":`, `"build":`)
			contains("frontend/vite.config.ts", plugin[frontend], "loadEnv(mode, '..', 'WEB__')", "'9100'", "'/v1': backend", "'/readyz': backend", "outDir: '../internal/frontend/dist'")
			contains("frontend/index.html", "<title>shop</title>", `<div id="app">`)
			contains("frontend/src/api.ts", "export type Order = ", "latestOrders", "createOrder", "'/v1/orders'", `"db" is the database`)
			page := contains("frontend/"+entry[frontend],
				"gosei.svg", "gosei logo", // our logo…
				frontend+".svg", frontendLabel(frontend)+" logo", // …next to the framework's
				"gosei</span> + "+frontendLabel(frontend),
				"readiness", "PostgreSQL connected", // the database is reported as connected
				"POST /v1/orders", "createOrder", "latestOrders", // the backend demo
				"rows of the <code>orders</code> table",
			)
			if strings.Contains(page, "kept in memory") {
				t.Errorf("a project with a database must not say the data is in memory")
			}
			for _, file := range []string{"frontend/src/assets/gosei.svg", "frontend/src/assets/" + frontend + ".svg", "frontend/public/favicon.svg", "frontend/public/.gitkeep", "frontend/src/style.css", "frontend/tsconfig.json", "frontend/tsconfig.app.json", "frontend/tsconfig.node.json", "frontend/.gitignore"} {
				if _, err := os.Stat(filepath.Join(root, file)); err != nil {
					t.Error(err)
				}
			}
			// The stub module keeps the Go tools out of node_modules.
			contains("frontend/go.mod", "module shop/frontend")

			// The Go side.
			contains("internal/frontend/embed.go", "//go:embed all:dist", "func Dist() fs.FS")
			if _, err := os.Stat(filepath.Join(root, "internal/frontend/dist/.gitkeep")); err != nil {
				t.Errorf("the embedded directory must exist before the first build: %v", err)
			}
			contains("main.go", `"shop/internal/frontend"`, "web.WithFrontend(frontend.Dist())", "orders.New(db),")
			contains(".gitignore", "node_modules/", "/internal/frontend/dist/*", "!/internal/frontend/dist/.gitkeep")
			contains("README.md", "the frontend", "http://localhost:5173", "gosei build", frontendLabel(frontend))
			contains("AGENTS.md", "frontend/src/api.ts", "http://localhost:5173", "gosei build", "npm run check", "`frontend.md`")

			// Dependencies are installed, in the frontend directory.
			r.ran(t, "[shop] go mod tidy", "[shop/frontend] npm install")
			for _, want := range []string{"✔ Installed frontend dependencies", "Frontend       http://localhost:5173  (" + frontendLabel(frontend) + ", in frontend/)", "start PostgreSQL, run the API, run the frontend"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("the output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestNewWithAstro(t *testing.T) {
	dir := t.TempDir()
	r := &recorder{}
	e, out := r.env(dir)
	args := []string{"new", "shop", "--frontend", "astro", "--db", "pgx", "--first-module", "orders", "--port", "9100", "--git=false"}
	if err := run(context.Background(), args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	contains := func(file string, wants ...string) string {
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
		if strings.HasPrefix(content, "\n") {
			t.Errorf("%s starts with an empty line", file)
		}
		return content
	}

	// The site: Astro's own configuration, with the proxy and the build
	// output of the other frontends.
	contains("frontend/package.json", `"name": "shop-frontend"`, `"astro":`, `"@astrojs/check":`, `"dev": "astro dev"`, `"build": "astro build"`, `"check": "astro check"`, `"preview": "astro preview"`)
	contains("frontend/astro.config.mjs", "loadEnv('development', '..', 'WEB__')", "'9100'", "'/v1': backend", "'/readyz': backend", "'/openapi.json': backend", "outDir: '../internal/frontend/dist'")
	contains("frontend/tsconfig.json", "astro/tsconfigs/strict")
	contains("frontend/.gitignore", "node_modules", ".astro")
	contains("frontend/src/api.ts", "Astro dev server proxies them to the backend (astro.config.mjs)", "export type Order = ", "latestOrders", "createOrder", "'/v1/orders'", `"db" is the database`)
	contains("frontend/src/layouts/Layout.astro", "import '../style.css'", "<slot />", "'shop'", `href="/favicon.svg"`)
	page := contains("frontend/src/pages/index.astro",
		"gosei.svg", "gosei logo", "astro.svg", "Astro logo",
		"gosei</span> + Astro",
		"frontend/src/pages/index.astro", // the hint which file to edit
		"readiness", "setInterval(check, 5000)",
		"PostgreSQL connected", "not connected: ",
		"Try the API", "POST /v1/orders", "createOrder", "latestOrders(5)", "describeError",
		"rows of the <code>orders</code> table",
		"<script>", "from '../api.ts'",
	)
	if strings.Contains(page, "kept in memory") {
		t.Errorf("a project with a database must not say the data is in memory")
	}
	contains("frontend/src/pages/404.astro", "Page not found")
	for _, file := range []string{"frontend/src/assets/gosei.svg", "frontend/src/assets/astro.svg", "frontend/public/favicon.svg", "frontend/public/.gitkeep", "frontend/src/style.css", "frontend/go.mod", "internal/frontend/dist/.gitkeep"} {
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			t.Error(err)
		}
	}
	// Nothing of Vite's set-up: Astro brings its own.
	for _, file := range []string{"frontend/index.html", "frontend/vite.config.ts", "frontend/tsconfig.app.json", "frontend/tsconfig.node.json", "frontend/src/main.ts"} {
		if _, err := os.Stat(filepath.Join(root, file)); err == nil {
			t.Errorf("%s must not exist in an Astro project", file)
		}
	}

	// The Go side is the same as for any frontend.
	contains("internal/frontend/embed.go", "//go:embed all:dist", "func Dist() fs.FS")
	contains("main.go", `"shop/internal/frontend"`, "web.WithFrontend(frontend.Dist())", "orders.New(db),")
	contains(".gitignore", "node_modules/", "/internal/frontend/dist/*", "!/internal/frontend/dist/.gitkeep")
	readme := contains("README.md", "the frontend", "http://localhost:4321", "gosei build", "Astro", "src/pages")
	agents := contains("AGENTS.md", "frontend/src/api.ts", "http://localhost:4321", "gosei build", "npm run check", "`frontend.md`",
		"astro.config.mjs", "src/pages/", "404.astro", "with status 404")
	for name, doc := range map[string]string{"README.md": readme, "AGENTS.md": agents} {
		for _, unwanted := range []string{"5173", "vite.config.ts", "Vite", "single-page", "src/App."} {
			if strings.Contains(doc, unwanted) {
				t.Errorf("%s of an Astro project mentions %q", name, unwanted)
			}
		}
	}

	r.ran(t, "[shop] go mod tidy", "[shop/frontend] npm install")
	for _, want := range []string{"✔ Installed frontend dependencies", "Frontend       http://localhost:4321  (Astro, in frontend/)", "start PostgreSQL, run the API, run the frontend"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "5173") {
		t.Errorf("the output of an Astro project names the port of Vite:\n%s", out)
	}
}

func TestFrontendFollowsTheOtherChoices(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// No database, no first module: the page has nothing to say about either.
	r := &recorder{}
	e, out := r.env(dir)
	if err := run(ctx, []string{"new", "bare", "--frontend", "vue", "--first-module", "", "--no-install", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	page := read(t, filepath.Join(dir, "bare", "frontend/src/App.vue"))
	api := read(t, filepath.Join(dir, "bare", "frontend/src/api.ts"))
	for _, unwanted := range []string{"Database", "PostgreSQL", "Try the API", "/v1/"} {
		if strings.Contains(page, unwanted) || strings.Contains(api, unwanted) {
			t.Errorf("a project without a database and a first module must not mention %q", unwanted)
		}
	}
	if !strings.Contains(page, "readiness") || !strings.Contains(page, "gosei logo") {
		t.Errorf("the status of the API and the logo are always there:\n%s", page)
	}
	r.ran(t, "[bare] go mod tidy")
	if !strings.Contains(out.String(), `– Frontend dependencies · --no-install; run "npm install" in frontend/`) {
		t.Errorf("got:\n%s", out)
	}

	// No database but a module: the demo says the data is in memory.
	r = &recorder{}
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "mem", "--frontend", "react", "--no-install", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	page = read(t, filepath.Join(dir, "mem", "frontend/src/App.tsx"))
	if !strings.Contains(page, "kept in memory") || strings.Contains(page, "PostgreSQL") || !strings.Contains(page, "createHello") {
		t.Errorf("got:\n%s", page)
	}

	// Without npm the project is still created, with a note.
	r = &recorder{missing: map[string]bool{"npm": true}}
	e, out = r.env(dir)
	if err := run(ctx, []string{"new", "nonode", "--frontend", "svelte", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t)
	if !strings.Contains(out.String(), "npm is not installed; install Node.js") || !strings.Contains(out.String(), "✔ nonode is ready") {
		t.Errorf("got:\n%s", out)
	}

	// A project without a frontend has nothing of it.
	r = &recorder{}
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "api", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"frontend", "internal/frontend"} {
		if _, err := os.Stat(filepath.Join(dir, "api", file)); err == nil {
			t.Errorf("%s must not exist without a frontend", file)
		}
	}
	for _, file := range []string{"main.go", ".gitignore", "config.go"} {
		if content := read(t, filepath.Join(dir, "api", file)); strings.Contains(strings.ToLower(content), "frontend") {
			t.Errorf("%s mentions a frontend:\n%s", file, content)
		}
	}
	// The documents say only that one can be added.
	if readme := read(t, filepath.Join(dir, "api", "README.md")); !strings.Contains(readme, "gosei add                 # add a database or a frontend") || strings.Contains(readme, "localhost:5173") {
		t.Errorf("README.md:\n%s", readme)
	}

	// Astro follows the choices the same way.
	r = &recorder{}
	e, _ = r.env(dir)
	if err := run(ctx, []string{"new", "site", "--frontend", "astro", "--first-module", "", "--no-install", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	page = read(t, filepath.Join(dir, "site", "frontend/src/pages/index.astro"))
	api = read(t, filepath.Join(dir, "site", "frontend/src/api.ts"))
	for _, unwanted := range []string{"Database", "PostgreSQL", "Try the API", "/v1/", "<script>\n  // Calls"} {
		if strings.Contains(page, unwanted) || strings.Contains(api, unwanted) {
			t.Errorf("an Astro project without a database and a first module must not mention %q", unwanted)
		}
	}
	if !strings.Contains(page, "readiness") || !strings.Contains(page, "gosei logo") {
		t.Errorf("the status of the API and the logo are always there:\n%s", page)
	}
	if err := run(ctx, []string{"new", "memsite", "--frontend", "astro", "--no-install", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	page = read(t, filepath.Join(dir, "memsite", "frontend/src/pages/index.astro"))
	if !strings.Contains(page, "kept in memory") || strings.Contains(page, "PostgreSQL") || !strings.Contains(page, "createHello") {
		t.Errorf("got:\n%s", page)
	}

	if err := run(ctx, []string{"new", "bad", "--frontend", "angular", "--no-tidy"}, e); err == nil || !strings.Contains(err.Error(), "want none, react, vue, svelte, astro or templates") {
		t.Errorf("got %v", err)
	}
}

// TestFrontendTemplatesTypeCheckAndBuild installs real packages and runs
// the type checker and the bundler of every framework, with and without a
// database and a first module: the combinations differ in what is imported,
// and an unused import is a type error. Then it builds the Go binary with
// the frontend embedded.
func TestFrontendTemplatesTypeCheckAndBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("installs npm packages; skipped with -short")
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed; skipping a test that builds the frontends")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ frontend, db, module string }{
		{feReact, dbPgx, "orders"},
		{feReact, dbNone, ""},
		{feVue, dbGorm, "orders"},
		{feVue, dbNone, ""},
		{feSvelte, dbPgx, "orders"},
		{feSvelte, dbNone, ""},
		{feAstro, dbPgx, "orders"},
		{feAstro, dbNone, ""},
	} {
		name := tc.frontend + "/db=" + tc.db + "/module=" + tc.module
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			args := []string{"new", "shop", "--frontend", tc.frontend, "--db", tc.db, "--first-module", tc.module, "--module", "example.com/acme/shop", "--local", repo, "--git=false"}
			if err := run(ctx, args, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			tool := func(sub, name string, args ...string) string {
				t.Helper()
				cmd := exec.Command(name, args...)
				cmd.Dir = filepath.Join(root, sub)
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
				}
				return string(output)
			}

			tool("frontend", "npm", "run", "check")

			// The whole product in one binary.
			project, buildOut := testEnv(root)
			if err := run(ctx, []string{"build"}, project); err != nil {
				t.Fatalf("%v\n%s", err, buildOut)
			}
			built := []string{"internal/frontend/dist/index.html", "internal/frontend/dist/favicon.svg", "internal/frontend/dist/.gitkeep", "bin/shop"}
			if tc.frontend == feAstro {
				// A page per route, and the page for the rest.
				built = append(built, "internal/frontend/dist/404.html", "internal/frontend/dist/_astro")
			}
			for _, file := range built {
				if _, err := os.Stat(filepath.Join(root, file)); err != nil {
					t.Errorf("after the build: %v", err)
				}
			}
			// node_modules is full of other people's files; the Go tools
			// must not look there.
			tool("", "go", "vet", "./...")
			if listed := tool("", "go", "list", "./..."); strings.Contains(listed, "node_modules") || strings.Contains(listed, "shop/frontend") {
				t.Errorf("the Go tools see the frontend directory:\n%s", listed)
			}
		})
	}
}
