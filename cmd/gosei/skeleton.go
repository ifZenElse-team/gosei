package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The skeleton of a single-page frontend (React, Vue, Svelte): a router
// whose pages are listed in routes.ts, the shell around them, the query
// layer over the typed client (src/api/query.ts, queryClient.ts), the
// helpers of errors and pages, and a page per module. Frontends generated
// before it have one start page and plain calls per module; the CLI tells
// the two apart by the query layer (frontendSkeleton) and never converts one
// into the other.

const (
	// apiQueryName is the query layer of the skeleton, next to the client.
	apiQueryName = "query.ts"
	// pagesMarker is the line of routes.ts the page of a new module is
	// inserted above.
	pagesMarker = "// gosei:pages"
)

// frontendSkeleton reports whether the frontend of the project at dir has
// the skeleton: its query layer is next to the API client.
func frontendSkeleton(dir string, fsd bool) bool {
	return exists(filepath.Join(dir, frontendDir, filepath.FromSlash(apiDir(fsd)), apiQueryName))
}

// Skeleton tells the templates that the frontend is a single-page
// application with the skeleton: a new one, or one generated with it.
func (d templateData) Skeleton() bool { return d.Vite() && !d.NoSkeleton }

// startPage is the file of the start page of the frontend of the project at
// dir, relative to frontend/: frontendEntry, or src/App.* of a flat frontend
// generated before the skeleton.
func startPage(dir, frontend string, fsd bool) string {
	if usesVite(frontend) && !fsd {
		if old := "src/App." + componentExt(frontend); exists(filepath.Join(dir, frontendDir, filepath.FromSlash(old))) {
			return old
		}
	}
	return frontendEntry(frontend, fsd)
}

// routesFile is the file that lists the pages of a frontend with the
// skeleton, relative to frontend/.
func routesFile(fsd bool) string {
	if fsd {
		return "src/app/routes.ts"
	}
	return "src/routes.ts"
}

