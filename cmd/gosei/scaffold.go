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
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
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
	rpcPath  = corePath + "/rpc"
	// The broker of events between services and the outbox that feeds it.
	natsPath   = corePath + "/events/nats"
	outboxPath = dataPath + "/outbox"
	// The ways of signing in (see docs/auth.md).
	gatewayPath = corePath + "/auth/gateway"
	sessionPath = corePath + "/auth/session"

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

	// Authentication choices of a project: none, the headers of a trusted
	// gateway, or the project's own users with sessions (which need a database).
	authNone    = "none"
	authGateway = "gateway"
	authSession = "session"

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
	FirstModule string // the first module of a new project, or ""
	// ModulePage tells the templates of a module's frontend that the module
	// has a page (the list, the form, the route): the first module of a new
	// single-page frontend, and "gosei gen module" without --no-page.
	ModulePage bool
	// NoSkeleton tells that a frontend of a framework gosei knows has no
	// skeleton (router, query layer): the project's own, not one gosei
	// wrote. The documents then say nothing about its files, and the
	// commands leave it alone. It is read from the project
	// (frontendSkeleton), never stored.
	NoSkeleton  bool
	Name        string // module (package) name: orders
	Entity      string // main type of the module: Order
	EntityLower string // order
	// Model is the domain model of a module, unexported: order, or
	// orderModel where order is taken in the package (modelName).
	Model string
	// Auth is how users sign in: none, gateway or session. It is never
	// stored: projectAuth reads it from main.go. Everything it adds to a
	// template is behind it, so a project without authentication renders
	// as before.
	Auth string

	// GRPC tells that the project serves gRPC next to its HTTP API: the
	// rpc server in main.go, its section in config.go and .env, buf.yaml.
	GRPC bool
	// GRPCPort is the gRPC port for local development.
	GRPCPort int

	// Kind is what the project is: app or service. It is the one choice
	// the code of a project does not show; the marker of its README.md and
	// AGENTS.md records it (see stamp.go).
	Kind string
	// Broker is the broker of events between services: none or nats. It
	// is never stored: projectBroker reads it from main.go.
	Broker string

	// Docker tells that the project has the Dockerfile of its image
	// (ship.go), read from its files, never stored.
	Docker bool
	// GoVersion is the Go version of go.mod, major.minor: the Go image of
	// the Dockerfile.
	GoVersion string
	// ProjectDir is the directory of the project, where the Dockerfile
	// reads the name of the application from .env.example; "" where
	// nothing reads it.
	ProjectDir string
}

// NATS tells the templates that events between services go through NATS
// JetStream, relayed by the outbox.
func (d templateData) NATS() bool { return d.Broker == brokerNATS }

// Service tells the templates that the project is a microservice.
func (d templateData) Service() bool { return d.Kind == kindService }

// KindName names the kind of project in the documents.
func (d templateData) KindName() string {
	if d.Kind == kindService {
		return "service — a microservice: an API for other services"
	}
	return "app — a full application"
}

// AuthName names the way of signing in in the documents.
func (d templateData) AuthName() string {
	switch d.Auth {
	case authGateway:
		return "gateway headers (`auth/gateway`)"
	case authSession:
		return "own users with sessions (`auth/session`, `internal/users`)"
	}
	return "none"
}

// DBAccess names the storage in the documents.
func (d templateData) DBAccess() string {
	switch d.DB {
	case dbPgx:
		return "PostgreSQL through pgx (`data`)"
	case dbGorm:
		return "PostgreSQL through GORM (`data/gormdb`)"
	}
	return "none: the modules keep their data in memory"
}

// FrontendStack names the frontend and its layout in the documents.
func (d templateData) FrontendStack() string {
	switch {
	case d.Frontend == feNone || d.Frontend == "":
		return "none: the API only"
	case d.FSD:
		return d.FrontendName + ", laid out by Feature-Sliced Design"
	case usesVite(d.Frontend):
		return d.FrontendName + ", flat layout"
	}
	return d.FrontendName
}

// HasAuth tells the templates that the project signs users in, one way or
// another: its operations declare their access.
func (d templateData) HasAuth() bool { return d.Auth == authGateway || d.Auth == authSession }

