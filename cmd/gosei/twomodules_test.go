package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// guideExample reads the example of "Modules and their boundaries"
// (docs/modules.md): the code blocks that follow a "<!-- file: path -->"
// line are whole files, those that follow "<!-- excerpt: path -->" are
// parts of files. The test below builds the example from them, so the guide
// shows code that compiles and passes.
func guideExample(t *testing.T) (files, excerpts map[string]string) {
	t.Helper()
	guide := read(t, filepath.Join("..", "..", "docs", "modules.md"))
	block := regexp.MustCompile("(?s)<!-- (file|excerpt): (\\S+) -->\n```[a-z]*\n(.*?)```\n")
	files, excerpts = map[string]string{}, map[string]string{}
	for _, m := range block.FindAllStringSubmatch(guide, -1) {
		if m[1] == "file" {
			files[m[2]] = m[3]
		} else {
			excerpts[m[2]] = m[3]
		}
	}
	if len(files) != 4 || len(excerpts) != 4 {
		t.Fatalf("the example of docs/modules.md: %d files, %d excerpts", len(files), len(excerpts))
	}
	return files, excerpts
}

// replace changes a generated file of the project, failing when the text
// to change is not there: then the template changed, and so must the guide.
func replace(t *testing.T, root, file string, pairs ...string) {
	t.Helper()
	content := read(t, filepath.Join(root, file))
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(content, pairs[i]) {
			t.Fatalf("%s has no %q:\n%s", file, pairs[i], content)
		}
		content = strings.Replace(content, pairs[i], pairs[i+1], 1)
	}
	write(t, filepath.Join(root, file), content)
}

