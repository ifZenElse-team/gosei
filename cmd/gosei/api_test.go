package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeAPI stands in for the application and for openapi-typescript: the
// application prints document, and the generator turns whatever it reads
// into a line that names it, so a test sees which document it was given.
type fakeAPI struct {
	document string
	read     []string // the documents the generator was given
}

func (f *fakeAPI) run(c command) error {
	switch {
	case strings.HasSuffix(c.String(), "openapi -json"):
		_, err := io.WriteString(c.stdout, f.document)
		return err
	case strings.Contains(c.String(), openapiTypescript):
		doc, err := io.ReadAll(c.stdin)
		if err != nil {
			return err
		}
		f.read = append(f.read, string(doc))
		_, err = fmt.Fprintf(c.stdout, "export type paths = %s;\n", doc)
		return err
	}
	return nil
}

// frontendProject creates a project with a React frontend and a first
// module, with the tools recorded, and — unless bare — the dependencies of
// the frontend in place.
func frontendProject(t *testing.T, bare bool) (root string, r *recorder, api *fakeAPI) {
	t.Helper()
	root, r = plainProject(t, "--frontend", "react", "--no-install")
	if !bare {
		write(t, filepath.Join(root, frontendDir, "node_modules", openapiTypescript, "package.json"), "{}")
	}
	api = &fakeAPI{document: `{"v":1}`}
	r.onRun = api.run
	return root, r, api
}

func TestGenAPI(t *testing.T) {
	ctx := context.Background()
	root, r, api := frontendProject(t, false)
	types := filepath.Join(root, apiTypesPath(false))
	template := read(t, types)
	if !strings.HasPrefix(template, apiTypesHeader) || !strings.Contains(template, `"/v1/hello/{id}"`) {
		t.Fatalf("a new project starts with the types of its first module:\n%s", template)
	}

	// The template is not what this fake backend produces: --check says so,
	// names the file and the command, and writes nothing.
	e, out := r.env(root)
	err := run(ctx, []string{"gen", "api", "--check"}, e)
	if err == nil || !strings.Contains(err.Error(), "frontend/src/api/schema.d.ts is out of date") || !strings.Contains(err.Error(), `run "gosei gen api"`) {
		t.Fatalf("got %v\n%s", err, out)
	}
	if read(t, types) != template {
		t.Error("--check must not write")
	}
	r.ran(t, "go run . openapi -json", "[frontend] npm exec --no -- openapi-typescript")
	if len(api.read) != 1 || api.read[0] != `{"v":1}` {
		t.Errorf("the generator must be given the document of the application: %q", api.read)
	}

	// Without --check the file is written: the header, then the output.
	r.calls = nil
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "api"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := apiTypesHeader + "export type paths = {\"v\":1};\n"
	if got := read(t, types); got != want {
		t.Errorf("schema.d.ts:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out.String(), "✔ Wrote frontend/src/api/schema.d.ts") {
		t.Errorf("got:\n%s", out)
	}

	// Nothing changed: the file is not touched, so that nothing watching it
	// reacts, and --check passes.
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(types, old, old); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"gen", "api"}, {"gen", "api", "--check"}} {
		e, out = r.env(root)
		if err := run(ctx, args, e); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if !strings.Contains(out.String(), "✔ frontend/src/api/schema.d.ts is up to date") {
			t.Errorf("%v: got:\n%s", args, out)
		}
	}
	if info, err := os.Stat(types); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("an unchanged file must not be rewritten: %v", err)
	}

	// The API changes: --check fails again, gen api follows.
	api.document = `{"v":2}`
	e, _ = r.env(root)
	if err := run(ctx, []string{"gen", "api", "--check"}, e); err == nil {
		t.Error("--check must fail once the API changed")
	}
	if err := run(ctx, []string{"gen", "api"}, e); err != nil {
		t.Fatal(err)
	}
	if got := read(t, types); !strings.Contains(got, `{"v":2}`) {
		t.Errorf("got:\n%s", got)
	}

	// A missing file is out of date, and is written.
	if err := os.Remove(types); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"gen", "api", "--check"}, e); err == nil {
		t.Error("--check must fail without the file")
	}
	if err := run(ctx, []string{"gen", "api"}, e); err != nil {
		t.Fatal(err)
	}
	read(t, types)

	// The package manager of the project runs the generator.
	r.calls = nil
	write(t, filepath.Join(root, frontendDir, "pnpm-lock.yaml"), "")
	e, _ = r.env(root)
	if err := run(ctx, []string{"gen", "api"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "go run . openapi -json", "[frontend] pnpm exec openapi-typescript")
}