// AuthGateway tells the templates that the identity comes from the headers
// of a trusted gateway.
func (d templateData) AuthGateway() bool { return d.Auth == authGateway }

// AuthSession tells the templates that the application has users of its own
// (internal/users), kept signed in with a session cookie.
func (d templateData) AuthSession() bool { return d.Auth == authSession }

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
	entity, db, withGRPC, noPage, bare, pipeline, resource := "", "", false, false, false, false, false
	module := &cobra.Command{
		Use:   "module <name>",
		Short: "Add a module in internal/<name> and register it in main.go",
		Long: `Add a module in internal/<name> and register it in main.go.

A module is one package: internal/<name>. It starts bare: module.go (New,
Name), api.go (its contract, empty) and service.go (an empty service), for
the operations, the handlers of events and the jobs you write. Other
modules use only what api.go declares; the architecture test checks it.

With --resource it is a resource of one entity with a name: list (paged,
newest first), get, create, update and delete (soft), its storage, the
migration of its table, its tests and, where the site renders pages, its
page. In a project with a JavaScript frontend the command also writes the
module for the frontend and regenerates the API types it is checked against
(schema.d.ts): in a React, Vue or Svelte frontend the type, the queries and
the mutations of the module — frontend/src/api/<name>.ts, or in a frontend
laid out by Feature-Sliced Design the entity slice
frontend/src/entities/<entity>/ — and its page, with its route and entry in
the navigation added to src/routes.ts (src/app/routes.ts). --no-page leaves
the page out, in the frontend and on the server. In an Astro site it is the
calls of the module.

With --resource --grpc, in a project that serves gRPC ("gosei add grpc"),
the resource also serves its operations over gRPC: its contract in
proto/<name>/v1/<name>.proto, the handler that calls the same service in
internal/<name>/grpc.go, and the generated code, written by
"gosei gen proto", which needs buf.

With --pipeline the module is work in the background with a table and no
routes: one job per item of work and the table that records each item. It
gets module.go (New, Name, Jobs with the handler of its job), api.go (the
job <name>.process, Submit, Item), the service with the handler, the
repository over its table, the migration of the table, and tests through
the queue of jobs and jobstest. Its New takes the queue of the application,
"queue" in main.go; without one, the command prints how to add it.

Modules are registered in dependency order: when an existing module comes
to depend on the new one, move the new one above it in main.go (and, while
its migration is applied nowhere but on your machine, renumber it before
theirs); "gosei modules" and the architecture test say when the order is
wrong.`,
		Example: `  gosei gen module notifications
  gosei gen module orders --resource
  gosei gen module people --resource --entity Person
  gosei gen module audits --resource --no-page
  gosei gen module orders --resource --grpc
  gosei gen module delivery --pipeline`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if pipeline {
				if resource || entity != "" || withGRPC || noPage {
					return errors.New("--pipeline makes a module of jobs and a table, without routes: it takes no --resource, --entity, --grpc or --no-page")
				}
				if db == "" {
					db = projectDB(e.dir)
				}
				if err := validateDB(db); err != nil {
					return err
				}
				return generatePipelineModule(e, newUI(e), args[0], db)
			}
			if bare && resource {
				return errors.New("--bare and --resource exclude each other; a module is bare unless --resource is given")
			}
			if !resource {
				if db != "" || entity != "" || withGRPC || noPage {
					return fmt.Errorf("--db, --entity, --grpc and --no-page describe a resource: add --resource (gosei gen module %s --resource …)", args[0])
				}
				if err := generateBareModule(e, args[0]); err != nil {
					return err
				}
				fmt.Fprintf(e.stdout, "Created internal/%s, a bare module, and registered it in main.go.\n", args[0])
				return nil
			}
			if db == "" {
				db = projectDB(e.dir)
			}
			if err := validateDB(db); err != nil {
				return err
			}
			if withGRPC {
				if err := grpcModuleReady(e); err != nil {
					return err
				}
			}
			migration, err := generateModule(e, args[0], entity, db, withGRPC, noPage)
			if err != nil {
				return err
			}
			fmt.Fprintf(e.stdout, "Created internal/%s and registered the module in main.go.\n", args[0])
			if migration != "" {
				fmt.Fprintf(e.stdout, "Created %s, the migration of its table.\n", migration)
			}
			if withGRPC {
				fmt.Fprintf(e.stdout, "Created proto/%s/v1/%s.proto, its gRPC contract, and the handler that serves it.\n", args[0], args[0])
				if err := genProto(cmd.Context(), e, newUI(e), false); err != nil {
					return fmt.Errorf("the module is written, but its gRPC code is not generated: %w", err)
				}
			}
			moduleForFrontend(cmd.Context(), e, newUI(e), args[0], entityName(args[0], entity), !noPage)
			return nil
		},
	}
	module.Flags().BoolVar(&resource, "resource", false, "a resource of one entity: list, get, create, update, delete, with storage, migration, tests and pages")
	module.Flags().StringVar(&entity, "entity", "", "with --resource: `name` of the main type of the module (default: the singular of the module name)")
	module.Flags().StringVar(&db, "db", "", "with --resource or --pipeline: storage of the module: none, pgx or gorm (default: what the project uses)")
	module.Flags().BoolVar(&bare, "bare", false, "a bare module, which is what a module starts as")
	_ = module.Flags().MarkDeprecated("bare", "a module is bare unless --resource or --pipeline is given")
	module.Flags().BoolVar(&pipeline, "pipeline", false, "a module of jobs and a table, without routes: one job per item of work, and the table that records each item")
	module.Flags().BoolVar(&withGRPC, "grpc", false, "with --resource: serve the module over gRPC too: a .proto mirroring its operations and the handler over the same service (needs a project that serves gRPC, and buf)")
	module.Flags().BoolVar(&noPage, "no-page", false, "with --resource: write no page of the module, neither on the server nor in a React, Vue or Svelte frontend")
	gen.AddCommand(module, newGenMigrationCommand(e), newGenAPICommand(e), newGenProtoCommand(e))
	return gen
}

