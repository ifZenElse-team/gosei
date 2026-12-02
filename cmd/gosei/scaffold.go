package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
)

//go:embed templates
var templates embed.FS

const (
	corePath = "github.com/ifzenelse-team/gosei"
	webPath  = corePath + "/web"
	dataPath = corePath + "/data"
	gormPath = dataPath + "/gormdb"
	viewPath = webPath + "/view"

	// Storage choices of a project.
	dbNone = "none"
	dbPgx  = "pgx"
	dbGorm = "gorm"

	// Frontend choices of a project.
	feNone   = "none"
	feReact  = "react"
	feVue    = "vue"
	feSvelte = "svelte"
	// feAstro is a static site with a page per route, built by Astro.
	feAstro = "astro"
	// feTemplates is not a JavaScript frontend: the pages are rendered
	// by the application itself, with html/template and htmx.
	feTemplates = "templates"

	// frontendDir holds the sources of the frontend in a project.
	frontendDir = "frontend"

	// modulesMarker is the line of main.go new modules are inserted above.
	modulesMarker = "// gosei:modules"
)

// templateData is what the templates can refer to.
type templateData struct {
	App    string // application name: shop
	Module string // Go module path: example.com/shop
	Port   int    // HTTP port for local development
	DB     string // storage: none, pgx or gorm
	// ProjectMigrations tells that the migrations of the project live in
	// migrations/ at its root, in one sequence, handed to the database in
	// main.go. Without it, as in projects generated before that layout,
	// every module with a database ships its own.
	ProjectMigrations bool
	// ModuleContracts tells that the project is laid out for modules with
	// a contract and a closed part (internal/<name>/internal/core), and
	// checks their boundaries with its architecture test. README.md and
	// AGENTS.md of projects generated before that keep describing their
	// flat modules (see refreshDocs).
	ModuleContracts bool
	// Events tells that README.md and AGENTS.md describe events between
	// modules (docs/events.md). Those of projects generated before keep
	// their text (see refreshDocs). It is set only with ModuleContracts.
	Events bool
	DBPort int    // PostgreSQL port for local development
	DBName string // database, user and password for local development
	// ComposeName is the Compose project of the development database.
	ComposeName string
	Frontend    string // frontend: none, react, vue, svelte, astro or templates
	// FrontendName is the framework the way people write it: React.
	FrontendName string
	// FSD lays the single-page frontend out by Feature-Sliced Design
	// (app, pages, features, entities, shared) instead of one App component.
	FSD         bool
	FirstModule string // the example module of a new project, or ""
	// DemoInMemory tells the start page of the frontend that the module it
	// calls keeps its data in memory rather than in the database.
	DemoInMemory bool
	Name         string // module (package) name: orders
	Entity       string // main type of the module: Order
	EntityLower  string // order
}

var identifier = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

func newGenCommand(e env) *cobra.Command {
	gen := &cobra.Command{
		Use:     "gen",
		Aliases: []string{"generate", "g"},
		Short:   "Generate code in the project",
		// Without these a mistyped subcommand would print the help and
		// report success.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	entity, db := "", ""
	module := &cobra.Command{
		Use:   "module <name>",
		Short: "Add a module in internal/<name> and register it in main.go",
		Long: `Add a module in internal/<name> and register it in main.go.

In a project with a JavaScript frontend the command also writes the calls of
the module for the frontend and regenerates the API types the calls are
checked against (schema.d.ts). In the flat layout the calls are
frontend/src/api/<name>.ts; in a frontend laid out by Feature-Sliced Design
they are an entity slice, frontend/src/entities/<entity>/ (api/<name>.ts and
the public API index.ts).`,
		Example: `  gosei gen module orders
  gosei gen module people --entity Person`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if db == "" {
				db = projectDB(e.dir)
			}
			if err := validateDB(db); err != nil {
				return err
			}
			migration, err := generateModule(e, args[0], entity, db)
			if err != nil {
				return err
			}
			fmt.Fprintf(e.stdout, "Created internal/%s and registered the module in main.go.\n", args[0])
			if migration != "" {
				fmt.Fprintf(e.stdout, "Created %s, the migration of its table.\n", migration)
			}
			moduleForFrontend(cmd.Context(), e, newUI(e), args[0], entityName(args[0], entity))
			return nil
		},
	}
	module.Flags().StringVar(&entity, "entity", "", "`name` of the main type of the module (default: the singular of the module name)")
	module.Flags().StringVar(&db, "db", "", "storage of the module: none, pgx or gorm (default: what the project uses)")
	gen.AddCommand(module, newGenMigrationCommand(e), newGenAPICommand(e))
	return gen
}

