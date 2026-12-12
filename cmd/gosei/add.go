package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
)

// What can be added to a project.
const (
	addFrontend = "frontend"
	addDatabase = "db"
	addAuth     = "auth"
	addGRPC     = "grpc"
	addBroker   = "broker"
	addDocker   = "docker"
)

type addOptions struct {
	Kind    string // frontend or db; empty means "offer what is missing"
	Variant string // react, vue, svelte / pgx, gorm; empty means "ask"

	// FSD lays a single-page frontend out by Feature-Sliced Design.
	FSD bool
	// fsdSet tells that --fsd was given, so the layout is not asked.
	fsdSet bool

	DBPort    int
	GRPCPort  int
	Local     string
	NoTidy    bool
	NoInstall bool
}

func newAddCommand(e env) *cobra.Command {
	o := addOptions{}
	cmd := &cobra.Command{
		Use:   "add [frontend|db|auth|grpc|broker|docker] [variant]",
		Short: "Add a frontend, a database, authentication, gRPC, a broker, or the Dockerfile",
		Long: `Add to an existing project what it was created without.

Without arguments the command looks at the project, says what it has and
offers what it lacks. With arguments it adds one thing directly:

  gosei add frontend react     react, vue, svelte, astro or templates
  gosei add frontend react --fsd   laid out by Feature-Sliced Design
  gosei add db pgx             pgx or gorm
  gosei add auth session       gateway (headers of a trusted gateway) or
                               session (own accounts; needs a database)
  gosei add grpc               a gRPC server next to the HTTP API
  gosei add broker nats        events between services through NATS
                               JetStream, relayed by the outbox (needs a
                               database)
  gosei add docker             the Dockerfile and .dockerignore of the image

Existing code is extended, never rewritten: the frontend or the database is
wired into main.go and config.go, and the modules of the project stay as
they are. Where a file was reworked so much that the place to extend is not
recognised, the command leaves it alone and prints what to add by hand.`,
		Example: `  gosei add                    # offer what the project lacks
  gosei add frontend           # ask which framework
  gosei add frontend svelte
  gosei add db gorm --db-port 5433
  gosei add auth gateway
  gosei add grpc --grpc-port 9091
  gosei add broker nats
  gosei add docker`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				o.Kind = args[0]
			}
			if len(args) > 1 {
				o.Variant = args[1]
			}
			o.fsdSet = cmd.Flags().Changed("fsd")
			return add(cmd.Context(), e, newUI(e), o)
		},
	}
	f := cmd.Flags()
	f.IntVar(&o.DBPort, "db-port", 5432, "PostgreSQL port for local development")
	f.IntVar(&o.GRPCPort, "grpc-port", defaultGRPCPort, "gRPC port for local development")
	f.StringVar(&o.Local, "local", os.Getenv("GOSEI_LOCAL"), "use the gosei checkout in `dir` instead of the published module (default: $GOSEI_LOCAL)")
	f.BoolVar(&o.NoTidy, "no-tidy", false, `do not run "go mod tidy"`)
	f.BoolVar(&o.NoInstall, "no-install", false, "do not install the dependencies of the frontend")
	f.BoolVar(&o.FSD, "fsd", false, "lay the frontend (react, vue or svelte) out by Feature-Sliced Design — layers app, pages, features, entities, shared — instead of one App component")
	return cmd
}

// projectState is what a project already has.
type projectState struct {
	dir      string
	module   string // Go module path
	app      string
	db       string // none, pgx or gorm
	frontend string // none, react, vue, svelte, astro, templates or other
	fsd      bool   // the frontend is laid out by Feature-Sliced Design
	auth     string // none, gateway or session
	port     int    // HTTP port of local development
	dbPort   int
	grpc     bool // the project serves gRPC
	grpcPort int
	kind     string // app or service, as the marker of its documents records
	broker   string // none or nats
	// contracts tells that the modules of the project have a contract,
	// and its architecture test checks them.
	contracts bool
	// closed tells that modules of the project have a closed part
	// (internal/<name>/internal/), the shape of gosei v0.5.0 to v0.8.0.
	closed bool
	// migrations tells that the project keeps its migrations in
	// migrations/ at the root rather than in its modules.
	migrations bool
	// It has the Dockerfile of its image (ship.go).
	docker bool
	// main.go assembles the application in a function the tests of
	// main_test.go run too (assembled).
	assembled bool
}

func inspectProject(dir string) (projectState, error) {
	module, err := projectModulePath(dir)
	if err != nil {
		return projectState{}, err
	}
	if !exists(filepath.Join(dir, "main.go")) {
		return projectState{}, errors.New("there is no main.go here: run the command in the root of a gosei project")
	}
	// The ports that describe the project are the ones everybody shares —
	// .env.example — not the ones a developer overrides for themselves in
	// .env.local or in the shell.
	get := envFiles(dir, ".env", ".env.example")
	number := func(key string, fallback int) int {
		if n, err := strconv.Atoi(get(key)); err == nil && n > 0 {
			return n
		}
		return fallback
	}
	// A project whose layout is half moved is described as the old one: its
	// README.md and AGENTS.md are then left as they are.
	migrations, _ := projectMigrations(dir, module)
	return projectState{
		migrations: migrations,
		dir:        dir,
		module:     module,
		app:        path.Base(module),
		db:         projectDB(dir),
		frontend:   projectFrontend(dir),
		fsd:        projectFSD(dir),
		auth:       projectAuth(dir),
		port:       number("WEB__PORT", 8080),
		dbPort:     number("DATABASE__PORT", 5432),
		grpc:       projectGRPC(dir),
		grpcPort:   number("GRPC__PORT", defaultGRPCPort),
		kind:       projectKind(dir),
		broker:     projectBroker(dir),
		// architecture_test.go is written only into projects whose modules
		// have a contract.
		contracts: exists(filepath.Join(dir, "architecture_test.go")),
		closed:    closedModules(dir),
		docker:    exists(filepath.Join(dir, dockerfile)),
		assembled: assembled(dir),
	}, nil
}

// assembled reports whether main.go of the project assembles the
// application in func assemble and main_test.go runs it: the shape of a
// project generated since that function came. It is read, never stored.
func assembled(dir string) bool {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	return err == nil && bytes.Contains(main, []byte("\nfunc assemble(")) && exists(filepath.Join(dir, "main_test.go"))
}

// projectFrontend tells which frontend framework the project uses, by the
// dependencies of frontend/package.json.
func projectFrontend(dir string) string {
	if rendersPages(dir) {
		return feTemplates
	}
	pkg, err := os.ReadFile(filepath.Join(dir, frontendDir, "package.json"))
	if err != nil {
		return feNone
	}
	// Astro comes first: an Astro site may carry React, Vue or Svelte
	// components, while none of those depends on Astro.
	for _, fw := range []string{feAstro, feSvelte, feVue, feReact} {
		if bytes.Contains(pkg, []byte(`"`+fw+`"`)) {
			return fw
		}
	}
	// A frontend the generator does not know: still a frontend.
	return "other"
}