// moduleForFrontend gives a new module its place in the JavaScript frontend
// of the project, if there is one with the generated API client (see
// moduleFrontend), and regenerates the API types to include it. The module
// exists already, so nothing here fails the command: what could not be
// done is said, with what to run.
func moduleForFrontend(ctx context.Context, e env, u *ui, name, entity string, page bool) {
	fsd, err := frontendFSD(e.dir)
	if err != nil {
		// No generated API client: a frontend the generator did not write.
		return
	}
	moduleFrontend(e, u, name, entity, fsd, page)
	if !apiTypesStep(ctx, e, u) {
		u.note("The frontend does not type-check until " + apiTypesPath(fsd) + ` knows the module: run "gosei gen api" once that is fixed ("gosei dev" does it too).`)
	}
}

func validateModuleName(name string) error {
	if !identifier.MatchString(name) || token.IsKeyword(name) {
		return fmt.Errorf("module name %q must be lower-case letters and digits, starting with a letter, without underscores (formtypes, not form_types): "+
			"it is the Go package, the path /v1/<name> and the prefix of the module's tables, and an underscore would make the owner of a table ambiguous", name)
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

// validateAuth tells why the way of signing in cannot be chosen with the
// storage, or returns nil when it can.
func validateAuth(auth, db string) error {
	switch auth {
	case authNone, authGateway:
		return nil
	case authSession:
		if db == dbNone {
			return errors.New("own users (--auth session) are kept, with their sessions, in PostgreSQL: add --db pgx or --db gorm, or choose --auth gateway")
		}
		return nil
	}
	return fmt.Errorf("unknown authentication choice %q: want none, gateway or session", auth)
}

// authLabel names a way of signing in.
func authLabel(auth string) string {
	switch auth {
	case authGateway:
		return "Gateway headers"
	case authSession:
		return "Own users · sessions"
	}
	return "None"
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
		return errors.New("--fsd lays out a JavaScript single-page frontend; server-rendered pages belong to the modules (templates/<name>) and have no such layout")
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
	switch {
	case fsd && usesVite(frontend):
		return "src/pages/home/ui/HomePage." + componentExt(frontend)
	case usesVite(frontend):
		return "src/pages/HomePage." + componentExt(frontend)
	case frontend == feAstro:
		return "src/pages/index.astro"
	}
	return ""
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

// EntitySnake is the entity in lower snake case, the form of error codes:
// FormType is form_type, so its code is form_type_not_found.
func (d templateData) EntitySnake() string { return strings.ReplaceAll(kebab(d.Entity), "-", "_") }

// EntityWords is the entity as words of a sentence: FormType is
// "form type". Comments, documentation and messages use it; EntityLower is
// for Go identifiers.
func (d templateData) EntityWords() string { return strings.ReplaceAll(kebab(d.Entity), "-", " ") }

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

// Pages tells the templates that the pages of the project are rendered on
// the server, so a module has pages of its own.
func (d templateData) Pages() bool { return d.Frontend == feTemplates }

// renderFrontend writes the JavaScript frontend of the chosen framework
// into frontend/ of the project: the files all of them share, the Vite
// set-up and the skeleton the single-page applications share, then the
// framework's own — and the module the start page points at, when there is
// one: its calls, and in a single-page application its page.
//
// The Feature-Sliced Design layout takes the same files to the places of
// its layers (fsdPath) and adds the public APIs of the slices from
// templates/frontend/fsd.
func renderFrontend(target string, data templateData) error {
	files, err := renderFrontendFiles(data)
	if err != nil {
		return err
	}
	for rel, content := range files {
		if err := writeFile(filepath.Join(target, frontendDir, filepath.FromSlash(rel)), content); err != nil {
			return err
		}
	}
	if data.FirstModule == "" {
		return nil
	}
	module := data
	module.Name = data.FirstModule
	module.ModulePage = data.Vite()
	if _, err := writeModuleAPI(target, module, data.Vite()); err != nil {
		return err
	}
	if module.ModulePage {
		// Its route is in routes.ts already: the template lists it.
		_, err := writeModulePage(target, module)
		return err
	}
	return nil
}

// fsdPath is where a file the flat layout shares with the Feature-Sliced
// Design one goes in the latter, relative to frontend/; keep is false for a
// file of the flat layout alone.
func fsdPath(rel string) (to string, keep bool) {
	dir, file := path.Split(rel)
	name := strings.TrimSuffix(file, path.Ext(file))
	switch {
	case dir == "src/" && (name == "main" || name == "router" || name == "routes" || name == "routes.test" || name == "App"):
		// What wraps every page is the application.
		return "src/app/" + file, true
	case rel == "src/style.css":
		return "src/app/styles/style.css", true
	case dir == "src/components/" && name == "Shell":
		// A layout is a widget: app may have no ui segment.
		return "src/widgets/shell/ui/" + file, true
	case dir == "src/components/" && name == "Pager":
		return "src/shared/ui/" + file, true
	case dir == "src/pages/":
		// HomePage is pages/home/ui/HomePage.tsx, SignInPage is in
		// pages/sign-in/ui/.
		return "src/pages/" + kebab(strings.TrimSuffix(name, "Page")) + "/ui/" + file, true
	case strings.HasPrefix(rel, "src/api/"):
		return apiDirFSD + "/" + strings.TrimPrefix(rel, "src/api/"), true
	}
	return rel, true
}

// isSessionFile reports whether a file of a frontend template is there for
// own users only: the session calls of the API client, who may open a page and the sign-in page — or, in an Astro site, the account block.
func isSessionFile(rel string) bool {
	base := path.Base(rel)
	return rel == "src/api/session.ts" || rel == "src/api/access.ts" || rel == "src/api/access.test.ts" ||
		strings.HasPrefix(base, "Account.") || strings.HasPrefix(base, "SignInPage.") ||
		strings.HasPrefix(rel, "src/features/sign-in/") || strings.HasPrefix(rel, "src/pages/sign-in/")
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

// projectAuth tells how users sign in to the project at dir, by what its
// main.go imports.
func projectAuth(dir string) string {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		return authNone
	}
	switch {
	case bytes.Contains(main, []byte(`"`+sessionPath+`"`)):
		return authSession
	case bytes.Contains(main, []byte(`"`+gatewayPath+`"`)):
		return authGateway
	}
	return authNone
}

// rendersPages reports whether the project at dir renders its pages on the
// server: its main.go builds the view engine of the site.
func rendersPages(dir string) bool {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	return err == nil && bytes.Contains(main, []byte("site.Views("))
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

// namesOfAuth are the names a project with own users has no other use for:
// its module users, which serves /v1/auth, and the module of the sessions.
var namesOfAuth = []string{"users", "auth", "session"}

// nameOfAuth tells why a module cannot have a name that own users take, or
// returns nil.
func nameOfAuth(name, auth string) error {
	if auth != authSession || !slices.Contains(namesOfAuth, name) {
		return nil
	}
	return fmt.Errorf("the name %q is taken in a project with own users: internal/users has them and serves /v1/auth, and the module of auth/session is named \"session\"; choose another name", name)
}

// generateUsersModule writes internal/users, the module of the users of a
// project that has its own, with its page in a project that renders pages
// and the migration of its table, whose path it returns. main.go is
// not changed.
func generateUsersModule(dir string, data templateData) (string, error) {
	data.Name, data.Entity = "users", "User"
	if err := render("templates/usersmodule", filepath.Join(dir, "internal", data.Name), data); err != nil {
		return "", err
	}
	if data.Pages() {
		if err := render("templates/userspages", filepath.Join(dir, "templates", data.Name), data); err != nil {
			return "", err
		}
	}
	return writeModuleMigration(dir, "users.sql", data)
}

// generateBareModule writes a module without storage and routes and
// registers it in main.go.
func generateBareModule(e env, name string) error {
	if err := validateModuleName(name); err != nil {
		return err
	}
	modulePath, err := projectModulePath(e.dir)
	if err != nil {
		return err
	}
	if err := nameOfAuth(name, projectAuth(e.dir)); err != nil {
		return err
	}
	target := filepath.Join(e.dir, "internal", name)
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("internal/%s already exists", name)
	}
	data := templateData{App: path.Base(modulePath), Module: modulePath, Name: name, DB: dbNone, Frontend: feNone}
	if err := render("templates/baremodule", target, data); err != nil {
		return err
	}
	if err := registerModule(filepath.Join(e.dir, "main.go"), modulePath, name, ""); err != nil {
		fmt.Fprintf(e.stderr, "warning: main.go was not changed (%v).\nAdd the module by hand:\n\n\timport \"%s/internal/%s\"\n\n\tapp.Use(%s.New())\n\n",
			err, modulePath, name, name)
	}
	return nil
}

// generateModule writes internal/<name> into the project at e.dir and
// registers the module in main.go. A module with a database gets the
// migration of its table, in migrations/ of the project, whose path it
// returns.
func generateModule(e env, name, entity, db string, withGRPC, noPage bool) (string, error) {
	if err := validateModuleName(name); err != nil {
		return "", err
	}
	entity = entityName(name, entity)
	if !token.IsExported(entity) || !token.IsIdentifier(entity) {
		return "", fmt.Errorf("entity name %q must be an exported Go identifier", entity)
	}
	if entity == "Module" || entity == "New" {
		// The module is one package: its type would be declared twice.
		return "", fmt.Errorf("entity name %q is taken by the module itself (Module, New in module.go); choose another with --entity", entity)
	}

	modulePath, err := projectModulePath(e.dir)
	if err != nil {
		return "", err
	}
	if err := nameOfAuth(name, projectAuth(e.dir)); err != nil {
		return "", err
	}
	target := filepath.Join(e.dir, "internal", name)
	if _, err := os.Stat(target); err == nil {
		return "", fmt.Errorf("internal/%s already exists", name)
	}
	if name == "partials" && rendersPages(e.dir) {
		return "", errors.New(`templates/partials holds the templates every page may use; choose another name for the module`)
	}
	if withGRPC && exists(filepath.Join(e.dir, "proto", name)) {
		return "", fmt.Errorf("proto/%s already exists", name)
	}
	if db != dbNone {
		if err := migrationsReady(e.dir, modulePath); err != nil {
			return "", err
		}
	}

	data := templateData{
		App:         path.Base(modulePath),
		Module:      modulePath,
		Name:        name,
		Entity:      entity,
		EntityLower: strings.ToLower(entity[:1]) + entity[1:],
		Model:       modelName(entity),
		DB:          db,
		Frontend:    feNone,
		Auth:        projectAuth(e.dir),
	}
	if rendersPages(e.dir) && !noPage {
		data.Frontend = feTemplates
	}
	pagesDir := filepath.Join(e.dir, "templates", name)
	if data.Pages() {
		if _, err := os.Stat(pagesDir); err == nil {
			return "", fmt.Errorf("templates/%s already exists", name)
		}
	}
	if err := render("templates/module", target, data); err != nil {
		return "", err
	}
	if data.Pages() {
		// Its pages are in its directory of the templates of the project.
		if err := render("templates/modulepages", pagesDir, data); err != nil {
			return "", err
		}
	}
	if withGRPC {
		// The contract at the root of the project, where the clients of
		// other applications import its code from, and the handler next
		// to handler.go.
		if err := render("templates/grpcmodule", e.dir, data); err != nil {
			return "", err
		}
	}
	var migration string
	if db != dbNone {
		if migration, err = writeModuleMigration(e.dir, "module.sql", data); err != nil {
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

// takenInAModule are the names the files of a generated module declare
// or import at the level of the package, and those of their variables
// that a function would shadow the model with: the domain model must take
// none of them.
var takenInAModule = []string{
	// The packages its files import.
	"bytes", "clause", "context", "data", "embed", "errors", "fiber", "fs", "gorm", "gormdb", "http", "huma", "pgx", "problem",
	"rpc", "slices", "strings", "sync", "time", "timestamppb", "utf8", "uuid", "view", "web",
	// What it declares.
	"changes", "checkName", "cleanName", "columns", "createInput", "deleteInput", "errBlankName", "errNoChanges", "errNotFound",
	"getInput", "grpcHandler", "handler", "itemOutput", "listInput", "listOutput", "migrations", "newHandler", "newRepository",
	"newService", "one", "pageData", "parseID", "repository", "row", "service", "stored", "templates", "toMessage", "toResponse",
	// Its variables.
	"api", "ch", "ctx", "err", "form", "id", "in", "item", "items", "live", "name", "out", "page", "query", "res", "rows", "rw",
	"set", "tag", "total",
}

// modelName is the name of the domain model of a module of the entity: the
// entity unexported, order — or orderModel when that is a keyword or a
// predeclared identifier of Go, or a name the module takes already
// (takenInAModule): the module errors has the model errorModel, not error.
func modelName(entity string) string {
	name := strings.ToLower(entity[:1]) + entity[1:]
	if token.IsKeyword(name) || types.Universe.Lookup(name) != nil || slices.Contains(takenInAModule, name) {
		return name + "Model"
	}
	return name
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
	// The constructor takes variables main.go is expected to declare.
	if arg != "" {
		for _, variable := range strings.Split(arg, ", ") {
			if !bytes.Contains(src[:marker], []byte(variable+" := ")) {
				return fmt.Errorf("main.go declares no %q variable to pass to the module", variable)
			}
		}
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
		if !data.JSFrontend() && strings.HasPrefix(rel, "internal/frontend/") {
			return nil
		}
		// The roles of the application, where somebody signs in.
		if !data.HasAuth() && strings.HasPrefix(rel, "internal/access/") {
			return nil
		}
		// The pages of a module exist only where pages are rendered on the
		// server.
		if base := path.Base(rel); !data.Pages() && (base == "pages.go" || base == "pages_test.go" || strings.HasPrefix(rel, "templates/")) {
			return nil
		}
		// What only own users bring to a frontend: the session calls, the
		// sign-in page, the account block.
		if !data.AuthSession() && isSessionFile(rel) {
			return nil
		}
		if rel == "gitignore" || rel == "env.example" {
			rel = "." + rel
		}
		// Files and directories starting with a dot are not embedded, so
		// templates spell the dot out: dot_gitkeep is .gitkeep, dot_github/
		// is .github/.
		rel = outputName(rel)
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
		// The documents of a project end with the marker that lets
		// "gosei add" recognise them later (stamp.go).
		if dir == "templates/project" && docsWithStamp[rel] {
			content = stamp(content, data.Kind)
		}
		// So do the files of shipping, in a comment of their own syntax.
		if strings.HasPrefix(dir, "templates/ship/") {
			content = stampComment(content, data.Kind)
		}
		return emit(rel, content)
	})
}
