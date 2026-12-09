package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadStamp(t *testing.T) {
	doc := stamp([]byte("# shop\n\nText.\n"), kindService)
	if s := readStamp(doc); !s.found || !s.intact || s.kind != kindService {
		t.Fatalf("a fresh document: %+v\n%s", s, doc)
	}
	if !strings.HasSuffix(string(doc), " -->\n") || !strings.Contains(string(doc), "Text.\n\n<!-- gosei:generated format=2 kind=service sha256=") {
		t.Errorf("the marker is the last line, after an empty one:\n%s", doc)
	}

	// What editors and tools do without anybody editing is forgiven.
	for name, changed := range map[string]string{
		"CRLF line endings":      strings.ReplaceAll(string(doc), "\n", "\r\n"),
		"no newline at the end":  strings.TrimSuffix(string(doc), "\n"),
		"blank lines at the end": string(doc) + "\n\n",
		"spaces after the text":  strings.Replace(string(doc), "Text.\n\n", "Text.\n\n\n", 1),
	} {
		if s := readStamp([]byte(changed)); !s.found || !s.intact {
			t.Errorf("%s: %+v", name, s)
		}
	}
	// Anything else is an edit.
	for name, changed := range map[string]string{
		"a changed word":   strings.Replace(string(doc), "Text.", "Test.", 1),
		"a line added":     strings.Replace(string(doc), "# shop\n", "# shop\nMine.\n", 1),
		"a trailing space": strings.Replace(string(doc), "# shop\n", "# shop \n", 1),
	} {
		if s := readStamp([]byte(changed)); !s.found || s.intact {
			t.Errorf("%s: %+v", name, s)
		}
	}
	// Without the marker the document is not recognised by it.
	removed := string(doc[:strings.LastIndex(string(doc), "<!--")])
	if s := readStamp([]byte(removed)); s.found {
		t.Errorf("marker removed: %+v", s)
	}
	// A format this CLI does not know is somebody else's.
	future := strings.Replace(string(doc), "format=2", "format=3", 1)
	if s := readStamp([]byte(future)); !s.found || s.intact || s.kind != kindService {
		t.Errorf("a later format: %+v", s)
	}
}

// The project's region of a document is not covered by the marker: the
// project writes there, and the document is still as generated.
func TestTheRegionOfTheProjectIsItsOwn(t *testing.T) {
	const open = "<!-- gosei:project — the project's own section -->\n"
	const closed = "<!-- /gosei:project -->\n"
	doc := string(stamp([]byte("# shop\n\nText.\n\n"+open+closed), kindApp))
	if s := readStamp([]byte(doc)); !s.intact {
		t.Fatalf("a fresh document: %+v\n%s", s, doc)
	}
	mine := "## This project\n\nOrders are never deleted.\n"
	filled := strings.Replace(doc, closed, mine+closed, 1)
	for name, text := range map[string]string{
		"written in the region": filled,
		"with CRLF":             strings.ReplaceAll(filled, "\n", "\r\n"),
	} {
		if s := readStamp([]byte(text)); !s.found || !s.intact {
			t.Errorf("%s: %+v\n%s", name, s, text)
		}
	}
	for name, text := range map[string]string{
		"an edit outside":       strings.Replace(filled, "Text.", "Test.", 1),
		"the region moved":      strings.Replace(strings.Replace(filled, open, "", 1), "# shop\n", "# shop\n"+open, 1),
		"the region not closed": strings.Replace(filled, closed, "", 1),
	} {
		if s := readStamp([]byte(text)); !s.found || s.intact {
			t.Errorf("%s: %+v\n%s", name, s, text)
		}
	}

	// A refresh carries the region over, as it is.
	fresh := stamp([]byte("# shop\n\nNew text.\n\n"+open+closed), kindApp)
	carried := carryRegion(fresh, []byte(strings.ReplaceAll(filled, "\n", "\r\n")))
	if !strings.Contains(string(carried), "New text.\n\n"+open+mine+closed+"\n<!-- gosei:generated") {
		t.Errorf("carried over:\n%s", carried)
	}
	if s := readStamp(carried); !s.intact {
		t.Errorf("the refreshed document: %+v", s)
	}
	// From a document without a region, nothing.
	if got := carryRegion(fresh, []byte("# shop\n")); string(got) != string(fresh) {
		t.Errorf("without a region:\n%s", got)
	}

	// A document of format 1 — before the region — is still recognised:
	// its hash covers all of its text.
	body := "# shop\n\nText."
	old := body + "\n\n<!-- gosei:generated format=1 kind=service sha256=" + stampHash([]byte(body)) + " — … -->\n"
	if s := readStamp([]byte(old)); !s.found || !s.intact || s.kind != kindService {
		t.Errorf("format 1: %+v", s)
	}
	if s := readStamp([]byte(strings.Replace(old, "Text.", "Test.", 1))); s.intact {
		t.Errorf("format 1, edited: %+v", s)
	}
}

