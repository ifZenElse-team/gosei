package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/archtest"
)

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const module = "package %s\n\ntype Module struct{}\n\nfunc (m *Module) Name() string { return \"%s\" }\n"

func project(t *testing.T, cascade bool) string {
	action := ""
	if cascade {
		action = " ON DELETE CASCADE"
	}
	return writeProject(t, map[string]string{
		"go.mod":                    "module example.com/shop\n",
		"internal/users/module.go":  strings.ReplaceAll(module, "%s", "users"),
		"internal/users/api.go":     "package users\n",
		"internal/orders/module.go": "package orders\n\nimport _ \"example.com/shop/internal/users\"\n\ntype Module struct{}\n\nfunc (m *Module) Name() string { return \"orders\" }\n",
		"migrations/00001_init.sql": "-- +goose Up\nCREATE TABLE users (id bigserial PRIMARY KEY);\n" +
			"CREATE TABLE orders (id bigserial PRIMARY KEY, user_id bigint REFERENCES users (id)" + action + ");\n",
	})
}

func TestDescribe(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{project(t, false)}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	want := `orders  (flat: everything it exports is reachable)
  depends on  users
  tables      orders

users  (one package, its contract in api.go)
  depends on  —
  tables      users

No violations of the module boundaries.
`
	if out.String() != want {
		t.Errorf("got:\n%s", out.String())
	}
}

// The packages of internal/ that are not modules are listed, so that what
// the check does not look into is visible.
func TestDescribeListsThePackagesThatAreNotModules(t *testing.T) {
	dir := project(t, false)
	for _, f := range []string{"internal/access/access.go", "internal/ui/ui.go", "internal/testkit/sub/kit.go"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package "+filepath.Base(filepath.Dir(p))+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "internal", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "\nPackages of internal/ that are not modules (not checked): access, testkit, ui\n") {
		t.Errorf("got:\n%s", out.String())
	}
	p, err := archtest.Describe(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Packages, []string{"access", "testkit", "ui"}) {
		t.Errorf("Packages = %q", p.Packages)
	}
}

// A module with the closed part of an earlier layout is not described as
// one package.
func TestDescribeNamesAClosedPart(t *testing.T) {
	dir := project(t, false)
	p := filepath.Join(dir, "internal", "users", "internal", "core", "dto.go")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("package core\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{"users  (not one package: the files of internal/users/internal/core belong in internal/users)\n", "1 violation of the module boundaries"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code := run([]string{"-check", dir}, &out, &errOut); code != 1 || !strings.Contains(out.String(), "[closed-part]") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

func TestDescribeEvents(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"go.mod":  "module example.com/shop\n",
		"main.go": "package main\n\nfunc main() {}\n",
		"internal/orders/module.go": strings.ReplaceAll(module, "%s", "orders") +
			"\ntype Created struct{}\n\nfunc (Created) EventName() string { return \"orders.created\" }\n" +
			"\ntype Cancelled struct{}\n\nfunc (Cancelled) EventName() string { return \"orders.cancelled\" }\n",
		"internal/notifications/module.go": "package notifications\n\nimport (\n\t\"context\"\n\n\t\"example.com/shop/internal/orders\"\n)\n\n" +
			"type Module struct{}\n\nfunc (m *Module) Name() string { return \"notifications\" }\n\nfunc (m *Module) Subscribe(any) {}\n\n" +
			"func (m *Module) created(ctx context.Context, e orders.Created) error { return nil }\n\n" +
			"type Settled struct{}\n\nfunc (Settled) EventName() string { return \"notifications.settled\" }\n\n" +
			"func (m *Module) settled(ctx context.Context, e Settled) error { return nil }\n\n" +
			"type Notify struct{}\n\nfunc (Notify) JobName() string { return \"notifications.notify\" }\n",
	})
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	want := `notifications  (flat: everything it exports is reachable)
  depends on  orders
  tables      —
  publishes   notifications.settled → notifications
  subscribes  notifications.settled (from notifications); orders.created (from orders)
  jobs        notifications.notify

orders  (flat: everything it exports is reachable)
  depends on  —
  tables      —
  publishes   orders.cancelled → no subscriber; orders.created → notifications

No violations of the module boundaries.
`
	if out.String() != want {
		t.Errorf("got:\n%s", out.String())
	}
}

func TestCheck(t *testing.T) {
	dir := project(t, true)
	var out, errOut bytes.Buffer
	// Without -check the violations are counted, and the exit status is 0.
	if code := run([]string{dir}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `1 violation of the module boundaries: run "gosei modules --check"`) {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
	out.Reset()
	if code := run([]string{"-check", dir}, &out, &errOut); code != 1 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(out.String(), "migrations/00001_init.sql:3: foreign key orders(user_id) → users has ON DELETE CASCADE") ||
		!strings.Contains(out.String(), "[foreign-key-action]") {
		t.Errorf("got:\n%s", out.String())
	}

	out.Reset()
	if code := run([]string{"-check", project(t, false)}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "No violations") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

func TestJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-json", project(t, true)}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var p archtest.Project
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Modules) != 2 || p.Modules[0].Name != "orders" || p.Modules[1].Shape != archtest.Single || len(p.Violations) != 1 {
		t.Errorf("got %+v", p)
	}
}

func TestErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{t.TempDir()}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "go.mod") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
	if code := run([]string{"a", "b"}, &out, &errOut); code != 2 {
		t.Errorf("exit %d", code)
	}
}