func TestGenAPIExplainsWhatIsMissing(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		setup func(t *testing.T) (string, *recorder)
		want  string
	}{
		"outside a project": {
			func(t *testing.T) (string, *recorder) { return t.TempDir(), &recorder{} },
			"not a Go project",
		},
		"no frontend": {
			func(t *testing.T) (string, *recorder) { return plainProject(t) },
			"the project has no JavaScript frontend in frontend/",
		},
		"server-rendered pages": {
			func(t *testing.T) (string, *recorder) { return plainProject(t, "--frontend", "templates") },
			"the project has no JavaScript frontend in frontend/",
		},
		"dependencies not installed": {
			func(t *testing.T) (string, *recorder) {
				root, r, _ := frontendProject(t, true)
				return root, r
			},
			`the dependencies of the frontend are not installed: run "npm install" in frontend/`,
		},
		"no generator among them": {
			func(t *testing.T) (string, *recorder) {
				root, r, _ := frontendProject(t, true)
				write(t, filepath.Join(root, frontendDir, "node_modules", "vite", "package.json"), "{}")
				return root, r
			},
			"openapi-typescript is not installed in frontend/",
		},
		"no Node.js": {
			func(t *testing.T) (string, *recorder) {
				root, r, _ := frontendProject(t, false)
				r.missing = map[string]bool{"npm": true}
				return root, r
			},
			"npm is not installed; install Node.js",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, r := tc.setup(t)
			e, _ := r.env(root)
			err := run(ctx, []string{"gen", "api"}, e)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			r.ran(t)
		})
	}

	// The application does not compile: what the compiler said is the
	// explanation, and the file stays as it is.
	root, r, _ := frontendProject(t, false)
	before := read(t, filepath.Join(root, apiTypesPath(false)))
	r.fail = map[string]string{"go run": "internal/hello/dto.go:12:2: undefined: Thing"}
	e, out := r.env(root)
	err := run(ctx, []string{"gen", "api"}, e)
	if err == nil || !strings.Contains(err.Error(), "the application did not print its OpenAPI document") || !strings.Contains(err.Error(), "undefined: Thing") {
		t.Errorf("got %v", err)
	}
	if !strings.Contains(out.String(), "✖ Generating the API types") {
		t.Errorf("got:\n%s", out)
	}
	if read(t, filepath.Join(root, apiTypesPath(false))) != before {
		t.Error("a failed generation must not touch the file")
	}

	// The generator fails: its output is the explanation.
	r.fail = map[string]string{"npm exec": "Error: Can't parse empty schema"}
	e, _ = r.env(root)
	if err := run(ctx, []string{"gen", "api"}, e); err == nil || !strings.Contains(err.Error(), "Can't parse empty schema") {
		t.Errorf("got %v", err)
	}
}

func TestDevRegeneratesAPITypesAfterABuild(t *testing.T) {
	ctx := context.Background()
	root, r, api := frontendProject(t, false)
	binary := filepath.Join(t.TempDir(), "app")
	types := filepath.Join(root, apiTypesPath(false))

	e, out := r.env(root)
	d := &devAPITypes{e: e}

	// The binary just built is asked for the document; no second compile.
	d.refresh(ctx, binary)
	r.ran(t, binary+" openapi -json", "[frontend] npm exec --no -- openapi-typescript")
	if got := read(t, types); !strings.Contains(got, `{"v":1}`) {
		t.Errorf("got:\n%s", got)
	}
	if !strings.Contains(out.String(), "gosei: the API changed; regenerated frontend/src/api/schema.d.ts") {
		t.Errorf("got:\n%s", out)
	}

	// The same API again: nothing written, nothing said.
	out.Reset()
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(types, old, old); err != nil {
		t.Fatal(err)
	}
	d.refresh(ctx, binary)
	if info, _ := os.Stat(types); !info.ModTime().Equal(old) || out.Len() != 0 {
		t.Errorf("an unchanged API must change nothing; said:\n%s", out)
	}

	// A failure is reported once, not on every rebuild, and stops nothing.
	r.fail = map[string]string{"npm exec": "Error: boom"}
	d.refresh(ctx, binary)
	d.refresh(ctx, binary)
	if n := strings.Count(out.String(), "was not regenerated"); n != 1 || !strings.Contains(out.String(), "boom") {
		t.Errorf("reported %d times:\n%s", n, out)
	}
	// Once it works again, a later failure is news again.
	r.fail = nil
	api.document = `{"v":2}`
	d.refresh(ctx, binary)
	r.fail = map[string]string{"npm exec": "Error: boom"}
	d.refresh(ctx, binary)
	if n := strings.Count(out.String(), "was not regenerated"); n != 2 {
		t.Errorf("reported %d times:\n%s", n, out)
	}

	// A frontend that does not generate its API types is left alone.
	r = &recorder{}
	dir := t.TempDir()
	write(t, filepath.Join(dir, frontendDir, "package.json"), `{"dependencies": {"solid-js": "^1"}}`)
	e, out = r.env(dir)
	(&devAPITypes{e: e}).refresh(ctx, binary)
	r.ran(t)
	if out.Len() != 0 {
		t.Errorf("got:\n%s", out)
	}
}

