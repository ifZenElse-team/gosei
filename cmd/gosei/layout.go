package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// gosei supports one layout of a project, the one it writes. What a project
// of gosei v0.8.0 or before may still have, and what would otherwise go
// unnoticed — it builds, starts and passes its tests — is found here, so
// that no command writes the present layout next to the earlier one or
// describes the project as something it is not.

// upgradeNotes is where the steps of the move are.
const upgradeNotes = `"Upgrading from v0.8.0" in the notes of v0.9.0, https://github.com/ifZenElse-team/gosei/blob/main/CHANGELOG.md`

// templatesMethod is how a module handed out its own templates.
var templatesMethod = regexp.MustCompile(`(?m)^func \([^)]*\) Templates\(\) fs\.FS\b`)

// earlierLayout lists what of the project at dir is where gosei v0.8.0 and
// before put it, each with where it belongs; nil for a project of the
// present layout.
func earlierLayout(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, "internal"))
	if err != nil {
		return nil
	}
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if closedPart(filepath.Join(dir, "internal", name)) {
			found = append(found, fmt.Sprintf("internal/%[1]s/internal/core: a module is one package, its files belong in internal/%[1]s", name))
		}
		if name == "site" {
			if exists(filepath.Join(dir, "internal", name, "templates", "layout.html")) {
				found = append(found, "internal/site/templates: the templates of a site belong in templates/, at the root of the project")
			}
			continue
		}
		files, _ := filepath.Glob(filepath.Join(dir, "internal", name, "*.go"))
		for _, file := range files {
			if src, err := os.ReadFile(file); err == nil && templatesMethod.Match(src) {
				found = append(found, fmt.Sprintf("internal/%[1]s/%[2]s: the method Templates is not read; the templates of the module belong in templates/%[1]s", name, filepath.Base(file)))
			}
		}
	}
	return found
}

// closedPart reports whether the module in dir has the package core below
// its own internal/ — unless it accepts the finding of the architecture
// check with a directive.
func closedPart(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "internal", "core", "*.go"))
	for _, file := range files {
		if src, err := os.ReadFile(file); err == nil && bytes.Contains(src, []byte("archtest:allow ")) {
			return false
		}
	}
	return len(files) > 0
}

// presentLayout refuses to write into a project of an earlier layout.
func presentLayout(dir string) error {
	found := earlierLayout(dir)
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("nothing was written: the project is laid out as gosei v0.8.0 and before did it, and this gosei supports the present layout only:\n  - %s\n"+
		"Move it first: %s. A project that stays at v0.8.0 needs the command line of v0.8.0 (go install %s/cmd/gosei@v0.8.0)",
		strings.Join(found, "\n  - "), upgradeNotes, corePath)
}

// noteEarlierLayout says it where a command goes on, and reports whether
// there was anything to say.
func noteEarlierLayout(u *ui, dir string) bool {
	found := earlierLayout(dir)
	if len(found) == 0 {
		return false
	}
	u.manual("The project is laid out as gosei v0.8.0 and before did it; from v0.9.0 on it has to be moved: "+upgradeNotes, found...)
	return true
}

// coreSchema is a schema of the OpenAPI document named after a package core.
var coreSchema = regexp.MustCompile(`"(Page)?Core[A-Z]\w*"\s*:`)

// namedAfterTheModules refuses an OpenAPI document whose schemas are named
// after the closed part of a module: the types generated from it would give
// the clients other names without the API having changed.
func namedAfterTheModules(dir string, document []byte) error {
	if exists(filepath.Join(dir, "internal", "core")) || !coreSchema.Match(document) {
		return nil
	}
	modules, _ := filepath.Glob(filepath.Join(dir, "internal", "*"))
	for _, module := range modules {
		if closedPart(module) {
			name := filepath.Base(module)
			return fmt.Errorf("the schemas of the API are named after the package internal/%[1]s/internal/core (Core…) instead of the module: a module is one package. "+
				"Do not generate the types from it: move the files into internal/%[1]s, and the names are as before — %[2]s", name, upgradeNotes)
		}
	}
	return nil
}

// installFrontend installs the dependencies of the frontend, e being in its
// directory. npm leaves packages in a lockfile it writes from nothing that
// nothing depends on, marked extraneous, and drops them at the next install;
// they are dropped here, so that the lockfile committed with the project is
// the one it keeps.
func installFrontend(ctx context.Context, e env, manager string) error {
	if err := e.tool(ctx, manager, "install"); err != nil || manager != "npm" {
		return err
	}
	lock, err := os.ReadFile(filepath.Join(e.dir, "package-lock.json"))
	if errors.Is(err, fs.ErrNotExist) || !bytes.Contains(lock, []byte(`"extraneous": true`)) {
		return nil
	}
	return e.tool(ctx, manager, "prune")
}