// moduleForFrontend gives a new module its place in the JavaScript frontend
// of the project, if there is one with the generated API client: a file with
// the calls of the module, and the API types regenerated to include it. The
// module exists already, so nothing here fails the command: what could not
// be done is said, with what to run.
func moduleForFrontend(ctx context.Context, e env, u *ui, name, entity string) {
	fsd, err := frontendFSD(e.dir)
	if err != nil {
		// No generated API client: a frontend the generator did not write.
		return
	}
	data := templateData{Name: name, FSD: fsd}.withDemo("", entity)
	if written, err := writeModuleAPI(e.dir, data); err != nil {
		u.skipped("Frontend calls", err.Error()+"; write the calls of the module by hand")
	} else {
		u.done("Wrote the calls of the module for the frontend · " + written)
	}
	if !apiTypesStep(ctx, e, u) {
		u.note("The frontend does not type-check until " + apiTypesPath(fsd) + ` knows the module: run "gosei gen api" once that is fixed ("gosei dev" does it too).`)
	}
}

func validateModuleName(name string) error {
	if !identifier.MatchString(name) || token.IsKeyword(name) {
		return fmt.Errorf("module name %q must be a lower-case Go package name: letters and digits, starting with a letter", name)
	}
	return nil
}

func validateDB(db string) error {
	switch db {
	case dbNone, dbPgx, dbGorm:
		return nil
	}
	return fmt.Errorf("unknown database choice %q: want none, pgx or gorm", db)
}

func validateFrontend(frontend string) error {
	switch frontend {
	case feNone, feReact, feVue, feSvelte, feAstro, feTemplates:
		return nil
	}
	return fmt.Errorf("unknown frontend choice %q: want none, react, vue, svelte, astro or templates", frontend)
}

// validateFSD tells why the Feature-Sliced Design layout cannot be asked for
// with the frontend, or returns nil when it can. Only the single-page
// applications have it.
func validateFSD(frontend string, fsd bool) error {
	if !fsd || usesVite(frontend) {
		return nil
	}
	switch frontend {
	case feAstro:
		return errors.New("--fsd is for the single-page frontends (react, vue, svelte): an Astro site is laid out by its pages, src/pages is its router, so it keeps the layout of Astro")
	case feTemplates:
		return errors.New("--fsd lays out a JavaScript single-page frontend; server-rendered pages belong to the modules (internal/<name>/templates) and have no such layout")
	}
	return errors.New("--fsd lays out the frontend, and none is chosen: add --frontend react, vue or svelte")
}

// layoutLabel names the layout of a single-page frontend.
func layoutLabel(fsd bool) string {
	if fsd {
		return "Feature-Sliced Design"
	}
	return "Flat"
}

func frontendLabel(frontend string) string {
	switch frontend {
	case feReact:
		return "React"
	case feVue:
		return "Vue"
	case feSvelte:
		return "Svelte"
	case feAstro:
		return "Astro"
	case feTemplates:
		return "Go templates + htmx"
	}
	return ""
}

// isJSFrontend reports whether the frontend choice is a JavaScript frontend
// in frontend/: built by its own tool chain into static files that the Go
// binary embeds and serves. The single-page applications are built with
// Vite, Astro builds a site with a page per route.
func isJSFrontend(frontend string) bool {
	return usesVite(frontend) || frontend == feAstro
}

