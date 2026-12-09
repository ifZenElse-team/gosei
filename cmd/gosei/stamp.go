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
// format number.

// stampFormat is the format of the marker gosei writes.
const stampFormat = 1

// docsWithStamp are the files of templates/project that carry the marker.
var docsWithStamp = map[string]bool{"README.md": true, "AGENTS.md": true}

var stampPattern = regexp.MustCompile(`^<!-- gosei:generated format=(\d+) kind=([a-z]+) sha256=([0-9a-f]{64})\b.*-->$`)

// commentStampPattern is the same marker in a file whose comments start
// with "#": the Dockerfile, .dockerignore, the YAML of the CI and of the
// manifests (ship.go). The hash is taken the same way.
var commentStampPattern = regexp.MustCompile(`^# gosei:generated format=(\d+) kind=([a-z]+) sha256=([0-9a-f]{64})\b.*$`)

// stampHash is the hash of the text a marker covers.
func stampHash(body []byte) string {
	sum := sha256.Sum256(normalizeDoc(body))
	return hex.EncodeToString(sum[:])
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
	fmt.Fprintf(&out, "\n\n<!-- gosei:generated format=%d kind=%s sha256=%s — gosei docs and gosei add regenerate this file while it is unchanged; once edited, it is left alone -->\n",
		stampFormat, kind, stampHash(body))
	return out.Bytes()
}

// stampComment ends a generated file of shipping with its marker, a
// comment line.
func stampComment(content []byte, kind string) []byte {
	if kind == "" {
		kind = kindApp
	}
	body := normalizeDoc(content)
	var out bytes.Buffer
	out.Write(body)
	fmt.Fprintf(&out, "\n\n# gosei:generated format=%d kind=%s sha256=%s — gosei docs and gosei add regenerate this file while it is unchanged; once edited, it is left alone\n",
		stampFormat, kind, stampHash(body))
	return out.Bytes()
}

// docStamp is what the marker of a document says.
type docStamp struct {
	found bool   // the document ends with a marker
	kind  string // the kind of project it records
	// intact tells that the text above the marker is what the hash
	// covers: nobody edited the document.
	intact bool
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
	if string(m[1]) != fmt.Sprint(stampFormat) {
		// A format this CLI does not know: the document is a newer CLI's
		// and is left alone.
		return docStamp{found: true, kind: string(m[2])}
	}
	return docStamp{found: true, kind: string(m[2]), intact: stampHash(text[:start]) == string(m[3])}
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
