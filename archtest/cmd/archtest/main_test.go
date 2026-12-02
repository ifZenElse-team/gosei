package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
		"go.mod":                            "module example.com/shop\n",
		"internal/users/module.go":          strings.ReplaceAll(module, "%s", "users"),
		"internal/users/internal/core/x.go": "package core\n",
		"internal/orders/module.go":         "package orders\n\nimport _ \"example.com/shop/internal/users\"\n\ntype Module struct{}\n\nfunc (m *Module) Name() string { return \"orders\" }\n",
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

users  (contract in api.go, the rest closed in internal/)
  depends on  —
  tables      users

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
	if len(p.Modules) != 2 || p.Modules[0].Name != "orders" || p.Modules[1].Shape != archtest.Closed || len(p.Violations) != 1 {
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
