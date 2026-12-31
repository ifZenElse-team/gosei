package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// localGoMod is go.mod as "gosei new --local /src/gosei" writes it for a
// project with GORM and own users: the modules without a release at a
// placeholder version that only the replaces resolve.
const localGoMod = `module example.com/shop

go 1.27.0

require (
	github.com/google/uuid v1.6.0
	github.com/ifzenelse-team/gosei v0.5.0
	github.com/ifzenelse-team/gosei/auth/session v0.0.0-00010101000000-000000000000
	github.com/ifzenelse-team/gosei/data v0.5.0
	github.com/ifzenelse-team/gosei/data/gormdb v0.0.0-00010101000000-000000000000
	github.com/ifzenelse-team/gosei/web v0.5.0
)

replace github.com/ifzenelse-team/gosei => /src/gosei

replace github.com/ifzenelse-team/gosei/web => /src/gosei/web

replace github.com/ifzenelse-team/gosei/data => /src/gosei/data

replace github.com/ifzenelse-team/gosei/data/gormdb => /src/gosei/data/gormdb

replace github.com/ifzenelse-team/gosei/auth/session => /src/gosei/auth/session

replace example.com/tools => ../tools
`

// pinGo makes the recorder the go command of gosei pin: "go mod edit" runs
// for real (it only edits go.mod), "go list -m" answers with the version
// of the commit 3ab08bc — or fails as listFails says —, "go mod tidy"
// succeeds unless tidyFails says what it prints.
func pinGo(r *recorder, listFails, tidyFails string) {
	r.onRun = func(c command) error {
		line := c.String()
		switch {
		case strings.HasPrefix(line, "go mod edit"):
			cmd := exec.Command("go", c.args...)
			cmd.Dir, cmd.Stdout, cmd.Stderr = c.dir, c.stdout, c.stderr
			return cmd.Run()
		case strings.HasPrefix(line, "go list -m -json "):
			if !slices.Contains(c.env, "GOWORK=off") || exists(filepath.Join(c.dir, "go.mod")) {
				return fmt.Errorf("resolved inside a module or a workspace: %s in %s", c.env, c.dir)
			}
			if listFails != "" {
				fmt.Fprintln(c.stderr, listFails)
				return errors.New(line + ": exit status 1")
			}
			module, _, _ := strings.Cut(strings.TrimPrefix(line, "go list -m -json "), "@")
			version := "v0.5.1-0.20261208120000-3ab08bc00000"
			if module == sessionPath {
				version = "v0.0.0-20261208120000-3ab08bc00000"
			}
			fmt.Fprintf(c.stdout, `{"Path": %q, "Version": %q}`, module, version)
		case line == "go mod tidy" && tidyFails != "":
			fmt.Fprintln(c.stderr, tidyFails)
			return errors.New(line + ": exit status 1")
		}
		return nil
	}
}

func pinProject(t *testing.T, gomod string) (root string, r *recorder, e env) {
	t.Helper()
	root = t.TempDir()
	write(t, filepath.Join(root, "go.mod"), gomod)
	write(t, filepath.Join(root, "go.sum"), "github.com/google/uuid v1.6.0 h1:x\n")
	r = &recorder{}
	e, _ = r.env(root)
	return root, r, e
}