// usesVite reports whether the frontend is a single-page application built
// with Vite directly.
func usesVite(frontend string) bool {
	return frontend == feReact || frontend == feVue || frontend == feSvelte
}

// devServerURL is where the dev server of a JavaScript frontend listens
// unless its usual port is taken.
func devServerURL(frontend string) string {
	if frontend == feAstro {
		return "http://localhost:4321"
	}
	return "http://localhost:5173"
}

// frontendEntry is the file of a JavaScript frontend that holds its start
// page, relative to frontend/; "" for a frontend the generator does not
// know. In the Feature-Sliced Design layout it is the page slice home.
func frontendEntry(frontend string, fsd bool) string {
	if fsd && usesVite(frontend) {
		return "src/pages/home/ui/HomePage." + componentExt(frontend)
	}
	return map[string]string{
		feReact:  "src/App.tsx",
		feVue:    "src/App.vue",
		feSvelte: "src/App.svelte",
		feAstro:  "src/pages/index.astro",
	}[frontend]
}

// JSFrontend tells the templates that the project has a JavaScript
// frontend in frontend/.
func (d templateData) JSFrontend() bool { return isJSFrontend(d.Frontend) }

// Vite tells the templates that the frontend is a single-page application
// built with Vite.
func (d templateData) Vite() bool { return usesVite(d.Frontend) }

// DevServerURL is where the dev server of the frontend listens.
func (d templateData) DevServerURL() string { return devServerURL(d.Frontend) }

// FrontendEntry is the file of the frontend that holds its start page.
func (d templateData) FrontendEntry() string { return frontendEntry(d.Frontend, d.FSD) }

// componentExt is the extension of a component file of a single-page
// framework.
func componentExt(frontend string) string {
	return map[string]string{feReact: "tsx", feVue: "vue", feSvelte: "svelte"}[frontend]
}

// ComponentImport is the suffix with which a module imports a component of
// the framework: React components are imported like any TypeScript module,
// a .vue or .svelte file by its full name.
func (d templateData) ComponentImport() string {
	if d.Frontend == feReact {
		return ""
	}
	return "." + componentExt(d.Frontend)
}

// EntitySlice is the name of the entity slice of a module in a frontend
// laid out by Feature-Sliced Design: the entity in kebab case, OrderLine is
// order-line.
func (d templateData) EntitySlice() string { return kebab(d.Entity) }

