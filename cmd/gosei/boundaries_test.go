package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// moduleTree lists the files of a module, relative to it.
func moduleTree(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A generated module is one package — its assembly, its contract and the
// rest next to them — for every storage, with and without pages; what only
// the module uses is unexported.
func TestGeneratedModuleShape(t *testing.T) {
	rest := []string{"dto.go", "handler.go", "handler_test.go", "repository.go", "service.go"}
	for _, db := range []string{dbNone, dbPgx, dbGorm} {
		for _, frontend := range []string{feNone, feTemplates} {
			t.Run(db+"-"+frontend, func(t *testing.T) {
				dir := t.TempDir()
				e, out := testEnv(dir)
				if err := run(context.Background(), []string{"new", "shop", "--db", db, "--frontend", frontend, "--first-module", "orders", "--resource", "--no-tidy", "--git=false"}, e); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				root := filepath.Join(dir, "shop")
				want := append([]string{"api.go"}, rest...)
				if frontend == feTemplates {
					want = append(want, "pages.go", "pages_test.go")
				}
				want = append(want, "module.go")
				slices.Sort(want)
				if got := moduleTree(t, filepath.Join(root, "internal", "orders")); !slices.Equal(got, want) {
					t.Errorf("internal/orders:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
				}
				has(t, root, "architecture_test.go", "archtest.Verify(t, \".\")", `"github.com/ifzenelse-team/gosei/archtest"`)
				has(t, root, "internal/orders/module.go", "handler *handler", "newService(newRepository(", "m.handler.create", "web.Errors(errNotFound)")
				has(t, root, "internal/orders/service.go", "package orders", "type service struct", "errNotFound  = problem.NotFound(")
				has(t, root, "internal/orders/repository.go", "type repository struct", "func newRepository(")
				has(t, root, "internal/orders/handler_test.go", "package orders_test", "orders.CreateOrderRequest")
				agents := has(t, root, "AGENTS.md", "`modules.md`", "gosei modules --check", "a module: one package", "only what its `api.go`", "architecture_test.go")
				if strings.Contains(agents, "internal/core") {
					t.Error("AGENTS.md of a new project describes a closed part it does not have")
				}
				has(t, root, "README.md", "the boundaries between the modules included")
				if db != dbNone {
					has(t, root, "AGENTS.md", "A table belongs to the module it is named after", "never cascades")
				}
				if frontend == feTemplates {
					has(t, root, "templates/orders/index.html", `{{define "panel"}}`)
					has(t, root, "internal/orders/module.go", "func (m *Module) Nav() []view.Link")
					has(t, root, "AGENTS.md", "templates/       the pages", "**A module renders only its own pages**")
				}
			})
		}
	}
}

// legacyModule writes a flat module of the kind gosei generated before
// modules had a contract: everything in internal/<name>.
func legacyModule(t *testing.T, root, name string) {
	t.Helper()
	write(t, filepath.Join(root, "internal", name, "module.go"), "package "+name+"\n\ntype Module struct{}\n\nfunc New() *Module { return &Module{} }\n\nfunc (m *Module) Name() string { return \""+name+"\" }\n")
	write(t, filepath.Join(root, "internal", name, "dto.go"), "package "+name+"\n\ntype CreateLegacyRequest struct {\n\tName string `json:\"name\"`\n}\n")
	write(t, filepath.Join(root, "internal", name, "repository.go"), "package "+name+"\n\n// repository keeps the module's data in memory: enough to run.\ntype repository struct{}\n")
}

// A project whose modules are flat gets new modules of the current shape,
// which keep their files in the same places, and the commands that look
// into modules find files in both.
func TestFlatModulesNextToNewOnes(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t, "--first-module", "")
	legacyModule(t, root, "legacy")
	main := read(t, filepath.Join(root, "main.go"))
	write(t, filepath.Join(root, "main.go"), strings.Replace(main, "\t// gosei:modules", "\t\tlegacy.New(),\n\t// gosei:modules", 1))
	before := moduleTree(t, filepath.Join(root, "internal", "legacy"))

	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/orders/service.go", "package orders")
	has(t, root, "internal/orders/api.go", "package orders")
	if after := moduleTree(t, filepath.Join(root, "internal", "legacy")); !slices.Equal(before, after) {
		t.Errorf("the flat module was touched: %v", after)
	}

	// The start page of a frontend calls the first module with the
	// generated API, flat or not — with UUID keys: one generated before
	// them, with int64 IDs and a list oldest first, is not called.
	write(t, filepath.Join(root, "internal", "legacy", "dto.go"), read(t, filepath.Join(root, "internal", "legacy", "dto.go"))+
		"\ntype LegacyResponse struct {\n\tID   int64  `json:\"id\"`\n\tName string `json:\"name\"`\n}\n")
	if got, entity := demoModule(root, false); got != "orders" || entity != "Order" {
		t.Errorf("demoModule = %q, %q: a module with int64 IDs must be passed over", got, entity)
	}
	write(t, filepath.Join(root, "internal", "legacy", "dto.go"), strings.Replace(read(t, filepath.Join(root, "internal", "legacy", "dto.go")),
		"ID   int64  `json:\"id\"`", "ID   uuid.UUID `json:\"id\"`", 1))
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "frontend", "vue", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "the API of legacy in the frontend") {
		t.Errorf("the flat module must be found:\n%s", out)
	}
	if got, _ := demoModule(root, false); got != "legacy" {
		t.Errorf("demoModule = %q", got)
	}
	write(t, filepath.Join(root, "main.go"), strings.Replace(read(t, filepath.Join(root, "main.go")), "legacy.New(),", "", 1))
	if got, entity := demoModule(root, false); got != "orders" || entity != "Order" {
		t.Errorf("demoModule = %q, %q: the new shape must be found", got, entity)
	}

	// Both keep their data in memory, and add db says so for both.
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "db", "pgx", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "In memory      legacy, orders — existing modules are not rewritten") {
		t.Errorf("add db must find both in-memory modules:\n%s", out)
	}
	has(t, root, "internal/legacy/repository.go", "keeps the module's data in memory")
	has(t, root, "internal/orders/repository.go", "keeps the module's data in memory")

	// A module created now uses the database, in the current shape.
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "invoices"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/invoices/repository.go", "r.db.Conn(ctx)")
	has(t, root, "migrations/00001_create_invoices.sql", "CREATE TABLE invoices")
}

