package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// withoutMarker is a framework's file without its marker: the text
// gosei wrote.
func withoutMarker(t *testing.T, content string) string {
	t.Helper()
	at := strings.LastIndex(content, "\n\n// gosei:generated ")
	if at < 0 {
		t.Fatalf("no marker in:\n%s", content)
	}
	return content[:at+1]
}

// TestTheFrameworkFilesOfTheFrontend: a new frontend's framework's files end
// with the marker, its own files do not; gosei docs refreshes a file an
// earlier gosei wrote, leaves an edited one with <name>.gosei next to it,
// writes a missing one, and --check fails on one behind. A library of
// package.json older than the files want is reported, package.json left
// alone.
func TestTheFrameworkFilesOfTheFrontend(t *testing.T) {
	ctx := context.Background()
	root, _ := plainProject(t, "--frontend", "react", "--db", "pgx", "--auth", "session", "--no-install")
	fe := filepath.Join(root, frontendDir)
	for _, rel := range []string{"src/api/client.ts", "src/api/query.ts", "src/api/queryClient.ts", "src/api/access.test.ts", "src/api/session.ts", "src/router.tsx"} {
		has(t, fe, rel, "\n\n// gosei:generated format=1 kind=app sha256=")
	}
	for _, rel := range []string{"src/routes.ts", "src/main.tsx", "src/components/Shell.tsx", "src/api/schema.d.ts", "src/api/hello.ts", "package.json"} {
		if strings.Contains(read(t, filepath.Join(fe, rel)), "gosei:generated") {
			t.Errorf("%s, the project's, has the marker", rel)
		}
	}
	docs := func(args ...string) (string, error) {
		t.Helper()
		project, out := testEnv(root)
		err := run(ctx, append([]string{"docs"}, args...), project)
		return out.String(), err
	}
	if out, err := docs("--check"); err != nil || !strings.Contains(out, "frontend/src/api/query.ts is up to date") || !strings.Contains(out, "frontend/src/router.tsx is up to date") {
		t.Fatalf("a fresh project: %v\n%s", err, out)
	}

	query := read(t, filepath.Join(fe, "src/api/query.ts"))
	errorsTS := read(t, filepath.Join(fe, "src/api/errors.ts"))
	paging := read(t, filepath.Join(fe, "src/api/paging.ts"))
	pkg := read(t, filepath.Join(fe, "package.json"))
	// An earlier gosei wrote another query.ts, under its marker.
	old := string(stampSource([]byte(strings.Replace(withoutMarker(t, query), "// The query layer", "// The old query layer", 1)), kindApp))
	write(t, filepath.Join(fe, "src/api/query.ts"), old)
	// The project changed errors.ts, deleted paging.ts and asks an older
	// TanStack Query.
	// errors.ts as an earlier gosei wrote it, edited since.
	edited := strings.Replace(string(stampSource([]byte(strings.Replace(withoutMarker(t, errorsTS), "// What an error", "// What an old error", 1)), kindApp)),
		"// What an old error", "// Ours: what an old error", 1)
	write(t, filepath.Join(fe, "src/api/errors.ts"), edited)
	if err := os.Remove(filepath.Join(fe, "src/api/paging.ts")); err != nil {
		t.Fatal(err)
	}
	olderPkg := regexp.MustCompile(`"@tanstack/react-query": "[^"]+"`).ReplaceAllString(pkg, `"@tanstack/react-query": "^5.0.0"`)
	write(t, filepath.Join(fe, "package.json"), olderPkg)
	if behind := docsBehind(root); strings.Join(behind, ",") != "frontend/src/api/paging.ts,frontend/src/api/query.ts" {
		t.Errorf("docsBehind = %v", behind)
	}

	out, err := docs("--check")
	if err == nil || !strings.Contains(err.Error(), "2 framework's files of the frontend behind what gosei writes now; run: gosei docs") ||
		!strings.Contains(out, "frontend/src/api/errors.ts · edited by hand") {
		t.Errorf("check with files behind: %v\n%s", err, out)
	}
	if read(t, filepath.Join(fe, "src/api/query.ts")) != old || exists(filepath.Join(fe, "src/api/paging.ts")) || exists(filepath.Join(fe, "src/api/errors.ts.gosei")) {
		t.Fatal("--check wrote")
	}

	out, err = docs()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"✔ Updated frontend/src/api/query.ts",
		"✔ Wrote frontend/src/api/paging.ts",
		"frontend/src/api/errors.ts · edited by hand: the project's, left alone; what gosei writes now is in frontend/src/api/errors.ts.gosei",
		"@tanstack/react-query: ^5.0.0 → ^", "in frontend/: npm install @tanstack/react-query@^",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if got := read(t, filepath.Join(fe, "src/api/query.ts")); got != query {
		t.Errorf("query.ts is not what gosei writes now:\n%s", got)
	}
	if got := read(t, filepath.Join(fe, "src/api/paging.ts")); got != paging {
		t.Errorf("paging.ts is not what gosei writes now:\n%s", got)
	}
	if got := read(t, filepath.Join(fe, "src/api/errors.ts")); got != edited {
		t.Errorf("an edited errors.ts was changed:\n%s", got)
	}
	if got := read(t, filepath.Join(fe, "src/api/errors.ts.gosei")); got != errorsTS {
		t.Errorf("errors.ts.gosei is not what gosei writes now:\n%s", got)
	}
	if got := read(t, filepath.Join(fe, "package.json")); got != olderPkg {
		t.Errorf("package.json was changed:\n%s", got)
	}
	if behind := docsBehind(root); behind != nil {
		t.Errorf("docsBehind after the refresh = %v", behind)
	}

	// Line endings and whitespace at the end are not an edit.
	crlf := strings.ReplaceAll(query, "\n", "\r\n") + "\r\n\r\n"
	write(t, filepath.Join(fe, "src/api/query.ts"), crlf)
	if !readStamp([]byte(crlf)).intact {
		t.Error("query.ts with CRLF and blank lines at the end is not recognised")
	}
	// gosei add refreshes them too, and says so.
	write(t, filepath.Join(fe, "src/api/query.ts"), old)
	for _, name := range []string{"Dockerfile", ".dockerignore"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	r := &recorder{}
	project, addOut := r.env(root)
	if err := run(ctx, []string{"add", "docker"}, project); err != nil {
		t.Fatalf("%v\n%s", err, addOut)
	}
	for _, want := range []string{"✔ Updated the framework's files of the frontend · frontend/src/api/query.ts", "frontend/src/api/errors.ts · framework's files edited in the project"} {
		if !strings.Contains(addOut.String(), want) {
			t.Errorf("gosei add: the output lacks %q:\n%s", want, addOut)
		}
	}
	if got := read(t, filepath.Join(fe, "src/api/query.ts")); got != query {
		t.Errorf("gosei add left query.ts behind:\n%s", got)
	}
}

// TestNoFrameworkFilesWithoutTheSkeleton: a frontend gosei did not write
// and an Astro site have no framework's files; gosei docs lists none and
// writes none.
func TestNoFrameworkFilesWithoutTheSkeleton(t *testing.T) {
	ctx := context.Background()
	astro, _ := plainProject(t, "--frontend", "astro", "--no-install")
	own, _ := plainProject(t)
	ownFrontend(t, own)
	for _, root := range []string{own, astro} {
		project, out := testEnv(root)
		if err := run(ctx, []string{"docs"}, project); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if strings.Contains(out.String(), "frontend/") {
			t.Errorf("gosei docs touched the frontend:\n%s", out)
		}
	}
	if strings.Contains(read(t, filepath.Join(astro, frontendDir, "src/api/client.ts")), "gosei:generated") {
		t.Error("the client of an Astro site has the marker")
	}
}

// TestLowerBound reads the plain ranges of npm.
func TestLowerBound(t *testing.T) {
	for r, want := range map[string]string{"^5.108.7": "[5 108 7]", "~6.0.3": "[6 0 3]", "8": "[8 0 0]", ">=1.2": "[1 2 0]", "1.0.0-beta.1": "[1 0 0]"} {
		if v, ok := lowerBound(r); !ok || fmt.Sprint(v) != want {
			t.Errorf("lowerBound(%q) = %v, %t; want %s", r, v, ok, want)
		}
	}
	for _, r := range []string{"", "*", "latest", "^1 || ^2", "1.x", "workspace:*"} {
		if _, ok := lowerBound(r); ok {
			t.Errorf("lowerBound(%q) is read", r)
		}
	}
}
