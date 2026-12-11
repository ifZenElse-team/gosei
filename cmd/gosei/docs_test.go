package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDocsRefreshesWhatGoseiWrote makes AGENTS.md what an earlier gosei
// wrote — another text under an intact marker — and README.md edited by
// hand, and runs gosei docs on them.
func TestDocsRefreshesWhatGoseiWrote(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	e, created := r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, created)
	}
	root := filepath.Join(dir, "shop")
	agents := read(t, filepath.Join(root, "AGENTS.md"))
	readme := read(t, filepath.Join(root, "README.md"))

	docs := func(args ...string) (string, error) {
		t.Helper()
		project, out := testEnv(root)
		err := run(ctx, append([]string{"docs"}, args...), project)
		return out.String(), err
	}
	// The documents and the files of the image, which every project has.
	if out, err := docs("--check"); err != nil || strings.Count(out, "is up to date") != 4 || !strings.Contains(out, "Dockerfile is up to date") {
		t.Fatalf("a fresh project: %v\n%s", err, out)
	}

	// An earlier gosei wrote a shorter AGENTS.md, under its marker.
	body := agents[:strings.LastIndex(agents, "<!-- gosei:generated")]
	old := stamp([]byte(strings.Replace(body, "## ", "## Old ", 1)), kindApp)
	write(t, filepath.Join(root, "AGENTS.md"), string(old))
	// README.md is what an earlier gosei wrote, edited by hand above its
	// marker: gosei has something new for it.
	readmeBody := readme[:strings.LastIndex(readme, "<!-- gosei:generated")]
	edited := strings.Replace(string(stamp([]byte(strings.Replace(readmeBody, "## ", "## Old ", 1)), kindApp)),
		"\n\n<!-- gosei:generated", "\nOur own notes.\n\n<!-- gosei:generated", 1)
	write(t, filepath.Join(root, "README.md"), edited)
	if behind := docsBehind(root); strings.Join(behind, ",") != "AGENTS.md" {
		t.Errorf("docsBehind = %v", behind)
	}

	out, err := docs("--check")
	if err == nil || !strings.Contains(err.Error(), "AGENTS.md behind what gosei writes now; run: gosei docs") || !strings.Contains(out, "README.md · edited by hand") {
		t.Errorf("check with a document behind: %v\n%s", err, out)
	}
	if read(t, filepath.Join(root, "AGENTS.md")) != string(old) || exists(filepath.Join(root, "README.md.gosei")) {
		t.Fatal("--check wrote")
	}

	out, err = docs()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"✔ Updated AGENTS.md", "README.md · edited by hand: the project's, left alone; what gosei writes now is in README.md.gosei"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if got := read(t, filepath.Join(root, "AGENTS.md")); got != agents {
		t.Errorf("AGENTS.md is not what gosei writes now:\n%s", got)
	}
	if got := read(t, filepath.Join(root, "README.md")); got != edited {
		t.Errorf("an edited README.md was changed:\n%s", got)
	}
	if got := read(t, filepath.Join(root, "README.md.gosei")); got != readme {
		t.Errorf("README.md.gosei is not what gosei writes now:\n%s", got)
	}
	if out, err := docs("--check"); err != nil || !strings.Contains(out, "AGENTS.md is up to date") {
		t.Errorf("check after the refresh: %v\n%s", err, out)
	}
	if behind := docsBehind(root); behind != nil {
		t.Errorf("docsBehind after the refresh = %v", behind)
	}

	// Outside a project it says so.
	outside, _ := testEnv(t.TempDir())
	var buf bytes.Buffer
	outside.stdout, outside.stderr = &buf, &buf
	if err := run(ctx, []string{"docs"}, outside); err == nil {
		t.Error("gosei docs outside a project succeeded")
	}
}

// TestDocsKeepsTheSectionOfTheProject writes a section of the project into
// the region of AGENTS.md, makes the rest of it what an earlier gosei wrote,
// and runs gosei docs: the rest is refreshed, the section kept. A document
// of format 1, from before the region, is refreshed too.
func TestDocsKeepsTheSectionOfTheProject(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	e, created := r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, created)
	}
	root := filepath.Join(dir, "shop")
	agents := read(t, filepath.Join(root, "AGENTS.md"))
	readme := read(t, filepath.Join(root, "README.md"))
	const closed = "<!-- /gosei:project -->\n"
	if !strings.Contains(agents, "\n<!-- gosei:project") || !strings.Contains(agents, closed) || !strings.Contains(readme, closed) {
		t.Fatalf("a new document has no region of the project:\n%s", agents)
	}
	docs := func(args ...string) (string, error) {
		t.Helper()
		project, out := testEnv(root)
		err := run(ctx, append([]string{"docs"}, args...), project)
		return out.String(), err
	}

	// The project writes its section; the document is still gosei's.
	mine := "## This project\n\nOrders are never deleted; `GAPS.md` lists what gosei lacks.\n"
	withSection := strings.Replace(agents, closed, mine+closed, 1)
	write(t, filepath.Join(root, "AGENTS.md"), withSection)
	if out, err := docs("--check"); err != nil || !strings.Contains(out, "AGENTS.md is up to date") {
		t.Fatalf("a section in the region: %v\n%s", err, out)
	}

	// An earlier gosei wrote the rest.
	body := withSection[:strings.LastIndex(withSection, "<!-- gosei:generated")]
	write(t, filepath.Join(root, "AGENTS.md"), string(stamp([]byte(strings.Replace(body, "## ", "## Old ", 1)), kindApp)))
	// And README.md is of format 1, before the region: all of its text
	// under the hash.
	oldReadme := strings.Replace(readme[:strings.Index(readme, "\n<!-- gosei:project")], "## ", "## Old ", 1)
	write(t, filepath.Join(root, "README.md"), oldReadme+"\n<!-- gosei:generated format=1 kind=app sha256="+stampHash([]byte(oldReadme))+" — … -->\n")

	out, err := docs()
	if err != nil || !strings.Contains(out, "✔ Updated AGENTS.md") || !strings.Contains(out, "✔ Updated README.md") {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := read(t, filepath.Join(root, "AGENTS.md")); got != withSection {
		t.Errorf("AGENTS.md is not the current text with the section:\n%s", got)
	}
	if got := read(t, filepath.Join(root, "README.md")); got != readme {
		t.Errorf("README.md is not the current text:\n%s", got)
	}

	// Edited outside the region, the document is the project's; what gosei
	// writes now, next to it, carries the section.
	write(t, filepath.Join(root, "AGENTS.md"), strings.Replace(
		string(stamp([]byte(strings.Replace(body, "## ", "## Old ", 1)), kindApp)), "## Old ", "## Mine ", 1))
	if _, err := docs(); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(root, "AGENTS.md.gosei")); got != withSection {
		t.Errorf("AGENTS.md.gosei lacks the section:\n%s", got)
	}
}

