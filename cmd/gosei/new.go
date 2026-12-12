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
// the wizard. The choices among them are described by newChoices.
type newOptions struct {
	Kind        string // what is built: app or service; empty means not chosen yet (app)
	Dir         string // project directory
	Module      string // Go module path; empty means the directory name
	FirstModule string // name of the first module; empty means none
	Resource    bool   // the first module is a resource (list, get, create, …) rather than bare
	Port        int    // HTTP port for local development
	DB          string // storage: none, pgx or gorm
	DBPort      int    // PostgreSQL port for local development
	// Auth is how users sign in: none, gateway or session; empty means not
	// chosen yet, and the kind decides.
	Auth     string
	Frontend string // frontend: none, react, vue, svelte, astro or templates
	FSD      bool   // lay a single-page frontend out by Feature-Sliced Design
	GRPC     bool   // serve gRPC next to the HTTP API
	GRPCPort int    // gRPC port for local development
	Broker   string // broker of events between services: none or nats
	Git      bool   // run "git init"

	Local     string // path to a gosei checkout to use instead of the published module
	NoTidy    bool
	NoInstall bool // do not install the dependencies of the frontend
	Yes       bool // take the defaults, ask nothing
	// Explicit refuses to default a stack choice: every one that applies
	// must be given as a flag.
	Explicit bool

	// given are the choices given as flags.
	given choiceSet
}

// choiceSet is a set of names of choices; a string, so that newOptions
// stays comparable.
type choiceSet string

func (o *newOptions) give(name string) {
	if !o.isGiven(name) {
		o.given += choiceSet(" " + name)
	}
}

func (o *newOptions) isGiven(name string) bool {
	return strings.Contains(string(o.given)+" ", " "+name+" ")
}

// kind is the kind of project, app until one is chosen.
func (o *newOptions) kind() string {
	if o.Kind == "" {
		return kindApp
	}
	return o.Kind
}

// defaultNewOptions are the options before any flag: the defaults that do
// not depend on the kind of project.
func defaultNewOptions() newOptions {
	return newOptions{
		Port: 8080, DB: dbNone, DBPort: 5432, Frontend: feNone,
		GRPCPort: defaultGRPCPort, Broker: brokerNone, Git: true,
	}
}

