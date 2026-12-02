package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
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
	Git         bool   // run "git init"

	Local  string // path to a gosei checkout to use instead of the published module
	NoTidy bool
	Yes    bool // take the defaults, ask nothing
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
  gosei init . --module example.com/acme/shop --first-module orders --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				o.Dir = args[0]
			}
			if e.interactive && !o.Yes {
				if err := wizard(&o, e); err != nil {
					return err
				}
			}
			return createProject(cmd.Context(), e, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.Module, "module", "", "Go module `path` (default: the directory name)")
	f.StringVar(&o.FirstModule, "first-module", "hello", "`name` of the example module; empty for none")
	f.IntVar(&o.Port, "port", 8080, "HTTP port for local development")
	f.StringVar(&o.DB, "db", dbNone, "database: none, pgx (PostgreSQL with plain SQL, sqlc-ready) or gorm (PostgreSQL with GORM)")
	f.IntVar(&o.DBPort, "db-port", 5432, "PostgreSQL port for local development")
	f.BoolVar(&o.Git, "git", true, "initialize a git repository")
	f.StringVar(&o.Local, "local", os.Getenv("GOSEI_LOCAL"), "use the gosei checkout in `dir` instead of the published module (default: $GOSEI_LOCAL)")
	f.BoolVar(&o.NoTidy, "no-tidy", false, `do not run "go mod tidy"`)
	f.BoolVarP(&o.Yes, "yes", "y", false, "ask nothing, use the flags and defaults")
	return cmd
}

// wizard reviews the options with the user, one step per screen.
func wizard(o *newOptions, e env) error {
	port := strconv.Itoa(o.Port)
	create := true

	// In the plain-prompt mode an empty line means "keep the suggestion",
	// but the form validates the line as typed. So an empty answer passes
	// whenever there is a suggestion to keep.
	suggested := func(value *string, validate func(string) error) func(string) error {
		return func(input string) error {
			if e.accessible && strings.TrimSpace(input) == "" && *value != "" {
				return nil
			}
			return validate(input)
		}
	}

	form := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("Project directory").
				Description("Where to create the project. It must not exist yet, or be empty.").
				Value(&o.Dir).
				Validate(suggested(&o.Dir, func(dir string) error { return validateDir(e, dir) })),
		),
		huh.NewGroup(
			huh.NewInput().
				Title("Go module path").
				Description("The import path of the project, e.g. github.com/acme/shop.\nLeave empty to use the directory name.").
				Value(&o.Module).
				Validate(validateModulePath),
		),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Database").
				Description("How the modules store their data. PostgreSQL comes with migrations,\ntransactions and a compose.yaml for local development.").
				Options(
					huh.NewOption("None — keep data in memory for now", dbNone),
					huh.NewOption("PostgreSQL with pgx — plain SQL, ready for sqlc", dbPgx),
					huh.NewOption("PostgreSQL with GORM", dbGorm),
				).
				Value(&o.DB),
		),
		huh.NewGroup(
			huh.NewInput().
				Title("First module").
				Description("A working example of a module: routes, handlers, a service and tests\nin internal/<name>. Leave empty to start without one.").
				Value(&o.FirstModule).
				Validate(func(name string) error {
					if name == "" {
						return nil
					}
					return validateModuleName(name)
				}),
		),
		huh.NewGroup(
			huh.NewInput().
				Title("HTTP port").
				Description("The port the API listens on in local development (WEB__PORT in .env).").
				Value(&port).
				Validate(suggested(&port, validatePort)),
		),
		huh.NewGroup(
			huh.NewConfirm().
				Title("Initialize a git repository?").
				Value(&o.Git),
		),
		huh.NewGroup(
			huh.NewConfirm().
				Title("Create the project?").
				Affirmative("Create").
				Negative("Cancel").
				Value(&create),
		),
	).
		WithInput(e.stdin).
		WithOutput(e.stdout).
		WithAccessible(e.accessible)

	if err := form.Run(); err != nil {
		if errors.Is(err, huh.ErrUserAborted) {
			return errors.New("cancelled")
		}
		return err
	}
	if !create {
		return errors.New("cancelled")
	}
	o.Port, _ = strconv.Atoi(strings.TrimSpace(port))
	return nil
}