// A document with the marker is regenerated from the current templates when
// the project changes, whichever stack it was generated with; one edited by
// hand, or without its marker, is left alone.
func TestGeneratedDocumentsAreRecognisedByTheirMarker(t *testing.T) {
	ctx := context.Background()

	t.Run("regenerated", func(t *testing.T) {
		root, r := plainProject(t, "--kind", "service", "--db", "pgx", "--auth", "none")
		has(t, root, "AGENTS.md", "| Authentication | none |", "| Broker | none |")
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "gateway"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
			t.Errorf("the documents must be recognised:\n%s", out)
		}
		agents := has(t, root, "AGENTS.md", "| Authentication | gateway headers (`auth/gateway`) |", "| Kind | service", "Never read `X-User-ID`")
		if s := readStamp([]byte(agents)); !s.intact || s.kind != kindService {
			t.Errorf("the new marker: %+v", s)
		}
		has(t, root, "README.md", "- **Authentication:** gateway headers", "## Sign in")
		// The symlinks of the agents of other vendors still point at it.
		for _, alias := range []string{"CLAUDE.md", "GEMINI.md"} {
			if target, err := os.Readlink(filepath.Join(root, alias)); err != nil || target != "AGENTS.md" {
				t.Errorf("%s: %q, %v", alias, target, err)
			}
			if read(t, filepath.Join(root, alias)) != agents {
				t.Errorf("%s does not show the regenerated AGENTS.md", alias)
			}
		}

		// A broker, added to the service, goes into the stack too.
		e, out = r.env(root)
		if err := run(ctx, []string{"add", "broker", "nats", "--no-tidy"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "AGENTS.md", "| Broker | NATS JetStream (`events/nats`), fed by the outbox |", "**Announce an event to other services**")
	})

	t.Run("line endings and the end of the file", func(t *testing.T) {
		root, r := plainProject(t)
		readme := filepath.Join(root, "README.md")
		crlf := strings.ReplaceAll(read(t, readme), "\n", "\r\n") + "\r\n"
		write(t, readme, crlf)
		agents := filepath.Join(root, "AGENTS.md")
		write(t, agents, strings.TrimSuffix(read(t, agents), "\n"))
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "db", "pgx", "--no-tidy"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(out.String(), "✔ Updated README.md and AGENTS.md") {
			t.Errorf("the documents must be recognised:\n%s", out)
		}
		has(t, root, "README.md", "- **Database:** PostgreSQL through pgx")
	})

	t.Run("edited", func(t *testing.T) {
		root, r := plainProject(t)
		agents := filepath.Join(root, "AGENTS.md")
		edited := strings.Replace(read(t, agents), "## Commands", "## Our rules\n\nAsk first.\n\n## Commands", 1)
		write(t, agents, edited)
		readme := filepath.Join(root, "README.md")
		content := read(t, readme)
		withoutMarker := content[:strings.LastIndex(content, "<!--")]
		write(t, readme, withoutMarker)
		e, out := r.env(root)
		if err := run(ctx, []string{"add", "auth", "gateway"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(out.String(), "– README.md and AGENTS.md · edited by hand, left as it is") {
			t.Errorf("the edited documents must be left alone:\n%s", out)
		}
		if read(t, agents) != edited || read(t, readme) != withoutMarker {
			t.Error("an edited document was changed")
		}
	})
}
