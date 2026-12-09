package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// frontendFiles lists the files of frontend/src of the project at root,
// relative to frontend/.
func frontendFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	src := filepath.Join(root, frontendDir)
	err := filepath.WalkDir(filepath.Join(src, "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

func TestNewWithFeatureSlicedDesign(t *testing.T) {
	for _, frontend := range []string{feReact, feVue, feSvelte} {
		ext := componentExt(frontend)
		main, router := "src/app/main.ts", "src/app/router.ts"
		if frontend == feReact {
			main, router = "src/app/main.tsx", "src/app/router.tsx"
		}
		for _, module := range []string{"orders", ""} {
			t.Run(frontend+"/module="+module, func(t *testing.T) {
				dir := t.TempDir()
				r := &recorder{}
				e, out := r.env(dir)
				args := []string{"new", "shop", "--frontend", frontend, "--fsd", "--db", "pgx", "--first-module", module, "--git=false", "--no-tidy"}
				if err := run(context.Background(), args, e); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				root := filepath.Join(dir, "shop")

				// The tree: the layers the skeleton needs, nothing of the
				// flat layout, no empty layer.
				want := []string{
					main, router, "src/app/routes.ts", "src/app/styles/style.css",
					"src/widgets/shell/index.ts", "src/widgets/shell/ui/Shell." + ext,
					"src/pages/home/index.ts",
					"src/pages/home/ui/BackendStatus." + ext, "src/pages/home/ui/HomePage." + ext,
					"src/pages/home/ui/" + frontend + ".svg", "src/pages/home/ui/gosei.svg",
					"src/pages/not-found/index.ts", "src/pages/not-found/ui/NotFoundPage." + ext,
					"src/shared/ui/index.ts", "src/shared/ui/Pager." + ext,
				}
				if frontend == feSvelte {
					want = append(want, "src/app/App.svelte")
				}
				for _, api := range []string{"client.ts", "errors.test.ts", "errors.ts", "index.ts", "paging.test.ts", "paging.ts", "query.test.ts", "query.ts", "queryClient.ts", "schema.d.ts"} {
					want = append(want, "src/shared/api/"+api)
				}
				if module != "" {
					want = append(want,
						"src/entities/order/api/orders.ts", "src/entities/order/index.ts", "src/entities/order/ui/OrderList."+ext,
						"src/features/save-order/index.ts", "src/features/save-order/ui/OrderForm."+ext,
						"src/features/delete-order/index.ts", "src/features/delete-order/ui/DeleteOrderButton."+ext,
						"src/pages/orders/index.ts", "src/pages/orders/ui/OrdersPage."+ext,
					)
				}
				sort.Strings(want)
				if got := frontendFiles(t, root); strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Errorf("frontend/src:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
				}

				contains := func(file string, wants ...string) string {
					t.Helper()
					content := has(t, root, file, wants...)
					if strings.Contains(content, "<%") || strings.Contains(content, "%>") {
						t.Errorf("%s has unrendered template markers", file)
					}
					if strings.HasPrefix(content, "\n") {
						t.Errorf("%s starts with an empty line", file)
					}
					return content
				}
				lacks := func(file string, unwanted ...string) {
					t.Helper()
					content := read(t, filepath.Join(root, file))
					for _, u := range unwanted {
						if strings.Contains(content, u) {
							t.Errorf("%s must not have %q:\n%s", file, u, content)
						}
					}
				}

				// The tool chain: the alias of src/ for the bundler and the
				// type checker, the entry point in app/, the linter, the tests.
				contains("frontend/index.html", `src="/`+main+`"`)
				contains("frontend/vite.config.ts", "import { fileURLToPath } from 'node:url'", "alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) }")
				contains("frontend/tsconfig.app.json", `"@/*": ["./src/*"]`)
				contains("frontend/tsconfig.node.json", `"include": ["vite.config.ts", "steiger.config.ts"]`)
				contains("frontend/package.json", `"lint:fsd": "steiger ./src"`, `"steiger": "^0.10.0"`, `"@feature-sliced/steiger-plugin": "^0.8.2"`, `"test": "vitest run"`)
				contains("frontend/steiger.config.ts", "...fsd.configs.recommended", "'fsd/insignificant-slice': 'off'")

				// app: the entry point, the router, the pages.
				contains("frontend/"+main, "./styles/style.css")
				contains("frontend/"+router, "@/pages/not-found", "from './routes'")
				if frontend == feSvelte {
					contains("frontend/src/app/App.svelte", "@/widgets/shell", "<Router />")
				} else {
					contains("frontend/"+router, "@/widgets/shell")
				}
				routes := contains("frontend/src/app/routes.ts", "'@/pages/home'", "// gosei:pages")
				// shared/api: the client, the query layer, the generated types, the public API.
				contains("frontend/src/shared/api/client.ts", "createClient<paths>()", "from './schema'", "function readiness")
				contains("frontend/src/shared/api/schema.d.ts", `// Generated by "gosei gen api"`)
				contains("frontend/src/shared/api/index.ts", "client", "unwrap", "describeError", "readiness", "type { components, paths } from './schema'",
					"queryOptions", "mutationOptions", "formErrors", "userMessage", "pageOf", "queryClient")
				// pages/home: the start page, with the status of the backend.
				contains("frontend/src/pages/home/index.ts", "HomePage")
				page := contains("frontend/src/pages/home/ui/HomePage."+ext,
					"gosei logo", frontendLabel(frontend)+" logo", "./gosei.svg",
					"frontend/src/pages/home/ui/HomePage."+ext, // the hint which file to edit
					"BackendStatus",
				)
				contains("frontend/src/pages/home/ui/BackendStatus."+ext, "readiness", "from '@/shared/api'", "PostgreSQL connected", "GET /readyz")
				contains("frontend/src/widgets/shell/ui/Shell."+ext, `class`, "Main")
				lacks("frontend/src/widgets/shell/ui/Shell."+ext, "@/app", "../routes")

				if module == "" {
					if strings.Contains(page, "Try the API") || strings.Contains(routes, "label: 'Orders'") {
						t.Errorf("a project without a module has no page of one:\n%s\n%s", page, routes)
					}
					r.ran(t, "[shop/frontend] npm install")
					return
				}
				// The module: an entity with its queries, mutations and list,
				// the features that save and delete one, its page and route.
				calls := contains("frontend/src/entities/order/api/orders.ts", "from '@/shared/api'", "export type Order = MethodResponse<typeof client, 'get', '/v1/orders/{id}'>", "orderQueries", "orderMutations")
				if strings.Contains(calls, "./client") {
					t.Errorf("the module imports the client through the public API of shared/api:\n%s", calls)
				}
				contains("frontend/src/entities/order/index.ts", "export type { Order } from './api/orders'", "export { orderMutations, orderQueries } from './api/orders'", "OrderList")
				contains("frontend/src/entities/order/ui/OrderList."+ext, "Nothing here yet.", "from '../api/orders'", "item.createdAt")
				contains("frontend/src/features/save-order/index.ts", "OrderForm")
				contains("frontend/src/features/save-order/ui/OrderForm."+ext, "from '@/entities/order'", "orderMutations.create", "formErrors", "field-error")
				lacks("frontend/src/features/save-order/ui/OrderForm."+ext, "@/pages", "@/features")
				contains("frontend/src/features/delete-order/ui/DeleteOrderButton."+ext, "orderMutations.delete")
				contains("frontend/src/pages/orders/index.ts", "OrdersPage")
				contains("frontend/src/pages/orders/ui/OrdersPage."+ext, "from '@/entities/order'", "from '@/features/save-order'", "from '@/features/delete-order'", "from '@/shared/ui'", "pageOf(")
				if !strings.Contains(routes, "path: '/orders', label: 'Orders'") || !strings.Contains(routes, "'@/pages/orders'") {
					t.Errorf("routes.ts lists the page of the module:\n%s", routes)
				}
				if !strings.Contains(page, "rows of the <code>orders</code> table") {
					t.Errorf("the start page points at the page of the module:\n%s", page)
				}

				// The documents describe the layout the project has.
				agents := contains("AGENTS.md", "laid out by Feature-Sliced Design", "**Frontend layers**", "strictly below", "npm run lint:fsd", "npm test",
					"frontend/src/shared/api/schema.d.ts", "frontend/src/entities/<entity>/api/<module>.ts", "'@/entities/order'", "fsd/insignificant-slice",
					"src/app/routes.ts", "queryOptions", "formErrors", "// gosei:pages")
				for _, unwanted := range []string{"src/App.", "frontend/src/api/", "describeError(e)"} {
					if strings.Contains(agents, unwanted) {
						t.Errorf("AGENTS.md of a project laid out by Feature-Sliced Design mentions %q", unwanted)
					}
				}
				contains("README.md", "laid out by Feature-Sliced Design", "npm run lint:fsd", "frontend/src/shared/api/schema.d.ts")
				lacks("README.md", "frontend/src/api/")

				// The summary says which layout it is.
				if !strings.Contains(out.String(), "Frontend       http://localhost:5173  ("+frontendLabel(frontend)+", Feature-Sliced Design, in frontend/)") {
					t.Errorf("got:\n%s", out)
				}
			})
		}
	}
}

func TestNewRefusesFeatureSlicedDesignWithoutASinglePageFrontend(t *testing.T) {
	for frontend, want := range map[string]string{
		feAstro:     "src/pages is its router",
		feTemplates: "server-rendered pages belong to the modules",
		feNone:      "none is chosen: add --frontend react, vue or svelte",
	} {
		dir := t.TempDir()
		r := &recorder{}
		e, _ := r.env(dir)
		err := run(context.Background(), []string{"new", "shop", "--frontend", frontend, "--fsd", "--no-tidy", "--git=false"}, e)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "--fsd") {
			t.Errorf("%s: got %v, want %q", frontend, err, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "shop")); err == nil {
			t.Errorf("%s: nothing must be written for a refused request", frontend)
		}
		r.ran(t)
	}

	// A first module whose entity slice would be named like shared/api.
	r := &recorder{}
	e, _ := r.env(t.TempDir())
	err := run(context.Background(), []string{"new", "shop", "--frontend", "react", "--fsd", "--first-module", "apis", "--no-tidy", "--git=false"}, e)
	if err == nil || !strings.Contains(err.Error(), "src/entities/api, named like the segment src/shared/api") {
		t.Errorf("got %v", err)
	}
	// The names the flat layout reserves are free here: the calls of a
	// module do not live next to the client.
	e, out := r.env(t.TempDir())
	if err := run(context.Background(), []string{"new", "shop", "--frontend", "vue", "--fsd", "--first-module", "client", "--no-tidy", "--no-install", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestWizardAsksTheLayoutOfASinglePageFrontend(t *testing.T) {
	dir := t.TempDir()
	defaults := func() newOptions {
		return newOptions{FirstModule: "hello", Port: 8080, DB: dbNone, DBPort: 5432, Frontend: feNone, Git: true}
	}
	// Directory, module path, database, authentication, frontend, [layout,]
	// gRPC, first module, HTTP port, git, create.
	for _, tc := range []struct {
		frontend string // the number of its option
		want     string
		layout   bool
	}{
		{"1", feNone, false}, {"2", feReact, true}, {"3", feVue, true}, {"4", feSvelte, true}, {"5", feAstro, false}, {"6", feTemplates, false},
	} {
		answers := []string{"shop", "", "1", "", tc.frontend}
		if tc.layout {
			answers = append(answers, "2") // Feature-Sliced Design
		}
		answers = append(answers, "", "", "", "n", "") // gRPC, first module, HTTP port, git, create
		e, out := wizardEnv(dir, answers...)
		o := defaults()
		if err := wizard(&o, e, newUI(e)); err != nil {
			t.Fatalf("%s: %v\n%s", tc.want, err, out)
		}
		asked := strings.Contains(out.String(), "Frontend layout")
		if o.Frontend != tc.want || asked != tc.layout || o.FSD != tc.layout {
			t.Errorf("%s: asked the layout %v, FSD %v:\n%s", tc.want, asked, o.FSD, out)
		}
		if tc.layout && !strings.Contains(out.String(), "✔ Layout         Feature-Sliced Design") {
			t.Errorf("%s: the answer is not shown:\n%s", tc.want, out)
		}
	}

	// --fsd suggests the answer; Enter keeps it.
	e, out := wizardEnv(dir, "shop", "", "", "", "", "", "", "", "", "", "")
	o := defaults()
	o.Frontend, o.FSD = feSvelte, true
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !o.FSD || !strings.Contains(out.String(), "✔ Layout         Feature-Sliced Design") {
		t.Errorf("the suggestion was not kept: %+v\n%s", o, out)
	}

	// Choosing a frontend without the choice drops what --fsd suggested,
	// rather than failing at the end.
	e, out = wizardEnv(dir, "site", "", "", "", "5", "", "", "", "", "")
	o = defaults()
	o.Frontend, o.FSD = feReact, true
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Frontend != feAstro || o.FSD {
		t.Errorf("got %+v", o)
	}
}

// fsdProject creates a project with a React frontend laid out by
// Feature-Sliced Design and a first module, with the tools recorded and the
// dependencies of the frontend in place.
func fsdProject(t *testing.T) (root string, r *recorder, api *fakeAPI) {
	t.Helper()
	root, r = plainProject(t, "--frontend", "react", "--fsd", "--no-install")
	write(t, filepath.Join(root, frontendDir, "node_modules", openapiTypescript, "package.json"), "{}")
	api = &fakeAPI{document: `{"v":1}`}
	r.onRun = api.run
	return root, r, api
}

func TestGenAPIFindsTheTypesByTheLayout(t *testing.T) {
	ctx := context.Background()
	root, r, _ := fsdProject(t)
	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "api"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "frontend/src/shared/api/schema.d.ts", apiTypesHeader, `{"v":1}`)
	if _, err := os.Stat(filepath.Join(root, "frontend/src/api")); err == nil {
		t.Error("nothing is written where the flat layout keeps the types")
	}
	if !strings.Contains(out.String(), "✔ Wrote frontend/src/shared/api/schema.d.ts") {
		t.Errorf("got:\n%s", out)
	}
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "api", "--check"}, e); err != nil || !strings.Contains(out.String(), "frontend/src/shared/api/schema.d.ts is up to date") {
		t.Errorf("got %v\n%s", err, out)
	}

	// "gosei dev" writes to the same place.
	binary := filepath.Join(t.TempDir(), "app")
	write(t, filepath.Join(root, "frontend/src/shared/api/schema.d.ts"), "old")
	e, out = r.env(root)
	(&devAPITypes{e: e}).refresh(ctx, binary)
	has(t, root, "frontend/src/shared/api/schema.d.ts", `{"v":1}`)
	if !strings.Contains(out.String(), "gosei: the API changed; regenerated frontend/src/shared/api/schema.d.ts") {
		t.Errorf("got:\n%s", out)
	}

	// Two clients: which one the types belong to is not guessed.
	write(t, filepath.Join(root, "frontend/src/api/client.ts"), "")
	e, _ = r.env(root)
	err := run(ctx, []string{"gen", "api"}, e)
	if err == nil || !strings.Contains(err.Error(), "has both src/api/client.ts and src/shared/api/client.ts") {
		t.Errorf("got %v", err)
	}
	// No client at all: the types have no place.
	for _, client := range []string{"frontend/src/api/client.ts", "frontend/src/shared/api/client.ts"} {
		if err := os.Remove(filepath.Join(root, client)); err != nil {
			t.Fatal(err)
		}
	}
	e, _ = r.env(root)
	err = run(ctx, []string{"gen", "api"}, e)
	if err == nil || !strings.Contains(err.Error(), "has no API client — neither src/api/client.ts (the flat layout) nor src/shared/api/client.ts (Feature-Sliced Design)") {
		t.Errorf("got %v", err)
	}
}

func TestGenModuleWritesAnEntitySlice(t *testing.T) {
	ctx := context.Background()
	root, r, _ := fsdProject(t)
	before := frontendFiles(t, root)
	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "module", "payments", "--entity", "PaymentIntent"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The entity — its queries and mutations, its list — the features that
	// save and delete one, and the page that shows them.
	after := frontendFiles(t, root)
	want := append(append([]string{}, before...),
		"src/entities/payment-intent/api/payments.ts", "src/entities/payment-intent/index.ts", "src/entities/payment-intent/ui/PaymentIntentList.tsx",
		"src/features/save-payment-intent/index.ts", "src/features/save-payment-intent/ui/PaymentIntentForm.tsx",
		"src/features/delete-payment-intent/index.ts", "src/features/delete-payment-intent/ui/DeletePaymentIntentButton.tsx",
		"src/pages/payments/index.ts", "src/pages/payments/ui/PaymentsPage.tsx")
	sort.Strings(want)
	if strings.Join(after, "\n") != strings.Join(want, "\n") {
		t.Errorf("frontend/src:\n%s\nwant:\n%s", strings.Join(after, "\n"), strings.Join(want, "\n"))
	}
	has(t, root, "frontend/src/entities/payment-intent/api/payments.ts",
		"export type PaymentIntent = MethodResponse<typeof client, 'get', '/v1/payments/{id}'>", "import { client, mutationOptions, queryOptions } from '@/shared/api'",
		"export const paymentIntentQueries", "mutationOptions('post', '/v1/payments')")
	has(t, root, "frontend/src/entities/payment-intent/index.ts",
		"export type { PaymentIntent } from './api/payments'", "export { paymentIntentMutations, paymentIntentQueries } from './api/payments'",
		"export { PaymentIntentList } from './ui/PaymentIntentList'", "'@/entities/payment-intent'")
	has(t, root, "frontend/src/pages/payments/index.ts", "export { PaymentsPage } from './ui/PaymentsPage'")
	has(t, root, "frontend/src/pages/payments/ui/PaymentsPage.tsx", "'@/features/save-payment-intent'", "<h1>Payments</h1>")
	// Its route and its entry in the navigation, above the marker.
	routes := has(t, root, "frontend/src/app/routes.ts",
		"  { path: '/payments', label: 'Payments', load: () => import('@/pages/payments').then((m) => m.PaymentsPage) },\n  // gosei:pages")
	if strings.Index(routes, "path: '/hello'") > strings.Index(routes, "path: '/payments'") {
		t.Errorf("the page of the new module goes after the others:\n%s", routes)
	}
	has(t, root, "frontend/src/shared/api/schema.d.ts", `{"v":1}`)
	for _, want := range []string{
		"✔ Wrote the module of the API for the frontend · frontend/src/entities/payment-intent/",
		"✔ Wrote the page of the module · frontend/src/features/delete-payment-intent/, frontend/src/features/save-payment-intent/, frontend/src/pages/payments/",
		"✔ Added the page to the routes and the navigation · frontend/src/app/routes.ts",
		"✔ Generated the API types · frontend/src/shared/api/schema.d.ts",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// --no-page: the entity slice of the module, without UI, and no route.
	before = frontendFiles(t, root)
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "audits", "--no-page"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want = append(append([]string{}, before...), "src/entities/audit/api/audits.ts", "src/entities/audit/index.ts")
	sort.Strings(want)
	if got := frontendFiles(t, root); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("frontend/src with --no-page:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if index := read(t, filepath.Join(root, "frontend/src/entities/audit/index.ts")); strings.Contains(index, "List") {
		t.Errorf("an entity without a page has no UI:\n%s", index)
	}
	if strings.Contains(read(t, filepath.Join(root, "frontend/src/app/routes.ts")), "/audits") || strings.Contains(out.String(), "page") {
		t.Errorf("--no-page adds no route:\n%s", out)
	}

	// "client" and "schema" are ordinary names here.
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "client"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "frontend/src/entities/client/index.ts", "clientQueries")

	// A routes.ts without its marker is not guessed at: the line to add is
	// printed.
	routesFile := filepath.Join(root, "frontend/src/app/routes.ts")
	write(t, routesFile, strings.ReplaceAll(read(t, routesFile), "// gosei:pages", ""))
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "invoices"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"has 0 lines \"// gosei:pages\", want exactly one", "{ path: '/invoices', label: 'Invoices', load: () => import('@/pages/invoices').then((m) => m.InvoicesPage) },"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	has(t, root, "frontend/src/pages/invoices/index.ts", "InvoicesPage")

	// A slice that exists is not overwritten, and one named like a segment
	// of shared is refused; the module is created all the same.
	write(t, filepath.Join(root, "frontend/src/entities/order/index.ts"), "// ours\n")
	for _, tc := range []struct{ module, want string }{
		{"orders", "– Frontend calls · frontend/src/entities/order already exists"},
		{"apis", "– Frontend calls · an entity slice src/entities/api would be named like the segment frontend/src/shared/api"},
	} {
		e, out = r.env(root)
		if err := run(ctx, []string{"gen", "module", tc.module}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: got:\n%s", tc.module, out)
		}
		has(t, root, "internal/"+tc.module+"/module.go", "package "+tc.module)
	}
	if read(t, filepath.Join(root, "frontend/src/entities/order/index.ts")) != "// ours\n" {
		t.Error("an existing slice must be left alone")
	}

	// A page slice that exists is left alone; the module keeps its entity,
	// whose public API then names no list.
	write(t, filepath.Join(root, "frontend/src/pages/refunds/index.ts"), "// ours\n")
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "refunds"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "– Page of the module · frontend/src/pages/refunds already exists") {
		t.Errorf("got:\n%s", out)
	}
	if index := read(t, filepath.Join(root, "frontend/src/entities/refund/index.ts")); strings.Contains(index, "List") {
		t.Errorf("the entity names a list that was not written:\n%s", index)
	}
}

