package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// closePart gives the module hello of a project the closed part gosei wrote
// up to v0.8.0.
func closePart(t *testing.T, root string) (file string) {
	t.Helper()
	file = filepath.Join(root, "internal", "hello", "internal", "core", "dto.go")
	write(t, file, "package core\n\ntype HelloResponse struct{}\n")
	return file
}

// What an earlier layout leaves is found by what only gosei wrote; a
// project as gosei writes it has none, with every kind of pages.
func TestEarlierLayout(t *testing.T) {
	for _, extra := range [][]string{nil, {"--frontend", "templates"}} {
		root, _ := plainProject(t, extra...)
		if got := earlierLayout(root); got != nil {
			t.Errorf("%v: a new project: %q", extra, got)
		}
	}

	root, _ := plainProject(t)
	core := closePart(t, root)
	write(t, filepath.Join(root, "internal", "site", "templates", "layout.html"), "x")
	write(t, filepath.Join(root, "internal", "orders", "module.go"), "package orders\n\nfunc (m *Module) Templates() fs.FS { return templates }\n")
	// Not gosei's: the templates of a module's mails, a helper package.
	write(t, filepath.Join(root, "internal", "mails", "templates", "welcome.html"), "x")
	write(t, filepath.Join(root, "internal", "mails", "internal", "mime", "mime.go"), "package mime\n")
	got := earlierLayout(root)
	for i, want := range []string{"internal/hello/internal/core: ", "internal/orders/module.go: ", "internal/site/templates: "} {
		if len(got) != 3 || !strings.HasPrefix(got[i], want) {
			t.Fatalf("got %q", got)
		}
	}
	write(t, core, "// archtest:allow by design\npackage core\n")
	if got := earlierLayout(root); len(got) != 2 {
		t.Errorf("an accepted finding: %q", got)
	}
}

// The commands that write the present layout, or describe it, refuse a
// project of an earlier one and change nothing.
func TestAnEarlierLayoutIsRefused(t *testing.T) {
	root, r := plainProject(t)
	closePart(t, root)
	before := strings.Join(moduleTree(t, root), "\n")
	main, agents := read(t, filepath.Join(root, "main.go")), read(t, filepath.Join(root, "AGENTS.md"))
	for _, args := range [][]string{
		{"gen", "module", "orders"}, {"gen", "module", "orders", "--resource"}, {"gen", "module", "orders", "--pipeline"},
		{"docs"}, {"docs", "--check"}, {"docs", "--offer"}, {"add", "auth", "gateway"}, {"add", "frontend", "templates"},
	} {
		e, _ := r.env(root)
		err := run(context.Background(), args, e)
		if err == nil || !strings.Contains(err.Error(), "internal/hello/internal/core: a module is one package") || !strings.Contains(err.Error(), "Upgrading from v0.8.0") {
			t.Errorf("%v: got %v", args, err)
		}
	}
	if after := strings.Join(moduleTree(t, root), "\n"); after != before {
		t.Errorf("files:\n%s\nwant:\n%s", after, before)
	}
	if read(t, filepath.Join(root, "main.go")) != main || read(t, filepath.Join(root, "AGENTS.md")) != agents {
		t.Error("main.go or AGENTS.md changed")
	}
	r.ran(t)
}

// The types of the API are not generated from schemas named after a closed
// part: neither by gen api nor by the check, nor while gosei dev runs. A
// document with the names of the modules — gosei v0.8.0 gives them to the
// same layout — is.
func TestTheAPITypesAreNotNamedAfterAClosedPart(t *testing.T) {
	root, r, api := frontendProject(t, false)
	types := filepath.Join(root, apiTypesPath(false))
	template := read(t, types)
	api.document = `{"components":{"schemas":{"CoreHelloResponse":{}}}}`

	// Without a closed part Core… is a name like any other.
	if err := namedAfterTheModules(root, []byte(api.document)); err != nil {
		t.Error(err)
	}
	closePart(t, root)
	for _, args := range [][]string{{"gen", "api", "--check"}, {"gen", "api"}} {
		e, _ := r.env(root)
		err := run(context.Background(), args, e)
		if err == nil || !strings.Contains(err.Error(), "named after the package internal/hello/internal/core") || strings.Contains(err.Error(), `run "gosei gen api"`) {
			t.Errorf("%v: got %v", args, err)
		}
	}
	e, out := r.env(root)
	(&devAPITypes{e: e}).refresh(context.Background(), "app")
	if !strings.Contains(out.String(), "schema.d.ts was not regenerated: the schemas of the API are named after") {
		t.Errorf("gosei dev: %s", out)
	}
	if read(t, types) != template {
		t.Error("the types were written")
	}

	api.document = `{"components":{"schemas":{"HelloHelloResponse":{}}}}`
	e, out = r.env(root)
	if err := run(context.Background(), []string{"gen", "api"}, e); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestPinSaysThatTheProjectHasToBeMoved(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), localGoMod)
	closePart(t, root)
	r := &recorder{}
	pinGo(r, "", "")
	e, _ := r.env(root)
	var out bytes.Buffer
	e.stdout = &out
	if err := run(context.Background(), []string{"pin", "3ab08bc"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "from v0.9.0 on it has to be moved") || !strings.Contains(out.String(), "internal/hello/internal/core") {
		t.Errorf("got:\n%s", out.String())
	}
}

// npm leaves in a new lockfile packages nothing depends on; they are pruned,
// so that the next npm install does not change it.
func TestInstallFrontendPrunesTheLockfile(t *testing.T) {
	for _, tc := range []struct {
		manager, lock string
		want          []string
	}{
		{"npm", `{"packages":{"a":{"extraneous": true}}}`, []string{"npm install", "npm prune"}},
		{"npm", `{"packages":{"a":{}}}`, []string{"npm install"}},
		{"npm", "", []string{"npm install"}},
		{"pnpm", `"extraneous": true`, []string{"pnpm install"}},
	} {
		dir := t.TempDir()
		r := &recorder{onRun: func(c command) error {
			if tc.lock != "" {
				return os.WriteFile(filepath.Join(c.dir, "package-lock.json"), []byte(tc.lock), 0o644)
			}
			return nil
		}}
		e, _ := r.env(dir)
		if err := installFrontend(context.Background(), e, tc.manager); err != nil {
			t.Fatal(err)
		}
		r.ran(t, tc.want...)
	}
}

func TestVersionCommand(t *testing.T) {
	var out [2]string
	for i, arg := range []string{"version", "--version"} {
		e, b := testEnv(t.TempDir())
		if err := run(context.Background(), []string{arg}, e); err != nil {
			t.Fatal(err)
		}
		out[i] = b.String()
	}
	if out[0] != out[1] || !strings.HasPrefix(out[0], "gosei version ") {
		t.Errorf("got %q", out)
	}
}
