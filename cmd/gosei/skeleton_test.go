package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestAServiceWithAFrontendHasTheSkeleton: the kind of project is a preset
// over the same templates — a service asks no frontend, and one given by
// flag is the same skeleton, recorded in the stack and the marker.
func TestAServiceWithAFrontendHasTheSkeleton(t *testing.T) {
	dir := t.TempDir()
	r := &recorder{}
	e, out := r.env(dir)
	args := []string{"new", "shop", "--kind", "service", "--frontend", "vue", "--fsd", "--first-module", "orders", "--resource", "--no-install", "--no-tidy", "--git=false", "--yes"}
	if err := run(context.Background(), args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	has(t, root, "frontend/src/app/routes.ts", "path: '/orders', label: 'Orders'", "// gosei:pages")
	has(t, root, "frontend/src/shared/api/query.ts", "export function queryOptions")
	has(t, root, "AGENTS.md", "| Kind | service", "| Frontend | Vue, laid out by Feature-Sliced Design |", "<!-- gosei:generated format=2 kind=service sha256=",
		"src/app/routes.ts", "npm test")
	has(t, root, "README.md", "- **Kind:** service", "- **Frontend:** Vue, laid out by Feature-Sliced Design", "<!-- gosei:generated format=2 kind=service sha256=")
}

// ownFrontend gives the project at root a React frontend gosei did not
// write.
func ownFrontend(t *testing.T, root string) {
	t.Helper()
	write(t, filepath.Join(root, frontendDir, "package.json"), `{"dependencies": {"react": "^19.0.0"}}`)
	write(t, filepath.Join(root, frontendDir, "src/main.tsx"), "export {}\n")
}

// TestAFrontendOfTheProjectIsLeftAlone: a frontend gosei did not write has
// no framework's files; the commands neither write into it nor describe a
// router it does not have.
func TestAFrontendOfTheProjectIsLeftAlone(t *testing.T) {
	root, r := plainProject(t, "--db", "pgx")
	ownFrontend(t, root)
	for _, args := range [][]string{{"docs"}, {"gen", "module", "--resource", "items"}, {"add", "auth", "session", "--no-tidy"}, {"docs", "--offer"}} {
		e, out := r.env(root)
		if err := run(context.Background(), args, e); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if args[0] == "add" && !strings.Contains(out.String(), "call /v1/auth from it by hand") {
			t.Errorf("gosei add auth does not say what is left to do:\n%s", out)
		}
	}
	if files := moduleTree(t, filepath.Join(root, frontendDir)); !slices.Equal(files, []string{"package.json", "src/main.tsx"}) {
		t.Errorf("the frontend of the project was written into: %v", files)
	}
	agents := has(t, root, "AGENTS.md", "| Frontend | React, flat layout |")
	for _, unwanted := range []string{"routes.ts", "queryOptions", "npm test"} {
		if strings.Contains(agents, unwanted) {
			t.Errorf("AGENTS.md of a frontend without the skeleton describes %q", unwanted)
		}
	}
}
