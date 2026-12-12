// Command archtest prints the modules of a gosei project — their shape,
// what each depends on, the tables each owns — and checks the boundaries
// between them with package archtest.
//
// Run it in the project, with the version of gosei the project requires:
//
//	go run github.com/ifzenelse-team/gosei/archtest/cmd/archtest [-check] [-json] [dir]
//
// "gosei modules" is this command. Without -check it describes the
// project and says how many violations there are; with -check it lists
// them and exits with status 1 when there is any. -json prints the
// description (archtest.Project) as JSON instead.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ifzenelse-team/gosei/archtest"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("archtest", flag.ContinueOnError)
	flags.SetOutput(stderr)
	check := flags.Bool("check", false, "list the violations and exit with status 1 when there is any")
	asJSON := flags.Bool("json", false, "print the description as JSON")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	dir := "."
	if flags.NArg() > 1 {
		fmt.Fprintln(stderr, "archtest: at most one directory")
		return 2
	} else if flags.NArg() == 1 {
		dir = flags.Arg(0)
	}
	p, err := archtest.Describe(dir)
	if err != nil {
		fmt.Fprintln(stderr, "archtest:", err)
		return 2
	}
	switch {
	case *asJSON:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(p); err != nil {
			fmt.Fprintln(stderr, "archtest:", err)
			return 2
		}
	case *check:
		writeCheck(stdout, p)
	default:
		writeDescription(stdout, dir, p)
	}
	if *check && len(p.Violations) > 0 {
		return 1
	}
	return 0
}

// writeDescription prints the modules of the project in dir.
func writeDescription(w io.Writer, dir string, p *archtest.Project) {
	if len(p.Modules) == 0 {
		fmt.Fprintln(w, "No modules in internal/.")
	}
	for i, m := range p.Modules {
		if i > 0 {
			fmt.Fprintln(w)
		}
		// The contract is the root package; the generated modules keep it
		// in api.go, which is named only where it exists.
		shape := "contract in the root package, the rest closed in internal/"
		if _, err := os.Stat(filepath.Join(dir, "internal", m.Name, "api.go")); err == nil {
			shape = "contract in api.go, the rest closed in internal/"
		}
		switch m.Shape {
		case archtest.Single:
			shape = "one package, its contract in api.go"
		case archtest.Flat:
			shape = "flat: everything it exports is reachable"
		}
		fmt.Fprintf(w, "%s  (%s)\n", m.Name, shape)
		fmt.Fprintf(w, "  depends on  %s\n", list(m.DependsOn))
		fmt.Fprintf(w, "  tables      %s\n", list(m.Tables))
		if len(m.Publishes) > 0 {
			fmt.Fprintf(w, "  publishes   %s\n", publishes(p, m.Publishes))
		}
		if len(m.Subscribes)+len(m.External) > 0 {
			fmt.Fprintf(w, "  subscribes  %s\n", subscribes(p, m))
		}
		if len(m.Jobs) > 0 {
			fmt.Fprintf(w, "  jobs        %s\n", list(m.Jobs))
		}
	}
	var unowned []string
	for _, t := range p.Tables {
		if t.Owner == "" {
			unowned = append(unowned, t.Name)
		}
	}
	if len(unowned) > 0 {
		fmt.Fprintf(w, "\nTables of no module: %s\n", strings.Join(unowned, ", "))
	}
	if len(p.Packages) > 0 {
		fmt.Fprintf(w, "\nPackages of internal/ that are not modules (not checked): %s\n", strings.Join(p.Packages, ", "))
	}
	fmt.Fprintln(w)
	switch n := len(p.Violations); n {
	case 0:
		fmt.Fprintln(w, "No violations of the module boundaries.")
	case 1:
		fmt.Fprintln(w, `1 violation of the module boundaries: run "gosei modules --check" to list it.`)
	default:
		fmt.Fprintf(w, "%d violations of the module boundaries: run \"gosei modules --check\" to list them.\n", n)
	}
}

// writeCheck prints the violations and the notes.
func writeCheck(w io.Writer, p *archtest.Project) {
	for _, n := range p.Notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	if len(p.Notes) > 0 {
		fmt.Fprintln(w)
	}
	for _, v := range p.Violations {
		fmt.Fprintf(w, "%s [%s]\n", v, v.Rule)
	}
	switch n := len(p.Violations); n {
	case 0:
		fmt.Fprintln(w, "No violations of the module boundaries.")
	case 1:
		fmt.Fprintln(w, "\n1 violation of the module boundaries.")
	default:
		fmt.Fprintf(w, "\n%d violations of the module boundaries.\n", n)
	}
}

// publishes is each event with who receives it: the subscribing modules,
// the broker, or nobody.
func publishes(p *archtest.Project, names []string) string {
	var out []string
	for _, name := range names {
		for _, e := range p.Events {
			if e.Name != name {
				continue
			}
			to := slices.Clone(e.Subscribers)
			if e.Public {
				to = append(to, "the broker")
			}
			if len(to) == 0 {
				to = []string{"no subscriber"}
			}
			out = append(out, fmt.Sprintf("%s → %s", name, strings.Join(to, ", ")))
		}
	}
	return strings.Join(out, "; ")
}

// subscribes is each event a module handles with its publisher.
func subscribes(p *archtest.Project, m archtest.Module) string {
	var out []string
	for _, name := range m.Subscribes {
		for _, e := range p.Events {
			if e.Name == name {
				out = append(out, fmt.Sprintf("%s (from %s)", name, e.Publisher))
			}
		}
	}
	for _, name := range m.External {
		out = append(out, name+" (from another service)")
	}
	return strings.Join(out, "; ")
}

func list(items []string) string {
	if len(items) == 0 {
		return "—"
	}
	return strings.Join(items, ", ")
}