// TestTwoModules builds the example of the guide for real: orders depends
// on the contract of users and refers to its table. The project builds and
// passes its tests, the architecture test included; then each way of
// breaking the boundaries fails with a message a person can act on.
func TestTwoModules(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(ctx, []string{"new", "shop", "--db", "pgx", "--first-module", "", "--module", "example.com/shop", "--local", repo, "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	project, out := testEnv(root)
	for _, name := range []string{"users", "orders"} {
		if err := run(ctx, []string{"gen", "module", name}, project); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}

	// The example of the guide.
	files, excerpts := guideExample(t)
	for file, content := range files {
		write(t, filepath.Join(root, file), content)
	}
	replace(t, root, "internal/users/module.go",
		"type Module struct {\n\thandler *core.Handler\n}", "type Module struct {\n\tservice *core.Service\n\thandler *core.Handler\n}",
		"\treturn &Module{handler: core.NewHandler(service)}", "\treturn &Module{service: service, handler: core.NewHandler(service)}")
	replace(t, root, "internal/orders/internal/core/service.go",
		"type Service struct {\n\trepo Repository\n}", "type Service struct {\n\trepo  Repository\n\tusers Users\n}",
		"func NewService(repo Repository) *Service {\n\treturn &Service{repo: repo}\n}", "func NewService(repo Repository, users Users) *Service {\n\treturn &Service{repo: repo, users: users}\n}")
	replace(t, root, "internal/orders/module.go",
		"func New(db *data.DB) *Module {\n\tservice := core.NewService(core.NewRepository(db))", "func New(db *data.DB, users core.Users) *Module {\n\tservice := core.NewService(core.NewRepository(db), users)")
	replace(t, root, "internal/orders/internal/core/handler_test.go",
		"\t\"example.com/shop/internal/orders/internal/core\"\n", "\t\"example.com/shop/internal/orders/internal/core\"\n\t\"example.com/shop/internal/users\"\n",
		"orders.New(db)", "orders.New(db, users.New(db))")
	replace(t, root, "main.go",
		"\tapp.Use(\n\t\tusers.New(db),\n\t\torders.New(db),\n", "\tusersModule := users.New(db)\n\tapp.Use(\n\t\tusersModule,\n\t\torders.New(db, usersModule),\n")
	for file, excerpt := range excerpts {
		if !strings.Contains(read(t, filepath.Join(root, file)), excerpt) {
			t.Errorf("%s does not hold what the guide shows:\n%s\n--- the file:\n%s", file, excerpt, read(t, filepath.Join(root, file)))
		}
	}

	goCmd := func(args ...string) (string, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	mustGo := func(args ...string) string {
		t.Helper()
		output, err := goCmd(args...)
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return output
	}
	mustGo("mod", "tidy")
	mustGo("vet", "./...")
	if unformatted := strings.TrimSpace(mustGo("fmt", "./...")); unformatted != "" {
		t.Errorf("not gofmt-ed: %s", unformatted)
	}
	result := mustGo("test", "-count=1", "-v", "./...")
	for _, want := range []string{"--- PASS: TestArchitecture", "--- PASS: TestBuyer", "--- PASS: TestCreateGetAndList"} {
		if !strings.Contains(result, want) {
			t.Errorf("the tests lack %q:\n%s", want, result)
		}
	}
	if strings.Contains(result, "SKIP") || strings.Contains(result, "FAIL") {
		t.Errorf("the tests of the example did not all run and pass:\n%s", result)
	}

	// gosei modules, for real: the program of the project's gosei.
	var listing bytes.Buffer
	project.stdout = &listing
	if err := run(ctx, []string{"modules"}, project); err != nil {
		t.Fatal(err)
	}
	want := "orders  (contract in api.go, the rest closed in internal/)\n  depends on  users\n  tables      orders\n\n" +
		"users  (contract in api.go, the rest closed in internal/)\n  depends on  —\n  tables      users\n\nNo violations of the module boundaries.\n"
	if listing.String() != want {
		t.Errorf("gosei modules:\n%s", listing.String())
	}
	listing.Reset()
	if err := run(ctx, []string{"modules", "--check"}, project); err != nil {
		t.Errorf("gosei modules --check: %v\n%s", err, listing.String())
	}

	// Each way of breaking the rules, one at a time.
	architecture := func(want ...string) {
		t.Helper()
		output, err := goCmd("test", "-count=1", "-run", "TestArchitecture", ".")
		if err == nil {
			t.Fatalf("the architecture test passed; want %q", want)
		}
		for _, w := range want {
			if !strings.Contains(output, w) {
				t.Errorf("the failure lacks %q:\n%s", w, output)
			}
		}
		t.Logf("architecture test:\n%s", output)
	}
	migration := filepath.Join(root, "migrations", "00003_add_user_to_orders.sql")
	original := read(t, migration)

	// 1. A key that cascades.
	write(t, migration, strings.Replace(original, "REFERENCES users (id);", "REFERENCES users (id) ON DELETE CASCADE;", 1))
	architecture("migrations/00003_add_user_to_orders.sql:2: foreign key orders(user_id) → users has ON DELETE CASCADE",
		"Write ON DELETE RESTRICT or leave the action out")
	listing.Reset()
	if err := run(ctx, []string{"modules", "--check"}, project); err == nil || !strings.Contains(err.Error(), "the module boundaries are broken") ||
		!strings.Contains(listing.String(), "has ON DELETE CASCADE") {
		t.Errorf("gosei modules --check: %v\n%s", err, listing.String())
	}
	write(t, migration, original)

	// 2. A key against the dependency: users does not import orders.
	reverse := filepath.Join(root, "migrations", "00004_add_last_order_to_users.sql")
	write(t, reverse, "-- +goose Up\nALTER TABLE users ADD COLUMN last_order_id bigint REFERENCES orders (id);\n\n-- +goose Down\nALTER TABLE users DROP COLUMN last_order_id;\n")
	architecture("migrations/00004_add_last_order_to_users.sql:2: foreign key users(last_order_id) → orders: users does not depend on orders",
		"drop the key and keep the ID as a plain column")
	if err := os.Remove(reverse); err != nil {
		t.Fatal(err)
	}

	// 3. orders reading the table of users.
	peek := filepath.Join(root, "internal", "orders", "internal", "core", "peek.go")
	write(t, peek, "package core\n\nconst buyerName = \"SELECT name FROM users WHERE id = $1\"\n")
	architecture(`internal/orders/internal/core/peek.go:3: orders names the table "users" (after FROM), which belongs to users`,
		"Get the data through the contract of users (internal/users/api.go)")

	// 4. orders importing the closed part of users: the compiler refuses.
	write(t, peek, "package core\n\nimport _ \"example.com/shop/internal/users/internal/core\"\n")
	output, err := goCmd("build", "./...")
	if err == nil || !strings.Contains(output, "use of internal package example.com/shop/internal/users/internal/core not allowed") {
		t.Errorf("the compiler must refuse the import: %v\n%s", err, output)
	}
	t.Logf("go build:\n%s", output)
	if err := os.Remove(peek); err != nil {
		t.Fatal(err)
	}
	mustGo("test", "-count=1", "-run", "TestArchitecture", ".")
}