// data describes the project to the templates, as it is now.
func (p projectState) data() templateData {
	frontend := p.frontend
	if frontend == "other" {
		frontend = feNone
	}
	return templateData{
		App: p.app, Module: p.module, Port: p.port,
		DB: p.db, DBPort: p.dbPort, DBName: databaseName(p.app),
		Frontend: frontend, FrontendName: frontendLabel(frontend), FSD: p.fsd && usesVite(frontend),
		Auth:              p.auth,
		ProjectMigrations: p.db != dbNone && p.migrations,
		GRPC:              p.grpc, GRPCPort: p.grpcPort,
		Kind: p.kind, Broker: p.broker,
		// The shape of the frontend, read from the project like the shape
		// of the modules: one generated before the skeleton keeps it.
		NoSkeleton:      usesVite(frontend) && !frontendSkeleton(p.dir, p.fsd),
		ModuleContracts: p.contracts,
		RootTemplates:   rootTemplates(p.dir),
		ClosedModules:   p.contracts && p.closed,
		// Events is the shape of documents before the marker; refreshDocs
		// tells which ones a project without the marker has.
		Events:     true,
		Docker:     p.docker,
		Assembled:  p.assembled,
		GoVersion:  goDirective(p.dir),
		ProjectDir: p.dir,
	}
}

func add(ctx context.Context, e env, u *ui, o addOptions) error {
	if o.Kind == "ci" || o.Kind == "deploy" {
		// Commands of v0.6.0; said plainly for those who still ask for them.
		return errors.New(noPipelines)
	}
	state, err := inspectProject(e.dir)
	if err != nil {
		return err
	}

	u.intro("add to " + state.app)
	u.fact("Database", databaseShort(state.db))
	u.fact("Frontend", frontendSummary(state.frontend, state.fsd))
	if state.auth != authNone {
		u.fact("Authentication", authLabel(state.auth))
	}
	if state.broker != brokerNone {
		u.fact("Broker", brokerLabel(state.broker))
	}
	fmt.Fprintln(u.out)

	var missing []string
	// A frontend is offered to an application: a service has none (it can
	// still be added by name).
	if state.frontend == feNone && state.kind != kindService {
		missing = append(missing, addFrontend)
	}
	if state.db == dbNone {
		missing = append(missing, addDatabase)
	}
	if state.auth == authNone {
		missing = append(missing, addAuth)
	}
	// A broker is offered to a service, which has the database it needs.
	if state.kind == kindService && state.db != dbNone && state.broker == brokerNone {
		missing = append(missing, addBroker)
	}

	switch o.Kind {
	case "":
		switch {
		case len(missing) == 0:
			u.note("The project has everything gosei adds to its kind of project; there is nothing to add.")
			return nil
		case !e.interactive:
			return fmt.Errorf("say what to add: %s", strings.Join(addHints(missing), " or "))
		case len(missing) == 1:
			o.Kind = missing[0]
		default:
			o.Kind = missing[0]
			labels := map[string]string{
				addFrontend: "A frontend — React, Vue, Svelte, Astro or Go templates",
				addDatabase: "A database — PostgreSQL",
				addAuth:     "Authentication — gateway headers or own accounts",
				addBroker:   "A broker — events between services through NATS",
			}
			options := make([]huh.Option[string], len(missing))
			for i, m := range missing {
				options[i] = huh.NewOption(labels[m], m)
			}
			err := ask(e, huh.NewSelect[string]().
				Title("What to add?").
				Filtering(false).
				Options(options...).
				Value(&o.Kind))
			if err != nil {
				return err
			}
		}
	case addFrontend:
		if state.frontend != feNone {
			name := frontendLabel(state.frontend)
			if name == "" {
				name = "not one of the generated ones"
			}
			return fmt.Errorf("the project already has a frontend (%s, in %s/)", name, frontendDir)
		}
	case addGRPC:
		if state.grpc {
			return errors.New("the project already serves gRPC (rpc.New in main.go)")
		}
		if o.Variant != "" {
			return fmt.Errorf("gosei add grpc takes no variant, got %q: modules get gRPC services with \"gosei gen module <name> --grpc\"", o.Variant)
		}
		if o.FSD {
			return errors.New("--fsd lays out a frontend; gRPC has no layout")
		}
		u.answered("gRPC", "yes")
		fmt.Fprintln(u.out)
		return addGRPCTo(ctx, e, u, state, o)
	case addDatabase, "database":
		o.Kind = addDatabase
		if state.db != dbNone {
			return fmt.Errorf("the project already has a database (%s)", databaseShort(state.db))
		}
	case addAuth:
		if state.auth != authNone {
			return fmt.Errorf("the project already signs users in (%s); a second way is wired by hand, see docs/auth.md", authLabel(state.auth))
		}
	case addBroker:
		if state.broker != brokerNone {
			return fmt.Errorf("the project already has a broker (%s)", brokerLabel(state.broker))
		}
		if o.FSD {
			return errors.New("--fsd lays out a frontend; a broker has no layout")
		}
	case addDocker:
		if o.FSD {
			return fmt.Errorf("--fsd lays out a frontend; %s has no layout", o.Kind)
		}
		return addShipTo(e, u, state, o)
	default:
		return fmt.Errorf("cannot add %q: want frontend, db, auth, grpc, broker or docker", o.Kind)
	}

	if o.Kind == addBroker {
		if err := chooseVariant(e, &o.Variant, "Broker",
			"Events the service announces to other services, and theirs it reacts to,\nrelayed by the transactional outbox in PostgreSQL.",
			[]string{brokerNATS}, brokerLabel, "gosei add broker nats"); err != nil {
			return err
		}
		if err := validateBroker(o.Variant, state.db); err != nil {
			return errors.New("a broker is fed by the transactional outbox, which keeps the events in PostgreSQL: run \"gosei add db pgx\" (or gorm) first")
		}
		u.answered("Broker", brokerLabel(o.Variant))
		fmt.Fprintln(u.out)
		return addBrokerTo(ctx, e, u, state, o)
	}

	if o.Kind == addAuth {
		if o.FSD {
			return errors.New("--fsd lays out a frontend; authentication has no layout")
		}
		choices := []string{authGateway, authSession}
		if state.db == dbNone && o.Variant == "" {
			choices = []string{authGateway}
			u.note("Own accounts need a database: \"gosei add db pgx\" first to have them.")
		}
		if err := chooseVariant(e, &o.Variant, "Authentication",
			"Gateway headers: a gateway in front of the service signs users in.\nOwn accounts: users of the application itself, with a session cookie.",
			choices, authLabel, "gosei add auth gateway|session"); err != nil {
			return err
		}
		if err := validateAuth(o.Variant, state.db); err != nil {
			return errors.New("own accounts keep their users and sessions in PostgreSQL: run \"gosei add db pgx\" (or gorm) first")
		}
		u.answered("Authentication", authLabel(o.Variant))
		fmt.Fprintln(u.out)
		return addAuthTo(ctx, e, u, state, o)
	}

	if o.Kind == addFrontend {
		asked := o.Variant == ""
		if err := chooseVariant(e, &o.Variant, "Frontend",
			"React, Vue, Svelte: a single-page application in frontend/, built with Vite\nand served by the Go binary. Astro: a static site with a page per route, in\nfrontend/, served the same way. Go templates: pages rendered by the\napplication itself, made interactive with htmx.",
			[]string{feReact, feVue, feSvelte, feAstro, feTemplates}, frontendLabel, "gosei add frontend react|vue|svelte|astro|templates"); err != nil {
			return err
		}
		if err := validateFSD(o.Variant, o.FSD); err != nil {
			return err
		}
		u.answered("Frontend", frontendLabel(o.Variant))
		// The layout is asked along with the framework, unless --fsd said it.
		if asked && !o.fsdSet && usesVite(o.Variant) {
			err := ask(e, huh.NewSelect[bool]().
				Title("Frontend layout").
				Description("Flat: the start page is one App component, and you organise the rest.\nFeature-Sliced Design: the code is split into layers, each importing only\nfrom the layers below it, checked by the Steiger linter (npm run lint:fsd).").
				Filtering(false).
				Options(
					huh.NewOption("Flat — one App component", false),
					huh.NewOption("Feature-Sliced Design — layers: app, pages, features, entities, shared", true),
				).
				Value(&o.FSD))
			if err != nil {
				return err
			}
		}
		if usesVite(o.Variant) {
			u.answered("Layout", layoutLabel(o.FSD))
		}
		fmt.Fprintln(u.out)
		if o.Variant == feTemplates {
			return addPagesTo(e, u, state, o)
		}
		return addFrontendTo(ctx, e, u, state, o)
	}

	if o.FSD {
		return errors.New("--fsd lays out a frontend; a database has no layout")
	}
	if err := chooseVariant(e, &o.Variant, "Database",
		"PostgreSQL with migrations, transactions and a compose.yaml for local development.",
		[]string{dbPgx, dbGorm}, databaseLabel, "gosei add db pgx|gorm"); err != nil {
		return err
	}
	if err := validatePort(strconv.Itoa(o.DBPort)); err != nil {
		return fmt.Errorf("--db-port: %w", err)
	}
	u.answered("Database", databaseShort(o.Variant))
	fmt.Fprintln(u.out)
	return addDatabaseTo(ctx, e, u, state, o)
}