func TestAddFrontendWithFeatureSlicedDesign(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t)
	readme := read(t, filepath.Join(root, "README.md"))
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "frontend", "svelte", "--fsd", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The start page calls the module of the project, through its slices.
	for _, file := range []string{
		"src/app/main.ts", "src/app/App.svelte", "src/app/routes.ts", "src/pages/home/ui/HomePage.svelte", "src/pages/hello/ui/HelloPage.svelte",
		"src/features/save-hello/ui/HelloForm.svelte", "src/entities/hello/ui/HelloList.svelte",
		"src/entities/hello/api/hello.ts", "src/shared/api/client.ts",
	} {
		if _, err := os.Stat(filepath.Join(root, frontendDir, file)); err != nil {
			t.Error(err)
		}
	}
	has(t, root, "frontend/src/pages/home/ui/HomePage.svelte", "kept in memory")
	has(t, root, "frontend/src/app/routes.ts", "path: '/hello'")
	has(t, root, "frontend/package.json", `"lint:fsd"`)
	// No dependencies, so no types: none is left behind, and the note names
	// the right file.
	if _, err := os.Stat(filepath.Join(root, "frontend/src/shared/api/schema.d.ts")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("schema.d.ts must not be left behind: %v", err)
	}
	for _, want := range []string{
		"✔ Layout         Feature-Sliced Design",
		"The frontend does not type-check without frontend/src/shared/api/schema.d.ts",
		"Frontend       http://localhost:5173  (Svelte, Feature-Sliced Design, in frontend/)",
		"✔ Updated README.md and AGENTS.md",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// The documents the generator wrote describe the new layout…
	if got := has(t, root, "README.md", "laid out by Feature-Sliced Design", "frontend/src/shared/api/schema.d.ts"); got == readme {
		t.Error("README.md was not regenerated")
	}
	has(t, root, "AGENTS.md", "**Frontend layers**", "npm run lint:fsd")

	// …and they are still what the generator writes for this project, so a
	// later change regenerates them again: the layout is read from the
	// project itself.
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "db", "pgx", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") || !strings.Contains(out.String(), "· Frontend       Svelte, Feature-Sliced Design") {
		t.Errorf("got:\n%s", out)
	}
	has(t, root, "README.md", "laid out by Feature-Sliced Design", "PostgreSQL")
	has(t, root, "AGENTS.md", "**Frontend layers**", "GOSEI_TEST_DATABASE_URL")

	// Refusals: a layout for a frontend without one, a layout for a database.
	root, r = plainProject(t)
	for args, want := range map[string]string{
		"add frontend astro --fsd":     "src/pages is its router",
		"add frontend templates --fsd": "server-rendered pages belong to the modules",
		"add db pgx --fsd":             "--fsd lays out a frontend; a database has no layout",
	} {
		e, _ = r.env(root)
		if err := run(ctx, strings.Fields(args), e); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, frontendDir)); err == nil {
		t.Error("nothing must be written for a refused request")
	}
	r.ran(t)

	// In a terminal the layout is asked along with the framework.
	e, out = r.env(root)
	e.interactive, e.accessible = true, true
	e.stdin = &lines{rest: []string{"2", "2"}} // Vue; Feature-Sliced Design
	if err := run(ctx, []string{"add", "frontend", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "Frontend layout") || !strings.Contains(out.String(), "✔ Layout         Feature-Sliced Design") {
		t.Errorf("got:\n%s", out)
	}
	has(t, root, "frontend/src/pages/home/ui/HomePage.vue", "gosei</span> + Vue")
}

func TestKebab(t *testing.T) {
	for in, want := range map[string]string{"Order": "order", "OrderLine": "order-line", "Hello": "hello", "HTTPLog": "http-log", "Item2": "item2", "Item2Box": "item2-box"} {
		if got := kebab(in); got != want {
			t.Errorf("kebab(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEntityNames(t *testing.T) {
	for entity, want := range map[string][2]string{
		"Order":    {"order", "order"},
		"FormType": {"form_type", "form type"},
		"HTTPLog":  {"http_log", "http log"},
		"Item2Box": {"item2_box", "item2 box"},
	} {
		d := templateData{Entity: entity}
		if got := [2]string{d.EntitySnake(), d.EntityWords()}; got != want {
			t.Errorf("%s: snake and words %q, want %q", entity, got, want)
		}
	}
}
