package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// --- gosei pin ----------------------------------------------------------------

func newPinCommand(e env) *cobra.Command {
	return &cobra.Command{
		Use:   "pin <version|commit|branch>",
		Short: "Point every gosei module the project requires at one version or commit",
		Long: `Point every gosei module the project requires at one version or commit of
the framework, and tidy go.mod.

The reference is a release (v0.6.0), a commit of the repository
(3ab08bc) or a branch (main), which Go resolves to the pseudo-version of
its current commit. Every module of the framework the project requires
gets the version Go resolves for it: released together, they are moved
together. The replaces "gosei new --local" and "gosei add --local" wrote
— each module pointed at its directory in one checkout — are dropped, and
with them the placeholder versions (v0.0.0-00010101000000-000000000000)
only they resolved. The project then builds anywhere.

Nothing is changed until every module is resolved. A go.mod the command
did not write — a replace of a gosei module by another module or a
version, or by directories of different checkouts — is refused, not
guessed at; so is a reference that does not exist, and a module proxy
that cannot be reached.

It changes go.mod and go.sum only. At its end it prints the steps that are
left: build, "gosei docs", "gosei env --write", with a frontend its
dependencies and "gosei gen api", and the tests.`,
		Example: `  gosei pin v0.6.0     # a release
  gosei pin 3ab08bc    # a commit of main not released yet
  gosei pin main       # the current commit of main`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return pinFramework(cmd.Context(), e, newUI(e), args[0])
		},
	}
}

// goModule is what "go mod edit -json" says about go.mod: the parts the pin
// reads.
type goModule struct {
	Require []struct {
		Path    string
		Version string
	}
	Replace []struct {
		Old struct{ Path, Version string }
		New struct{ Path, Version string }
	}
}

// pseudoCommit finds the commit at the end of a pseudo-version.
var pseudoCommit = regexp.MustCompile(`[-.]\d{14}-([0-9a-f]{12})$`)

// isFrameworkModule reports whether a module path is a module of gosei.
func isFrameworkModule(p string) bool {
	return p == corePath || strings.HasPrefix(p, corePath+"/")
}