func newNewCommand(e env) *cobra.Command {
	o := defaultNewOptions()
	choices := newChoices()
	var listing, asJSON bool
	cmd := &cobra.Command{
		Use:     "new [dir]",
		Aliases: []string{"init"},
		Short:   "Create a project",
		Long: `Create a project.

The first choice is the kind of project: an application (--kind app) or a
microservice (--kind service). Both have the same structure, modules and
rules; the kind decides which questions follow and what they suggest.

In a terminal the command walks through the choices step by step; the flags
set the suggested answers. With --yes, or when the input is not a terminal,
nothing is asked: the flags and their defaults are used as they are, and the
stack choices that were left to a default are listed.

For AI agents: settle the stack with the person before creating anything.
"gosei new --choices --json" lists every choice; ask each one that applies,
then run gosei new with --explicit and a flag for every choice.`,
		Example: `  gosei new                      # ask everything
  gosei new shop                 # ask everything, suggest "shop"
  gosei new --choices            # list every choice, its values and default
  gosei new shop --yes           # ask nothing
  gosei new shop --db pgx --yes  # with PostgreSQL through pgx
  gosei new shop --db pgx --frontend react --yes
  gosei new shop --frontend vue --fsd --yes   # Feature-Sliced Design layout
  gosei new shop --db pgx --auth session --frontend react --yes   # own accounts
  gosei new shop --db pgx --grpc --yes        # gRPC next to the HTTP API
  gosei new orders --kind service --db pgx --auth gateway --grpc --broker nats --yes
  gosei init . --module example.com/acme/shop --first-module orders --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if asJSON && !listing {
				return errors.New("--json goes with --choices: gosei new --choices --json")
			}
			if listing {
				return printChoices(e.stdout, choices, asJSON)
			}
			if len(args) == 1 {
				o.Dir = args[0]
				o.give("dir")
			}
			u := newUI(e)
			if e.interactive && !o.Yes {
				if err := wizard(&o, e, u); err != nil {
					return err
				}
			} else {
				u.intro("new project")
				defaulted := settleDefaults(&o, choices)
				if len(defaulted) > 0 {
					if o.Explicit {
						return fmt.Errorf("--explicit: these choices were not given and would take their defaults: %s; pass each as a flag (gosei new --choices lists them)", strings.Join(defaulted, ", "))
					}
					u.note("Defaulted, not given as flags: " + strings.Join(defaulted, ", ") + ".")
					u.note("Every choice: gosei new --choices. Give each as a flag, or --explicit to refuse defaults.")
					fmt.Fprintln(u.out)
				}
			}
			return createProject(cmd.Context(), e, o, u)
		},
	}
	f := cmd.Flags()
	registerChoiceFlags(f, &o, choices)
	f.BoolVar(&listing, "choices", false, "list every choice of the wizard, in order — its flag, values, default and when it is asked — and create nothing")
	f.BoolVar(&asJSON, "json", false, "with --choices: the listing as JSON")
	f.BoolVar(&o.Explicit, "explicit", false, "refuse to default a stack choice: every one that applies (gosei new --choices) must be given as a flag")
	f.BoolVar(&o.NoInstall, "no-install", false, "do not install the dependencies of the frontend")
	f.StringVar(&o.Local, "local", os.Getenv("GOSEI_LOCAL"), "use the gosei checkout in `dir` instead of the published module (default: $GOSEI_LOCAL)")
	f.BoolVar(&o.NoTidy, "no-tidy", false, `do not run "go mod tidy"`)
	f.BoolVarP(&o.Yes, "yes", "y", false, "ask nothing, use the flags and defaults")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		// --ci and --deploy were flags of v0.6.0.
		if msg := err.Error(); msg == "unknown flag: --ci" || msg == "unknown flag: --deploy" {
			return fmt.Errorf("%w: %s", err, noPipelines)
		}
		return err
	})
	return cmd
}

// settleDefaults fills in the choices that depend on the kind of project
// and were not given, and returns the stack choices that apply to the
// project and were left to their defaults, as the flags that would give
// them ("--kind app") — what a non-interactive run reports, and --explicit
// refuses.
func settleDefaults(o *newOptions, choices []*choice) []string {
	var defaulted []string
	for _, c := range choices {
		if c.unset(o) {
			_ = c.set(o, c.def(o))
		}
		if c.Stack && !o.isGiven(c.Name) && c.asked(o) {
			defaulted = append(defaulted, c.flagWith(c.get(o)))
		}
	}
	return defaulted
}

// flagWith is the flag of the choice with a value, as it is typed:
// "--db pgx", "--grpc=false".
func (c *choice) flagWith(value string) string {
	if (choiceFlag{c: c}).Type() == "bool" {
		return "--" + c.Flag + "=" + value
	}
	return "--" + c.Flag + " " + value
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

// askOptions asks every question that applies once, in the order of the
// choices. A stack choice the kind of project does not ask keeps a value
// given as a flag; one the earlier answers rule out falls back to its
// default.
func askOptions(o *newOptions, e env, u *ui) error {
	choices := newChoices()
	// The number of questions depends on the answers: a database brings its
	// port along, the kind of project the frontend or the broker.
	step := 0
	title := func(text, suggestion string) string {
		step++
		total := 0
		for _, c := range choices {
			if c.asked(o) {
				total++
			}
		}
		// The plain prompts show nothing but the title, so the suggestion
		// an empty answer keeps has to be part of it.
		if e.accessible && suggestion != "" {
			text += " [" + suggestion + "]"
		}
		return fmt.Sprintf("%s  (%d/%d)", text, step, total)
	}

	for _, c := range choices {
		if !c.asked(o) {
			// A setting (a port) not asked is unused and stays as it is.
			ruledOut := c.when != nil && !c.when(o)
			if c.Stack && (ruledOut || !o.isGiven(c.Name)) {
				_ = c.set(o, c.def(o))
			}
			continue
		}
		if err := askChoice(c, o, e, title); err != nil {
			return err
		}
		u.answered(c.Label, c.display(o))
	}
	return nil
}

// askChoice asks one question; the current value is the suggestion, or the
// default when there is none yet.
func askChoice(c *choice, o *newOptions, e env, title func(text, suggestion string) string) error {
	if c.Name == "module" && strings.TrimSpace(o.Module) == "" {
		// The module path is suggested from the directory.
		o.Module = filepath.Base(resolve(e, o.Dir))
		if abs, err := filepath.Abs(resolve(e, o.Dir)); err == nil {
			o.Module = filepath.Base(abs)
		}
	}
	value := c.get(o)
	if c.unset(o) {
		value = c.def(o)
	}

	switch c.Type {
	case answerSelect:
		offered := c.offered(o)
		options := make([]huh.Option[string], len(offered))
		found := false
		for i, v := range offered {
			options[i] = huh.NewOption(v.Label, v.Value)
			found = found || v.Value == value
		}
		// An answer of a previous round the answers since rule out.
		if !found {
			value = c.def(o)
		}
		// The plain prompts show no selected option: the title names the
		// one an empty answer keeps, as the option starts.
		suggestion := ""
		for _, v := range offered {
			if v.Value == value {
				suggestion, _, _ = strings.Cut(v.Label, " — ")
			}
		}
		err := ask(e, huh.NewSelect[string]().
			Title(title(c.Title, suggestion)).
			Description(c.Description(o)).
			Filtering(false).
			Options(options...).
			Value(&value))
		if err != nil {
			return err
		}
	case answerConfirm:
		yes := value == "true"
		err := ask(e, huh.NewConfirm().
			Title(title(c.Title, "")).
			Description(c.Description(o)).
			Value(&yes))
		if err != nil {
			return err
		}
		value = boolString(yes)
	default:
		// In the plain-prompt mode an empty line means "keep the
		// suggestion", but the answer is validated as typed. So an empty
		// answer passes whenever there is a suggestion to keep — except
		// for the first module, where empty means none.
		suggestion := value
		keepsSuggestion := c.Name != "first-module"
		input := huh.NewInput().
			Title(title(c.Title, suggestion)).
			Description(c.Description(o)).
			Value(&value).
			Validate(func(in string) error {
				if keepsSuggestion && e.accessible && strings.TrimSpace(in) == "" && value != "" {
					return nil
				}
				if c.validate == nil {
					return nil
				}
				return c.validate(e, in)
			})
		if c.Name == "dir" {
			input = input.Placeholder("shop")
		}
		if err := ask(e, input); err != nil {
			return err
		}
	}
	return c.set(o, strings.TrimSpace(value))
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

// resourceLabel is what the first module starts as, in a word or two.
func resourceLabel(resource bool) string {
	if resource {
		return "a resource"
	}
	return "bare"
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
	// What was not chosen takes the default of the kind of project.
	settleDefaults(&o, newChoices())
	if err := validateKind(o.Kind); err != nil {
		return err
	}
	if err := validateDB(o.DB); err != nil {
		return err
	}
	if err := validateAuth(o.Auth, o.DB); err != nil {
		return err
	}
	if err := validateBroker(o.Broker, o.DB); err != nil {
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
		// A first resource serves gRPC, and its code is generated with buf.
		if o.FirstModule != "" && o.Resource && !e.has("buf") {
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

	if o.GRPC && o.FirstModule != "" && o.Resource {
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

	facts := [][2]string{{"Kind", kindLabel(o.Kind) + "  (the stack is recorded in AGENTS.md and README.md)"}}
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
	if o.Broker == brokerNATS {
		facts = append(facts, [2]string{"Broker", "NATS JetStream at BROKER__NATS__URLS (.env); list the public events in main.go (outbox.WithBroker)"})
	}
	u.outro(app+" is ready", commands, append(facts, [][2]string{
		{"Image", "gosei build --image  (Dockerfile)"},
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
		Frontend: o.Frontend, FrontendName: frontendLabel(o.Frontend), FSD: o.FSD, FirstModule: firstResource(o),
		Auth: o.Auth, GRPC: o.GRPC, GRPCPort: o.GRPCPort,
		Kind: o.Kind, Broker: o.Broker,
		ProjectMigrations: o.DB != dbNone,
		ModuleContracts:   true,
		RootTemplates:     true,
		// Every project gets the Dockerfile.
		Docker:    true,
		Assembled: true,
		GoVersion: defaultGoVersion, ProjectDir: target,
	}
	if err := render("templates/project", target, data); err != nil {
		return "", err
	}
	// What only one kind of project gets lives in templates/kind/<kind>;
	// there is no such file yet, for either kind.
	if dir := kindTemplates(o.Kind); dir != "" {
		if err := render(dir, target, data); err != nil {
			return "", err
		}
	}
	if isJSFrontend(o.Frontend) {
		// A first resource has its API in the frontend, and its page.
		if data.FirstModule != "" {
			data = data.withDemo(o.FirstModule, entityName(o.FirstModule, ""))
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
	// Shipping: the image. The Dockerfile reads .env.example, written
	// above.
	if err := renderShip(target, data); err != nil {
		return "", err
	}
	// The module file is written by hand: "go mod tidy" completes it.
	gomod := "module " + o.Module + "\n\ngo " + defaultGoVersion + "\n\ntoolchain " + goToolchain + "\n"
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
	switch {
	case o.FirstModule != "" && o.Resource:
		if _, err := generateModule(project, o.FirstModule, "", o.DB, o.GRPC, false); err != nil {
			return "", err
		}
	case o.FirstModule != "":
		if err := generateBareModule(project, o.FirstModule); err != nil {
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

// firstResource is the first module when it is a resource — the one the
// frontend shows — or "".
func firstResource(o newOptions) string {
	if o.Resource {
		return o.FirstModule
	}
	return ""
}

// kindTemplates is the directory of templates only the given kind of
// project gets, or "" when there is none.
func kindTemplates(kind string) string {
	dir := "templates/kind/" + kind
	if _, err := fs.Stat(templates, dir); err != nil {
		return ""
	}
	return dir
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
		// Exactly the modules the project uses are pointed at the
		// checkout; what "gosei add" brings later is pointed there then.
		// Go requires a module replaced by a directory at a version:
		// "go mod tidy" writes v0.0.0-00010101000000-000000000000 for one
		// that has none released, which only the replace resolves.
		args := []string{"mod", "edit"}
		for _, m := range frameworkModules(o.DB, o.Auth, o.GRPC, o.Broker) {
			args = append(args, "-replace="+m+"="+filepath.Join(local, filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(m, corePath), "/"))))
		}
		if err := goTool(ctx, project, args...); err != nil {
			return err
		}
	} else if pins := frameworkPins(version(), o.DB, o.Auth, o.GRPC, o.Broker); len(pins) > 0 {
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
// storage, way of signing in, gRPC or not, and broker uses, each at the
// version of the CLI: all gosei modules are
// released together under one version. A development build of the CLI has
// no release version and pins nothing.
func frameworkPins(cliVersion, db, auth string, withGRPC bool, broker string) []string {
	if !releaseVersion.MatchString(cliVersion) {
		return nil
	}
	modules := frameworkModules(db, auth, withGRPC, broker)
	pins := make([]string, len(modules))
	for i, m := range modules {
		pins[i] = m + "@" + cliVersion
	}
	return pins
}

// frameworkModules lists the framework modules a project with the given
// storage, way of signing in, gRPC or not, and broker uses.
func frameworkModules(db, auth string, withGRPC bool, broker string) []string {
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
	if broker == brokerNATS {
		modules = append(modules, natsPath)
	}
	return modules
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