func addHints(missing []string) []string {
	hints := make([]string, len(missing))
	for i, m := range missing {
		switch m {
		case addFrontend:
			hints[i] = `"gosei add frontend react|vue|svelte|astro|templates"`
		case addDatabase:
			hints[i] = `"gosei add db pgx|gorm"`
		case addBroker:
			hints[i] = `"gosei add broker nats"`
		default:
			hints[i] = `"gosei add auth gateway|session"`
		}
	}
	return hints
}

// chooseVariant settles which variant to add: the one given on the command
// line if it is valid, otherwise a question — or, without a terminal, an
// error that shows the command to run.
func chooseVariant(e env, variant *string, title, description string, choices []string, label func(string) string, usage string) error {
	if *variant != "" {
		for _, c := range choices {
			if c == *variant {
				return nil
			}
		}
		return fmt.Errorf("unknown choice %q: want %s", *variant, strings.Join(choices, ", "))
	}
	if !e.interactive {
		return fmt.Errorf("say which one: %s", usage)
	}
	*variant = choices[0]
	options := make([]huh.Option[string], len(choices))
	for i, c := range choices {
		options[i] = huh.NewOption(label(c), c)
	}
	return ask(e, huh.NewSelect[string]().
		Title(title).
		Description(description).
		Filtering(false).
		Options(options...).
		Value(variant))
}

// --- frontend ---------------------------------------------------------------

