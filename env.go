package gosei

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/ifzenelse-team/gosei/config"
)

// EnvCommand is the name of the built-in command that describes the
// configuration of the application (see WithConfig):
//
//	env               list the variables: name, type, default, required, secret, doc
//	env --write       write .env.example from them, keeping the values it holds
//	env --check       fail when .env.example is not what --write would write
//	env --check FILE  fail when FILE (.env) is not a configuration of the application
//
// .env.example is written wholly from the Config struct: the description
// of a variable is its doc tag (an application describes a variable of a
// framework section with the tag doc.KEY on the section field, see package
// config), and its value is the one the file held. --write and --check
// refuse a value the configuration refuses — one that does not parse, or
// that a Validate rejects —, naming the variable; a required variable left
// empty is not a problem there, it is filled in .env. --check names every
// difference in one run, each with its variable: a refused value, a
// variable missing or read by no field, a description or a default that
// changed, a line --write writes otherwise, a variable out of its place or
// written twice.
//
// --check FILE checks a local configuration — .env, as a person edited it
// — against the struct: a variable named SECTION__KEY that no field reads (a
// misspelt name, a setting that was renamed or removed), a required one that is not set, a value
// that is refused, and a variable .env.example sets that the file does not
// (.env starts as a copy of it: a value left out there is usually one
// forgotten). The process environment is not consulted.
const EnvCommand = "env"

// envExampleFile is the file the env command writes and checks, in the
// working directory: the configuration for local development, which .env
// starts as a copy of.
const envExampleFile = ".env.example"

// WithConfig gives the application its configuration and the error of
// loading it:
//
//	var cfg Config
//	err := config.Load(&cfg)
//	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
//
// cfg is a pointer to the struct config.Load filled. The application then
//
//   - refuses to serve while err is not nil, and prints it ("configuration:"
//     and every problem, each naming its variable);
//   - runs the commands of its modules (routes, openapi, migrate, …) when
//     the only problems are required variables that are not set: a command
//     that reads none of them works without them. They are named in a
//     warning; any other problem — a value that does not parse, a failed
//     Validate — refuses the commands too;
//   - has the built-in command env (EnvCommand), which describes the
//     variables and keeps .env.example in step with cfg.
func WithConfig(cfg any, err error) Option {
	return func(a *App) {
		a.config = cfg
		a.configErr = err
	}
}

// ConfigError is the error of an application refused because of its
// configuration (see WithConfig).
type ConfigError struct {
	Err error // the error of config.Load
}

func (e *ConfigError) Error() string { return "configuration:\n" + e.Err.Error() }

func (e *ConfigError) Unwrap() error { return e.Err }

// checkConfig returns the error that refuses what the application is
// asked to do because of its configuration: anything for serve, anything
// but missing variables for a command.
func (a *App) checkConfig(serve bool) error {
	if a.configErr == nil {
		return nil
	}
	missing := config.Missing(a.configErr)
	if serve || missing == nil {
		return &ConfigError{Err: a.configErr}
	}
	a.log.Warn("config.incomplete", "missing", missing,
		"detail", "the command runs without them; the application does not start until they are set")
	return nil
}