// pinFramework points the framework requirements of the project at e.dir
// at ref.
func pinFramework(ctx context.Context, e env, u *ui, ref string) error {
	if _, err := projectModulePath(e.dir); err != nil {
		return err
	}
	if strings.TrimSpace(ref) == "" || strings.ContainsAny(ref, " @") {
		return fmt.Errorf("%q is not a version, a commit or a branch", ref)
	}

	var out, errs bytes.Buffer
	if err := e.exec(ctx, command{dir: e.dir, name: "go", args: []string{"mod", "edit", "-json"}, stdout: &out, stderr: &errs}); err != nil {
		return fmt.Errorf("go.mod cannot be read: %w\n\n%s", err, strings.TrimSpace(errs.String()))
	}
	var mod goModule
	if err := json.Unmarshal(out.Bytes(), &mod); err != nil {
		return fmt.Errorf("go.mod cannot be read: %w", err)
	}

	var modules []string
	before := map[string]string{}
	for _, r := range mod.Require {
		if isFrameworkModule(r.Path) {
			modules = append(modules, r.Path)
			before[r.Path] = r.Version
		}
	}
	if len(modules) == 0 {
		return fmt.Errorf("go.mod requires no module of gosei (%s…): there is nothing to pin", corePath)
	}
	replaced, checkout, err := localReplaces(mod)
	if err != nil {
		return err
	}

	u.intro("pin " + ref)
	resolved := map[string]string{}
	err = u.step("Resolving "+ref, "Resolved "+ref, func() (string, error) {
		dir, err := os.MkdirTemp("", "gosei-pin-")
		if err != nil {
			return "", err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		// A branch moves: once it is resolved for one module, the others
		// are resolved at the commit it named then.
		at := ref
		for _, m := range modules {
			version, err := resolveModule(ctx, e, dir, m, at)
			if err != nil {
				return "", err
			}
			resolved[m] = version
			if match := pseudoCommit.FindStringSubmatch(version); match != nil {
				at = match[1]
			}
		}
		return fmt.Sprintf("%d modules", len(modules)), nil
	})
	if err != nil {
		var gone *moduleWithoutVersion
		if errors.As(err, &gone) && resolved[corePath] != "" {
			// gosei has the version and the module has not: it was dropped.
			return fmt.Errorf("gosei %s has no module %s: delete its imports, and its require in go.mod, first%s\n%w\ngo.mod is unchanged",
				ref, gone.module, listed(importsOf(e.dir, gone.module)), err)
		}
		return fmt.Errorf("%w\ngo.mod is unchanged", err)
	}
	for _, m := range modules {
		label := strings.TrimPrefix(strings.TrimPrefix(m, corePath), "/")
		if label == "" {
			label = path.Base(corePath)
		}
		u.fact(label, before[m]+" → "+resolved[m])
	}
	if len(replaced) > 0 {
		u.fact("Replaces", fmt.Sprintf("%d, of the checkout %s (--local) — dropped", len(replaced), checkout))
	}
	fmt.Fprintln(u.out)

	// go.mod and go.sum change together, or not at all.
	saved := map[string][]byte{}
	for _, name := range []string{"go.mod", "go.sum"} {
		if data, err := os.ReadFile(filepath.Join(e.dir, name)); err == nil {
			saved[name] = data
		}
	}
	restore := func() {
		for _, name := range []string{"go.mod", "go.sum"} {
			file := filepath.Join(e.dir, name)
			if data, ok := saved[name]; ok {
				_ = os.WriteFile(file, data, 0o644)
			} else {
				_ = os.Remove(file)
			}
		}
	}

	var output bytes.Buffer
	quiet := e
	quiet.stdout, quiet.stderr = &output, &output
	err = u.step("Pinning go.mod", "Pinned go.mod", func() (string, error) {
		args := []string{"mod", "edit"}
		for _, m := range replaced {
			args = append(args, "-dropreplace="+m)
		}
		for _, m := range modules {
			args = append(args, "-require="+m+"@"+resolved[m])
		}
		if err := goTool(ctx, quiet, args...); err != nil {
			return "", err
		}
		return "", goTool(ctx, quiet, "mod", "tidy")
	})
	if err != nil {
		restore()
		var where []string
		for _, p := range packagesNotFound(output.String()) {
			where = append(where, importsOf(e.dir, p)...)
		}
		if len(where) > 0 {
			err = fmt.Errorf("the project imports packages gosei %s does not have; delete these imports, with the code that uses them, and pin again "+
				"(the notes of the release, CHANGELOG.md, say what replaces a package):%s\n\n%w", ref, listed(where), err)
		}
		return fmt.Errorf("%w\n\n%s\ngo.mod and go.sum are as they were", err, strings.TrimSpace(output.String()))
	}
	earlier := noteEarlierLayout(u, e.dir)
	u.outro("The project requires gosei at "+ref, afterPin(e.dir, earlier), nil)
	return nil
}

// afterPin is what is left to do in the project at dir once go.mod is
// pinned: the code first, because the commands after it run the
// application, then the files gosei writes. gosei docs refuses a project of
// an earlier layout.
func afterPin(dir string, earlier bool) []string {
	next := []string{"go build ./...  # what does not compile is in the notes of the release, CHANGELOG.md"}
	if !earlier {
		next = append(next, "gosei docs  # the documents and the framework's files, as this version writes them")
	}
	if exists(filepath.Join(dir, ".env.example")) {
		next = append(next, "gosei env --write  # .env.example: the settings of this version and their descriptions")
	}
	if front := filepath.Join(dir, frontendDir); usesAPITypes(dir) && !earlier {
		next = append(next,
			"cd "+frontendDir+" && "+packageManager(front)+" install  # gosei gen api needs what it installs",
			"gosei gen api  # the types of the API; look at what changed")
	}
	return append(next, "go test ./...")
}

// localReplaces returns the modules of gosei that go.mod replaces with the
// directories of one checkout, as --local writes them — each module by its
// own directory in it. Any other replace of a gosei module is refused: the
// pin does not know what it is for. checkout is the directory of the
// checkout.
func localReplaces(mod goModule) (modules []string, checkout string, err error) {
	for _, r := range mod.Replace {
		if !isFrameworkModule(r.Old.Path) {
			continue
		}
		foreign := func(why string) error {
			to := r.New.Path
			if r.New.Version != "" {
				to += " " + r.New.Version
			}
			return fmt.Errorf("go.mod replaces %s with %s, %s; gosei pin changes only what --local writes. "+
				"Drop the replace (go mod edit -dropreplace=%s) or change it by hand, then run gosei pin again", r.Old.Path, to, why, r.Old.Path)
		}
		if r.New.Version != "" || r.Old.Version != "" {
			return nil, "", foreign("a version, not a checkout")
		}
		dir := filepath.ToSlash(filepath.Clean(r.New.Path))
		sub := strings.TrimPrefix(strings.TrimPrefix(r.Old.Path, corePath), "/")
		root := dir
		if sub != "" {
			var ok bool
			if root, ok = strings.CutSuffix(dir, "/"+sub); !ok {
				return nil, "", foreign("a directory that is not " + sub + "/ of a checkout of gosei")
			}
		}
		if checkout == "" {
			checkout = root
		} else if root != checkout {
			return nil, "", foreign("a directory of another checkout than " + checkout)
		}
		modules = append(modules, r.Old.Path)
	}
	return modules, checkout, nil
}

// resolveModule asks Go for the version of module m at ref, in dir, an
// empty directory outside any module and workspace: there the replaces and
// the placeholder versions of the project do not count.
func resolveModule(ctx context.Context, e env, dir, m, ref string) (string, error) {
	var out, errs bytes.Buffer
	err := e.exec(ctx, command{
		dir: dir, name: "go", args: []string{"list", "-m", "-json", m + "@" + ref},
		env:    []string{"GOWORK=off", "GOFLAGS="},
		stdout: &out, stderr: &errs,
	})
	if err != nil {
		said := strings.TrimSpace(errs.String())
		switch {
		case unreachable(said):
			return "", fmt.Errorf("the Go module proxy cannot be reached to resolve %s (offline?): %s", ref, said)
		case strings.Contains(said, "unknown revision"), strings.Contains(said, "no matching versions"),
			strings.Contains(said, "404 Not Found"), strings.Contains(said, "410 Gone"):
			return "", &moduleWithoutVersion{m, fmt.Sprintf("%s has no version %s: neither a release, a commit nor a branch of the repository has that name (go: %s)", m, ref, said)}
		}
		return "", fmt.Errorf("%s at %s cannot be resolved: %w\n%s", m, ref, err, said)
	}
	var info struct{ Version string }
	if err := json.Unmarshal(out.Bytes(), &info); err != nil || info.Version == "" {
		return "", fmt.Errorf("go list -m %s@%s said nothing of a version: %s", m, ref, strings.TrimSpace(out.String()))
	}
	return info.Version, nil
}

// moduleWithoutVersion is the error of a module that has no version of the
// name asked for.
type moduleWithoutVersion struct{ module, message string }

func (e *moduleWithoutVersion) Error() string { return e.message }

// notFound is a line of "go mod tidy" about a package of gosei no module
// has: "<package>: module … found (v0.9.0), but does not contain package …".
var notFound = regexp.MustCompile(`(?m)(` + regexp.QuoteMeta(corePath) + `/[\w./-]+): (?:module |cannot find |no required )`)

// packagesNotFound lists the packages of gosei that go, in the output of
// "go mod tidy", says it cannot find.
func packagesNotFound(said string) []string {
	var found []string
	for _, m := range notFound.FindAllStringSubmatch(said, -1) {
		if !slices.Contains(found, m[1]) {
			found = append(found, m[1])
		}
	}
	return found
}

// importsOf lists where the Go files of the project at dir import the
// package or one below it: "main_test.go:12 imports …".
func importsOf(dir, pkg string) []string {
	var found []string
	_ = filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if n := d.Name(); file != dir && (n == "node_modules" || n == "vendor" || n == "testdata" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		for _, imp := range parsed.Imports {
			p := strings.Trim(imp.Path.Value, "`\"")
			if p == pkg || strings.HasPrefix(p, pkg+"/") {
				rel, _ := filepath.Rel(dir, file)
				found = append(found, fmt.Sprintf("%s:%d imports %s", filepath.ToSlash(rel), fset.Position(imp.Pos()).Line, p))
			}
		}
		return nil
	})
	return found
}

// listed is lines under a sentence.
func listed(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return "\n  " + strings.Join(lines, "\n  ")
}

// unreachable reports whether the go command failed for want of the
// network rather than because of what it was asked.
func unreachable(said string) bool {
	// An answer of the proxy is "reading <url>: 404 Not Found"; a request
	// that got no answer is `Get "<url>": <why>`.
	for _, sign := range []string{`: Get "`, "dial tcp", "no such host", "connection refused", "network is unreachable",
		"i/o timeout", "TLS handshake timeout", "module lookup disabled by GOPROXY=off"} {
		if strings.Contains(said, sign) {
			return true
		}
	}
	return false
}