func addFrontendTo(ctx context.Context, e env, u *ui, state projectState, o addOptions) error {
	for _, dir := range []string{frontendDir, filepath.Join("internal", "frontend")} {
		if exists(filepath.Join(e.dir, dir)) {
			return fmt.Errorf("%s/ already exists; move it away or remove it first", filepath.ToSlash(dir))
		}
	}

	before := state.data()
	after := before
	after.Frontend, after.FrontendName, after.FSD = o.Variant, frontendLabel(o.Variant), o.FSD
	// A module of the project that still looks the way the generator wrote
	// it gets its API in the frontend, and its page.
	after = after.withDemo(demoModule(e.dir, o.FSD))

	err := u.step("Writing the frontend", "Wrote the frontend · "+frontendDir+"/", func() (string, error) {
		if err := renderFrontend(e.dir, after); err != nil {
			return "", err
		}
		// The package that embeds the built frontend into the binary.
		err := renderEach("templates/project", after, func(rel string, content []byte) error {
			if !strings.HasPrefix(rel, "internal/frontend/") {
				return nil
			}
			out := filepath.Join(e.dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			return os.WriteFile(out, content, 0o644)
		})
		if err != nil {
			return "", err
		}
		return "", appendSection(e.dir, ".gitignore", "node_modules/", "# Frontend:", after)
	})
	if err != nil {
		return err
	}

	wired := editFile(filepath.Join(e.dir, "main.go"), func(src []byte) ([]byte, error) {
		src, err := addImport(src, state.module+"/internal/frontend", state.module+"/")
		if err != nil {
			return nil, err
		}
		return addCallArgument(src, "web", "New", "web.WithFrontend(frontend.Dist())")
	})
	if wired == nil {
		u.done("Wired it into main.go")
	} else {
		u.manual("main.go was not changed ("+wired.Error()+"). Add by hand:",
			`import "`+state.module+`/internal/frontend"`,
			"",
			"web.New(cfg.Web, web.WithFrontend(frontend.Dist()))",
		)
	}

	refreshDocs(e.dir, u, before, after)

	frontend := e
	frontend.dir = filepath.Join(e.dir, frontendDir)
	manager := packageManager(frontend.dir)
	switch {
	case o.NoInstall:
		u.skipped("Frontend dependencies", "--no-install; run \""+manager+" install\" in "+frontendDir+"/")
	case !e.has(manager):
		u.skipped("Frontend dependencies", manager+" is not installed; install Node.js, then run \""+manager+" install\" in "+frontendDir+"/")
	default:
		var output bytes.Buffer
		frontend.stdout, frontend.stderr = &output, &output
		err := u.step("Installing frontend dependencies", "Installed frontend dependencies", func() (string, error) {
			return "", frontend.tool(ctx, manager, "install")
		})
		if err != nil {
			return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
		}
	}

	// The schema.d.ts of the template describes the module of the start page
	// alone; the project may have more. It is generated from the API the
	// project has, or not left behind at all.
	if !apiTypesStep(ctx, e, u) {
		types := apiTypesPath(o.FSD)
		if err := os.Remove(filepath.Join(e.dir, types)); err != nil && !os.IsNotExist(err) {
			return err
		}
		u.note("The frontend does not type-check without " + types + `: run "gosei gen api" once that is fixed ("gosei dev" does it too).`)
	}

	facts := [][2]string{{"Frontend", devServerURL(o.Variant) + "  (" + frontendSummary(o.Variant, o.FSD) + ", in " + frontendDir + "/)"}}
	if after.FirstModule != "" {
		module := "the API of " + after.FirstModule + " in the frontend"
		if after.Vite() {
			module += ", and its page"
		}
		facts = append(facts, [2]string{"Module", module})
	}
	remember(e, e.dir)
	u.outro("The frontend is added", []string{
		"gosei dev  # run the API and the frontend dev server",
		"gosei build  # the frontend, then one binary that embeds it",
	}, facts)
	return nil
}

var (
	createRequest = regexp.MustCompile(`type Create(\w+)Request struct \{\s*Name\s+string`)
	// uuidResponse is the ID of the response of a module generated with
	// UUID keys; a module generated before has an int64 one, and a list
	// oldest first, which the calls of the start page do not fit.
	uuidResponse = regexp.MustCompile(`\bID\s+uuid\.UUID\s+` + "`" + `json:"id"` + "`")
)

// demoModule finds a module of the project whose API the start page of the
// frontend can call: one that still has the list-and-create API with a name
// and a UUID the module template generates. Modules are tried in the order
// main.go registers them. It returns "" when there is none.
func demoModule(dir string, fsd bool) (module, entity string) {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		return "", ""
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*(\w+)\.New\(`).FindAllSubmatch(main, -1) {
		name := string(m[1])
		if !fsd && reservedAPIFiles[name] {
			continue // its calls cannot have a file of their own in src/api
		}
		dto, err := os.ReadFile(moduleFile(dir, name, "dto.go"))
		if err != nil {
			continue
		}
		if found := createRequest.FindSubmatch(dto); found != nil && uuidResponse.Match(dto) {
			if fsd && kebab(string(found[1])) == "api" {
				continue // its entity slice would be named like shared/api
			}
			return name, string(found[1])
		}
	}
	return "", ""
}

// --- server-rendered pages ---------------------------------------------------

// addPagesTo makes the project render pages on the server: it writes the
// site module — layout, start page, static files — and wires the view
// engine into main.go and config.go. Existing modules get no pages; the
// ones created afterwards do.
func addPagesTo(e env, u *ui, state projectState, o addOptions) error {
	if exists(filepath.Join(e.dir, "internal", "site")) {
		return errors.New("internal/site/ already exists; move it away or remove it first")
	}
	if exists(filepath.Join(e.dir, "templates")) {
		return errors.New("templates/ already exists; move it away or remove it first: the templates of the pages go there")
	}
	before := state.data()
	after := before
	after.Frontend, after.FrontendName = feTemplates, frontendLabel(feTemplates)

	err := u.step("Writing the site", "Wrote the site · templates/, internal/site/", func() (string, error) {
		if err := render("templates/site", e.dir, after); err != nil {
			return "", err
		}
		for _, name := range []string{".env.example", ".env"} {
			if !exists(filepath.Join(e.dir, name)) {
				continue
			}
			if err := appendSection(e.dir, name, "VIEW__", "VIEW__", after); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if err != nil {
		return err
	}

	wired := wirePages(e.dir, state.module)
	if wired == nil {
		u.done("Wired it into main.go and config.go")
	} else {
		u.manual("main.go and config.go were not changed ("+wired.Error()+"). Add by hand:",
			"// config.go, in the Config struct:",
			"View view.Config",
			"",
			"// main.go, right after gosei.New:",
			"pages := site.Views(cfg.View)",
			"app.Use(pages)",
			"app.Use(site.New())",
			"",
			"// main.go, in the web.New call:",
			"web.WithViews(pages)",
		)
	}

	refreshDocs(e.dir, u, before, after)
	remember(e, e.dir)

	facts := [][2]string{
		{"Site", fmt.Sprintf("http://127.0.0.1:%d  (Go templates + htmx)", state.port)},
		{"Templates", "templates/: layout, start page, error page; a directory per module"},
		{"Shell", "internal/site: the start page, the view engine, static files"},
		{"New modules", "gosei gen module <name> --resource creates them with pages"},
	}
	if existing := modulesWithoutPages(e.dir); len(existing) > 0 {
		facts = append(facts, [2]string{"Without pages", strings.Join(existing, ", ") + " — existing modules are not rewritten; see \"Giving a module pages\" in the pages guide"})
	}
	u.outro("Server-rendered pages are added", []string{"gosei dev  # run; the page reloads when a template is saved"}, facts)
	return nil
}

// wirePages adds the View section to config.go and, to main.go, the view
// engine, the site module and the option that gives the engine to the HTTP
// server. Both files are changed, or neither.
func wirePages(dir, module string) error {
	mainFile, configFile := filepath.Join(dir, "main.go"), filepath.Join(dir, "config.go")
	main, err := os.ReadFile(mainFile)
	if err != nil {
		return err
	}
	config, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}
	if declares(main, "pages") {
		return errors.New(`main.go already declares a variable named "pages"`)
	}

	statements := "\n\t// Pages are rendered on the server. The view engine (internal/site)\n" +
		"\t// collects the templates of the modules; the site module is the shell.\n" +
		"\tpages := site.Views(cfg.View)\n\tapp.Use(pages)\n\tapp.Use(site.New())\n"

	if main, err = addImport(main, module+"/internal/site", module+"/"); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = addToAssembly(main, statements); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = addCallArgument(main, "web", "New", "web.WithViews(pages)"); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = formatted(main); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}

	if config, err = addImport(config, viewPath, corePath); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = addStructField(config, "Config", "\tView view.Config"); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = formatted(config); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}

	if err := os.WriteFile(configFile, config, 0o644); err != nil {
		return err
	}
	return os.WriteFile(mainFile, main, 0o644)
}

// modulesWithoutPages lists the modules of the project that have an API
// but no pages.
func modulesWithoutPages(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, "internal"))
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		module := filepath.Join(dir, "internal", entry.Name())
		if exists(filepath.Join(module, "module.go")) && !exists(moduleFile(dir, entry.Name(), "pages.go")) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// --- database ---------------------------------------------------------------

func addDatabaseTo(ctx context.Context, e env, u *ui, state projectState, o addOptions) error {
	before := state.data()
	after := before
	after.DB, after.DBPort, after.ComposeName = o.Variant, o.DBPort, newComposeProject(state.app)
	after.ProjectMigrations = true
	if exists(filepath.Join(e.dir, migrationsDir)) && !exists(filepath.Join(e.dir, migrationsDir, "migrations.go")) {
		return fmt.Errorf("%s/ already exists and is not the migrations package of gosei; move it away or remove it first", migrationsDir)
	}

	err := u.step("Writing the database settings", "Wrote compose.yaml and the settings in .env", func() (string, error) {
		if !exists(filepath.Join(e.dir, composeFile)) {
			content, err := renderFile("templates/project", composeFile, after)
			if err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(e.dir, composeFile), content, 0o644); err != nil {
				return "", err
			}
		}
		for _, name := range []string{".env.example", ".env"} {
			if !exists(filepath.Join(e.dir, name)) {
				continue
			}
			if err := appendSection(e.dir, name, "DATABASE__", "DATABASE__", after); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if err != nil {
		return err
	}

	err = u.step("Writing the migrations directory", "Wrote "+migrationsDir+"/, the migrations of the project", func() (string, error) {
		return "", writeMigrationsPackage(e.dir, after)
	})
	if err != nil {
		return err
	}

	wired := wireDatabase(e.dir, state.module, o.Variant)
	if wired == nil {
		u.done("Wired it into main.go and config.go")
	} else {
		lines := []string{
			"// config.go, in the Config struct:",
			"Database data.Config",
			"",
			"// main.go, in the imports:",
			`"` + state.module + "/" + migrationsDir + `"`,
			"",
			"// main.go, right after gosei.New:",
			"db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))",
			"app.Use(db)",
		}
		if o.Variant == dbGorm {
			lines = append(lines, "orm := gormdb.New(db)", "app.Use(orm)")
		}
		u.manual("main.go and config.go were not changed ("+wired.Error()+"). Add by hand:", lines...)
	}

	if o.NoTidy {
		u.skipped("Dependencies", "--no-tidy; run \"go mod tidy\" in the project")
	} else {
		var output bytes.Buffer
		quiet := e
		quiet.stdout, quiet.stderr = &output, &output
		err := u.step("Resolving dependencies", "Resolved dependencies", func() (string, error) {
			return "", resolveDependencies(ctx, quiet, newOptions{Local: o.Local, DB: o.Variant, Auth: state.auth, GRPC: state.grpc, Broker: state.broker})
		})
		if err != nil {
			return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
		}
	}

	refreshDocs(e.dir, u, before, after)

	arg := constructorArg(o.Variant)
	facts := [][2]string{
		{"New modules", "gosei gen module <name> creates them with a repository, and the migration of their table in " + migrationsDir + "/"},
		{"Migrations", "gosei gen migration <name> adds the next one to " + migrationsDir + "/"},
	}
	if inMemory := modulesInMemory(e.dir); len(inMemory) > 0 {
		facts = append(facts,
			[2]string{"In memory", strings.Join(inMemory, ", ") + " — existing modules are not rewritten"},
			[2]string{"To move one", "see \"Moving a module to the database\" in the data guide; its constructor then takes " + arg},
		)
	}
	if state.frontend != feNone {
		facts = append(facts, [2]string{"Start page", "to show the database there, read checks.db from readiness() in frontend/src/api/client.ts"})
	}
	remember(e, e.dir)
	u.outro("The database is added", []string{
		"gosei dev  # starts PostgreSQL, then the application",
		"gosei db psql  # open psql in the database",
	}, facts)
	return nil
}

// wireDatabase adds the Database section to config.go and the database
// module (and GORM) to main.go, with the migrations of the project. Both
// files are changed, or neither.
func wireDatabase(dir, module, variant string) error {
	mainFile, configFile := filepath.Join(dir, "main.go"), filepath.Join(dir, "config.go")
	main, err := os.ReadFile(mainFile)
	if err != nil {
		return err
	}
	config, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}
	for _, name := range []string{"db", "orm"} {
		if declares(main, name) && (name == "db" || variant == dbGorm) {
			return fmt.Errorf("main.go already declares a variable named %q", name)
		}
	}

	statements := "\n\t// The database goes first: it is started before the modules that use\n" +
		"\t// it and closed after them. Starting, it applies the migrations of the\n" +
		"\t// project, in migrations/.\n" +
		"\tdb := data.New(cfg.Database, data.WithMigrations(migrations.Files()))\n\tapp.Use(db)\n"
	if variant == dbGorm {
		statements += "\n\t// GORM runs on the connection pool of the database module.\n" +
			"\torm := gormdb.New(db)\n\tapp.Use(orm)\n"
	}

	if main, err = addImport(main, dataPath, corePath); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if variant == dbGorm {
		if main, err = addImport(main, gormPath, corePath); err != nil {
			return fmt.Errorf("main.go: %w", err)
		}
	}
	if declares(main, "migrations") {
		return errors.New(`main.go already declares a variable named "migrations"`)
	}
	if main, err = addImport(main, module+"/"+migrationsDir, module+"/"); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = addToAssembly(main, statements); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = formatted(main); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}

	if config, err = addImport(config, dataPath, corePath); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = addStructField(config, "Config", "\tDatabase data.Config"); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = formatted(config); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}

	if err := os.WriteFile(configFile, config, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(mainFile, main, 0o644); err != nil {
		return err
	}
	testDatabase(dir)
	return nil
}

// testDatabase gives the application that main_test.go runs a database of
// its own, when the project has the file as gosei wrote it. A test file
// changed beyond that is the project's: its test then fails, naming the
// database it lacks.
func testDatabase(dir string) {
	file := filepath.Join(dir, "main_test.go")
	src, err := os.ReadFile(file)
	if err != nil || bytes.Contains(src, []byte("datatest.Config(t)")) {
		return
	}
	src, err = addImport(src, dataPath+"/datatest", corePath)
	if err == nil {
		src, err = addBeforeAssemble(src, "\tcfg.Database = datatest.Config(t)\n")
	}
	if err == nil {
		src, err = formatted(src)
	}
	if err == nil {
		_ = os.WriteFile(file, src, 0o644)
	}
}

// modulesInMemory lists the modules of the project that still keep their
// data in the in-memory repository the generator writes.
func modulesInMemory(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, "internal"))
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if inMemory(dir, entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// inMemory reports whether a module of the project keeps its data in the
// in-memory repository the generator writes.
func inMemory(dir, module string) bool {
	if module == "" {
		return false
	}
	repo, err := os.ReadFile(moduleFile(dir, module, "repository.go"))
	return err == nil && bytes.Contains(repo, []byte("keeps the module's data in memory"))
}

// --- authentication ---------------------------------------------------------

// addAuthTo makes the project sign users in: the way of signing in in
// main.go and config.go, its settings in .env, and — for own accounts — the
// sign-in page of a site or the account block of a frontend. Existing
// modules are not rewritten: their operations, which declare no access, now
// require a signed-in user.
func addAuthTo(ctx context.Context, e env, u *ui, state projectState, o addOptions) error {
	before := state.data()
	after := before
	after.Auth = o.Variant

	err := u.step("Writing the settings", "Wrote the settings in .env", func() (string, error) {
		present := "GATEWAY__"
		if o.Variant == authSession {
			present = "AUTH__"
		}
		for _, name := range []string{".env.example", ".env"} {
			if !exists(filepath.Join(e.dir, name)) {
				continue
			}
			if err := appendSection(e.dir, name, present, present, after); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if err != nil {
		return err
	}

	// The roles of the application, unless the project names them already.
	if access := filepath.Join(e.dir, "internal", "access", "access.go"); !exists(access) {
		err := u.step("Writing the roles", "Wrote the roles of the application · internal/access/access.go", func() (string, error) {
			content, err := renderFile("templates/project", "internal/access/access.go", after)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(access), 0o755); err != nil {
				return "", err
			}
			return "", os.WriteFile(access, content, 0o644)
		})
		if err != nil {
			return err
		}
	}

	var extra [][2]string
	if o.Variant == authSession {
		extra, err = writeSessionPieces(e, u, state, after)
		if err != nil {
			return err
		}
	}

	pages := o.Variant == authSession && state.frontend == feTemplates
	wired := wireAuth(e.dir, state, o.Variant, pages)
	if wired == nil {
		u.done("Wired it into main.go and config.go")
	} else {
		u.manual("main.go and config.go were not changed ("+wired.Error()+"). Add by hand:", authManual(o.Variant, pages)...)
	}

	if o.Variant == authSession {
		if o.NoTidy {
			u.skipped("Dependencies", "--no-tidy; run \"go mod tidy\" in the project")
		} else {
			var output bytes.Buffer
			quiet := e
			quiet.stdout, quiet.stderr = &output, &output
			err := u.step("Resolving dependencies", "Resolved dependencies", func() (string, error) {
				return "", resolveDependencies(ctx, quiet, newOptions{Local: o.Local, DB: state.db, Auth: authSession, GRPC: state.grpc, Broker: state.broker})
			})
			if err != nil {
				return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
			}
		}
		if isJSFrontend(state.frontend) && !apiTypesStep(ctx, e, u) {
			u.note("The frontend does not type-check until " + apiTypesPath(state.fsd) + ` knows the operations of /v1/auth: run "gosei gen api" once that is fixed ("gosei dev" does it too).`)
		}
	}

	refreshDocs(e.dir, u, before, after)
	remember(e, e.dir)

	facts := authFacts(o.Variant)
	if names := modulesOf(e.dir); len(names) > 0 {
		facts = append(facts, [2]string{"Existing modules", strings.Join(names, ", ") + " declare no access: their operations now require a signed-in user. Declare web.Public(), web.SignedIn() or web.Role(access.Admin) on each (docs/auth.md)"})
	}
	facts = append(facts, extra...)
	commands := []string{"gosei dev"}
	if o.Variant == authSession {
		commands = append(commands, "gosei users create you@example.com --role admin  # the first administrator")
	}
	u.outro("Authentication is added", commands, facts)
	return nil
}

// writeSessionPieces writes what own accounts bring besides the wiring:
// the sign-in page of a site, or the session calls and the account block of
// a frontend. Files that exist are left alone. It returns lines for the
// summary.
func writeSessionPieces(e env, u *ui, state projectState, data templateData) ([][2]string, error) {
	var facts [][2]string
	switch {
	case state.frontend == feTemplates && exists(filepath.Join(e.dir, "internal", "site")):
		if signIn := sessionPagePath(e.dir, sessionPages[0]); exists(filepath.Join(e.dir, filepath.FromSlash(signIn))) {
			return nil, fmt.Errorf("%s already exists; move it away or remove it first", signIn)
		}
		var written []string
		for _, rel := range sessionPages {
			to := sessionPagePath(e.dir, rel)
			page := filepath.Join(e.dir, filepath.FromSlash(to))
			if exists(page) {
				continue
			}
			content, err := renderFile("templates/site", rel, data)
			if err != nil {
				return nil, err
			}
			if err := writeFile(page, content); err != nil {
				return nil, err
			}
			written = append(written, to)
		}
		u.done("Wrote the pages of the accounts · " + strings.Join(written, ", "))
		facts = append(facts, [2]string{"Layout", "internal/site is not rewritten: its layout shows who is signed in and the sign-out form when it asks user and can (\"The layout and the request\" in the pages guide)"})
	case usesVite(state.frontend) && frontendSkeleton(e.dir, state.fsd):
		return sessionInSkeleton(e.dir, u, state.data(), data)
	case isJSFrontend(state.frontend):
		var written []string
		err := renderAccountFiles(e.dir, data, func(rel string) { written = append(written, rel) })
		if err != nil {
			return nil, err
		}
		if len(written) > 0 {
			u.done("Wrote the account block of the frontend · " + strings.Join(written, ", "))
			facts = append(facts, [2]string{"Start page", "is not rewritten: show the account block on it — see \"Frontend\" in the auth guide"})
		}
	}
	return facts, nil
}

// renderAccountFiles writes the files of the frontend that own accounts
// bring — the session calls of the API client and the account block — that
// do not exist yet, reporting each.
func renderAccountFiles(target string, data templateData, wrote func(rel string)) error {
	dir := filepath.Join(target, frontendDir)
	// An Astro site has its block in its own templates; a single-page
	// frontend without the skeleton gets the block it was generated with.
	sets := []string{"templates/frontend/common", "templates/frontend/" + data.Frontend}
	if usesVite(data.Frontend) {
		sets[1] = "templates/frontend/legacy/" + data.Frontend
	}
	if data.FSD {
		sets = append(sets, "templates/frontend/legacy/fsd/"+data.Frontend)
	}
	for _, set := range sets {
		err := renderEach(set, data, func(rel string, content []byte) error {
			if !isSessionFile(rel) {
				return nil
			}
			if data.FSD && !strings.HasPrefix(set, "templates/frontend/fsd/") {
				var keep bool
				if rel, keep = fsdPath(rel); !keep {
					return nil
				}
			}
			out := filepath.Join(dir, filepath.FromSlash(rel))
			if exists(out) {
				return nil
			}
			wrote(frontendDir + "/" + rel)
			return writeFile(out, content)
		})
		if err != nil {
			return err
		}
	}
	if !data.FSD {
		return nil
	}
	// The public API of the api segment exports the session calls.
	index := filepath.Join(dir, apiDirFSD, "index.ts")
	current, err := os.ReadFile(index)
	if err != nil || bytes.Contains(current, []byte("'./session'")) {
		return nil
	}
	current = append(bytes.TrimRight(current, "\n"), "\nexport { me, signIn, signOut } from './session'\nexport type { Me } from './session'\n"...)
	wrote(frontendDir + "/" + apiDirFSD + "/index.ts")
	return os.WriteFile(index, current, 0o644)
}

// wireAuth adds the way of signing in to config.go and main.go. Both files
// are changed, or neither.
func wireAuth(dir string, state projectState, variant string, pages bool) error {
	mainFile, configFile := filepath.Join(dir, "main.go"), filepath.Join(dir, "config.go")
	main, err := os.ReadFile(mainFile)
	if err != nil {
		return err
	}
	config, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}

	importPath, field := gatewayPath, "\tGateway gateway.Config"
	if variant == authSession {
		importPath, field = sessionPath, "\tAuth session.Config"
	}
	if main, err = addImport(main, importPath, corePath); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if variant == authGateway {
		main, err = addToAssembly(main, gatewayStatements)
	} else {
		if declares(main, "userAccounts") {
			return errors.New(`main.go already declares a variable named "userAccounts"`)
		}
		after := "db"
		if state.db == dbGorm {
			after = "orm"
		}
		main, err = addAfterUse(main, after, sessionStatements(pages))
		if err == nil && pages {
			main, err = addCallArgument(main, "web", "New", "web.WithSignInPage(session.SignInPath)")
		}
	}
	if err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = formatted(main); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}

	if config, err = addImport(config, importPath, corePath); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = addStructField(config, "Config", field); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = formatted(config); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}

	if err := os.WriteFile(configFile, config, 0o644); err != nil {
		return err
	}
	return os.WriteFile(mainFile, main, 0o644)
}

const gatewayStatements = "\n\t// The gateway in front of the service signs users in and passes who they\n" +
	"\t// are in request headers (X-User-ID, X-User-Roles). They are trusted only\n" +
	"\t// from GATEWAY__TRUSTED_NETWORKS (or with GATEWAY__SECRET); the gateway\n" +
	"\t// must remove them from the requests of clients.\n" +
	"\tapp.Use(gateway.New(cfg.Gateway))\n"

// sessionStatements register the accounts, on the pool of the data module
// — in a GORM project too: the accounts run their own SQL.
func sessionStatements(pages bool) string {
	args := "db, cfg.Auth"
	if pages {
		args += ", session.WithPages()"
	}
	return "\n\t// Users sign in with an e-mail address and a password; the session is\n" +
		"\t// kept in a cookie. The first administrator:\n" +
		"\t//   gosei users create you@example.com --role admin\n" +
		"\tuserAccounts := session.New(" + args + ")\n\tapp.Use(userAccounts)\n"
}

// authManual is what to add by hand when the files were not recognised.
func authManual(variant string, pages bool) []string {
	if variant == authGateway {
		return []string{
			"// config.go, in the Config struct:",
			"Gateway gateway.Config",
			"",
			"// main.go, right after gosei.New:",
			"app.Use(gateway.New(cfg.Gateway))",
		}
	}
	accounts := "userAccounts := session.New(db, cfg.Auth)"
	if pages {
		accounts = "userAccounts := session.New(db, cfg.Auth, session.WithPages())"
	}
	lines := []string{
		"// config.go, in the Config struct:",
		"Auth session.Config",
		"",
		"// main.go, after app.Use(db) (and app.Use(orm)):",
		accounts,
		"app.Use(userAccounts)",
	}
	if pages {
		lines = append(lines, "", "// main.go, in the web.New call:", "web.WithSignInPage(session.SignInPath)")
	}
	return lines
}

// modulesOf lists the modules of the project: the directories of internal/
// with a module.go.
func modulesOf(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, "internal"))
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Name() != "site" && entry.Name() != "frontend" && exists(filepath.Join(dir, "internal", entry.Name(), "module.go")) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// --- broker -----------------------------------------------------------------

// addBrokerTo makes the project exchange events with other services: the
// broker and the outbox that feeds it in main.go and config.go, the
// settings of the broker in .env. No event is public yet: main.go lists
// them.
func addBrokerTo(ctx context.Context, e env, u *ui, state projectState, o addOptions) error {
	before := state.data()
	after := before
	after.Broker = o.Variant

	err := u.step("Writing the settings", "Wrote the settings in .env", func() (string, error) {
		for _, name := range []string{".env.example", ".env"} {
			if !exists(filepath.Join(e.dir, name)) {
				continue
			}
			// The outbox, then the broker it relays to: the order of
			// their sections in config.go.
			for _, section := range []string{"EVENTS__", "BROKER__"} {
				if err := appendSection(e.dir, name, section, section, after); err != nil {
					return "", err
				}
			}
		}
		return "", nil
	})
	if err != nil {
		return err
	}

	wired := wireBroker(e.dir, state)
	if wired == nil {
		u.done("Wired it into main.go and config.go")
	} else {
		u.manual("main.go and config.go were not changed ("+wired.Error()+"). Add by hand:", brokerManual(state.db)...)
	}

	if o.NoTidy {
		u.skipped("Dependencies", "--no-tidy; run \"go mod tidy\" in the project")
	} else {
		var output bytes.Buffer
		quiet := e
		quiet.stdout, quiet.stderr = &output, &output
		err := u.step("Resolving dependencies", "Resolved dependencies", func() (string, error) {
			return "", resolveDependencies(ctx, quiet, newOptions{Local: o.Local, DB: state.db, Auth: state.auth, GRPC: state.grpc, Broker: o.Variant})
		})
		if err != nil {
			return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
		}
	}

	refreshDocs(e.dir, u, before, after)
	remember(e, e.dir)
	u.outro("The broker is added", []string{
		"docker run --rm -p 127.0.0.1:4222:4222 nats:2 -js  # NATS for local development",
		"gosei dev",
	}, [][2]string{
		{"Broker", "NATS JetStream at BROKER__NATS__URLS (.env)"},
		{"Public events", "none yet: list them in main.go, outbox.WithBroker(broker, orders.Created{}) (broker.md)"},
		{"Publishers", "pass box, the outbox, to the modules that publish"},
	})
	return nil
}

// brokerStatements create the broker and the outbox, after the database;
// boxStatements register the outbox after the modules. They are what the
// template of main.go writes.
const (
	brokerStatements = "\n\t// Events between services. The broker goes before the outbox: it is\n" +
		"\t// started before it and stopped after it.\n" +
		"\tbroker := nats.New(cfg.Broker)\n\tapp.Use(broker)\n" +
		"\n\t// The outbox stores the events of the modules in the transaction of\n" +
		"\t// their change and delivers them: to the modules subscribed to them, and\n" +
		"\t// the public ones to other services, through the broker. Pass box to the\n" +
		"\t// modules that publish. Only the events listed in WithBroker leave the\n" +
		"\t// service — outbox.WithBroker(broker, orders.Created{}); see broker.md\n" +
		"\t// of the gosei guide.\n" +
		"\tbox := outbox.New(db, cfg.Events, outbox.WithBroker(broker))\n"
	boxStatements = "\n\t// The relay of events goes after the modules whose handlers it runs, so\n" +
		"\t// that it stops before them.\n" +
		"\tapp.Use(box)\n"
)

// wireBroker adds the broker and the outbox to main.go and their sections to
// config.go. Both files are changed, or neither. A project that has an
// outbox already gets nothing: its outbox is given the broker by hand.
func wireBroker(dir string, state projectState) error {
	mainFile, configFile := filepath.Join(dir, "main.go"), filepath.Join(dir, "config.go")
	main, err := os.ReadFile(mainFile)
	if err != nil {
		return err
	}
	config, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}
	if callsFunction(main, "outbox", "New") {
		return errors.New("main.go creates an outbox already; give it the broker: outbox.WithBroker(broker)")
	}
	for _, name := range []string{"broker", "box"} {
		if declares(main, name) {
			return fmt.Errorf("main.go already declares a variable named %q", name)
		}
	}
	for _, imp := range []string{outboxPath, natsPath} {
		if main, err = addImport(main, imp, corePath); err != nil {
			return fmt.Errorf("main.go: %w", err)
		}
	}
	after := "db"
	if state.db == dbGorm {
		after = "orm"
	}
	if main, err = addAfterUse(main, after, brokerStatements); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = addAfterModules(main, boxStatements); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}
	if main, err = formatted(main); err != nil {
		return fmt.Errorf("main.go: %w", err)
	}

	for _, imp := range []string{outboxPath, natsPath} {
		if config, err = addImport(config, imp, corePath); err != nil {
			return fmt.Errorf("config.go: %w", err)
		}
	}
	if config, err = addStructField(config, "Config", "\tEvents outbox.Config\n\tBroker nats.Config"); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}
	if config, err = formatted(config); err != nil {
		return fmt.Errorf("config.go: %w", err)
	}

	if err := os.WriteFile(configFile, config, 0o644); err != nil {
		return err
	}
	return os.WriteFile(mainFile, main, 0o644)
}

// brokerManual is what to add by hand when the files were not recognised.
func brokerManual(db string) []string {
	after := "app.Use(db)"
	if db == dbGorm {
		after = "app.Use(orm)"
	}
	return []string{
		"// config.go, in the Config struct:",
		"Events outbox.Config",
		"Broker nats.Config",
		"",
		"// main.go, after " + after + ":",
		"broker := nats.New(cfg.Broker)",
		"app.Use(broker)",
		"box := outbox.New(db, cfg.Events, outbox.WithBroker(broker))",
		"",
		"// main.go, after the app.Use of the modules (or, with an outbox already,",
		"// give it outbox.WithBroker(broker) instead):",
		"app.Use(box)",
	}
}

// --- shared -----------------------------------------------------------------

// coreDir is where a module generated by gosei v0.5.0 to v0.8.0 keeps
// everything but its contract and its assembly, relative to the module.
// The CLI reads it and never writes it.
const coreDir = "internal/core"

// moduleFile is the path of a file of a module of the project: in its
// closed part (internal/<module>/internal/core) when it is there, otherwise
// in the module directory itself — a module of one package, as gosei
// generates them, or a flat module of v0.4.0, which keep their files in the
// same places. The shape is never stored; it is read from each module.
func moduleFile(dir, module, name string) string {
	closed := filepath.Join(dir, "internal", module, filepath.FromSlash(coreDir), name)
	if exists(closed) {
		return closed
	}
	return filepath.Join(dir, "internal", module, name)
}

// closedModules reports whether a module of the project has a closed part,
// internal/<module>/internal/<package>, as gosei v0.5.0 to v0.8.0
// generated them.
func closedModules(dir string) bool {
	found, _ := filepath.Glob(filepath.Join(dir, "internal", "*", "internal", "*", "*.go"))
	for _, f := range found {
		module := filepath.Dir(filepath.Dir(filepath.Dir(f)))
		if exists(filepath.Join(module, "module.go")) {
			return true
		}
	}
	return false
}

// editFile applies an edit to a Go file and writes the result, formatted.
// When the edit fails the file is left untouched.
func editFile(file string, edit func([]byte) ([]byte, error)) error {
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	out, err := edit(src)
	if err != nil {
		return err
	}
	if out, err = formatted(out); err != nil {
		return err
	}
	return os.WriteFile(file, out, 0o644)
}

// appendSection appends to a file of the project the part of its template
// that holds the first line beginning with from — or with "# "+from, a
// variable commented out — unless the file already contains present. A
// part is a block of lines between empty lines. It is how .gitignore and
// .env learn about something added later without losing what the user put
// there.
func appendSection(dir, name, present, from string, data templateData) error {
	file := filepath.Join(dir, name)
	current, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if bytes.Contains(current, []byte(present)) {
		return nil
	}
	template := name
	if name == ".env" {
		template = ".env.example" // .env starts as a copy of it
	}
	rendered, err := renderFile("templates/project", template, data)
	if err != nil {
		return err
	}
	start := -1
	for _, prefix := range []string{from, "# " + from} {
		if bytes.HasPrefix(rendered, []byte(prefix)) {
			start = 0
		} else if i := bytes.Index(rendered, []byte("\n"+prefix)); i >= 0 && (start < 0 || i+1 < start) {
			start = i + 1
		}
	}
	if start < 0 {
		return fmt.Errorf("the template of %s has no %q section", name, from)
	}
	// The section starts after the previous empty line and runs to the
	// next one.
	if i := bytes.LastIndex(rendered[:start], []byte("\n\n")); i >= 0 {
		start = i + 2
	} else {
		start = 0
	}
	section := rendered[start:]
	if end := bytes.Index(section, []byte("\n\n")); end >= 0 {
		section = section[:end]
	}
	section = bytes.TrimRight(section, "\n")
	out := bytes.TrimRight(current, "\n")
	if len(out) > 0 {
		out = append(out, "\n\n"...)
	}
	out = append(append(out, section...), '\n')
	return os.WriteFile(file, out, 0o644)
}

// refreshDocs regenerates README.md and AGENTS.md of the project for its
// new shape — but only a file that is still exactly what the generator
// wrote. A file somebody edited is theirs, and is left alone with a note.
//
// A document written since the marker exists is recognised by it
// (stamp.go). One written before has no marker and is recognised by
// rendering what earlier versions wrote — the frozen templates of
// templates/legacy, with the flags that reproduce each rendering — from the
// state of the project before the change. Either way it is written anew
// from the current templates, with a marker.
func refreshDocs(dir string, u *ui, before, after templateData) {
	var updated, updatedShip, updatedFrontend, kept, keptShip, keptFrontend []string
	for _, name := range keptFiles(dir, after) {
		d := examineDoc(dir, name, before, after)
		switch d.state {
		case docMissing, docCurrent:
			continue
		case docEdited:
			switch {
			case isShipFile(name):
				keptShip = append(keptShip, name)
			case isFrameworkFileName(name):
				keptFrontend = append(keptFrontend, name)
			default:
				kept = append(kept, name)
			}
			continue
		}
		if writeFile(filepath.Join(dir, filepath.FromSlash(name)), d.fresh) != nil {
			kept = append(kept, name)
			continue
		}
		switch {
		case isShipFile(name):
			updatedShip = append(updatedShip, name)
		case isFrameworkFileName(name):
			updatedFrontend = append(updatedFrontend, name)
		default:
			updated = append(updated, name)
		}
	}
	if len(updatedFrontend) > 0 {
		u.done("Updated the framework's files of the frontend · " + strings.Join(updatedFrontend, ", "))
		if behind := librariesBehind(dir, after); len(behind) > 0 {
			u.note(librariesNote(behind))
		}
	}
	if len(keptFrontend) > 0 {
		u.skipped(joinAnd(keptFrontend), "framework's files edited in the project, left as they are; gosei docs writes what gosei would next to each that has its marker, in <name>.gosei (--offer: next to every one)")
	}
	if len(updated) > 0 {
		u.done("Updated " + joinAnd(updated))
	}
	if len(updatedShip) > 0 {
		u.done("Updated " + joinAnd(updatedShip) + " for it")
	}
	if len(kept) > 0 {
		u.skipped(joinAnd(kept), "edited by hand, left as it is; describe the change there yourself")
	}
	if len(keptShip) > 0 {
		u.skipped(joinAnd(keptShip), "edited by hand, left as it is; it may need the change too (gosei docs writes what gosei would, next to it)")
	}
}

// joinAnd joins names as a sentence does: "a, b and c".
func joinAnd(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// projectDocs are the documents of a project the generator keeps current.
var projectDocs = []string{"README.md", "AGENTS.md"}

// keptFiles are the files of the project at dir the generator keeps
// current: its documents, the files of shipping it has, and the framework's
// files of its frontend as data describes it (frontendfiles.go).
func keptFiles(dir string, data templateData) []string {
	names := append(append([]string{}, projectDocs...), shipFilesIn(dir)...)
	return append(names, frameworkFileNames(data)...)
}

// isShipFile reports whether name is one of the generated files of
// shipping (ship.go).
func isShipFile(name string) bool { return shipFiles()[name] != "" }

// docState is what a document of a project is to the generator.
type docState int

const (
	docMissing docState = iota // the project has no such file
	docCurrent                 // what gosei writes now
	docBehind                  // what an earlier gosei wrote: refreshed
	docEdited                  // edited by hand, or without its marker: the user's
)

// doc is a document of a project and its current rendering.
type doc struct {
	state docState
	fresh []byte // the rendering for the project now, with its marker
}

// examineDoc tells what the document name of the project at dir is — the
// project as before describes it, for the renderings of earlier versions —
// and renders it as gosei writes it now for the project as after describes
// it. A document whose marker matches its text, or that is one of the
// renderings before the marker, is the generator's; any other is the
// user's.
func examineDoc(dir, name string, before, after templateData) doc {
	if isFrameworkFileName(name) {
		return examineFrameworkFile(dir, name, after)
	}
	current, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return doc{state: docMissing}
	}
	fresh := after
	generated := false
	templateDir := "templates/project"
	if ship := shipFiles()[name]; ship != "" {
		// A file of shipping has had its marker from the start.
		templateDir = ship
		s := readStamp(current)
		generated = s.intact
		if s.found {
			fresh.Kind = s.kind
		}
	} else if s := readStamp(current); s.found {
		generated = s.intact
		fresh.Kind = s.kind
	} else {
		var contracts bool
		generated, contracts = legacyDocument(name, current, before)
		// A project generated before modules had a contract keeps
		// documents of flat modules.
		if generated {
			fresh.ModuleContracts = contracts
		}
	}
	content, err := renderFile(templateDir, name, fresh)
	if err != nil {
		return doc{state: docEdited}
	}
	if docsWithStamp[name] {
		// The project's region of a document is the project's text, which
		// the marker does not cover: it goes into the new text as it is.
		content = carryRegion(content, current)
	}
	switch {
	case !generated:
		return doc{state: docEdited, fresh: content}
	case bytes.Equal(current, content):
		return doc{state: docCurrent, fresh: content}
	}
	return doc{state: docBehind, fresh: content}
}

// legacyDocument reports whether a document without a marker is one of the
// renderings of earlier versions for the project described by before, and
// whether that rendering describes modules with a contract. The renderings,
// newest first: modules with a contract and events; with a contract and
// without events; flat modules (v0.4.0 and before). Each of them as the
// current main wrote it before the marker, as v0.5.0 wrote it (without the
// error codes and what came after), and as v0.4.0 wrote it (a bare
// "gofmt -l ."). Those templates are frozen: new text goes into
// templates/project only.
func legacyDocument(name string, current []byte, before templateData) (generated, contracts bool) {
	for _, shape := range []struct{ contracts, events bool }{{true, true}, {true, false}, {false, false}} {
		for _, earlier := range []struct{ gofmtList, preErrorCodes bool }{{false, false}, {false, true}, {true, true}} {
			b := before
			b.ModuleContracts, b.Events = shape.contracts, shape.events
			b.GofmtList, b.PreErrorCodes = earlier.gofmtList, earlier.preErrorCodes
			if original, err := renderFile("templates/legacy", name, b); err == nil && bytes.Equal(current, original) {
				return true, shape.contracts
			}
		}
	}
	return false, false
}