// envCommand runs the built-in command env.
func (a *App) envCommand(args []string) error {
	flags := flag.NewFlagSet(EnvCommand, flag.ContinueOnError)
	flags.SetOutput(a.stdout)
	write := flags.Bool("write", false, "write "+envExampleFile+" from the configuration, keeping the values it holds")
	check := flags.Bool("check", false, "fail when "+envExampleFile+" is not what --write would write, or when the file given (.env) is not a configuration of the application")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 1 || flags.NArg() == 1 && !*check || *write && *check {
		return errors.New("usage: env [--write | --check [FILE]]")
	}
	vars, err := config.Describe(a.config)
	if err != nil {
		return err
	}
	if !*write && !*check {
		return listVars(a.stdout, vars)
	}
	if file := flags.Arg(0); file != "" && filepath.Clean(file) != envExampleFile {
		return a.checkLocal(file, vars)
	}

	old, err := os.ReadFile(envExampleFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	values, err := config.ReadDotenv(old)
	if err != nil {
		return fmt.Errorf("%s:%w", envExampleFile, err)
	}
	fresh := envExample(vars, values)
	refused := a.refused(values, false)
	if *check {
		if old == nil {
			return fmt.Errorf("%s does not exist; write it with: gosei env --write", envExampleFile)
		}
		if bytes.Equal(old, fresh) && len(refused) == 0 {
			fmt.Fprintf(a.stdout, "%s is up to date: %d variables\n", envExampleFile, len(vars))
			return nil
		}
		return outOfDate(refused, old, fresh)
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s holds values the configuration refuses:\n  %s\nfix them in %s, then run: gosei env --write",
			envExampleFile, strings.Join(refused, "\n  "), envExampleFile)
	}
	if bytes.Equal(old, fresh) {
		fmt.Fprintf(a.stdout, "%s is up to date: %d variables\n", envExampleFile, len(vars))
		return nil
	}
	if err := os.WriteFile(envExampleFile, fresh, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "wrote %s: %d variables\n", envExampleFile, len(vars))
	return nil
}

// refused returns the problems config.Load finds in values, a
// configuration of the application, one per line: values that do not
// parse, what the Validate methods refuse and, with required, the required
// variables that are not set.
func (a *App) refused(values map[string]string, required bool) []string {
	fresh := reflect.New(reflect.TypeOf(a.config).Elem()).Interface()
	err := config.Load(fresh, config.WithFiles(), config.WithLookup(func(name string) (string, bool) {
		v, ok := values[name]
		return v, ok
	}))
	var problems []string
	var walk func(error)
	walk = func(err error) {
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range j.Unwrap() {
				walk(e)
			}
			return
		}
		var missing *config.RequiredError
		if err == nil || errors.As(err, &missing) && !required {
			return
		}
		problems = append(problems, err.Error())
	}
	walk(err)
	return problems
}

