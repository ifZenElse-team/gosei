package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func newDocsCommand(e env) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "docs",
		Short: "Refresh README.md and AGENTS.md of the project to what gosei writes now (--check for CI)",
		Long: `Refresh the documents gosei wrote for the project — README.md and
AGENTS.md — to the text this version of gosei writes for it: the rules of
the framework, the guide pages, the stack of the project.

A document is refreshed only while its marker (the last line,
<!-- gosei:generated … -->) says it is still what gosei wrote. The text
between the two gosei:project lines above the marker is the project's own
section: it is not covered by the marker and is carried over as it is.
One edited elsewhere, or without its marker, is the project's and is left
alone; the text gosei writes now is put next to it, in <name>.gosei, with
the project's section, to compare and take from — then delete that file.

With --check nothing is written: the command fails when a document gosei
wrote is behind, which CI can run next to "gosei modules --check".`,
		Example: `  gosei docs
  gosei docs --check`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return refreshProjectDocs(e, newUI(e), check)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "write nothing; fail when a document gosei wrote is behind")
	return cmd
}

// refreshProjectDocs is gosei docs: it reports, for each document of the
// project, what it did.
func refreshProjectDocs(e env, u *ui, check bool) error {
	state, err := inspectProject(e.dir)
	if err != nil {
		return err
	}
	data := state.data()
	u.intro("docs of " + state.app)
	var behind []string
	for _, name := range keptFiles(e.dir) {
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
			if err := os.WriteFile(filepath.Join(e.dir, filepath.FromSlash(name)), d.fresh, 0o644); err != nil {
				return err
			}
			u.done("Updated " + name)
		case docEdited:
			if check || d.fresh == nil {
				u.skipped(name, "edited by hand: the project's, left alone")
				continue
			}
			next := name + ".gosei"
			if err := os.WriteFile(filepath.Join(e.dir, filepath.FromSlash(next)), d.fresh, 0o644); err != nil {
				return err
			}
			u.skipped(name, fmt.Sprintf("edited by hand: the project's, left alone; what gosei writes now is in %s — compare (git diff --no-index %s %s), take what you want, delete %s", next, name, next, next))
		}
	}
	if len(behind) > 0 {
		return errors.New(strings.Join(behind, " and ") + " behind what gosei writes now; run: gosei docs")
	}
	return nil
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
	for _, name := range keptFiles(dir) {
		if examineDoc(dir, name, data, data).state == docBehind {
			behind = append(behind, name)
		}
	}
	return behind
}
