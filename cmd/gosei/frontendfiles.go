package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The framework's files of a frontend: the part of the skeleton of a
// single-page frontend that is logic the project uses and does not edit —
// the API client, the query layer, errors, paging, who may open a page, the
// router with its guards, and their tests. Like the documents, they end
// with the marker (stamp.go, a // comment), and "gosei docs" and
// "gosei add" refresh each one while it is unchanged; an edited one is the
// project's, and gosei docs writes what gosei writes now next to it, in
// <name>.gosei.
//
// Everything else the generator writes into a frontend is the project's
// from the first minute and is never refreshed: routes.ts (the list of
// pages, and in Svelte the helpers next to it), the entry point, the shell,
// the pages, the components, the styles, the configuration, package.json.
// schema.d.ts is generated from the backend by "gosei gen api".
//
// A frontend without the skeleton (.NoSkeleton) and an Astro site have no
// framework's files: their client is the project's.

// frameworkFiles are the framework's files of a frontend with the
// skeleton, in the paths of the flat layout relative to frontend/
// (fsdPath gives those of Feature-Sliced Design). A file only some
// projects have — the guards of own accounts, the router of React — is
// one when the rendering for the project has it.
var frameworkFiles = []string{
	"src/api/client.ts",
	"src/api/errors.ts",
	"src/api/errors.test.ts",
	"src/api/paging.ts",
	"src/api/paging.test.ts",
	"src/api/query.ts",
	"src/api/query.test.ts",
	"src/api/queryClient.ts",
	"src/api/access.ts",
	"src/api/access.test.ts",
	"src/api/session.ts",
	"src/router.ts",
	"src/router.tsx",
}

// fsdFrameworkFiles are the framework's files only the Feature-Sliced
// Design layout has: the public API of the api segment, which exports
// what the files above export.
var fsdFrameworkFiles = []string{apiDirFSD + "/index.ts"}

// isFrameworkFile reports whether rel, a path relative to frontend/, is a
// framework's file in the layout fsd says.
func isFrameworkFile(rel string, fsd bool) bool {
	for _, f := range frameworkFiles {
		if fsd {
			f, _ = fsdPath(f)
		}
		if rel == f {
			return true
		}
	}
	return fsd && slices.Contains(fsdFrameworkFiles, rel)
}

// frameworkFilesOf renders the framework's files of the frontend data
// describes, with their markers, by their paths relative to frontend/:
// none for a frontend without the skeleton.
func frameworkFilesOf(data templateData) (map[string][]byte, error) {
	if !data.Skeleton() {
		return nil, nil
	}
	files, err := renderFrontendFiles(data)
	if err != nil {
		return nil, err
	}
	for rel := range files {
		if !isFrameworkFile(rel, data.FSD) {
			delete(files, rel)
		}
	}
	return files, nil
}

// frameworkFileNames lists the framework's files of the frontend data
// describes, as names of the project (frontend/src/api/query.ts), sorted.
func frameworkFileNames(data templateData) []string {
	files, err := frameworkFilesOf(data)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, frontendDir+"/"+rel)
	}
	sort.Strings(names)
	return names
}

// isFrameworkFileName reports whether name, a path in the project, is
// under frontend/ — the only place keptFiles lists such files from.
func isFrameworkFileName(name string) bool {
	return strings.HasPrefix(name, frontendDir+"/")
}

// examineFrameworkFile is examineDoc for a framework's file of the
// frontend, name being its path in the project: rendered for the project
// as data describes it. A missing one is behind: the project has the
// skeleton, and the other files import it.
func examineFrameworkFile(dir, name string, data templateData) doc {
	rel := strings.TrimPrefix(name, frontendDir+"/")
	current, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	missing := err != nil
	s := readStamp(current)
	if s.found {
		data.Kind = s.kind
	}
	files, err := frameworkFilesOf(data)
	if err != nil || files[rel] == nil {
		return doc{state: docEdited}
	}
	fresh := files[rel]
	switch {
	case missing:
		return doc{state: docBehind, fresh: fresh}
	case !s.intact:
		return doc{state: docEdited, fresh: fresh}
	case bytes.Equal(current, fresh):
		return doc{state: docCurrent, fresh: fresh}
	}
	return doc{state: docBehind, fresh: fresh}
}

