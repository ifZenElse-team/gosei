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
				has(t, root, "AGENTS.md", "`modules.md`", "gosei modules --check", "a module: one package", "only what its `api.go`", "architecture_test.go")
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

// flatModule writes a module without a contract, as somebody writes one by
// hand: no api.go.
func flatModule(t *testing.T, root, name string) {
	t.Helper()
	write(t, filepath.Join(root, "internal", name, "module.go"), "package "+name+"\n\ntype Module struct{}\n\nfunc New() *Module { return &Module{} }\n\nfunc (m *Module) Name() string { return \""+name+"\" }\n")
	write(t, filepath.Join(root, "internal", name, "dto.go"), "package "+name+"\n\ntype CreateLegacyRequest struct {\n\tName string `json:\"name\"`\n}\n")
	write(t, filepath.Join(root, "internal", name, "repository.go"), "package "+name+"\n\n// repository keeps the module's data in memory: enough to run.\ntype repository struct{}\n")
}

// A generated module is written next to a flat one, which is left as it is,
// and the commands that look into modules find files in both.
func TestFlatModulesNextToNewOnes(t *testing.T) {
	ctx := context.Background()
	root, r := plainProject(t, "--first-module", "")
	flatModule(t, root, "legacy")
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
	// generated API, flat or not — with UUID keys: one with other IDs is
	// not called.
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