// checkLocal checks a local configuration file (see EnvCommand).
func (a *App) checkLocal(file string, vars []config.Var) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	values, err := config.ReadDotenv(data)
	if err != nil {
		return fmt.Errorf("%s:%w", file, err)
	}
	problems := a.refused(values, true)

	known, sections := map[string]bool{}, map[string]bool{}
	for _, v := range vars {
		known[v.Name] = true
		if s, _, ok := strings.Cut(v.Name, config.Separator); ok {
			sections[s] = true
		}
	}
	// A variable named like one of a section is meant for the application;
	// others (POSTGRES_PASSWORD) are of other tools.
	for _, name := range slices.Sorted(maps.Keys(values)) {
		s, _, ok := strings.Cut(name, config.Separator)
		switch {
		case !ok || s == "" || known[name]:
		case sections[s]:
			problems = append(problems, name+" is read by no field of the configuration; a misspelt name? `gosei env` lists them")
		default:
			problems = append(problems, name+" is read by no field of the configuration, which has no section "+s+"; a setting that was renamed or removed? `gosei env` lists them")
		}
	}

	if example, err := os.ReadFile(envExampleFile); err == nil {
		if want, err := config.ReadDotenv(example); err == nil {
			for _, v := range vars {
				value, set := want[v.Name]
				if _, have := values[v.Name]; set && value != "" && !have {
					problems = append(problems, fmt.Sprintf("%s is set in %s (%s) and not here", v.Name, envExampleFile, value))
				}
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s is not a configuration of the application:\n  %s", file, strings.Join(problems, "\n  "))
	}
	fmt.Fprintf(a.stdout, "%s is a configuration of the application: %d variables set\n", file, len(values))
	return nil
}

// outOfDate says every way .env.example (old) differs from what --write
// would write (fresh), each with its variable, after the values the
// configuration refuses.
func outOfDate(refused []string, old, fresh []byte) error {
	problems := append([]string{}, refused...)
	problems = append(problems, exampleDifferences(old, fresh)...)
	hint := "update it with: gosei env --write"
	if len(refused) > 0 {
		hint = "fix the values in " + envExampleFile + ", then run: gosei env --write"
	}
	return fmt.Errorf("%s is not what gosei env --write writes:\n  %s\n%s", envExampleFile, strings.Join(problems, "\n  "), hint)
}

// exampleEntry is a variable of a .env.example: the comment right above
// it, whether it is commented out, and the text of its value.
type exampleEntry struct {
	doc       string
	commented bool
	value     string
}

// exampleVariable is the line of a variable in a .env.example: set, or
// commented out ("# NAME=default").
var exampleVariable = regexp.MustCompile(`^(# )?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

// example is what a .env.example holds: its variables in their order, and
// those written twice.
type example struct {
	names   []string
	entries map[string]exampleEntry
	twice   []string
}

// readExample reads the text of a .env.example.
func readExample(text []byte) example {
	e := example{entries: map[string]exampleEntry{}}
	var doc []string
	for line := range strings.SplitSeq(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n") {
		m := exampleVariable.FindStringSubmatch(line)
		// A commented line is a variable only when it is named like one
		// of the configuration, upper case, so that a sentence of a
		// comment is not taken for one.
		if m != nil && (m[1] == "" || strings.ToUpper(m[2]) == m[2]) {
			if _, seen := e.entries[m[2]]; seen {
				e.twice = append(e.twice, m[2])
			} else {
				e.names = append(e.names, m[2])
			}
			e.entries[m[2]] = exampleEntry{doc: strings.Join(doc, "\n"), commented: m[1] != "", value: m[3]}
			doc = nil
			continue
		}
		if strings.HasPrefix(line, "#") {
			doc = append(doc, line)
			continue
		}
		doc = nil
	}
	return e
}

// exampleDifferences lists every way old differs from fresh, the text
// --write writes, each with its variable: a variable missing or read by no
// field, a description, a default or a line that changed, a variable out
// of its place. Lines of neither (the header, the blank lines between the
// sections) are named last, once.
func exampleDifferences(old, fresh []byte) []string {
	have, want := readExample(old), readExample(fresh)
	oldNames, oldEntries, freshNames, freshEntries := have.names, have.entries, want.names, want.entries
	var problems []string
	for _, name := range freshNames {
		want := freshEntries[name]
		have, ok := oldEntries[name]
		if !ok {
			problems = append(problems, name+" is missing")
			continue
		}
		switch {
		case have.doc != want.doc && want.doc == "":
			problems = append(problems, name+": it has no description now")
		case have.doc != want.doc:
			problems = append(problems, fmt.Sprintf("%s: the description changed to %q", name, strings.TrimPrefix(want.doc, "# ")))
		}
		switch {
		case have.commented && want.commented && have.value != want.value:
			problems = append(problems, fmt.Sprintf("%s: the default changed from %q to %q", name, have.value, want.value))
		case have.commented != want.commented || have.value != want.value:
			line := name + "=" + want.value
			if want.commented {
				line = "# " + line
			}
			problems = append(problems, fmt.Sprintf("%s: its line is %q", name, line))
		}
	}
	for _, name := range oldNames {
		if _, ok := freshEntries[name]; !ok {
			problems = append(problems, name+" is read by no field of the configuration")
		}
	}
	// The variables both have, in the order of old, as positions in fresh:
	// those outside a longest increasing run are out of their place.
	position := map[string]int{}
	for i, name := range freshNames {
		position[name] = i
	}
	var common []string
	for _, name := range oldNames {
		if _, ok := freshEntries[name]; ok {
			common = append(common, name)
		}
	}
	for _, name := range outOfOrder(common, position) {
		problems = append(problems, name+" is out of its place")
	}
	for _, name := range have.twice {
		problems = append(problems, name+" is written twice")
	}
	if len(problems) == 0 && !bytes.Equal(old, fresh) {
		// What is left are the lines of no variable: the header, the blank
		// lines, a comment of no variable.
		problems = append(problems, "the header, a comment of no variable or the blank lines between the sections differ")
	}
	return problems
}

// outOfOrder returns the names that are not part of a longest run of names
// whose positions increase: the fewest names that, moved, put all in order.
func outOfOrder(names []string, position map[string]int) []string {
	n := len(names)
	length, prev := make([]int, n), make([]int, n)
	best := -1
	for i := range names {
		length[i], prev[i] = 1, -1
		for j := range i {
			if position[names[j]] < position[names[i]] && length[j]+1 > length[i] {
				length[i], prev[i] = length[j]+1, j
			}
		}
		if best < 0 || length[i] > length[best] {
			best = i
		}
	}
	inRun := make([]bool, n)
	for i := best; i >= 0; i = prev[i] {
		inRun[i] = true
	}
	var out []string
	for i, name := range names {
		if !inRun[i] {
			out = append(out, name)
		}
	}
	return out
}

// listVars prints the variables as a table.
func listVars(w io.Writer, vars []config.Var) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "VARIABLE\tTYPE\tDEFAULT\t\tDESCRIPTION")
	for _, v := range vars {
		var flags []string
		if v.Required {
			flags = append(flags, "required")
		}
		if v.Secret {
			flags = append(flags, "secret")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", v.Name, v.Type, v.Default, strings.Join(flags, ","), describe(v))
	}
	return tw.Flush()
}

// envExample returns the text of .env.example for the variables: every
// variable under its description, the sections apart. A variable values
// holds keeps its value — the one for local development —; one it does
// not is commented out with its default, or left empty when it is
// required. What it returns depends on nothing else, so that a file it
// wrote is checked by comparing.
func envExample(vars []config.Var, values map[string]string) []byte {
	var b bytes.Buffer
	b.WriteString("# The configuration of the application for local development; .env starts\n")
	b.WriteString("# as a copy of it. Values in .env.local override .env, and the process\n")
	b.WriteString("# environment overrides both. Written by `gosei env --write` from the\n")
	b.WriteString("# Config struct: change a description or a default there, a value here.\n")
	section := ""
	for _, v := range vars {
		if s, _, _ := strings.Cut(v.Name, config.Separator); s != section {
			section = s
			b.WriteByte('\n')
		}
		var notes []string
		if d := describe(v); d != "" {
			notes = append(notes, d)
		}
		if v.Required {
			notes = append(notes, "required")
		}
		if v.Secret {
			notes = append(notes, "secret: never a real one here")
		}
		if len(notes) > 0 {
			b.WriteString("# " + strings.Join(notes, "; ") + "\n")
		}
		value, set := values[v.Name]
		switch {
		case set:
			b.WriteString(v.Name + "=" + quoteDotenv(value) + "\n")
		case v.Required:
			b.WriteString(v.Name + "=\n")
		default:
			b.WriteString("# " + v.Name + "=" + quoteDotenv(v.Default) + "\n")
		}
	}
	return b.Bytes()
}

// describe is the description of a variable: its doc and its example.
func describe(v config.Var) string {
	switch {
	case v.Example == "":
		return v.Doc
	case v.Doc == "":
		return "e.g. " + v.Example
	}
	return v.Doc + "; e.g. " + v.Example
}

// quoteDotenv writes a value so that config reads it back unchanged.
func quoteDotenv(v string) string {
	if v == "" || !strings.ContainsAny(v, " \t#'\"\\\n\r") {
		return v
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\r", `\r`)
	return `"` + r.Replace(v) + `"`
}