// TestDocsOffersOnlyWhatIsNew: a document without a marker is the
// project's and gets no README.md.gosei unless asked (--offer); an edited
// one with its marker gets one only while what gosei writes differs from
// what the marker records, and it is not rewritten when it would not
// change. Taking the marker line of the offer settles it.
func TestDocsOffersOnlyWhatIsNew(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	e, created := r.env(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, created)
	}
	root := filepath.Join(dir, "shop")
	readme := read(t, filepath.Join(root, "README.md"))
	side := filepath.Join(root, "README.md.gosei")
	docs := func(args ...string) string {
		t.Helper()
		project, out := testEnv(root)
		if err := run(ctx, append([]string{"docs"}, args...), project); err != nil {
			t.Fatalf("gosei docs %v: %v\n%s", args, err, out)
		}
		return out.String()
	}
	body := readme[:strings.LastIndex(readme, "<!-- gosei:generated")]

	// The project's own README, without a marker.
	write(t, filepath.Join(root, "README.md"), "# Shop\n\nOur own README.\n")
	for range 2 {
		if out := docs(); !strings.Contains(out, "README.md · the project's (it has no marker), left alone; gosei docs --offer") || exists(side) {
			t.Fatalf("a README without a marker:\n%s", out)
		}
	}
	if out := docs("--check"); !strings.Contains(out, "README.md · the project's (it has no marker)") {
		t.Errorf("--check on a README without a marker:\n%s", out)
	}
	docs("--offer")
	if got := read(t, side); got != readme {
		t.Errorf("--offer wrote:\n%s", got)
	}
	project, out := testEnv(root)
	if err := run(ctx, []string{"docs", "--check", "--offer"}, project); err == nil {
		t.Errorf("--check with --offer ran:\n%s", out)
	}
	if err := os.Remove(side); err != nil {
		t.Fatal(err)
	}

	// Edited by hand under the marker of what gosei writes now: nothing new.
	edited := strings.Replace(readme, "\n\n<!-- gosei:generated", "\nOur own notes.\n\n<!-- gosei:generated", 1)
	write(t, filepath.Join(root, "README.md"), edited)
	if out := docs(); !strings.Contains(out, "README.md · edited by hand: the project's, left alone; what gosei writes for it has not changed since") || exists(side) {
		t.Fatalf("an edited README with nothing new:\n%s", out)
	}

	// Edited under the marker of an earlier gosei: offered, once.
	old := strings.Replace(string(stamp([]byte(strings.Replace(body, "## ", "## Old ", 1)), kindApp)),
		"\n\n<!-- gosei:generated", "\nOur own notes.\n\n<!-- gosei:generated", 1)
	write(t, filepath.Join(root, "README.md"), old)
	if out := docs("--check"); !strings.Contains(out, "what gosei writes for it has changed — gosei docs writes it next to it, in README.md.gosei") || exists(side) {
		t.Fatalf("--check on an edited README with something new:\n%s", out)
	}
	if out := docs(); !strings.Contains(out, "what gosei writes now is in README.md.gosei") || read(t, side) != readme {
		t.Fatalf("an edited README with something new:\n%s", out)
	}
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(side, past, past); err != nil {
		t.Fatal(err)
	}
	docs()
	if info, err := os.Stat(side); err != nil || !info.ModTime().Equal(past) {
		t.Errorf("README.md.gosei was written again with the same content: %v", err)
	}

	// The project takes the marker line of the offer: settled.
	marker := readme[strings.LastIndex(readme, "<!-- gosei:generated"):]
	write(t, filepath.Join(root, "README.md"), old[:strings.LastIndex(old, "<!-- gosei:generated")]+marker)
	if err := os.Remove(side); err != nil {
		t.Fatal(err)
	}
	if out := docs(); !strings.Contains(out, "has not changed since") || exists(side) {
		t.Fatalf("after taking the marker:\n%s", out)
	}
	if got := read(t, filepath.Join(root, "README.md")); !strings.Contains(got, "Our own notes.") {
		t.Errorf("the README was changed:\n%s", got)
	}
}
