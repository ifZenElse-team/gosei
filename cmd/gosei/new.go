package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
)

// newOptions is everything "gosei new" needs to know. It is filled from the
// flags, then — when a person is at the terminal — reviewed step by step in
// the wizard.
type newOptions struct {
	Dir         string // project directory
	Module      string // Go module path; empty means the directory name
	FirstModule string // name of the example module; empty means none
	Port        int    // HTTP port for local development
	DB          string // storage: none, pgx or gorm
	DBPort      int    // PostgreSQL port for local development
	Auth        string // how users sign in: none, gateway or session
	Frontend    string // frontend: none, react, vue, svelte, astro or templates
	FSD         bool   // lay a single-page frontend out by Feature-Sliced Design
	GRPC        bool   // serve gRPC next to the HTTP API
	GRPCPort    int    // gRPC port for local development
	Git         bool   // run "git init"

	Local     string // path to a gosei checkout to use instead of the published module
	NoTidy    bool
	NoInstall bool // do not install the dependencies of the frontend
	Yes       bool // take the defaults, ask nothing
}

func newNewCommand(e env) *cobra.Command {
	o := newOptions{}
	cmd := &cobra.Command{
		Use:     "new [dir]",
		Aliases: []string{"init"},
		Short:   "Create a project",
		Long: `Create a project.

In a terminal the command walks through the choices step by step; the flags
set the suggested answers. With --yes, or when the input is not a terminal,
nothing is asked: the flags and their defaults are used as they are.`,
		Example: `  gosei new                      # ask everything
  gosei new shop                 # ask everything, suggest "shop"
  gosei new shop --yes           # ask nothing
  gosei new shop --db pgx --yes  # with PostgreSQL through pgx
  gosei new shop --db pgx --frontend react --yes
  gosei new shop --frontend vue --fsd --yes   # Feature-Sliced Design layout
  gosei new shop --db pgx --auth session --frontend react --yes   # own accounts
  gosei new shop --db pgx --grpc --yes        # gRPC next to the HTTP API
  gosei init . --module example.com/acme/shop --first-module orders --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				o.Dir = args[0]
			}
			u := newUI(e)
			if e.interactive && !o.Yes {
				if err := wizard(&o, e, u); err != nil {
					return err
				}
			} else {
				u.intro("new project")
			}
			return createProject(cmd.Context(), e, o, u)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.Module, "module", "", "Go module `path` (default: the directory name)")
	f.StringVar(&o.FirstModule, "first-module", "hello", "`name` of the example module; empty for none")
	f.IntVar(&o.Port, "port", 8080, "HTTP port for local development")
	f.StringVar(&o.DB, "db", dbNone, "database: none, pgx (PostgreSQL with plain SQL, sqlc-ready) or gorm (PostgreSQL with GORM)")
	f.IntVar(&o.DBPort, "db-port", 5432, "PostgreSQL port for local development")
	f.StringVar(&o.Auth, "auth", authNone, "authentication: none; gateway (the identity from the headers of a trusted gateway); or session (own accounts: e-mail, password, a session cookie; needs --db)")
	f.StringVar(&o.Frontend, "frontend", feNone, "frontend: none; react, vue or svelte (a Vite application in frontend/); astro (a static site in frontend/); or templates (pages rendered by the application with Go templates and htmx)")
	f.BoolVar(&o.FSD, "fsd", false, "lay the frontend (react, vue or svelte) out by Feature-Sliced Design — layers app, pages, features, entities, shared — instead of one App component")
	f.BoolVar(&o.GRPC, "grpc", false, "serve gRPC next to the HTTP API: the gRPC server, buf.yaml, and the first module with its gRPC contract (needs buf)")
	f.IntVar(&o.GRPCPort, "grpc-port", 9090, "gRPC port for local development")
	f.BoolVar(&o.NoInstall, "no-install", false, "do not install the dependencies of the frontend")
	f.BoolVar(&o.Git, "git", true, "initialize a git repository, with a first commit when git has user.name and user.email")
	f.StringVar(&o.Local, "local", os.Getenv("GOSEI_LOCAL"), "use the gosei checkout in `dir` instead of the published module (default: $GOSEI_LOCAL)")
	f.BoolVar(&o.NoTidy, "no-tidy", false, `do not run "go mod tidy"`)
	f.BoolVarP(&o.Yes, "yes", "y", false, "ask nothing, use the flags and defaults")
	return cmd
}

var errCancelled = errors.New("cancelled")

// Choices of the last step of the wizard.
const (
	choiceCreate = "create"
	choiceChange = "change"
	choiceCancel = "cancel"
)

// wizard reviews the options with the user, one question at a time. Each
// answer stays on screen as a line; at the end the choices are summed up
// and the user creates the project, goes through the questions again, or
// cancels.
func wizard(o *newOptions, e env, u *ui) error {
	u.intro("new project")

	for {
		if err := askOptions(o, e, u); err != nil {
			return err
		}
		// The answers above are the summary; all that is left is to decide.
		fmt.Fprintln(u.out)
		choice := choiceCreate
		err := ask(e, huh.NewSelect[string]().
			Title("Create the project?").
			Filtering(false).
			Options(
				huh.NewOption("Create", choiceCreate),
				huh.NewOption("Change the answers", choiceChange),
				huh.NewOption("Cancel", choiceCancel),
			).
			Value(&choice))
		if err != nil {
			return err
		}
		switch choice {
		case choiceCreate:
			return nil
		case choiceCancel:
			return errCancelled
		}
		// Go round again, with the answers given so far as the suggestions.
		u.note("Once more — press Enter to keep an answer.")
		fmt.Fprintln(u.out)
	}
}

// askOptions asks every question once.
func askOptions(o *newOptions, e env, u *ui) error {
	// The number of questions depends on the answers: a database brings its
	// port along.
	step := 0
	title := func(text, suggestion string) string {
		step++
		total := 9
		if o.DB != dbNone {
			total++
		}
		if usesVite(o.Frontend) {
			total++ // the layout of the frontend
		}
		// The plain prompts show nothing but the title, so the suggestion
		// an empty answer keeps has to be part of it.
		if e.accessible && suggestion != "" {
			text += " [" + suggestion + "]"
		}
		return fmt.Sprintf("%s  (%d/%d)", text, step, total)
	}
	// In the plain-prompt mode an empty line means "keep the suggestion",
	// but the answer is validated as typed. So an empty answer passes
	// whenever there is a suggestion to keep.
	suggested := func(value *string, validate func(string) error) func(string) error {
		return func(input string) error {
			if e.accessible && strings.TrimSpace(input) == "" && *value != "" {
				return nil
			}
			return validate(input)
		}
	}

	// 1. Where.
	err := ask(e, huh.NewInput().
		Title(title("Project directory", o.Dir)).
		Description("Where to create the project. It must not exist yet, or be empty.").
		Placeholder("shop").
		Value(&o.Dir).
		Validate(suggested(&o.Dir, func(dir string) error { return validateDir(e, dir) })))
	if err != nil {
		return err
	}
	o.Dir = strings.TrimSpace(o.Dir)
	u.answered("Directory", o.Dir)

	// 2. The module path, suggested from the directory.
	if strings.TrimSpace(o.Module) == "" {
		o.Module = filepath.Base(resolve(e, o.Dir))
		if abs, err := filepath.Abs(resolve(e, o.Dir)); err == nil {
			o.Module = filepath.Base(abs)
		}
	}
	err = ask(e, huh.NewInput().
		Title(title("Go module path", o.Module)).
		Description("The import path of the project, e.g. github.com/acme/shop.").
		Value(&o.Module).
		Validate(suggested(&o.Module, func(p string) error {
			if strings.TrimSpace(p) == "" {
				return errors.New("enter a module path")
			}
			return validateModulePath(p)
		})))
	if err != nil {
		return err
	}
	o.Module = strings.TrimSpace(o.Module)
	u.answered("Module path", o.Module)

	// 3. Storage.
	err = ask(e, huh.NewSelect[string]().
		Title(title("Database", "")).
		Description("How the modules store their data. PostgreSQL comes with migrations,\ntransactions and a compose.yaml for local development.").
		Filtering(false).
		Options(
			huh.NewOption(databaseLabel(dbNone), dbNone),
			huh.NewOption(databaseLabel(dbPgx), dbPgx),
			huh.NewOption(databaseLabel(dbGorm), dbGorm),
		).
		Value(&o.DB))
	if err != nil {
		return err
	}
	u.answered("Database", databaseShort(o.DB))

	// 4. Its port — only when there is a database.
	if o.DB != dbNone {
		port := strconv.Itoa(o.DBPort)
		err = ask(e, huh.NewInput().
			Title(title("PostgreSQL port", port)).
			Description("The local port of the database started by compose.yaml (DATABASE__PORT in .env).\nPick another one if 5432 is taken on this machine.").
			Value(&port).
			Validate(suggested(&port, validatePort)))
		if err != nil {
			return err
		}
		o.DBPort, _ = strconv.Atoi(strings.TrimSpace(port))
		u.answered("Database port", strconv.Itoa(o.DBPort))
	}

	// 5. Authentication. Own accounts live in the database, so they are
	// offered only with one.
	if o.DB == dbNone && o.Auth == authSession {
		o.Auth = authNone
	}
	if o.Auth == "" {
		o.Auth = authNone
	}
	authOptions := []huh.Option[string]{
		huh.NewOption("None — every operation is public", authNone),
		huh.NewOption("Gateway headers — a gateway in front signs users in (X-User-ID, X-User-Roles)", authGateway),
	}
	description := "Who may call what: operations declare web.Public, web.SignedIn or web.Role.\nGateway headers: for a service behind a gateway that authenticates users."
	if o.DB != dbNone {
		authOptions = append(authOptions, huh.NewOption("Own accounts — e-mail and password, a session cookie", authSession))
		description += "\nOwn accounts: users of the application itself, kept in PostgreSQL."
	} else {
		description += "\nOwn accounts need a database: choose PostgreSQL above to have them."
	}
	err = ask(e, huh.NewSelect[string]().
		Title(title("Authentication", "")).
		Description(description).
		Filtering(false).
		Options(authOptions...).
		Value(&o.Auth))
	if err != nil {
		return err
	}
	u.answered("Authentication", authLabel(o.Auth))

	// 6. The frontend.
	err = ask(e, huh.NewSelect[string]().
		Title(title("Frontend", "")).
		Description("React, Vue, Svelte: a single-page application in frontend/, built with Vite\nand served by the Go binary. Astro: a static site with a page per route, in\nfrontend/, served the same way. Go templates: pages rendered by the\napplication itself, made interactive with htmx; no Node.js at all.").
		Filtering(false).
		Options(
			huh.NewOption("None — the API only", feNone),
			huh.NewOption("React", feReact),
			huh.NewOption("Vue", feVue),
			huh.NewOption("Svelte", feSvelte),
			huh.NewOption("Astro", feAstro),
			huh.NewOption("Go templates + htmx", feTemplates),
		).
		Value(&o.Frontend))
	if err != nil {
		return err
	}
	u.answered("Frontend", frontendLabel(o.Frontend))

	// 7. Its layout — only for a single-page application.
	if usesVite(o.Frontend) {
		err = ask(e, huh.NewSelect[bool]().
			Title(title("Frontend layout", "")).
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
		u.answered("Layout", layoutLabel(o.FSD))
	} else {
		// Only a single-page application has the choice.
		o.FSD = false
	}

	// 8. gRPC.
	err = ask(e, huh.NewSelect[bool]().
		Title(title("gRPC", "")).
		Description("A gRPC server next to the HTTP API, for calls from other services: typed\ncontracts in proto/, code generated with buf, the same errors and IDs as HTTP.").
		Filtering(false).
		Options(
			huh.NewOption("No — the HTTP API only", false),
			huh.NewOption("Yes — gRPC next to the HTTP API", true),
		).
		Value(&o.GRPC))
	if err != nil {
		return err
	}
	u.answered("gRPC", yesNo(o.GRPC))

	// 9. An example to start from.
	err = ask(e, huh.NewInput().
		Title(title("First module", o.FirstModule)).
		Description("A working example of a module — routes, handlers, a service, tests —\nin internal/<name>. Leave empty to start without one.").
		Value(&o.FirstModule).
		Validate(func(name string) error {
			if strings.TrimSpace(name) == "" {
				return nil
			}
			return validateModuleName(strings.TrimSpace(name))
		}))
	if err != nil {
		return err
	}
	o.FirstModule = strings.TrimSpace(o.FirstModule)
	u.answered("First module", o.FirstModule)

	// 10. The HTTP port.
	port := strconv.Itoa(o.Port)
	err = ask(e, huh.NewInput().
		Title(title("HTTP port", port)).
		Description("The port the API listens on in local development (WEB__PORT in .env).").
		Value(&port).
		Validate(suggested(&port, validatePort)))
	if err != nil {
		return err
	}
	o.Port, _ = strconv.Atoi(strings.TrimSpace(port))
	u.answered("HTTP port", strconv.Itoa(o.Port))

	// 11. Git.
	err = ask(e, huh.NewConfirm().
		Title(title("Initialize a git repository?", "")).
		Description("With a first commit of the generated project, when git knows your user.name and user.email.").
		Value(&o.Git))
	if err != nil {
		return err
	}
	u.answered("Git", yesNo(o.Git))
	return nil
}

// ask shows one question and waits for the answer. The question disappears
// when answered; the caller prints the answer in its place.
func ask(e env, field huh.Field) error {
	// Three options do not need a filter, and its key hint is noise.
	keys := huh.NewDefaultKeyMap()
	keys.Select.Filter.SetEnabled(false)

	err := huh.NewForm(huh.NewGroup(field)).
		WithInput(e.stdin).
		WithOutput(e.stdout).
		WithAccessible(e.accessible).
		WithTheme(theme()).
		WithKeyMap(keys).
		Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return errCancelled
	}
	return err
}

func databaseLabel(db string) string {
	switch db {
	case dbPgx:
		return "PostgreSQL with pgx — plain SQL, ready for sqlc"
	case dbGorm:
		return "PostgreSQL with GORM"
	}
	return "None — keep data in memory for now"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// databaseShort is the choice of storage in a few words, for the line an
// answer collapses into.
func databaseShort(db string) string {
	switch db {
	case dbPgx:
		return "PostgreSQL · pgx"
	case dbGorm:
		return "PostgreSQL · GORM"
	}
	return ""
}

// createProject writes the project described by o, reporting each step.
func createProject(ctx context.Context, e env, o newOptions, u *ui) error {
	o.Dir = strings.TrimSpace(o.Dir)
	o.Module = strings.TrimSpace(o.Module)
	o.FirstModule = strings.TrimSpace(o.FirstModule)

	if o.Dir == "" {
		return errors.New(`the project directory is required: gosei new <dir>`)
	}
	if err := validateDir(e, o.Dir); err != nil {
		return err
	}
	if err := validateModulePath(o.Module); err != nil {
		return err
	}
	if err := validatePort(strconv.Itoa(o.Port)); err != nil {
		return err
	}
	if err := validateDB(o.DB); err != nil {
		return err
	}
	if o.Auth == "" {
		o.Auth = authNone
	}
	if err := validateAuth(o.Auth, o.DB); err != nil {
		return err
	}
	if err := validateFrontend(o.Frontend); err != nil {
		return err
	}
	if err := validateFSD(o.Frontend, o.FSD); err != nil {
		return err
	}
	if o.DB != dbNone {
		if err := validatePort(strconv.Itoa(o.DBPort)); err != nil {
			return fmt.Errorf("--db-port: %w", err)
		}
	}
	if o.GRPC {
		if err := validatePort(strconv.Itoa(o.GRPCPort)); err != nil {
			return fmt.Errorf("--grpc-port: %w", err)
		}
		if o.GRPCPort == o.Port {
			return fmt.Errorf("--grpc-port: the HTTP API listens on %d already; the gRPC server needs a port of its own", o.Port)
		}
		// The first module serves gRPC, and its code is generated with buf.
		if o.FirstModule != "" && !e.has("buf") {
			return errBufMissing
		}
	}
	if o.FirstModule != "" {
		if err := validateModuleName(o.FirstModule); err != nil {
			return err
		}
		if isJSFrontend(o.Frontend) && !o.FSD && reservedAPIFiles[o.FirstModule] {
			return fmt.Errorf("a first module named %q would take the place of %s/%s/%s.ts of the frontend; choose another name", o.FirstModule, frontendDir, apiDirFlat, o.FirstModule)
		}
		// The entity slice of the module must not be named like the api
		// segment of the shared layer.
		if slice := kebab(entityName(o.FirstModule, "")); o.FSD && slice == "api" {
			return fmt.Errorf("a first module named %q would make an entity slice src/entities/%s, named like the segment src/shared/api of the frontend; choose another name", o.FirstModule, slice)
		}
	}

	target, err := filepath.Abs(resolve(e, o.Dir))
	if err != nil {
		return err
	}
	app := filepath.Base(target)
	if o.Module == "" {
		o.Module = app
	}

	// The tools that run below are noisy; their output is kept and shown
	// only if one of them fails.
	var toolOutput bytes.Buffer
	project := e
	project.dir = target
	project.stdout, project.stderr = &toolOutput, &toolOutput
	failed := func(err error) error {
		if out := strings.TrimSpace(toolOutput.String()); out != "" {
			return fmt.Errorf("%w\n\n%s", err, out)
		}
		return err
	}

	err = u.step("Writing the project", "Wrote the project", func() (string, error) {
		return writeProject(project, target, app, o)
	})
	if err != nil {
		return failed(err)
	}

	// A project of this name may have lived here before and left its
	// database in Docker. This one has a database of its own; the old one
	// is only worth deleting.
	if records, err := loadRegistry(e); err == nil {
		offerLeftovers(ctx, e, u, records, app, target, e.interactive && !o.Yes)
	}
	remember(e, target)

	if o.GRPC && o.FirstModule != "" {
		// The first module imports its generated code: the tools that
		// generate it are resolved first, then the code is generated, then
		// the dependencies are complete.
		err = u.step("Generating the gRPC code", "Generated the gRPC code · proto/"+o.FirstModule+"/v1", func() (string, error) {
			if err := prepareGRPCTools(ctx, project, o); err != nil {
				return "", err
			}
			return "", bufGenerate(ctx, project, "")
		})
		if err != nil {
			return failed(fmt.Errorf("%w\nthe project is written; fix the problem and run \"gosei gen proto\" and \"go mod tidy\" in %s", err, o.Dir))
		}
	}

	if o.NoTidy {
		u.skipped("Dependencies", "--no-tidy; run \"go mod tidy\" in the project")
	} else {
		err = u.step("Resolving dependencies", "Resolved dependencies", func() (string, error) {
			return "", resolveDependencies(ctx, project, o)
		})
		if err != nil {
			return failed(fmt.Errorf("%w\nthe project is written; fix the problem and run \"go mod tidy\" in %s", err, o.Dir))
		}
	}

	if isJSFrontend(o.Frontend) {
		frontend := project
		frontend.dir = filepath.Join(target, frontendDir)
		manager := packageManager(frontend.dir)
		switch {
		case o.NoInstall:
			u.skipped("Frontend dependencies", "--no-install; run \""+manager+" install\" in "+frontendDir+"/")
		case !e.has(manager):
			u.skipped("Frontend dependencies", manager+" is not installed; install Node.js, then run \""+manager+" install\" in "+frontendDir+"/")
		default:
			err = u.step("Installing frontend dependencies", "Installed frontend dependencies", func() (string, error) {
				return "", frontend.tool(ctx, manager, "install")
			})
			if err != nil {
				return failed(fmt.Errorf("%w\nthe project is written; fix the problem and run \"%s install\" in %s/%s", err, manager, o.Dir, frontendDir))
			}
		}
	}

	if o.Git {
		gitRepository(ctx, project, u)
	}

	var commands []string
	if o.Dir != "." {
		commands = append(commands, "cd "+o.Dir)
	}
	commands = append(commands, "gosei dev  # "+devSummary(o))

	facts := [][2]string{}
	if isJSFrontend(o.Frontend) {
		facts = append(facts, [2]string{"Frontend", devServerURL(o.Frontend) + "  (" + frontendSummary(o.Frontend, o.FSD) + ", in " + frontendDir + "/)"})
	}
	if o.Frontend == feTemplates {
		facts = append(facts, [2]string{"Site", fmt.Sprintf("http://127.0.0.1:%d  (Go templates + htmx, in internal/*/templates)", o.Port)})
	}
	facts = append(facts, authFacts(o.Auth)...)
	facts = append(facts, [][2]string{
		{"API", fmt.Sprintf("http://127.0.0.1:%d", o.Port)},
		{"API docs", fmt.Sprintf("http://127.0.0.1:%d/docs", o.Port)},
	}...)
	if o.GRPC {
		facts = append(facts, [2]string{"gRPC", fmt.Sprintf("127.0.0.1:%d  (contracts in proto/, gosei gen proto)", o.GRPCPort)})
		if o.Auth == authSession {
			// The session is a cookie, and gRPC calls carry none.
			facts = append(facts, [2]string{"gRPC sign-in", "own accounts sign in with a cookie, which gRPC calls do not carry: gRPC methods for signed-in callers need the gateway as well, or rpc.Public (docs/grpc.md)"})
		}
	}
	u.outro(app+" is ready", commands, append(facts, [][2]string{
		{"Add a module", "gosei gen module <name>"},
		{"For AI agents", "AGENTS.md"},
	}...))
	return nil
}

// writeProject renders the files of the project and returns how many there
// are.
func writeProject(project env, target, app string, o newOptions) (string, error) {
	data := templateData{
		App: app, Module: o.Module, Port: o.Port,
		DB: o.DB, DBPort: o.DBPort, DBName: databaseName(app), ComposeName: newComposeProject(app),
		Frontend: o.Frontend, FrontendName: frontendLabel(o.Frontend), FSD: o.FSD, FirstModule: o.FirstModule,
		Auth: o.Auth, GRPC: o.GRPC, GRPCPort: o.GRPCPort,
		ProjectMigrations: o.DB != dbNone,
		ModuleContracts:   true,
		Events:            true,
	}
	if err := render("templates/project", target, data); err != nil {
		return "", err
	}
	if isJSFrontend(o.Frontend) {
		// The start page of the frontend calls the API of the first module.
		if o.FirstModule != "" {
			data = data.withDemo(o.FirstModule, entityName(o.FirstModule, ""))
			data.DemoInMemory = o.DB == dbNone
		}
		if err := renderFrontend(target, data); err != nil {
			return "", err
		}
	}
	if o.GRPC {
		// buf.yaml and buf.gen.yaml: the contracts and their generation.
		if err := render("templates/grpc", target, data); err != nil {
			return "", err
		}
	}
	if o.Frontend == feTemplates {
		// The shell of the site: layout, start page, static files.
		if err := render("templates/site", target, data); err != nil {
			return "", err
		}
	}
	// The module file is written by hand: "go mod tidy" completes it.
	gomod := "module " + o.Module + "\n\ngo 1.27\n"
	if err := os.WriteFile(filepath.Join(target, "go.mod"), []byte(gomod), 0o644); err != nil {
		return "", err
	}
	// A working .env, so that the project runs right away.
	example, err := os.ReadFile(filepath.Join(target, ".env.example"))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(target, ".env"), example, 0o600); err != nil {
		return "", err
	}
	// Agents of different vendors look for their own file name; all of them
	// get the same instructions. Where symlinks are unavailable the project
	// simply has AGENTS.md alone.
	for _, alias := range []string{"CLAUDE.md", "GEMINI.md"} {
		_ = os.Symlink("AGENTS.md", filepath.Join(target, alias))
	}
	if o.FirstModule != "" {
		if _, err := generateModule(project, o.FirstModule, "", o.DB, o.GRPC); err != nil {
			return "", err
		}
	}

	files := 0
	_ = filepath.WalkDir(target, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files++
		}
		return nil
	})
	return fmt.Sprintf("%d files", files), nil
}

// frontendSummary names the frontend and, for one laid out by
// Feature-Sliced Design, its layout: "React" or "React, Feature-Sliced
// Design".
func frontendSummary(frontend string, fsd bool) string {
	if fsd {
		return frontendLabel(frontend) + ", " + layoutLabel(true)
	}
	return frontendLabel(frontend)
}

// resolveDependencies fills in go.mod and go.sum of the project.
func resolveDependencies(ctx context.Context, project env, o newOptions) error {
	if err := requireFramework(ctx, project, o); err != nil {
		return err
	}
	return goTool(ctx, project, "mod", "tidy")
}

// requireFramework points go.mod of the project at the framework: at the
// checkout of --local, or at the version of a released CLI; and, with
// gRPC, at the tools that generate the gRPC code.
func requireFramework(ctx context.Context, project env, o newOptions) error {
	if o.Local != "" {
		local, err := filepath.Abs(o.Local)
		if err != nil {
			return err
		}
		// Replacing a module the project does not use is harmless, so all
		// of them are pointed at the checkout.
		if err := goTool(ctx, project, "mod", "edit",
			"-replace="+corePath+"="+local,
			"-replace="+webPath+"="+filepath.Join(local, "web"),
			"-replace="+dataPath+"="+filepath.Join(local, "data"),
			"-replace="+gormPath+"="+filepath.Join(local, "data", "gormdb"),
			"-replace="+sessionPath+"="+filepath.Join(local, "auth", "session"),
			"-replace="+rpcPath+"="+filepath.Join(local, "rpc"),
		); err != nil {
			return err
		}
	} else if pins := frameworkPins(version(), o.DB, o.Auth, o.GRPC); len(pins) > 0 {
		// A released CLI creates projects on the framework version it was
		// built for, instead of whatever the module proxy calls latest.
		//
		// The modules are required by name. "go get" would take the same
		// arguments as package paths and guess the module, and right after
		// a release — before the proxy has fetched a nested module — it
		// guesses the parent and fails.
		args := []string{"mod", "edit"}
		for _, pin := range pins {
			args = append(args, "-require="+pin)
		}
		if err := goTool(ctx, project, args...); err != nil {
			return err
		}
	}
	if o.GRPC {
		return requireGRPCTools(ctx, project)
	}
	return nil
}

// devSummary says what "gosei dev" does for a project with these options.
func devSummary(o newOptions) string {
	parts := []string{}
	if o.DB != dbNone {
		parts = append(parts, "start PostgreSQL")
	}
	if o.Frontend == feTemplates {
		parts = append(parts, "run the site")
	} else {
		parts = append(parts, "run the API")
	}
	if isJSFrontend(o.Frontend) {
		parts = append(parts, "run the frontend")
	}
	return strings.Join(parts, ", ") + "; restart on changes"
}

// authFacts are the lines of the summary that say how users sign in.
func authFacts(auth string) [][2]string {
	switch auth {
	case authGateway:
		return [][2]string{{"Sign-in", "the gateway's headers X-User-ID and X-User-Roles, trusted from GATEWAY__TRUSTED_NETWORKS (.env)"}}
	case authSession:
		return [][2]string{
			{"Sign-in", "own accounts: POST /v1/auth/sign-in sets the session cookie"},
			{"First admin", "gosei users create you@example.com --role admin"},
		}
	}
	return nil
}

// databaseName makes a PostgreSQL-friendly name for the local database, its
// user and its password out of the application name: my-shop → my_shop.
func databaseName(app string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(app) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	name := strings.Trim(b.String(), "_")
	if name == "" || (name[0] >= '0' && name[0] <= '9') {
		name = "app_" + name
	}
	return strings.TrimRight(name, "_")
}

var releaseVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// frameworkPins lists the framework modules a project with the given
// storage, way of signing in, and with gRPC or without, uses, each at the
// version of the CLI: all gosei modules are
// released together under one version. A development build of the CLI has
// no release version and pins nothing.
func frameworkPins(cliVersion, db, auth string, withGRPC bool) []string {
	if !releaseVersion.MatchString(cliVersion) {
		return nil
	}
	modules := []string{corePath, webPath}
	switch db {
	case dbPgx:
		modules = append(modules, dataPath)
	case dbGorm:
		modules = append(modules, dataPath, gormPath)
	}
	if auth == authSession {
		modules = append(modules, sessionPath)
	}
	if withGRPC {
		modules = append(modules, rpcPath)
	}
	pins := make([]string, len(modules))
	for i, m := range modules {
		pins[i] = m + "@" + cliVersion
	}
	return pins
}

// gitRepository creates the repository of the project, with a first commit
// of what was generated: the working tree is clean and there is a base to
// diff against. The commit is made only with the identity the user has
// configured for git; without one, the repository is left without a commit
// and a note says how to make it — an identity is never invented. Creating
// a repository is a convenience: nothing here fails the command.
func gitRepository(ctx context.Context, project env, u *ui) {
	if reason := gitSkipReason(ctx, project); reason != "" {
		u.skipped("Git repository", reason)
		return
	}
	git := func(args ...string) (string, error) {
		var out, errs bytes.Buffer
		err := project.exec(ctx, command{dir: project.dir, name: "git", args: args, stdout: &out, stderr: &errs})
		if err != nil {
			if msg := strings.TrimSpace(errs.String()); msg != "" {
				err = fmt.Errorf("%w\n%s", err, msg)
			}
		}
		return strings.TrimSpace(out.String()), err
	}

	if err := u.step("Initializing a git repository", "Initialized a git repository", func() (string, error) {
		_, err := git("init", "--quiet")
		return "", err
	}); err != nil {
		u.note("\"git init\" failed: " + err.Error())
		return
	}

	// git would make up an identity from the name of the machine; the
	// commit is the user's, so it is made only under the user's own.
	name, _ := git("config", "--get", "user.name")
	email, _ := git("config", "--get", "user.email")
	if name == "" || email == "" {
		u.note("No first commit: git has no user.name and user.email configured.")
		u.note("Set them (git config --global user.name …, user.email …), then: git add -A && git commit -m \"Initial commit\"")
		return
	}
	if err := u.step("Committing the generated project", "Made the first commit", func() (string, error) {
		if _, err := git("add", "--all"); err != nil {
			return "", err
		}
		_, err := git("commit", "--quiet", "--message", "Initial commit")
		return "Initial commit", err
	}); err != nil {
		u.note("\"git commit\" failed; the repository has no commit yet: " + err.Error())
	}
}

// gitSkipReason tells why no repository should be created for the project,
// or "" when one should: it is skipped when git is missing or the project
// already lives inside a repository.
func gitSkipReason(ctx context.Context, project env) string {
	if !project.has("git") {
		return "git is not installed"
	}
	var out bytes.Buffer
	err := project.exec(ctx, command{dir: project.dir, name: "git", args: []string{"rev-parse", "--is-inside-work-tree"}, stdout: &out, stderr: io.Discard})
	if err == nil && strings.TrimSpace(out.String()) == "true" {
		return "the directory is already inside a repository"
	}
	return ""
}

// resolve makes a path given by the user relative to the working directory
// of e.
func resolve(e env, dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(e.dir, dir)
}

func validateDir(e env, dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return errors.New("enter a directory")
	}
	entries, err := os.ReadDir(resolve(e, dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s exists and is not empty", dir)
	}
	return nil
}

func validateModulePath(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil
	}
	if strings.ContainsAny(p, " \t\"'\\") || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
		return fmt.Errorf("%q is not a Go module path (want e.g. github.com/acme/shop)", p)
	}
	return nil
}

func validatePort(s string) error {
	port, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || port < 1 || port > 65535 {
		return errors.New("enter a port between 1 and 65535")
	}
	return nil
}
