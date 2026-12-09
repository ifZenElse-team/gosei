package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

func newDocsCommand(e env) *cobra.Command {
	var check, offer bool
	cmd := &cobra.Command{
		Use:   "docs",
		Short: "Refresh what gosei wrote for the project — README.md, AGENTS.md, the files of shipping, the framework's files of the frontend — to what it writes now (--check for CI)",
		Long: `Refresh the files gosei wrote for the project and keeps current to what
this version of gosei writes for it: the documents README.md and AGENTS.md
(the rules of the framework, the guide pages, the stack of the project),
the files of shipping (the Dockerfile and .dockerignore) and, in a React,
Vue or Svelte frontend with the skeleton, the framework's files of the
frontend — the API client, the query layer, errors, paging, the guards and
the router, and their tests (docs/frontend.md, "The framework's files"). A
framework's file the frontend lacks is written. A file an earlier gosei
wrote and this one does not — the pipeline of a CI, the manifests of a
deployment — is the project's: it is neither read nor reported.

A file is refreshed only while its marker (the last line,
<!-- gosei:generated … --> or the same in a # or // comment) says it is
still what gosei wrote; a framework's file of a frontend generated before
the marker is recognised by its text. The text between the two
gosei:project lines above the marker of a document is the project's own
section: it is not covered by the marker and is carried over as it is.
A file edited elsewhere, or one without its marker, is the project's and
is left alone. When what gosei writes for an edited file has changed since
it wrote the file — the hash in its marker — the new text is put next to
it, in <name>.gosei (with the project's section), to compare and take
from; copying its last line, the marker, into the file records that the
project has seen that text, and nothing is offered until gosei writes
something else. A file without a marker — written by the project, or whose
marker the project removed to make it its own — is offered nothing; with
--offer, every file of the project's gets its <name>.gosei. A <name>.gosei
is written only when its content changes.

The libraries the framework's files of the frontend are written for are
compared with frontend/package.json, which is the project's: a version it
asks below theirs is reported, with the npm command, never written.

With --check nothing is written: the command fails when a file gosei
wrote is behind, which CI can run next to "gosei modules --check".`,
		Example: `  gosei docs
  gosei docs --check
  gosei docs --offer   # what gosei writes, next to every file that is the project's`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if check && offer {
				return errors.New("--check writes nothing; --offer writes files next to the project's: give one of them")
			}
			return refreshProjectDocs(e, newUI(e), check, offer)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "write nothing; fail when a file gosei wrote is behind")
	cmd.Flags().BoolVar(&offer, "offer", false, "write what gosei would into <name>.gosei next to every file that is the project's, with a marker or without")
	return cmd
}

// refreshProjectDocs is gosei docs: it reports, for each document of the
// project, what it did.
func refreshProjectDocs(e env, u *ui, check, offer bool) error {
	state, err := inspectProject(e.dir)
	if err != nil {
		return err
	}
	data := state.data()
	u.intro("docs of " + state.app)
	var behind []string
	for _, name := range keptFiles(e.dir, data) {
		d := examineDoc(e.dir, name, data, data)
		switch d.state {
		case docMissing:
			u.skipped(name, "not in the project")
		case docCurrent:
			u.done(name + " is up to date")
		case docBehind:
			if check {
				behind = append(behind, name)
				u.skipped(name, "behind what gosei writes now; run: gosei docs")
				continue
			}
			file := filepath.Join(e.dir, filepath.FromSlash(name))
			verb := "Updated "
			if !exists(file) {
				verb = "Wrote "
			}
			if err := writeFile(file, d.fresh); err != nil {
				return err
			}
			u.done(verb + name)
		case docEdited:
			if err := offerDoc(e.dir, name, d.fresh, u, check, offer); err != nil {
				return err
			}
		}
	}
	if libs := librariesBehind(e.dir, data); len(libs) > 0 {
		u.note(librariesNote(libs))
	}
	if len(behind) > 0 {
		return errors.New(joinAnd(frontendNames(behind)) + " behind what gosei writes now; run: gosei docs")
	}
	return nil
}

// offerDoc deals with the file name of the project at dir that is the
// project's, fresh being what gosei writes for it now: it writes fresh next
// to it, in <name>.gosei, when the file has a marker and fresh is not what
// the marker records gosei wrote (or always, with offer), and only when
// that changes the file <name>.gosei. With check it only tells.
func offerDoc(dir, name string, fresh []byte, u *ui, check, offer bool) error {
	current, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	marked := readStamp(current).found
	switch {
	case fresh == nil:
		u.skipped(name, "edited by hand: the project's, left alone")
		return nil
	case !offer && !marked:
		u.skipped(name, "the project's (it has no marker), left alone; gosei docs --offer writes what gosei would next to it")
		return nil
	case !offer && !hasNews(current, fresh):
		u.skipped(name, "edited by hand: the project's, left alone; what gosei writes for it has not changed since")
		return nil
	case check:
		u.skipped(name, "edited by hand: the project's, left alone; what gosei writes for it has changed — gosei docs writes it next to it, in "+name+".gosei")
		return nil
	}
	next := name + ".gosei"
	path := filepath.Join(dir, filepath.FromSlash(next))
	if old, err := os.ReadFile(path); err != nil || !bytes.Equal(old, fresh) {
		if err := os.WriteFile(path, fresh, 0o644); err != nil {
			return err
		}
	}
	how := fmt.Sprintf("take what you want, delete %s", next)
	if marked {
		how = fmt.Sprintf("take what you want and its last line, the marker, then delete %s: gosei offers again only when what it writes changes", next)
	}
	u.skipped(name, fmt.Sprintf("edited by hand: the project's, left alone; what gosei writes now is in %s — compare (git diff --no-index %s %s), %s", next, name, next, how))
	return nil
}

// hasNews reports whether fresh, what gosei writes for a file now, is
// other than what the marker of current records gosei wrote into it. A
// file without a marker, or with one of a format this CLI does not read,
// has none.
func hasNews(current, fresh []byte) bool {
	c := readStamp(current)
	return c.hash != "" && c.hash != readStamp(fresh).hash
}

// docsBehind lists the documents of the project at dir that gosei wrote
// and that are behind what it writes now.
func docsBehind(dir string) []string {
	state, err := inspectProject(dir)
	if err != nil {
		return nil
	}
	data := state.data()
	var behind []string
	for _, name := range keptFiles(dir, data) {
		if examineDoc(dir, name, data, data).state == docBehind {
			behind = append(behind, name)
		}
	}
	return behind
}
