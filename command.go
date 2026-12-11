package gosei

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
)

// HealthChecker is implemented by modules whose readiness depends on
// something external: a database, a broker. CheckHealth must respect ctx and
// return nil when the module can serve. The check is reported under the
// module name.
type HealthChecker interface {
	CheckHealth(ctx context.Context) error
}

// Command is a command-line command of the application binary, e.g.
// "openapi" to print the API specification.
type Command struct {
	Name    string
	Summary string
	// Run executes the command. Modules are initialized (Init has run) but
	// not started, so a command must not rely on resources acquired in Start.
	Run func(ctx context.Context, out io.Writer, args []string) error
}

// CommandProvider is implemented by modules that add commands.
type CommandProvider interface {
	Commands() []Command
}

// ServeCommand is the name of the built-in command that runs the application.
const ServeCommand = "serve"

func isServe(args []string) bool {
	return len(args) == 0 || args[0] == ServeCommand
}

// Execute runs the application the way the command line asks:
//
//	(no arguments), serve         run the application, like Run
//	help, -h, --help              list the commands
//	env [--write|--check [FILE]]  describe the configuration (with WithConfig)
//	<name> [args]                 run a command provided by a module
//
// Commands run after the Init phase and without the Start phase; with a
// configuration given by WithConfig, also when it only misses required
// variables, which serving does not allow (see WithConfig). While a
// command runs, the application log goes to the standard error, so that the
// standard output carries only the result of the command.
func (a *App) Execute(ctx context.Context, args []string) error {
	if isServe(args) {
		return a.Run(ctx)
	}
	// The standard output of a command is its result — an OpenAPI document,
	// a table — and is often piped. The log moves out of its way.
	if a.logOut != nil {
		a.logOut.set(a.stderr)
	}
	// env describes the configuration: it needs no module and works with
	// a configuration that does not load.
	if args[0] == EnvCommand && a.config != nil {
		return a.envCommand(args[1:])
	}
	if err := a.checkConfig(false); err != nil {
		return err
	}
	if _, err := a.initialize(false); err != nil {
		return err
	}

	commands := map[string]Command{}
	for _, p := range Find[CommandProvider](a) {
		for _, c := range p.Commands() {
			if c.Name == "" || c.Run == nil {
				return fmt.Errorf("gosei: module %q provides a command without a name or Run", p.(Module).Name())
			}
			if _, dup := commands[c.Name]; dup || c.Name == ServeCommand || c.Name == "help" || c.Name == EnvCommand && a.config != nil {
				return fmt.Errorf("gosei: command %q is provided twice", c.Name)
			}
			commands[c.Name] = c
		}
	}

	switch name := args[0]; name {
	case "help", "-h", "--help":
		a.usage(commands)
		return nil
	default:
		c, ok := commands[name]
		if !ok {
			a.usage(commands)
			return fmt.Errorf("unknown command %q", name)
		}
		ctx = context.WithValue(ctx, inputKey{}, &input{r: bufio.NewReader(a.stdin), interactive: a.interactive})
		return guard(func() error { return c.Run(ctx, a.stdout, args[1:]) })
	}
}

func (a *App) usage(commands map[string]Command) {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)

	fmt.Fprintf(a.stdout, "Usage: %s [command]\n\nCommands:\n", a.cfg.Name)
	w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "  %s\trun the application (default)\n", ServeCommand)
	if a.config != nil {
		fmt.Fprintf(w, "  %s\tlist the configuration variables; --write or --check %s, --check .env\n", EnvCommand, envExampleFile)
	}
	for _, name := range names {
		fmt.Fprintf(w, "  %s\t%s\n", name, commands[name].Summary)
	}
	fmt.Fprintf(w, "  help\tshow this list\n")
	_ = w.Flush()
}

// input is what a command reads answers from.
type input struct {
	r           *bufio.Reader
	interactive bool
}

type inputKey struct{}

// ErrNotConfirmed is returned by Confirm when nobody can answer: the input
// of the command is not a terminal (or WithStdin said it is not
// interactive).
var ErrNotConfirmed = errors.New("there is no terminal to ask on; pass --yes to confirm")

// Confirm asks question on out and reads the answer from the input of the
// command (os.Stdin, or WithStdin): true for "y" or "yes", false for
// anything else, the end of the input included. It is how a command that
// deletes asks, after it has said what it is about to delete. Without a
// terminal — or outside a command run by Execute — it does not ask and
// returns ErrNotConfirmed: such a command takes --yes instead.
func Confirm(ctx context.Context, out io.Writer, question string) (bool, error) {
	in, _ := ctx.Value(inputKey{}).(*input)
	if in == nil || !in.interactive {
		return false, ErrNotConfirmed
	}
	fmt.Fprintf(out, "%s [y/N] ", question)
	line, err := in.r.ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(out)
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// isTerminal reports whether f is a terminal (a character device).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
