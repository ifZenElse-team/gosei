// Command gosei is the command-line tool of the gosei framework.
//
//	gosei new [dir]            create a project, asking what to set up
//	gosei gen module <name>    add a module to the project
//	gosei gen migration <name> add the next SQL migration to migrations/
//	gosei add [frontend|db|auth|docker]
//	                           add to the project what it was created without
//	gosei modules [--check]    the modules, their dependencies and tables;
//	                           the check of the boundaries between them
//	gosei list                 the projects created on this machine
//	gosei remove <name>        delete a project and its development database
//	gosei pin <version|commit> point the gosei modules of the project at one version
//	gosei dev                  run the project and restart it on changes
//	gosei build                build the frontend and the binary
//	gosei db up | down | …     manage the database of the project
//	gosei version              the version of the command
//	gosei openapi | routes | env | migrate | events | jobs
//	                           run a command of the project binary
//
// Install it with:
//
//	go install github.com/ifzenelse-team/gosei/cmd/gosei@latest
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	e := env{
		dir:    ".",
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
		// Questions are asked only when a person is there to answer them.
		interactive: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		// Plain line-by-line prompts for screen readers and dumb terminals.
		accessible: os.Getenv("ACCESSIBLE") != "" || os.Getenv("TERM") == "dumb",
	}
	err := run(ctx, os.Args[1:], e)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gosei:", err)
		os.Exit(1)
	}
}

// env is what a command acts on; tests substitute it.
type env struct {
	dir         string // working directory
	stdin       io.Reader
	stdout      io.Writer
	stderr      io.Writer
	interactive bool
	accessible  bool

	// home is where the CLI keeps what it remembers between runs; empty
	// means the configuration directory of the user.
	home string

	// run and lookPath stand between the commands and the outside tools
	// (docker, npm); nil means the real ones.
	run      func(ctx context.Context, c command) error
	lookPath func(name string) (string, error)
	// listening tells whether something listens on a port of this machine;
	// nil means asking the machine.
	listening func(port int) bool
}

// command is one invocation of an outside tool.
type command struct {
	dir    string
	name   string
	args   []string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	env    []string // variables set on top of the environment, NAME=value
}

func (c command) String() string {
	return strings.Join(append([]string{c.name}, c.args...), " ")
}

// tool runs an outside tool in the working directory of e, with the output
// going where e sends it.
func (e env) tool(ctx context.Context, name string, args ...string) error {
	return e.exec(ctx, command{dir: e.dir, name: name, args: args, stdout: e.stdout, stderr: e.stderr})
}

func (e env) exec(ctx context.Context, c command) error {
	if e.run != nil {
		return e.run(ctx, c)
	}
	cmd := exec.CommandContext(ctx, c.name, c.args...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = c.dir, c.stdin, c.stdout, c.stderr
	if len(c.env) > 0 {
		cmd.Env = append(os.Environ(), c.env...)
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", c, err)
	}
	return nil
}

// has reports whether an outside tool is installed.
func (e env) has(name string) bool {
	lookPath := e.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	_, err := lookPath(name)
	return err == nil
}

func run(ctx context.Context, args []string, e env) error {
	root := newRoot(e)
	root.SetArgs(args)
	root.SetIn(e.stdin)
	root.SetOut(e.stdout)
	root.SetErr(e.stderr)
	return root.ExecuteContext(ctx)
}

func newRoot(e env) *cobra.Command {
	root := &cobra.Command{
		Use:     "gosei",
		Short:   "A full-stack Go framework for modular monoliths",
		Version: version(),
		// Errors are printed once, by main; usage is not repeated on every
		// failure.
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.AddCommand(
		newNewCommand(e),
		newGenCommand(e),
		newAddCommand(e),
		newModulesCommand(e),
		newDocsCommand(e),
		newListCommand(e),
		newRemoveCommand(e),
		newPinCommand(e),
		newDevCommand(e),
		newBuildCommand(e),
		&cobra.Command{Use: "version", Short: "Print the version of gosei, as --version does", Args: cobra.NoArgs,
			Run: func(*cobra.Command, []string) { fmt.Fprintln(e.stdout, "gosei version "+version()) }},
		newDBCommand(e),
		passThrough(e, "openapi", "Print the OpenAPI document of the project (-o file, -json)"),
		passThrough(e, "routes", "List the API operations and the plain routes (pages, downloads) of the project"),
		passThrough(e, "env", "List the configuration variables of the project; --write updates .env.example from them, --check fails when it is out of date, --check .env checks the local configuration"),
		passThrough(e, "migrate", "Apply or inspect database migrations (up, status, down [module], redo [module], accept <version>, reset)"),
		passThrough(e, "events", "Inspect the deliveries of events and retry the failed ones (status, retry [subscriber], discard <event ID|subscriber>)"),
		passThrough(e, "jobs", "Inspect the queue of jobs, retry failed jobs, cancel waiting ones, steer groups (status, retry [kind|id], cancel <id>|--group <group>, pause|resume --group <group>)"),
	)
	return root
}

// passThrough is a command of the application binary itself: "gosei routes"
// is "go run . routes" in the project directory.
func passThrough(e env, name, short string) *cobra.Command {
	return &cobra.Command{
		Use:                name,
		Short:              short,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := projectModulePath(e.dir); err != nil {
				return err
			}
			c := command{dir: e.dir, name: "go", args: append([]string{"run", ".", name}, args...), stdout: e.stdout, stderr: e.stderr}
			return e.exec(cmd.Context(), c)
		},
	}
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// goTool runs the go command in the working directory of e.
func goTool(ctx context.Context, e env, args ...string) error {
	return e.tool(ctx, "go", args...)
}