// skeletonLibraries are the packages the framework's files of a frontend
// import or are tested with: their versions in package.json are what the
// files are written for.
func skeletonLibraries(frontend string) []string {
	router := map[string]string{feReact: "react-router", feVue: "vue-router", feSvelte: "sv-router"}[frontend]
	return []string{"openapi-fetch", "@tanstack/" + frontend + "-query", router, "vitest"}
}

// librariesBehind lists the libraries of the framework's files that the
// package.json of the frontend at dir asks in an older version than the
// framework's files are written for — the lower bound of its range below
// that of the package.json gosei writes now — as "name: has → wants".
// It only reads: package.json is the project's. A range it cannot read is
// not reported.
func librariesBehind(dir string, data templateData) []string {
	if !data.Skeleton() {
		return nil
	}
	want, err := renderFile("templates/frontend/"+data.Frontend, "package.json", data)
	if err != nil {
		return nil
	}
	have, err := os.ReadFile(filepath.Join(dir, frontendDir, "package.json"))
	if err != nil {
		return nil
	}
	wanted, had := packageVersions(want), packageVersions(have)
	var behind []string
	for _, lib := range skeletonLibraries(data.Frontend) {
		w, h := wanted[lib], had[lib]
		wv, wok := lowerBound(w)
		hv, hok := lowerBound(h)
		switch {
		case w == "" || !wok:
		case h == "":
			behind = append(behind, fmt.Sprintf("%s: missing → %s", lib, w))
		case hok && older(hv, wv):
			behind = append(behind, fmt.Sprintf("%s: %s → %s", lib, h, w))
		}
	}
	return behind
}

// packageVersions are the ranges of every dependency of a package.json.
func packageVersions(content []byte) map[string]string {
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(content, &pkg) != nil {
		return nil
	}
	all := map[string]string{}
	for name, v := range pkg.DevDependencies {
		all[name] = v
	}
	for name, v := range pkg.Dependencies {
		all[name] = v
	}
	return all
}

// lowerBound is the least version a range of npm allows when it is one of
// the plain forms — 1.2.3, ^1.2.3, ~1.2.3, >=1.2.3, with a missing minor or
// patch being 0; ok is false for any other form.
func lowerBound(r string) (v [3]int, ok bool) {
	r = strings.TrimSpace(r)
	r = strings.TrimLeft(r, "^~>=v ")
	if r == "" || strings.ContainsAny(r, " |<*xX") {
		return v, false
	}
	if i := strings.IndexAny(r, "-+"); i >= 0 {
		r = r[:i]
	}
	parts := strings.Split(r, ".")
	if len(parts) > 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// older reports whether version a is before version b.
func older(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// librariesNote is the line that tells the libraries of librariesBehind and
// how to take them; package.json stays the project's.
func librariesNote(behind []string) string {
	install := make([]string, 0, len(behind))
	for _, b := range behind {
		name, rest, _ := strings.Cut(b, ": ")
		_, to, _ := strings.Cut(rest, " → ")
		install = append(install, name+"@"+to)
	}
	return "The framework's files of the frontend are written for newer libraries than frontend/package.json asks (" +
		strings.Join(behind, ", ") + "); in frontend/: npm install " + strings.Join(install, " ")
}

// frontendNames shortens a list of names of the project for a line: the
// framework's files of the frontend become one entry.
func frontendNames(names []string) []string {
	var out []string
	n := 0
	for _, name := range names {
		if isFrameworkFileName(name) {
			n++
			continue
		}
		out = append(out, name)
	}
	switch {
	case n == 1:
		out = append(out, "a framework's file of the frontend")
	case n > 1:
		out = append(out, strconv.Itoa(n)+" framework's files of the frontend")
	}
	return out
}
