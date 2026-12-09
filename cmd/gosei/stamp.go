package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// The README.md and AGENTS.md gosei writes end with a marker, an HTML
// comment that is invisible when the file is rendered:
//
//	<!-- gosei:generated format=1 kind=app sha256=<64 hex digits> — … -->
//
// The hash covers everything above the marker line. A file is still as
// generated while its marker is there and the hash matches; then
// "gosei add" may regenerate it from the current templates. A file whose
// text changed, or whose marker is gone, belongs to whoever edited it.
//
// The comparison forgives what editors and tools do without anybody
// editing: line endings (CRLF, as git may check a file out on Windows) and
// whitespace or blank lines at the end of the file, before or after the
// marker. Nothing else.
//
// kind records the one choice of "gosei new" the code of a project does
// not show: whether it is an application or a microservice.
//
// The marker may only grow: new fields go after sha256, and a reader
// ignores what it does not know. A change to what the hash covers is a new
// format number:
//
//   - format=1: the hash covers the text above the marker. The files of
//     shipping and the framework's files of a frontend are written in it, and the documents were until the
//     project's region came; a reader still recognises both.
//   - format=2, the documents: the same, with the lines of the project's
//     region left out — everything between the line that opens it
//     (<!-- gosei:project … -->) and the line that closes it
//     (<!-- /gosei:project -->); the two lines themselves are covered. The
//     text the project writes there is its own: an edit there leaves the
//     document as generated, and a refresh carries it over.

// stampFormat is the format of the marker of the files of shipping, which
// have no region of the project.
const stampFormat = 1

// docStampFormat is the format of the marker of the documents: the hash
// leaves out the project's region.
const docStampFormat = 2

// The lines that open and close the project's region of a document. The
// opening line may say more before "-->".
var (
	regionStart = regexp.MustCompile(`^<!-- gosei:project\b.*-->$`)
	regionEnd   = "<!-- /gosei:project -->"
)

// projectRegion finds the project's region in text: the offsets of what is
// between its two lines (start is past the line break of the opening line,
// end is where the closing line begins). ok is false when text has no
// region, or one not closed — which is then no region at all.
func projectRegion(text []byte) (start, end int, ok bool) {
	opened := false
	for at := 0; at < len(text); {
		next := bytes.IndexByte(text[at:], '\n')
		lineEnd := at + next + 1
		if next < 0 {
			next, lineEnd = len(text)-at, len(text)
		}
		line := bytes.TrimRight(text[at:at+next], "\r")
		switch {
		case !opened && regionStart.Match(line):
			opened, start = true, lineEnd
		case opened && string(line) == regionEnd:
			return start, at, true
		}
		at = lineEnd
	}
	return 0, 0, false
}

// withoutRegion is text without what its project's region holds.
func withoutRegion(text []byte) []byte {
	start, end, ok := projectRegion(text)
	if !ok {
		return text
	}
	return append(append([]byte{}, text[:start]...), text[end:]...)
}

// carryRegion returns fresh, a document gosei writes now, with its region
// holding what the region of current holds — the project's text — or
// fresh itself when either has no region.
func carryRegion(fresh, current []byte) []byte {
	current = bytes.ReplaceAll(current, []byte("\r\n"), []byte("\n"))
	from, to, ok := projectRegion(current)
	start, end, fok := projectRegion(fresh)
	if !ok || !fok {
		return fresh
	}
	out := append([]byte{}, fresh[:start]...)
	out = append(out, current[from:to]...)
	return append(out, fresh[end:]...)
}

// docsWithStamp are the files of templates/project that carry the marker.
var docsWithStamp = map[string]bool{"README.md": true, "AGENTS.md": true}

var stampPattern = regexp.MustCompile(`^<!-- gosei:generated format=(\d+) kind=([a-z]+) sha256=([0-9a-f]{64})\b.*-->$`)

// commentStampPattern is the same marker in a file whose comments start
// with "#" — the Dockerfile, .dockerignore, the YAML of the CI and of the
// manifests (ship.go) — or with "//": the framework's files of a frontend
// (frontendfiles.go). The hash is taken the same way.
var commentStampPattern = regexp.MustCompile(`^(?:#|//) gosei:generated format=(\d+) kind=([a-z]+) sha256=([0-9a-f]{64})\b.*$`)