func TestGenModuleInAProjectWithAFrontend(t *testing.T) {
	ctx := context.Background()
	root, r, _ := frontendProject(t, false)
	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "payments"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	calls := has(t, root, "frontend/src/api/payments.ts",
		"export type Payment = MethodResponse<typeof client, 'get', '/v1/payments/{id}'>",
		"export const paymentQueries", "export const paymentMutations",
		"queryOptions('/v1/payments'", "mutationOptions('post', '/v1/payments')", "from './client'", "from './query'")
	// Its page, in the flat layout: the page and its parts, and the route.
	has(t, root, "frontend/src/pages/PaymentsPage.tsx", "paymentQueries.page", "from '../components/PaymentForm'")
	has(t, root, "frontend/src/components/PaymentList.tsx", "Payment[]")
	has(t, root, "frontend/src/components/PaymentForm.tsx", "paymentMutations.create")
	has(t, root, "frontend/src/components/DeletePaymentButton.tsx", "paymentMutations.delete")
	has(t, root, "frontend/src/routes.ts", "  { path: '/payments', label: 'Payments', load: () => import('./pages/PaymentsPage').then((m) => m.PaymentsPage) },\n  // gosei:pages")
	if strings.Contains(calls, "<%") {
		t.Errorf("unrendered template:\n%s", calls)
	}
	has(t, root, apiTypesPath(false), `{"v":1}`)
	has(t, root, "main.go", "payments.New(),")
	r.ran(t, "go run . openapi -json", "[frontend] npm exec --no -- openapi-typescript")
	for _, want := range []string{"Created internal/payments", "✔ Wrote the module of the API for the frontend · frontend/src/api/payments.ts",
		"✔ Wrote the page of the module · frontend/src/components/DeletePaymentButton.tsx, frontend/src/components/PaymentForm.tsx, frontend/src/components/PaymentList.tsx, frontend/src/pages/PaymentsPage.tsx",
		"✔ Added the page to the routes and the navigation · frontend/src/routes.ts", "✔ Generated the API types · frontend/src/api/schema.d.ts"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// The types cannot be generated: the module and its calls are there all
	// the same, and the command says what to run.
	root, r, _ = frontendProject(t, true)
	types := read(t, filepath.Join(root, apiTypesPath(false)))
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "payments", "--entity", "Charge"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "frontend/src/api/payments.ts", "export type Charge = ", "chargeMutations")
	if read(t, filepath.Join(root, apiTypesPath(false))) != types {
		t.Error("schema.d.ts must be left as it is")
	}
	r.ran(t)
	for _, want := range []string{`– API types · the dependencies of the frontend are not installed: run "npm install" in frontend/`, `run "gosei gen api" once that is fixed`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// The application does not build: the same, with the first line of why.
	root, r, _ = frontendProject(t, false)
	r.fail = map[string]string{"go run": "main.go:3:1: syntax error"}
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "payments"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✖ Generating the API types") || !strings.Contains(out.String(), "the application did not print its OpenAPI document") {
		t.Errorf("got:\n%s", out)
	}

	// A module whose calls would take the place of the client gets none.
	root, r, _ = frontendProject(t, false)
	client := read(t, filepath.Join(root, frontendDir, apiDirFlat, apiClientName))
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "client"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(t, filepath.Join(root, frontendDir, apiDirFlat, apiClientName)) != client {
		t.Error("client.ts must not be overwritten")
	}
	if !strings.Contains(out.String(), `– Frontend calls · a module named "client" would take the place of frontend/src/api/client.ts`) {
		t.Errorf("got:\n%s", out)
	}

	// Without a frontend, a module is only a module.
	root, r = plainProject(t)
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "payments"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t)
	if strings.Contains(out.String(), "frontend") || strings.Contains(out.String(), "API types") {
		t.Errorf("got:\n%s", out)
	}
}