// kebab writes a Go identifier in kebab case: OrderLine is order-line,
// HTTPLog is http-log. A word starts at an upper-case letter that follows a
// lower-case one or a digit, or that starts a word after an acronym.
func kebab(name string) string {
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if upper(c) {
			if i > 0 && (!upper(name[i-1]) || i+1 < len(name) && !upper(name[i+1]) && name[i+1] != '_') {
				b.WriteByte('-')
			}
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// APIDir is the directory of the API client of the frontend, relative to
// frontend/: src/api, or src/shared/api in the Feature-Sliced Design layout.
func (d templateData) APIDir() string { return apiDir(d.FSD) }

// OwnMigrations tells the templates that a module ships the migrations of
// its tables itself (data.Migrator): the layout of projects without a
// migrations/ directory at the root.
func (d templateData) OwnMigrations() bool { return d.DB != dbNone && !d.ProjectMigrations }

// Pages tells the templates that the pages of the project are rendered on
// the server, so a module has pages of its own.
func (d templateData) Pages() bool { return d.Frontend == feTemplates }

// renderFrontend writes the JavaScript frontend of the chosen framework
// into frontend/ of the project: the files all of them share, the Vite
// set-up the single-page applications share, then the framework's own —
// and the calls of the module the start page uses, when there is one.
//
// The Feature-Sliced Design layout takes the same shared files to the
// places of its layers (fsdPath) and replaces the start page of the flat
// layout with the slices of templates/frontend/fsd.
func renderFrontend(target string, data templateData) error {
	dir := filepath.Join(target, frontendDir)
	sets := []string{"templates/frontend/common"}
	if data.Vite() {
		sets = append(sets, "templates/frontend/vite")
	}
	sets = append(sets, "templates/frontend/"+data.Frontend)
	if data.FSD {
		sets = append(sets, "templates/frontend/fsd/common", "templates/frontend/fsd/"+data.Frontend)
	}
	for _, set := range sets {
		err := renderEach(set, data, func(rel string, content []byte) error {
			if data.FSD && !strings.HasPrefix(set, "templates/frontend/fsd/") {
				var keep bool
				if rel, keep = fsdPath(rel); !keep {
					return nil
				}
			}
			return writeFile(filepath.Join(dir, filepath.FromSlash(rel)), content)
		})
		if err != nil {
			return err
		}
	}
	if data.FirstModule == "" {
		return nil
	}
	module := data
	module.Name = data.FirstModule
	if _, err := writeModuleAPI(target, module); err != nil {
		return err
	}
	if data.FSD {
		// What the start page does with the module: the feature that
		// creates one, the list of the entity, the card of the page.
		return render("templates/frontend/fsd/"+data.Frontend+"-demo", dir, data)
	}
	return nil
}

// fsdPath is where a file the flat layout shares with the Feature-Sliced
// Design one goes in the latter, relative to frontend/; keep is false for a
// file of the flat start page, which the slices replace.
func fsdPath(rel string) (path string, keep bool) {
	switch {
	case strings.HasPrefix(rel, "src/App.") || strings.HasPrefix(rel, "src/main."):
		return "", false
	case rel == "src/style.css":
		return "src/app/styles/style.css", true
	case strings.HasPrefix(rel, "src/api/"):
		return apiDirFSD + "/" + strings.TrimPrefix(rel, "src/api/"), true
	case strings.HasPrefix(rel, "src/assets/"):
		// The logos are shown by the start page alone.
		return "src/pages/home/ui/" + strings.TrimPrefix(rel, "src/assets/"), true
	}
	return rel, true
}

// withDemo makes the start page of the frontend call the API of a module.
func (d templateData) withDemo(module, entity string) templateData {
	d.FirstModule, d.Entity = module, entity
	if entity != "" {
		d.EntityLower = strings.ToLower(entity[:1]) + entity[1:]
	}
	return d
}

// entityName is the name of the main type of a module, as the module
// template declares it.
func entityName(module, entity string) string {
	if entity == "" {
		entity = singular(module)
	}
	return strings.ToUpper(entity[:1]) + entity[1:]
}

// projectDB tells which storage the project at dir uses, by what its
// main.go imports.
func projectDB(dir string) string {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		return dbNone
	}
	switch {
	case bytes.Contains(main, []byte(`"`+gormPath+`"`)):
		return dbGorm
	case bytes.Contains(main, []byte(`"`+dataPath+`"`)):
		return dbPgx
	}
	return dbNone
}

// rendersPages reports whether the project at dir renders its pages on the
// server: its main.go imports the view engine.
func rendersPages(dir string) bool {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	return err == nil && bytes.Contains(main, []byte(`"`+viewPath+`"`))
}

// constructorArg is what main.go passes to the constructor of a module.
func constructorArg(db string) string {
	switch db {
	case dbPgx:
		return "db"
	case dbGorm:
		return "orm"
	}
	return ""
}

// generateModule writes internal/<name> into the project at e.dir and
// registers the module in main.go. A module with a database gets the
// migration of its table: in migrations/ of the project, whose path it
// returns, or — in a project whose modules carry their own migrations —
// in internal/<name>/migrations/.
func generateModule(e env, name, entity, db string) (string, error) {
	if err := validateModuleName(name); err != nil {
		return "", err
	}
	entity = entityName(name, entity)
	if !token.IsExported(entity) || !token.IsIdentifier(entity) {
		return "", fmt.Errorf("entity name %q must be an exported Go identifier", entity)
	}

	modulePath, err := projectModulePath(e.dir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(e.dir, "internal", name)
	if _, err := os.Stat(target); err == nil {
		return "", fmt.Errorf("internal/%s already exists", name)
	}
	project := false
	if db != dbNone {
		if project, err = projectMigrations(e.dir, modulePath); err != nil {
			return "", err
		}
	}

	data := templateData{
		App:         path.Base(modulePath),
		Module:      modulePath,
		Name:        name,
		Entity:      entity,
		EntityLower: strings.ToLower(entity[:1]) + entity[1:],
		DB:          db,
		Frontend:    feNone,

		ProjectMigrations: project,
	}
	if rendersPages(e.dir) {
		data.Frontend = feTemplates
		data.DemoInMemory = db == dbNone
	}
	if err := render("templates/module", target, data); err != nil {
		return "", err
	}
	var migration string
	if project && db != dbNone {
		if migration, err = writeModuleMigration(e.dir, data); err != nil {
			return "", err
		}
	}

	arg := constructorArg(db)
	mainFile := filepath.Join(e.dir, "main.go")
	if err := registerModule(mainFile, modulePath, name, arg); err != nil {
		fmt.Fprintf(e.stderr, "warning: main.go was not changed (%v).\nAdd the module by hand:\n\n\timport \"%s/internal/%s\"\n\n\tapp.Use(%s.New(%s))\n\n",
			err, modulePath, name, name, arg)
		if migration != "" && !importsPackageFile(mainFile, modulePath+"/"+migrationsDir) {
			fmt.Fprintf(e.stderr, "The migrations of the project are applied when main.go hands them to the database:\n\n\timport \"%s/%s\"\n\n\tdb := data.New(cfg.Database, data.WithMigrations(migrations.Files()))\n\n",
				modulePath, migrationsDir)
		}
	}
	return migration, nil
}

// registerModule adds the import of internal/<name> of the project and the
// "name.New(arg)," line above the marker in main.go.
func registerModule(file, modulePath, name, arg string) error {
	importPath := modulePath + "/internal/" + name
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	marker := bytes.Index(src, []byte(modulesMarker))
	if marker < 0 {
		return fmt.Errorf("no %q marker", modulesMarker)
	}

	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.ImportsOnly)
	if err != nil {
		return err
	}
	if len(parsed.Imports) == 0 {
		return errors.New("no import block")
	}
	for _, imp := range parsed.Imports {
		if imp.Path.Value == `"`+importPath+`"` {
			return errors.New("the module is already imported")
		}
	}
	lastImport := fset.Position(parsed.Imports[len(parsed.Imports)-1].End()).Offset
	if lastImport > marker {
		return errors.New("the marker is above the imports")
	}
	// The constructor takes a variable main.go is expected to declare.
	if arg != "" && !bytes.Contains(src[:marker], []byte(arg+" := ")) {
		return fmt.Errorf("main.go declares no %q variable to pass to the module", arg)
	}

	// A separate import group for the project's own packages.
	importLine := "\n\n\t\"" + importPath + "\""
	if strings.Contains(string(src[:lastImport]), `"`+modulePath+`/`) {
		importLine = "\n\t\"" + importPath + "\""
	}

	var out bytes.Buffer
	out.Write(src[:lastImport])
	out.WriteString(importLine)
	out.Write(src[lastImport:marker])
	out.WriteString(name + ".New(" + arg + "),\n")
	out.Write(src[marker:])

	formatted, err := format.Source(out.Bytes())
	if err != nil {
		return fmt.Errorf("the result does not parse: %w", err)
	}
	return os.WriteFile(file, formatted, 0o644)
}

// projectModulePath reads the module path from go.mod in dir.
func projectModulePath(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("not a Go project (run the command in the directory with go.mod): %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			if p := strings.Trim(strings.TrimSpace(rest), `"`); p != "" {
				return p, nil
			}
		}
	}
	return "", errors.New("go.mod has no module line")
}

// singular makes a type name out of a plural module name: orders → Order,
// categories → Category. It is a guess; -entity overrides it.
func singular(name string) string {
	switch {
	case strings.HasSuffix(name, "ies") && len(name) > 3:
		return name[:len(name)-3] + "y"
	case strings.HasSuffix(name, "sses") || strings.HasSuffix(name, "xes") || strings.HasSuffix(name, "ches") || strings.HasSuffix(name, "shes"):
		return name[:len(name)-2]
	case strings.HasSuffix(name, "s") && !strings.HasSuffix(name, "ss") && len(name) > 1:
		return name[:len(name)-1]
	}
	return name
}

// render writes every template of the embedded directory into target.
// "x.tmpl" becomes "x"; gitignore and env.example get their leading dot
// back (files starting with a dot are not embedded); NAME in a file name
// stands for the module name. Files that only make sense with a database
// are left out of a project without one.
func render(dir, target string, data templateData) error {
	return renderEach(dir, data, func(rel string, content []byte) error {
		out := filepath.Join(target, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(out, content, 0o644)
	})
}

// renderFile renders one file of an embedded template directory, named as
// it is written (".env.example", "AGENTS.md"), and returns its content.
func renderFile(dir, name string, data templateData) ([]byte, error) {
	var found []byte
	err := renderEach(dir, data, func(rel string, content []byte) error {
		if rel == name {
			found = content
		}
		return nil
	})
	if err == nil && found == nil {
		err = fmt.Errorf("template %s has no file %s", dir, name)
	}
	return found, err
}

// renderEach renders every template of the embedded directory and hands
// each result to emit, with the path the file is written at.
func renderEach(dir string, data templateData, emit func(rel string, content []byte) error) error {
	return fs.WalkDir(templates, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(p, dir+"/"), ".tmpl")
		if data.DB == dbNone && (rel == "compose.yaml" || strings.HasPrefix(rel, "migrations/")) {
			return nil
		}
		// The migrations live in the project or in each module, never both.
		if strings.HasPrefix(rel, "migrations/") && (dir == "templates/module") == data.ProjectMigrations {
			return nil
		}
		if rel == "architecture_test.go" && !data.ModuleContracts {
			return nil
		}
		if !data.JSFrontend() && strings.HasPrefix(rel, "internal/frontend/") {
			return nil
		}
		// The pages of a module exist only where pages are rendered on the
		// server.
		if base := path.Base(rel); !data.Pages() && (base == "pages.go" || base == "pages_test.go" || strings.HasPrefix(rel, "templates/")) {
			return nil
		}
		if rel == "gitignore" || rel == "env.example" {
			rel = "." + rel
		}
		// Files starting with a dot are not embedded, so templates spell
		// the dot out: dot_gitkeep is .gitkeep.
		if base := path.Base(rel); strings.HasPrefix(base, "dot_") {
			rel = path.Join(path.Dir(rel), "."+strings.TrimPrefix(base, "dot_"))
		}
		rel = strings.ReplaceAll(rel, "NAME", data.Name)
		// The slices of an entity in a frontend laid out by Feature-Sliced
		// Design: entities/SLICE/ui/ENTITYList.tsx is
		// entities/order-line/ui/OrderLineList.tsx.
		rel = strings.ReplaceAll(rel, "SLICE", data.EntitySlice())
		rel = strings.ReplaceAll(rel, "ENTITY", data.Entity)
		raw, err := templates.ReadFile(p)
		if err != nil {
			return err
		}
		tmpl, err := template.New(p).Delims("<%", "%>").Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return err
		}
		// A file that opens with a directive would otherwise open with the
		// line break that follows it.
		content := bytes.TrimLeft(buf.Bytes(), "\n")
		if strings.HasSuffix(rel, ".go") {
			if content, err = format.Source(content); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
		return emit(rel, content)
	})
}