// stampHash is the hash of the text a marker of format 1 covers.
func stampHash(body []byte) string {
	sum := sha256.Sum256(normalizeDoc(body))
	return hex.EncodeToString(sum[:])
}

// docHash is the hash of the text a marker of format 2 covers: the
// project's region left out.
func docHash(body []byte) string {
	return stampHash(withoutRegion(normalizeDoc(body)))
}

// normalizeDoc is the text the hash is taken of: LF line endings and no
// whitespace at the end.
func normalizeDoc(text []byte) []byte {
	text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	return bytes.TrimRight(text, " \t\r\n")
}

// stamp ends a generated document with its marker.
func stamp(content []byte, kind string) []byte {
	if kind == "" {
		kind = kindApp
	}
	body := normalizeDoc(content)
	var out bytes.Buffer
	out.Write(body)
	fmt.Fprintf(&out, "\n\n<!-- gosei:generated format=%d kind=%s sha256=%s — gosei docs and gosei add regenerate this file while it is unchanged, keeping the project's region; once edited elsewhere, it is left alone -->\n",
		docStampFormat, kind, docHash(body))
	return out.Bytes()
}

// stampComment ends a generated file of shipping with its marker, a
// comment line.
func stampComment(content []byte, kind string) []byte {
	return stampLine(content, kind, "#", "gosei docs and gosei add regenerate this file while it is unchanged; once edited, it is left alone")
}

// stampSource ends a framework's file of a frontend (TypeScript) with its
// marker, a // comment line.
func stampSource(content []byte, kind string) []byte {
	return stampLine(content, kind, "//", "the framework's file: gosei docs and gosei add refresh it while it is unchanged; once edited, it is left alone (\"The framework's files\" in docs/frontend.md)")
}

// stampLine ends content with the marker of format 1 in a comment line
// opened by comment, followed by note.
func stampLine(content []byte, kind, comment, note string) []byte {
	if kind == "" {
		kind = kindApp
	}
	body := normalizeDoc(content)
	var out bytes.Buffer
	out.Write(body)
	fmt.Fprintf(&out, "\n\n%s gosei:generated format=%d kind=%s sha256=%s — %s\n", comment, stampFormat, kind, stampHash(body), note)
	return out.Bytes()
}

// docStamp is what the marker of a document says.
type docStamp struct {
	found bool   // the document ends with a marker
	kind  string // the kind of project it records
	// intact tells that the text above the marker is what the hash
	// covers: nobody edited the document.
	intact bool
	// hash is the hash the marker records: of the text gosei wrote, in a
	// format this CLI reads; empty otherwise.
	hash string
}

// readStamp reads the marker at the end of a document.
func readStamp(content []byte) docStamp {
	text := normalizeDoc(content)
	start := bytes.LastIndexByte(text, '\n') + 1
	last := bytes.TrimSpace(text[start:])
	m := stampPattern.FindSubmatch(last)
	if m == nil {
		m = commentStampPattern.FindSubmatch(last)
	}
	if m == nil {
		return docStamp{}
	}
	var hash string
	switch string(m[1]) {
	case "1":
		hash = stampHash(text[:start])
	case "2":
		hash = docHash(text[:start])
	default:
		// A format this CLI does not know: the document is a newer CLI's
		// and is left alone.
		return docStamp{found: true, kind: string(m[2])}
	}
	return docStamp{found: true, kind: string(m[2]), intact: hash == string(m[3]), hash: string(m[3])}
}

// projectKind tells what the project at dir is, app or service, by the
// marker of its AGENTS.md or README.md. A project generated before the
// marker existed, or whose markers are gone, is an app: what every project
// was before the kind existed.
func projectKind(dir string) string {
	for _, name := range []string{"AGENTS.md", "README.md"} {
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if s := readStamp(content); s.found && (s.kind == kindApp || s.kind == kindService) {
			return s.kind
		}
	}
	return kindApp
}