// createProject writes the project described by o.
func createProject(ctx context.Context, e env, o newOptions) error {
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
	if o.DB != dbNone {
		if err := validatePort(strconv.Itoa(o.DBPort)); err != nil {
			return fmt.Errorf("--db-port: %w", err)
		}
	}
	if o.FirstModule != "" {
		if err := validateModuleName(o.FirstModule); err != nil {
			return err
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
	data := templateData{
		App: app, Module: o.Module, Port: o.Port,
		DB: o.DB, DBPort: o.DBPort, DBName: databaseName(app),
	}

	if err := render("templates/project", target, data); err != nil {
		return err
	}
	// The module file is written by hand: "go mod tidy" completes it.
	gomod := "module " + o.Module + "\n\ngo 1.27\n"
	if err := os.WriteFile(filepath.Join(target, "go.mod"), []byte(gomod), 0o644); err != nil {
		return err
	}
	// A working .env, so that the project runs right away.
	example, err := os.ReadFile(filepath.Join(target, ".env.example"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(target, ".env"), example, 0o600); err != nil {
		return err
	}

	// Agents of different vendors look for their own file name; all of them
	// get the same instructions. Where symlinks are unavailable the project
	// simply has AGENTS.md alone.
	for _, alias := range []string{"CLAUDE.md", "GEMINI.md"} {
		_ = os.Symlink("AGENTS.md", filepath.Join(target, alias))
	}

	project := e
	project.dir = target
	if o.FirstModule != "" {
		if err := generateModule(project, o.FirstModule, "", o.DB); err != nil {
			return err
		}
	}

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
		); err != nil {
			return err
		}
	}
	if !o.NoTidy {
		// A released CLI creates projects on the framework version it was
		// built for, instead of whatever the module proxy calls latest.
		if pins := frameworkPins(version(), o.DB); o.Local == "" && len(pins) > 0 {
			if err := goTool(ctx, project, append([]string{"get"}, pins...)...); err != nil {
				return fmt.Errorf("%w\nthe project is created; fix the problem and run \"go mod tidy\" in %s", err, o.Dir)
			}
		}
		if err := goTool(ctx, project, "mod", "tidy"); err != nil {
			return fmt.Errorf("%w\nthe project is created; fix the problem and run \"go mod tidy\" in %s", err, o.Dir)
		}
	}
	if o.Git {
		gitInit(ctx, project)
	}

	fmt.Fprintf(e.stdout, "\nCreated %s.\n\n", app)
	if o.Dir != "." {
		fmt.Fprintf(e.stdout, "  cd %s\n", o.Dir)
	}
	if o.DB != dbNone {
		fmt.Fprintln(e.stdout, "  docker compose up -d   # PostgreSQL for local development")
	}
	fmt.Fprintf(e.stdout, "  gosei dev\n\nThen open http://127.0.0.1:%d/docs\n", o.Port)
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
// storage uses, each at the version of the CLI: all gosei modules are
// released together under one version. A development build of the CLI has
// no release version and pins nothing.
func frameworkPins(cliVersion, db string) []string {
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
	pins := make([]string, len(modules))
	for i, m := range modules {
		pins[i] = m + "@" + cliVersion
	}
	return pins
}

// gitInit creates a repository for the project. It is a convenience: when
// git is missing, or the project already lives inside a repository, the
// step is skipped with a note rather than failing the command.
func gitInit(ctx context.Context, project env) {
	if _, err := exec.LookPath("git"); err != nil {
		fmt.Fprintln(project.stderr, "note: git is not installed; skipped \"git init\"")
		return
	}
	inside := exec.CommandContext(ctx, "git", "rev-parse", "--is-inside-work-tree")
	inside.Dir = project.dir
	if out, err := inside.Output(); err == nil && strings.TrimSpace(string(out)) == "true" {
		fmt.Fprintln(project.stderr, "note: the directory is inside a git repository; skipped \"git init\"")
		return
	}
	init := exec.CommandContext(ctx, "git", "init", "--quiet")
	init.Dir = project.dir
	init.Stderr = project.stderr
	if err := init.Run(); err != nil {
		fmt.Fprintf(project.stderr, "note: \"git init\" failed: %v\n", err)
	}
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
