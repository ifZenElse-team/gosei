package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// projectBeforeTheSkeleton copies a project whose frontend was generated
// before the skeleton into a temporary directory and returns its root. The
// fixtures in testdata/frontend-before-skeleton were written by the gosei of
// main at 3ab08bc, the last commit before the skeleton:
//
//	gosei new shop --frontend react --db pgx --auth session --first-module orders --no-install --no-tidy --git=false --yes
//	gosei new shop --frontend vue --fsd --first-module orders --no-install --no-tidy --git=false --yes
//
// (.env, the .gitignore files and the CLAUDE.md and GEMINI.md symlinks left
// out). Their README.md and AGENTS.md carry the marker of that version.
func projectBeforeTheSkeleton(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", "frontend-before-skeleton", name)
	root := filepath.Join(t.TempDir(), "shop")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		content, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeFile(filepath.Join(root, rel), content)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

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

// TestDocumentsOfAFrontendBeforeTheSkeleton: the documents of a project whose
// frontend has no skeleton are still recognised, refreshed by gosei add, and
// describe the frontend the project has — its start page and the calls of
// its modules, not a router it does not have. gen module keeps writing the
// calls such a frontend has.
func TestDocumentsOfAFrontendBeforeTheSkeleton(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		fixture, add string
		// What the documents say of the frontend the project has.
		has   []string
		calls string
	}{
		{"react-session", "add grpc --no-tidy",
			[]string{"frontend/        React, Vite, TypeScript\n  src/api/         the client of the API", "gRPC"},
			"frontend/src/api/items.ts"},
		{"vue-fsd", "add db pgx --no-tidy",
			[]string{"frontend/        Vue, Vite, TypeScript, laid out by Feature-Sliced Design\n  src/shared/api/  the client of the API", "PostgreSQL"},
			"frontend/src/entities/item/api/items.ts"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			root := projectBeforeTheSkeleton(t, tc.fixture)
			readme := read(t, filepath.Join(root, "README.md"))
			e, out := testEnv(root)
			if err := run(ctx, strings.Fields(tc.add), e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
				t.Errorf("the documents of the project are not recognised:\n%s", out)
			}
			if read(t, filepath.Join(root, "README.md")) == readme {
				t.Error("README.md was not refreshed")
			}
			agents := has(t, root, "AGENTS.md", tc.has...)
			for _, unwanted := range []string{"routes.ts", "queryOptions", "formErrors", "npm test", "// gosei:pages"} {
				if strings.Contains(agents, unwanted) {
					t.Errorf("AGENTS.md of a frontend without the skeleton describes %q", unwanted)
				}
			}
			has(t, root, "AGENTS.md", "<!-- gosei:generated format=2")

			// A module added later gets the calls this frontend has.
			e, out = testEnv(root)
			if err := run(ctx, []string{"gen", "module", "--resource", "items", "--db", "none"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			has(t, root, tc.calls, "export async function latestItems", "export function createItem")
			if !strings.Contains(out.String(), `"Adopting the skeleton"`) {
				t.Errorf("got:\n%s", out)
			}
		})
	}
}