// TestGenModuleInAFrontendWithoutTheSkeleton: a frontend generated before
// the router and the query layer gets the calls of a new module as it got
// them then, and no page; the command says what adopting the skeleton
// brings. The project is the only record of which kind it is.
func TestGenModuleInAFrontendWithoutTheSkeleton(t *testing.T) {
	ctx := context.Background()
	for _, fsd := range []bool{false, true} {
		var root string
		var r *recorder
		if fsd {
			root, r, _ = fsdProject(t)
		} else {
			root, r, _ = frontendProject(t, false)
		}
		// What a frontend of v0.6.0 has in place of the skeleton.
		if err := os.Remove(filepath.Join(root, frontendDir, apiDir(fsd), apiQueryName)); err != nil {
			t.Fatal(err)
		}
		routes := read(t, filepath.Join(root, frontendDir, routesFile(fsd)))
		e, out := r.env(root)
		if err := run(ctx, []string{"gen", "module", "--resource", "payments"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		calls := "frontend/src/api/payments.ts"
		if fsd {
			calls = "frontend/src/entities/payment/api/payments.ts"
			has(t, root, "frontend/src/entities/payment/index.ts", "export { createPayment, latestPayments } from './api/payments'")
		}
		has(t, root, calls, "export async function latestPayments", "export function createPayment", "client.GET('/v1/payments'")
		for _, page := range []string{"frontend/src/pages/PaymentsPage.tsx", "frontend/src/pages/payments"} {
			if _, err := os.Stat(filepath.Join(root, page)); err == nil {
				t.Errorf("fsd=%v: %s must not be written without the skeleton", fsd, page)
			}
		}
		if read(t, filepath.Join(root, frontendDir, routesFile(fsd))) != routes {
			t.Errorf("fsd=%v: the routes must be left alone", fsd)
		}
		if !strings.Contains(out.String(), `"Adopting the skeleton" in the frontend guide`) {
			t.Errorf("fsd=%v: got:\n%s", fsd, out)
		}
	}
}

func TestNewRefusesAFirstModuleNamedLikeTheClient(t *testing.T) {
	r := &recorder{}
	e, _ := r.env(t.TempDir())
	err := run(context.Background(), []string{"new", "shop", "--frontend", "vue", "--first-module", "schema", "--resource", "--no-tidy", "--git=false"}, e)
	if err == nil || !strings.Contains(err.Error(), `a first module named "schema" would take the place of frontend/src/api/schema.ts`) {
		t.Errorf("got %v", err)
	}
	// Without a JavaScript frontend the name is free.
	if err := run(context.Background(), []string{"new", "api", "--first-module", "schema", "--resource", "--no-tidy", "--git=false"}, e); err != nil {
		t.Error(err)
	}
}

func TestAddFrontendGeneratesTheAPITypes(t *testing.T) {
	ctx := context.Background()

	// The project has two modules; the start page calls the first, and the
	// types cover both — they are generated, not taken from the template.
	root, r := plainProject(t)
	e, _ := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{document: `{"modules":["hello","orders"]}`}
	r.calls = nil
	r.onRun = func(c command) error {
		if c.String() == "npm install" {
			// What npm install leaves behind.
			write(t, filepath.Join(c.dir, "node_modules", openapiTypescript, "package.json"), "{}")
		}
		return api.run(c)
	}
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "frontend", "svelte"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t, "[frontend] npm install", "go run . openapi -json", "[frontend] npm exec --no -- openapi-typescript")
	has(t, root, apiTypesPath(false), apiTypesHeader, `{"modules":["hello","orders"]}`)
	has(t, root, "frontend/src/api/hello.ts", "helloQueries")
	if _, err := os.Stat(filepath.Join(root, "frontend/src/api/orders.ts")); err == nil {
		t.Error("only the module of the start page gets its calls written")
	}
	if !strings.Contains(out.String(), "✔ Generated the API types · frontend/src/api/schema.d.ts") {
		t.Errorf("got:\n%s", out)
	}

	// Without the dependencies there is nothing to generate with: no
	// schema.d.ts is left behind that might not describe this project, and
	// the command says what to do.
	root, r = plainProject(t)
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "frontend", "astro", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(root, apiTypesPath(false))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("schema.d.ts must not be left behind: %v", err)
	}
	has(t, root, "frontend/src/api/client.ts", "createClient<paths>()")
	for _, want := range []string{"– API types · the dependencies of the frontend are not installed", `The frontend does not type-check without frontend/src/api/schema.d.ts: run "gosei gen api"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	r.ran(t)
}

// Every package manager runs the generator out of the project's own
// dependencies, never from the network.
func TestLocalBinary(t *testing.T) {
	for manager, want := range map[string]string{
		"npm":  "exec --no -- openapi-typescript",
		"pnpm": "exec openapi-typescript",
		"yarn": "run openapi-typescript",
		"bun":  "run openapi-typescript",
	} {
		if got := strings.Join(localBinary(manager, openapiTypescript), " "); got != want {
			t.Errorf("%s: %q, want %q", manager, got, want)
		}
	}
}