// ModuleTitle is the module as a title, for its page and its entry in the
// navigation: orders is Orders. It is the first module of a new project, or
// the module being generated.
func (d templateData) ModuleTitle() string {
	name := d.Name
	if name == "" {
		name = d.FirstModule
	}
	if name == "" {
		return ""
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// ExportComponent is the line of a public API (index.ts) that exports a
// component of the framework by name: React components are named exports,
// a .vue or .svelte file has a default one.
func (d templateData) ExportComponent(name, from string) string {
	if d.Frontend == feReact {
		return "export { " + name + " } from '" + from + "'"
	}
	return "export { default as " + name + " } from '" + from + d.ComponentImport() + "'"
}

// PageRoute is the entry of routes.ts for the page of a module.
func (d templateData) PageRoute() string {
	name := d.Name
	if name == "" {
		name = d.FirstModule
	}
	component := d.ModuleTitle() + "Page"
	from := "'@/pages/" + name + "'"
	if !d.FSD {
		from = "'./pages/" + component + d.ComponentImport() + "'"
	}
	load := "import(" + from + ").then((m) => m." + component + ")"
	switch {
	case d.Frontend == feSvelte && d.FSD:
		// sv-router wants the module of the page: { default }.
		load = "import(" + from + ").then((m) => ({ default: m." + component + " }))"
	case d.Frontend == feSvelte:
		load = "import(" + from + ")"
	case d.Frontend == feVue && !d.FSD:
		load = "import(" + from + ").then((m) => m.default)"
	}
	access := ""
	if d.AuthSession() {
		access = "access: { signedIn: true }, "
	}
	return "{ path: '/" + name + "', label: '" + d.ModuleTitle() + "', " + access + "load: () => " + load + " },"
}

// fsdModulePath is where a file of the page of a module, written by
// templates/frontend/module-<framework> in the paths of the flat layout,
// goes in the Feature-Sliced Design layout: the list is the UI of the
// entity, the form and the delete button are features, the page a page.
// The features of an entity are grouped in a folder named after it —
// features/order/save, features/order/delete —, so that the layer has one
// group per module rather than two slices: Steiger refuses more than 20
// ungrouped slices in a layer (fsd/excessive-slicing), which two features
// per module would reach at ten modules.
func fsdModulePath(rel string, d templateData) string {
	ext := "." + componentExt(d.Frontend)
	slice := d.EntitySlice()
	switch rel {
	case "src/components/" + d.Entity + "List" + ext:
		return "src/entities/" + slice + "/ui/" + d.Entity + "List" + ext
	case "src/components/" + d.Entity + "Form" + ext:
		return "src/features/" + slice + "/save/ui/" + d.Entity + "Form" + ext
	case "src/components/Delete" + d.Entity + "Button" + ext:
		return "src/features/" + slice + "/delete/ui/Delete" + d.Entity + "Button" + ext
	case "src/pages/" + d.ModuleTitle() + "Page" + ext:
		return "src/pages/" + d.Name + "/ui/" + d.ModuleTitle() + "Page" + ext
	}
	return rel
}

// writeModulePage writes the page of a module into the frontend of the
// project at dir — the list, the form, the delete button and the page that
// shows them — and returns the files and directories it wrote, relative to
// the project. Nothing is written when any of them exists.
func writeModulePage(dir string, data templateData) ([]string, error) {
	type file struct {
		rel     string
		content []byte
	}
	var files []file
	collect := func(rel string, content []byte) error {
		rel = strings.ReplaceAll(rel, "MODULE", data.ModuleTitle())
		if data.FSD {
			rel = fsdModulePath(rel, data)
		}
		files = append(files, file{rel, content})
		return nil
	}
	if err := renderEach("templates/frontend/module-"+data.Frontend, data, collect); err != nil {
		return nil, err
	}
	if data.FSD {
		// The public APIs of the slices of the features and of the page.
		if err := renderEach("templates/frontend/fsd/module", data, func(rel string, content []byte) error {
			if strings.HasPrefix(rel, "src/entities/") {
				return nil // written with the calls of the module
			}
			return collect(rel, content)
		}); err != nil {
			return nil, err
		}
	}
	var written []string
	seen := map[string]bool{}
	for _, f := range files {
		// What is reported, and must not exist yet: a file of the flat
		// layout; a slice of a feature (in the group of its entity, which
		// may exist) or a page in the other (the entity slice is the
		// module's, written with its calls).
		shown := f.rel
		if parts := strings.Split(f.rel, "/"); data.FSD && len(parts) > 3 {
			switch {
			case parts[1] == "entities":
				shown = ""
			case parts[1] == "features" && len(parts) > 4:
				shown = strings.Join(parts[:4], "/")
			default:
				shown = strings.Join(parts[:3], "/")
			}
		}
		if exists(filepath.Join(dir, frontendDir, filepath.FromSlash(f.rel))) {
			return nil, fmt.Errorf("%s/%s already exists", frontendDir, f.rel)
		}
		if shown != "" && !seen[shown] && exists(filepath.Join(dir, frontendDir, filepath.FromSlash(shown))) {
			return nil, fmt.Errorf("%s/%s already exists", frontendDir, shown)
		}
		if shown != "" && !seen[shown] {
			seen[shown] = true
			if data.FSD {
				shown += "/"
			}
			written = append(written, frontendDir+"/"+shown)
		}
	}
	sort.Strings(written)
	for _, f := range files {
		if err := writeFile(filepath.Join(dir, frontendDir, filepath.FromSlash(f.rel)), f.content); err != nil {
			return nil, err
		}
	}
	return written, nil
}

// renderFrontendFiles renders the files of a JavaScript frontend but the module
// of the start page, by their paths relative to frontend/: the files all of
// them share, the Vite set-up and the skeleton of the single-page
// applications, the framework's own; in the Feature-Sliced Design layout at
// the places of its layers (fsdPath), with the public APIs of the slices.
func renderFrontendFiles(data templateData) (map[string][]byte, error) {
	sets := []string{"templates/frontend/common"}
	if data.Vite() {
		sets = append(sets, "templates/frontend/vite")
	}
	sets = append(sets, "templates/frontend/"+data.Frontend)
	if data.FSD {
		sets = append(sets, "templates/frontend/fsd/common")
	}
	files := map[string][]byte{}
	for _, set := range sets {
		err := renderEach(set, data, func(rel string, content []byte) error {
			if data.FSD && !strings.HasPrefix(set, "templates/frontend/fsd/") {
				var keep bool
				if rel, keep = fsdPath(rel); !keep {
					return nil
				}
			}
			// The framework's files end with the marker that lets
			// "gosei docs" refresh them (frontendfiles.go).
			if data.Skeleton() && isFrameworkFile(rel, data.FSD) {
				content = stampSource(content, data.Kind)
			}
			files[rel] = content
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// sessionInSkeleton gives own accounts to a frontend with the skeleton, the
// project being described by before without them and by after with them:
// it writes the files only own accounts have (who may open a page, the
// sign-in page), and rewrites each file that changes with them — the
// router, the shell, the query client, the list of pages — while it is
// what the generator wrote; a file changed since is listed, to be changed
// by hand. It returns lines for the summary.
func sessionInSkeleton(dir string, u *ui, before, after templateData) ([][2]string, error) {
	old, err := renderFrontendFiles(before)
	if err != nil {
		return nil, err
	}
	fresh, err := renderFrontendFiles(after)
	if err != nil {
		return nil, err
	}
	rels := make([]string, 0, len(fresh))
	for rel := range fresh {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	var written, kept []string
	for _, rel := range rels {
		if rel == apiDir(after.FSD)+"/"+apiTypesName || bytes.Equal(old[rel], fresh[rel]) {
			continue // the API types are generated from the project
		}
		file := filepath.Join(dir, frontendDir, filepath.FromSlash(rel))
		current, err := os.ReadFile(file)
		switch {
		case errors.Is(err, os.ErrNotExist) && old[rel] == nil:
		case err == nil && bytes.Equal(current, fresh[rel]):
			continue
		case err == nil && bytes.Equal(current, old[rel]):
		case err == nil && isFrameworkFile(rel, after.FSD) && generatedFrameworkFile(rel, current):
			// A framework's file is the generator's by its marker, or by
			// the text a release wrote before the marker.
		default:
			kept = append(kept, frontendDir+"/"+rel)
			continue
		}
		if err := writeFile(file, fresh[rel]); err != nil {
			return nil, err
		}
		written = append(written, frontendDir+"/"+rel)
	}
	if len(written) > 0 {
		u.done("Wrote the sign-in page and the guards of the frontend · " + strings.Join(written, ", "))
	}
	var facts [][2]string
	if len(kept) > 0 {
		u.note("Changed since they were generated, so not rewritten: " + strings.Join(kept, ", ") +
			`. Compare them with a new project's ("gosei new --frontend ` + after.Frontend + ` --auth session"); in ` + routesFile(after.FSD) +
			`, give Page an "access?: Access" and the pages that need a signed-in user "access: { signedIn: true }" (see "Frontend" in the auth guide).`)
		facts = append(facts, [2]string{"Frontend", "own accounts in the files the generator still recognised; the rest by hand (see above)"})
	}
	return facts, nil
}

// moduleFrontend writes a new module into the frontend of the project at
// e.dir, laid out as fsd says. With the skeleton: the module of the API
// (type, queries, mutations) and, when page is true, its page with its
// route. Without (an Astro site, a frontend generated before the
// skeleton): the plain calls of the module, as such frontends have them.
func moduleFrontend(e env, u *ui, name, entity string, fsd, page bool) {
	frontend := projectFrontend(e.dir)
	skeleton := usesVite(frontend) && frontendSkeleton(e.dir, fsd)
	data := templateData{Name: name, FSD: fsd, Frontend: frontend, Auth: projectAuth(e.dir)}.withDemo("", entity)
	data.ModulePage = skeleton && page
	written, err := writeModuleAPI(e.dir, data, skeleton)
	if err != nil {
		u.skipped("Frontend calls", err.Error()+"; write the calls of the module by hand")
		return
	}
	u.done("Wrote the module of the API for the frontend · " + written)
	if usesVite(frontend) && !skeleton {
		u.note(`The frontend has no router and query layer, so the module got its calls and no page; "Adopting the skeleton" in the frontend guide (docs/frontend.md) says what a project gains by them.`)
	}
	if !data.ModulePage {
		return
	}
	pages, err := writeModulePage(e.dir, data)
	if err != nil {
		u.skipped("Page of the module", err.Error())
		if fsd {
			// The public API of the entity must not name a list that is
			// not there.
			data.ModulePage = false
			slice := filepath.Join(e.dir, frontendDir, "src", "entities", data.EntitySlice())
			if err := render("templates/frontend/fsd/module/src/entities/SLICE", slice, data); err != nil {
				u.note(err.Error())
			}
		}
		return
	}
	u.done("Wrote the page of the module · " + strings.Join(pages, ", "))
	if err := addPageRoute(e.dir, data); err != nil {
		u.manual(frontendDir+"/"+routesFile(fsd)+" was not changed ("+err.Error()+"). Add the page by hand, above the line "+pagesMarker+":", data.PageRoute())
		return
	}
	u.done("Added the page to the routes and the navigation · " + frontendDir + "/" + routesFile(fsd))
}

// addPageRoute adds the page of a module to routes.ts of the frontend of
// the project at dir, above the line gosei:pages. It changes nothing and
// says why when the line is not there exactly once, or the path has a page
// already.
func addPageRoute(dir string, data templateData) error {
	file := filepath.Join(dir, frontendDir, filepath.FromSlash(routesFile(data.FSD)))
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if n := bytes.Count(src, []byte(pagesMarker)); n != 1 {
		return fmt.Errorf("%s has %d lines %q, want exactly one", frontendDir+"/"+routesFile(data.FSD), n, pagesMarker)
	}
	if bytes.Contains(src, []byte("path: '/"+data.Name+"'")) {
		return fmt.Errorf("%s has a page at /%s already", frontendDir+"/"+routesFile(data.FSD), data.Name)
	}
	at := bytes.Index(src, []byte(pagesMarker))
	lineStart := bytes.LastIndexByte(src[:at], '\n') + 1
	indent := src[lineStart:at]
	if len(bytes.TrimLeft(indent, " \t")) != 0 {
		return errors.New("the line " + pagesMarker + " has something before it")
	}
	var out bytes.Buffer
	out.Write(src[:lineStart])
	out.Write(indent)
	out.WriteString(data.PageRoute() + "\n")
	out.Write(src[lineStart:])
	return os.WriteFile(file, out.Bytes(), 0o644)
}
