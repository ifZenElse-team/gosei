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

// A generated module is its assembly and contract in the root package and
// everything else in internal/core, for every storage, with and without
// pages; the templates of the pages stay next to module.go.
func TestGeneratedModuleShape(t *testing.T) {
	closed := []string{"internal/core/dto.go", "internal/core/handler.go", "internal/core/handler_test.go", "internal/core/repository.go", "internal/core/service.go"}
	for _, db := range []string{dbNone, dbPgx, dbGorm} {
		for _, frontend := range []string{feNone, feTemplates} {
			t.Run(db+"-"+frontend, func(t *testing.T) {
				dir := t.TempDir()
				e, out := testEnv(dir)
				if err := run(context.Background(), []string{"new", "shop", "--db", db, "--frontend", frontend, "--first-module", "orders", "--no-tidy", "--git=false"}, e); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				root := filepath.Join(dir, "shop")
				want := append([]string{"api.go"}, closed...)
				if frontend == feTemplates {
					want = append(want, "internal/core/pages.go", "internal/core/pages_test.go", "templates/index.html")
				}
				want = append(want, "module.go")
				slices.Sort(want)
				if got := moduleTree(t, filepath.Join(root, "internal", "orders")); !slices.Equal(got, want) {
					t.Errorf("internal/orders:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
				}
				has(t, root, "architecture_test.go", "archtest.Verify(t, \".\")", `"github.com/ifzenelse-team/gosei/archtest"`)
				has(t, root, "internal/orders/module.go", `"shop/internal/orders/internal/core"`, "m.handler.Create")
				has(t, root, "AGENTS.md", "`modules.md`", "gosei modules --check", "internal/core/", "Never import another module's `internal/`")
				has(t, root, "README.md", "gosei modules", "architecture_test.go")
				if db != dbNone {
					has(t, root, "AGENTS.md", "A table belongs to the module it is named after", "ON DELETE RESTRICT")
				}
				if frontend == feTemplates {
					has(t, root, "internal/orders/module.go", "//go:embed templates/*.html", "func (m *Module) Templates() fs.FS")
					has(t, root, "AGENTS.md", "`internal/orders/templates/index.html` is the\n  page `orders/index`")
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
// and the commands that look into modules find files in both.
func TestFlatModulesNextToNewOnes(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t, "--first-module", "")
	legacyModule(t, root, "legacy")
	main := read(t, filepath.Join(root, "main.go"))
	write(t, filepath.Join(root, "main.go"), strings.Replace(main, "\t// gosei:modules", "\t\tlegacy.New(),\n\t// gosei:modules", 1))
	before := moduleTree(t, filepath.Join(root, "internal", "legacy"))

	e, out := r.env(root)
	if err := run(ctx, []string{"gen", "module", "orders"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/orders/internal/core/service.go", "package core")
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
	if !strings.Contains(out.String(), "calls the API of the legacy module") {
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
	has(t, root, "internal/orders/internal/core/repository.go", "keeps the module's data in memory")

	// A module created now uses the database, in the current shape.
	e, out = r.env(root)
	if err := run(ctx, []string{"gen", "module", "invoices"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "internal/invoices/internal/core/repository.go", "r.db.Conn(ctx)")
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
	agents := has(t, root, "AGENTS.md", "frontend/", "dto.go           the API contract", "| Frontend | React, flat layout |", "<!-- gosei:generated format=1 kind=app ")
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
	agents = has(t, root, "AGENTS.md", "dto.go           the API contract", "| Authentication | gateway headers (`auth/gateway`) |")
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
	has(t, root, "AGENTS.md", "frontend/", "`web.Invalid(web.FieldError(\"body.slug\", message, value), …)`",
		"`web.ErrorCodes(http.StatusNotFound, core.CodeNotFound)`",
		"| `httpclient.md` |", "Never `http.DefaultClient`",
		"| `jobs.md` |", "**Never do slow work in a\n  request**", "**job handlers must be idempotent**", "**Do work in the background**",
		"| Kind | app — a full application |", "<!-- gosei:generated format=1 kind=app ")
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
	has(t, root, "AGENTS.md", "frontend/", "modules.md", "internal/core", "| `events.md` |", "**handlers must be idempotent**",
		"**Never publish from inside\n    another module's transaction.**", "<!-- gosei:generated format=1 kind=app ")
	has(t, root, "README.md", "\"Events\" in the\nguide", "<!-- gosei:generated format=1 kind=app ")
}