// A project of --local is pinned to a commit: every gosei module at the
// version Go resolves, the placeholders and the replaces of the checkout
// gone, other replaces kept, and go.mod tidied.
func TestPinMovesALocalProjectToACommit(t *testing.T) {
	root, r, e := pinProject(t, localGoMod)
	pinGo(r, "", "")
	var out strings.Builder
	e.stdout = &out
	if err := run(context.Background(), []string{"pin", "3ab08bc"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	got := read(t, filepath.Join(root, "go.mod"))
	for _, want := range []string{
		"github.com/ifzenelse-team/gosei v0.5.1-0.20261208120000-3ab08bc00000",
		"github.com/ifzenelse-team/gosei/auth/session v0.0.0-20261208120000-3ab08bc00000",
		"github.com/ifzenelse-team/gosei/data/gormdb v0.5.1-0.20261208120000-3ab08bc00000",
		"github.com/ifzenelse-team/gosei/web v0.5.1-0.20261208120000-3ab08bc00000",
		"github.com/google/uuid v1.6.0",
		"replace example.com/tools => ../tools",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("go.mod lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "00010101000000") || strings.Contains(got, "/src/gosei") {
		t.Errorf("the placeholders and the replaces of the checkout must go:\n%s", got)
	}
	// The reference is resolved once; the other modules at the commit it
	// named, so that a branch moving meanwhile cannot split them.
	var tidied bool
	var queries []string
	for _, call := range r.calls {
		tidied = tidied || call == "go mod tidy"
		if _, query, ok := strings.Cut(call, "go list -m -json "); ok {
			queries = append(queries, query)
		}
	}
	if want := []string{corePath + "@3ab08bc", sessionPath + "@3ab08bc00000", dataPath + "@3ab08bc00000", gormPath + "@3ab08bc00000", webPath + "@3ab08bc00000"}; !slices.Equal(queries, want) {
		t.Errorf("resolved %v, want %v", queries, want)
	}
	if !tidied || r.calls[len(r.calls)-1] != "go mod tidy" {
		t.Errorf("go.mod must be tidied last: %v", r.calls)
	}
	for _, want := range []string{
		"gosei · pin 3ab08bc",
		"✔ Resolved 3ab08bc · 5 modules",
		"· data/gormdb    v0.0.0-00010101000000-000000000000 → v0.5.1-0.20261208120000-3ab08bc00000",
		"· gosei          v0.5.0 → v0.5.1-0.20261208120000-3ab08bc00000",
		"· Replaces       5, of the checkout /src/gosei (--local) — dropped",
		"✔ Pinned go.mod",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out.String())
		}
	}
}

// The pin changes go.mod; the steps the notes of a release ask for after it
// are printed, those that apply to the project.
func TestPinNamesTheNextSteps(t *testing.T) {
	pinned := func(t *testing.T, root string, r *recorder, e env) string {
		t.Helper()
		pinGo(r, "", "")
		var out strings.Builder
		e.stdout = &out
		if err := run(context.Background(), []string{"pin", "3ab08bc"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		_, next, ok := strings.Cut(out.String(), "Next steps\n")
		if !ok {
			t.Fatalf("no next steps:\n%s", out.String())
		}
		var steps []string
		for line := range strings.Lines(next) {
			if line = strings.TrimSpace(line); line != "" {
				command, _, _ := strings.Cut(line, "   ")
				steps = append(steps, command)
			}
		}
		return strings.Join(steps, "\n")
	}

	root, r, e := pinProject(t, localGoMod)
	write(t, filepath.Join(root, ".env.example"), "WEB__PORT=8080\n")
	if got, want := pinned(t, root, r, e), "go build ./...\ngosei docs\ngosei env --write\ngo test ./..."; got != want {
		t.Errorf("next steps:\n%s\nwant:\n%s", got, want)
	}

	root, r, e = pinProject(t, localGoMod)
	write(t, filepath.Join(root, ".env.example"), "WEB__PORT=8080\n")
	write(t, filepath.Join(root, frontendDir, "package.json"), `{"devDependencies": {"openapi-typescript": "7.0.0"}}`)
	if got, want := pinned(t, root, r, e), "go build ./...\ngosei docs\ngosei env --write\ncd frontend && npm install\ngosei gen api\ngo test ./..."; got != want {
		t.Errorf("next steps with a frontend:\n%s\nwant:\n%s", got, want)
	}

	// gosei docs refuses a project of an earlier layout.
	root, r, e = pinProject(t, localGoMod)
	write(t, filepath.Join(root, "internal", "orders", "internal", "core", "service.go"), "package core\n")
	if got, want := pinned(t, root, r, e), "go build ./...\ngo test ./..."; got != want {
		t.Errorf("next steps of an earlier layout:\n%s\nwant:\n%s", got, want)
	}
}

// Whatever stops the pin before go.mod is changed leaves it as it was, and
// says why: a reference that does not exist, no network, a replace the
// command did not write, nothing of gosei to pin.
func TestPinRefusesAndChangesNothing(t *testing.T) {
	foreign := strings.Replace(localGoMod, "replace github.com/ifzenelse-team/gosei/web => /src/gosei/web",
		"replace github.com/ifzenelse-team/gosei/web => github.com/someone/web v1.0.0", 1)
	otherCheckout := strings.Replace(localGoMod, "=> /src/gosei/web", "=> /elsewhere/gosei/web", 1)
	notADir := strings.Replace(localGoMod, "=> /src/gosei/web", "=> /src/gosei/website", 1)
	for _, tc := range []struct {
		name, gomod, listFails, want string
	}{
		{"an unknown reference", localGoMod,
			"go: github.com/ifzenelse-team/gosei@nosuch: invalid version: unknown revision nosuch",
			"github.com/ifzenelse-team/gosei has no version nosuch: neither a release, a commit nor a branch"},
		{"offline", localGoMod,
			`go: github.com/ifzenelse-team/gosei@nosuch: invalid version: Get "https://proxy.golang.org/github.com/ifzenelse-team/gosei/@v/nosuch.info": dial tcp: lookup proxy.golang.org: no such host`,
			"the Go module proxy cannot be reached to resolve nosuch (offline?)"},
		{"a replace by another module", foreign, "",
			"go.mod replaces github.com/ifzenelse-team/gosei/web with github.com/someone/web v1.0.0, a version, not a checkout; gosei pin changes only what --local writes"},
		{"two checkouts", otherCheckout, "", "a directory of another checkout than /src/gosei"},
		{"a directory that is not the module's", notADir, "", "a directory that is not web/ of a checkout of gosei"},
		{"no gosei", "module example.com/shop\n\ngo 1.27.0\n", "", "go.mod requires no module of gosei"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, r, e := pinProject(t, tc.gomod)
			pinGo(r, tc.listFails, "")
			err := run(context.Background(), []string{"pin", "nosuch"}, e)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if got := read(t, filepath.Join(root, "go.mod")); got != tc.gomod {
				t.Errorf("go.mod changed:\n%s", got)
			}
			for _, call := range r.calls {
				if strings.HasPrefix(call, "go mod edit -") && call != "go mod edit -json" || call == "go mod tidy" {
					t.Errorf("ran %q", call)
				}
			}
		})
	}
}

// A tidy that fails takes the edit back: go.mod and go.sum are restored,
// and the output of go is shown.
func TestPinThatCannotBeTidiedIsUndone(t *testing.T) {
	root, r, e := pinProject(t, localGoMod)
	sum := read(t, filepath.Join(root, "go.sum"))
	pinGo(r, "", "go: example.com/shop imports github.com/ifzenelse-team/gosei/web/view: module github.com/ifzenelse-team/gosei/web@v0.5.1 found, but does not contain package")
	err := run(context.Background(), []string{"pin", "3ab08bc"}, e)
	if err == nil || !strings.Contains(err.Error(), "does not contain package") || !strings.Contains(err.Error(), "go.mod and go.sum are as they were") {
		t.Fatalf("got %v", err)
	}
	if got := read(t, filepath.Join(root, "go.mod")); got != localGoMod {
		t.Errorf("go.mod must be restored:\n%s", got)
	}
	if got := read(t, filepath.Join(root, "go.sum")); got != sum {
		t.Errorf("go.sum must be restored:\n%s", got)
	}
}

// A version that dropped a package or a module the project imports: the
// failure says where the imports are.
func TestPinNamesTheImportsOfWhatIsGone(t *testing.T) {
	const pkg = sessionPath + "/sessiontest"
	root, r, e := pinProject(t, localGoMod)
	write(t, filepath.Join(root, "main_test.go"), "package main\n\nimport (\n\t\"testing\"\n\n\t\""+pkg+"\"\n)\n")
	write(t, filepath.Join(root, "main.go"), "package main\n\nimport \""+webPath+"\"\n")
	pinGo(r, "", "go: finding module for package "+pkg+"\ngo: example.com/shop tested by\n\texample.com/shop.test imports\n\t"+pkg+
		": module "+sessionPath+"@latest found (v0.9.0), but does not contain package "+pkg)
	err := run(context.Background(), []string{"pin", "3ab08bc"}, e)
	for _, want := range []string{"the project imports packages gosei 3ab08bc does not have", "\n  main_test.go:6 imports " + pkg + "\n", "but does not contain package", "go.mod and go.sum are as they were"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), "main.go:") {
		t.Errorf("an import that is there is named: %v", err)
	}

	// A module of gosei the version does not have at all.
	real := r.onRun
	r.onRun = func(c command) error {
		if strings.HasPrefix(c.String(), "go list -m -json "+webPath+"@") {
			fmt.Fprintln(c.stderr, "go: "+webPath+"@3ab08bc: invalid version: unknown revision web/3ab08bc")
			return errors.New("exit status 1")
		}
		return real(c)
	}
	err = run(context.Background(), []string{"pin", "3ab08bc"}, e)
	for _, want := range []string{"gosei 3ab08bc has no module " + webPath, "\n  main.go:3 imports " + webPath + "\n", "go.mod is unchanged"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
}

// TestPinToTheRepository runs the pin for real: a project created with
// --local, on the checkout, is pinned to the current commit of main of the
// public repository; its go.mod then resolves without the checkout — the
// step the loop of the guide failed at. It needs the network and skips
// without it.
func TestPinToTheRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("creates a project and downloads modules; skipped with -short")
	}
	probe := exec.Command("go", "list", "-m", corePath+"@main")
	probe.Dir, probe.Env = t.TempDir(), append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if output, err := probe.CombinedOutput(); err != nil {
		t.Skipf("the repository cannot be reached: %v\n%s", err, output)
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	e, out := testEnv(dir)
	ctx := context.Background()
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "gorm", "--auth", "session", "--frontend", "none", "--local", repo, "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	if gomod := read(t, filepath.Join(root, "go.mod")); !strings.Contains(gomod, "v0.0.0-00010101000000-000000000000") || !strings.Contains(gomod, "replace ") {
		t.Fatalf("not the go.mod of --local:\n%s", gomod)
	}
	project, out := testEnv(root)
	if err := run(ctx, []string{"pin", "main"}, project); err != nil {
		if strings.Contains(err.Error(), "cannot be reached") {
			// The network went away after the probe: the same as no network.
			t.Skipf("the repository cannot be reached: %v", err)
		}
		t.Fatalf("%v\n%s", err, out)
	}
	gomod := read(t, filepath.Join(root, "go.mod"))
	if strings.Contains(gomod, "replace ") || strings.Contains(gomod, "00010101000000") {
		t.Fatalf("the replaces and the placeholders must go:\n%s", gomod)
	}
	// Every module at one commit: the same suffix of the pseudo-version.
	commits := map[string]bool{}
	for _, line := range strings.Split(gomod, "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && isFrameworkModule(fields[0]) {
			commits[fields[1][strings.LastIndex(fields[1], "-")+1:]] = true
		}
	}
	if len(commits) != 1 {
		t.Errorf("the modules are at several commits: %v\n%s", commits, gomod)
	}
	list := exec.Command("go", "list", "-m", "all")
	list.Dir, list.Env = root, append(os.Environ(), "GOWORK=off")
	if output, err := list.CombinedOutput(); err != nil {
		t.Fatalf("go list -m all: %v\n%s", err, output)
	}
	t.Logf("pinned:\n%s", out.String())
}