// README.md and AGENTS.md written before modules had a contract are still
// recognised as generated, and are regenerated describing flat modules,
// with the marker of the current form.
func TestDocumentsOfFlatModulesAreKept(t *testing.T) {
	root, r := plainProject(t)
	// A project of flat modules has no architecture test: it is what tells
	// the shape once the documents carry the marker.
	if err := os.Remove(filepath.Join(root, "architecture_test.go")); err != nil {
		t.Fatal(err)
	}
	state, err := inspectProject(root)
	if err != nil {
		t.Fatal(err)
	}
	flat := state.data()
	flat.ModuleContracts, flat.Events = false, false
	for _, name := range []string{"README.md", "AGENTS.md"} {
		content, err := renderFile("templates/legacy", name, flat)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(root, name), string(content))
	}
	e, out := r.env(root)
	if err := run(context.Background(), []string{"add", "frontend", "react", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
		t.Errorf("the documents must be recognised:\n%s", out)
	}
	agents := has(t, root, "AGENTS.md", "frontend/", "a module: module.go, dto.go, handler.go", "| Frontend | React, flat layout |", "<!-- gosei:generated format=2 kind=app ")
	for _, unwanted := range []string{"modules.md", "internal/core", "gosei modules"} {
		if strings.Contains(agents, unwanted) {
			t.Errorf("AGENTS.md of flat modules mentions %q", unwanted)
		}
	}

	// From then on the marker recognises them, still flat.
	e, out = r.env(root)
	if err := run(context.Background(), []string{"add", "auth", "gateway"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
		t.Errorf("the documents must be recognised by their marker:\n%s", out)
	}
	agents = has(t, root, "AGENTS.md", "a module: module.go, dto.go, handler.go", "| Authentication | gateway headers (`auth/gateway`) |")
	if strings.Contains(agents, "internal/core") {
		t.Error("the documents of flat modules must stay flat")
	}
}

// AGENTS.md as v0.5.0 wrote it, without web.Invalid and web.ErrorCodes, is
// recognised as generated and brought up to date, in the current form with
// the marker.
func TestDocumentsWithoutErrorCodesAreUpdated(t *testing.T) {
	root, r := plainProject(t)
	state, err := inspectProject(root)
	if err != nil {
		t.Fatal(err)
	}
	before := state.data()
	before.PreErrorCodes = true
	content, err := renderFile("templates/legacy", "AGENTS.md", before)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "web.ErrorCodes") || strings.Contains(string(content), "httpclient") ||
		strings.Contains(string(content), "jobs.md") {
		t.Fatal("the rendering of v0.5.0 must not describe web.ErrorCodes, httpclient or jobs")
	}
	write(t, filepath.Join(root, "AGENTS.md"), string(content))
	e, out := r.env(root)
	if err := run(context.Background(), []string{"add", "frontend", "react", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
		t.Errorf("the documents must be recognised:\n%s", out)
	}
	has(t, root, "AGENTS.md", "frontend/", "| `httpclient.md` |", "| `jobs.md` |", "| `http.md` |",
		"| Kind | app — a full application |", "<!-- gosei:generated format=2 kind=app ")
}

// README.md and AGENTS.md written before events were described are still
// recognised as generated, and come out in the current form, which
// describes events to every project whose modules have a contract.
func TestDocumentsWithoutEventsAreUpdated(t *testing.T) {
	root, r := plainProject(t)
	state, err := inspectProject(root)
	if err != nil {
		t.Fatal(err)
	}
	before := state.data()
	before.Events = false
	for _, name := range []string{"README.md", "AGENTS.md"} {
		content, err := renderFile("templates/legacy", name, before)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(content), "events.md") {
			t.Fatalf("the rendering before events must not describe them:\n%s", content)
		}
		write(t, filepath.Join(root, name), string(content))
	}
	e, out := r.env(root)
	if err := run(context.Background(), []string{"add", "frontend", "react", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
		t.Errorf("the documents must be recognised:\n%s", out)
	}
	has(t, root, "AGENTS.md", "frontend/", "modules.md", "a module: one package", "| `events.md` |", "<!-- gosei:generated format=2 kind=app ")
	has(t, root, "README.md", "the boundaries between the modules included", "<!-- gosei:generated format=2 kind=app ")
}

// closedModule writes a module of the shape gosei v0.5.0 to v0.8.0
// generated: module.go and api.go in internal/<name>, the rest in its
// closed part internal/<name>/internal/core.
func closedModule(t *testing.T, root, module, name string) {
	t.Helper()
	write(t, filepath.Join(root, "internal", name, "module.go"), "package "+name+"\n\nimport \""+module+"/internal/"+name+"/internal/core\"\n\n"+
		"type Module struct{ service *core.Service }\n\nfunc New() *Module { return &Module{service: core.NewService()} }\n\nfunc (m *Module) Name() string { return \""+name+"\" }\n")
	write(t, filepath.Join(root, "internal", name, "api.go"), "package "+name+"\n\n// Ping is the contract.\nfunc (m *Module) Ping() string { return m.service.Ping() }\n")
	write(t, filepath.Join(root, "internal", name, "internal", "core", "service.go"), "package core\n\ntype Service struct{}\n\n"+
		"func NewService() *Service { return &Service{} }\n\nfunc (s *Service) Ping() string { return \"pong\" }\n")
	write(t, filepath.Join(root, "internal", name, "internal", "core", "repository.go"), "package core\n\n// Repository keeps the module's data in memory, lost on restart.\ntype Repository struct{}\n")
}

// A project generated by gosei v0.5.0 to v0.8.0 keeps its modules with a
// closed part: new ones are of one package next to them, the commands that
// look into modules find files in both, and the documents describe both
// shapes — and only the current one once no module has a closed part.
func TestClosedModulesNextToNewOnes(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t, "--first-module", "")
	closedModule(t, root, "shop", "legacy")
	main := read(t, filepath.Join(root, "main.go"))
	write(t, filepath.Join(root, "main.go"), strings.Replace(main, "\t// gosei:modules", "\t\tlegacy.New(),\n\t// gosei:modules", 1))
	before := moduleTree(t, filepath.Join(root, "internal", "legacy"))
	if state, err := inspectProject(root); err != nil || !state.data().ClosedModules {
		t.Fatalf("the closed part is not seen: %v", err)
	}

	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/orders/service.go", "package orders")
	if exists(filepath.Join(root, "internal", "orders", "internal")) {
		t.Error("a new module got a closed part")
	}
	if after := moduleTree(t, filepath.Join(root, "internal", "legacy")); !slices.Equal(before, after) {
		t.Errorf("the closed module was touched: %v", after)
	}
	e, out = r.env(root)
	if err := run(ctx, []string{"docs"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "AGENTS.md", "a module: one package", "internal/core/   in the modules generated by gosei v0.5.0 to v0.8.0",
		"A module with\n  `internal/<name>/internal/core/` keeps that shape")
	if got := modulesInMemory(root); !slices.Equal(got, []string{"legacy", "orders"}) {
		t.Errorf("the modules in memory: %v", got)
	}

	// Without a closed part left, the documents describe the one shape.
	if err := os.RemoveAll(filepath.Join(root, "internal", "legacy")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "main.go"), strings.Replace(read(t, filepath.Join(root, "main.go")), "legacy.New(),", "", 1))
	e, out = r.env(root)
	if err := run(ctx, []string{"docs"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if agents := read(t, filepath.Join(root, "AGENTS.md")); strings.Contains(agents, "internal/core") {
		t.Errorf("AGENTS.md describes a closed part the project no longer has:\n%s", agents)
	}
}
