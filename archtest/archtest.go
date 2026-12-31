// Package archtest checks the boundaries between the modules of a gosei
// application: which module owns which table, which module may refer to
// which through a foreign key, and that modules use each other only through
// their contracts.
//
// A project runs the check as a test, at its root:
//
//	func TestArchitecture(t *testing.T) {
//		archtest.Verify(t, ".")
//	}
//
// Describe returns the same analysis as data: the modules, their shapes and
// dependencies, the tables and who owns them, the violations.
//
// # What a module is
//
// A module is a directory internal/<name> whose package declares a method
// Name — the gosei.Module. Its shape is "single" when it has an api.go,
// its contract: what gosei generates. A module without api.go is "flat":
// it has no contract, and everything it exports is reachable.
//
// # The rules
//
//   - A module is one package: Go code below internal/<name>/internal/ is a
//     violation (rule closed-part), reported once per package. It is where
//     gosei kept the logic of a module up to v0.8.0
//     (internal/<name>/internal/core); left there, the schemas of the API
//     are named after that package and an event declared through an alias
//     is not seen. A package elsewhere below the module (internal/<name>/pdf)
//     is not reported: the rule on imports keeps other modules out of it.
//   - The name of a module — its directory — is lower-case letters and
//     digits, starting with a letter: a Go package name without
//     underscores, which is also the path of its API (/v1/<name>) and the
//     prefix of its tables. An underscore would make the owner of a table
//     ambiguous: order_lines would be the table of a module order_lines
//     and a table of a module order alike.
//   - A module depends on another when one of its packages (tests left
//     out) imports the other's root package. Those imports are the whole
//     dependency graph.
//   - A module imports nothing of another module but its root package.
//     Imports of a flat module are reported as
//     notes: it has no contract to protect.
//   - A module renders only its own pages — those of its directory of
//     templates, templates/<module>/ — and those of the shell: a string
//     constant that names a page of another module's directory
//     ("orders/index", "orders/index#list") handed to a function or method
//     named Render or Fragment is a violation (rule foreign-template). A
//     name built at run time or held in a variable is not seen.
//   - Outside the directory of a module with an api.go, only what its
//     api.go declares may be used — and, to assemble it, what its module.go
//     declares (New, Module): a type, function, variable or constant of its
//     root package, a method or a field of one of its types, reached by
//     name, through an embedded field, or as the method that satisfies an
//     interface a value of the module is converted to. Other modules, their
//     tests, main.go and every other package of the project are held to it
//     (rule contract); the module's own tests are not. The code is read
//     with go/types, its dependencies through the go command ("go list
//     -export"), so names are followed as the compiler resolves them.
//   - A table belongs to the module it is named after: orders, or
//     orders_<anything> — the part of its name before the first
//     underscore. (A module whose name breaks the rule above owns the
//     tables it is the longest fitting name of, so that they are not
//     reported a second time.) A table created by migrations a module carries itself
//     (internal/<name>/migrations, data.Migrator) belongs to that module.
//     A table that belongs to no module is a violation.
//   - A foreign key from a table of module A to a table of module B is
//     allowed only when A depends on B, and only with ON DELETE and ON
//     UPDATE RESTRICT or NO ACTION (the default). Foreign keys inside a
//     module are not restricted.
//   - The Go code of a module (tests left out) and the .sql files of its
//     queries do not name a table of another module after FROM, JOIN, INTO
//     or UPDATE.
//   - The tables of the framework (gosei_*, created by the framework's own
//     migrations, not the project's) belong to no module of the project and
//     are not reported. A foreign key to one, and a query naming one, is a
//     violation: they change with the version of the framework and are read
//     through its Go API.
//
// # What it reads
//
// The migrations are the .sql files of migrations/ at the root of the
// project and of internal/<name>/migrations/, in the order goose applies
// them; only their "up" part counts. The check follows CREATE TABLE (with
// REFERENCES on columns and FOREIGN KEY constraints), ALTER TABLE … ADD /
// DROP CONSTRAINT / DROP COLUMN / RENAME, and DROP TABLE, and judges the
// schema the migrations leave behind. A statement it cannot follow — a
// function body or DO block that changes tables, SELECT … INTO, a table in
// another schema — is reported as a violation that says the check cannot
// tell, rather than passed over.
//
// A query is recognised in a string constant of the Go code (or a
// concatenation of constants) that starts like SQL — SELECT, INSERT,
// UPDATE, DELETE, WITH, MERGE, or a JOIN clause — and in the statements of
// .sql files outside migrations/, such as the queries of sqlc. Strings
// handed to errors.New, fmt.Errorf, logging and printing functions are not
// queries, and neither are SQL comments and string constants inside a
// query. A method TableName returning a constant names the table of a GORM
// model. Queries built at run time are not seen.
//
// # Events and jobs
//
// Describe also lists who publishes, subscribes to and executes what
// (Event, Module.Publishes, Subscribes, Jobs), read from the
// sources by the conventions of docs/events.md: an event — a type with a
// method EventName returning a constant — declared in the api.go of
// a module, or in the root package of a flat one, is published by that
// module; a module with a method Subscribe
// subscribes to the events its functions take the way a handler does,
// func(ctx, E) error; a job kind (JobName) is executed by the module that
// declares it. None of it is a violation: an event published with no
// subscriber is a note, because the outbox stores nothing for it.
//
// # Escape hatch
//
// A comment "archtest:allow <reason>" — "// archtest:allow …" in Go,
// "-- archtest:allow …" in SQL — on the line of a finding, or in the
// comment lines right above it, accepts that finding. For a statement of a
// migration the line is the one it starts on (the statement the check
// cannot tell about) or the line of REFERENCES (a foreign key). The reason
// is required: a directive without one is itself a violation.
package archtest

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Shape is how a module is laid out.
type Shape string

const (
	// Single is a module of one package with its contract in api.go:
	// outside the module, only what api.go declares (and module.go, for
	// the assembly) may be used, which the check enforces (rule contract).
	// It is what gosei generates.
	Single Shape = "single"
	// Flat is a module of one package without api.go: it has no contract,
	// and everything it exports is reachable by other modules.
	Flat Shape = "flat"
)

// Rule names a rule of the check.
type Rule string

// The rules a violation can break.
const (
	RuleModuleName          Rule = "module-name"
	RuleTableOwner          Rule = "table-owner"
	RuleForeignKeyDirection Rule = "foreign-key-direction"
	RuleForeignKeyAction    Rule = "foreign-key-action"
	RuleImport              Rule = "import"
	RuleForeignTable        Rule = "foreign-table"
	RuleCannotTell          Rule = "cannot-tell"
	RuleDirective           Rule = "directive"
	RuleFrameworkTable      Rule = "framework-table"
	// RuleMigrationOrder: a foreign key of a migration refers to a table a
	// later migration creates, so the migration fails on an empty database.
	RuleMigrationOrder Rule = "migration-order"
	// RuleRegistrationOrder: main.go registers a module before a module it
	// depends on, which then starts after it.
	RuleRegistrationOrder Rule = "registration-order"
	// RuleContract: code outside a module uses a name of its root package
	// that neither its api.go nor its module.go declares.
	RuleContract Rule = "contract"
	// RuleForeignTemplate: a module renders a page of another module's
	// directory of templates (templates/<module>/).
	RuleForeignTemplate Rule = "foreign-template"
	// RuleClosedPart: a module has a Go package below its own internal/,
	// the closed part modules had up to gosei v0.8.0.
	RuleClosedPart Rule = "closed-part"
)

// Project is the analysis of one project.
type Project struct {
	Dir        string      `json:"dir"`    // absolute path of the project
	Module     string      `json:"module"` // its Go module path
	Modules    []Module    `json:"modules"`
	Tables     []Table     `json:"tables"`
	Violations []Violation `json:"violations"`
	Notes      []Note      `json:"notes"`
	Events     []Event     `json:"events"` // the events the modules declare in their contracts, by name
	// Packages are the directories of internal/ with Go code that are not
	// modules (no Name method), sorted: internal/access, internal/frontend,
	// a project's helpers. The check does not look into them.
	Packages []string `json:"packages"`
}

// Module is one module of the project.
type Module struct {
	Name      string   `json:"name"`      // the directory in internal/
	Path      string   `json:"path"`      // the import path of its root package
	Shape     Shape    `json:"shape"`     // single or flat
	DependsOn []string `json:"dependsOn"` // modules whose root package it imports, sorted
	Tables    []string `json:"tables"`    // the tables it owns, sorted

	Publishes  []string `json:"publishes"`  // the events declared in its contract, sorted
	Subscribes []string `json:"subscribes"` // the events of other modules it handles, sorted
	Jobs       []string `json:"jobs"`       // the kinds of the jobs it declares, and so executes, sorted

	// Closed are the packages below its own internal/ — the closed part of
	// an earlier layout (RuleClosedPart) —, relative to the project, sorted.
	Closed []string `json:"closed,omitempty"`
}

// Table is a table the migrations of the project leave behind.
type Table struct {
	Name  string `json:"name"`
	Owner string `json:"owner"` // the module that owns it; "" for none
	File  string `json:"file"`  // the migration that created it, relative to the project
	Line  int    `json:"line"`
}

// Violation is a broken rule, at a place in a file.
type Violation struct {
	Rule    Rule   `json:"rule"`
	File    string `json:"file"` // relative to the project, with forward slashes
	Line    int    `json:"line"`
	Module  string `json:"module,omitempty"` // the module that breaks the rule
	Other   string `json:"other,omitempty"`  // the other module involved
	Message string `json:"message"`          // what is wrong and what to do
}

// String is the violation as a line of a report: file:line: message.
func (v Violation) String() string { return fmt.Sprintf("%s:%d: %s", v.File, v.Line, v.Message) }

// Note is information that is not a violation, such as a module importing
// a flat module.
type Note struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Module  string `json:"module,omitempty"`
	Other   string `json:"other,omitempty"`
	Message string `json:"message"`
}

// String is the note as a line of a report: file:line: message.
func (n Note) String() string { return fmt.Sprintf("%s:%d: %s", n.File, n.Line, n.Message) }

// Verify runs the check on the project in dir and fails t with one error
// per violation. Notes are logged. It needs no database: it reads the
// sources.
func Verify(t testing.TB, dir string) {
	t.Helper()
	p, err := Describe(dir)
	if err != nil {
		t.Fatalf("architecture check: %v", err)
		return
	}
	for _, n := range p.Notes {
		t.Log(n)
	}
	for _, v := range p.Violations {
		t.Error(v)
	}
}

// Describe analyses the project in dir: the directory with its go.mod.
// It returns an error only when the project cannot be read; what breaks
// the rules is in Violations.
func Describe(dir string) (*Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	modulePath, err := readModulePath(root)
	if err != nil {
		return nil, err
	}
	a := &analysis{
		root:        root,
		modulePath:  modulePath,
		modules:     map[string]*moduleInfo{},
		directives:  map[string]map[int]string{},
		commentOnly: map[string]map[int]bool{},
		schema:      newSchema(),
		facts:       eventFacts{subscriber: map[string]bool{}},
	}
	if err := a.findModules(); err != nil {
		return nil, err
	}
	if err := a.readGo(); err != nil {
		return nil, err
	}
	if err := a.readMigrations(); err != nil {
		return nil, err
	}
	if err := a.readQueryFiles(); err != nil {
		return nil, err
	}
	if err := a.readRegistrations(); err != nil {
		return nil, err
	}
	if err := a.checkContracts(); err != nil {
		return nil, err
	}
	return a.result(), nil
}

// readModulePath reads the module path from go.mod in dir.
func readModulePath(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("%s is not the root of a Go module: %w", dir, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			if p := strings.Trim(strings.TrimSpace(rest), `"`); p != "" {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s/go.mod has no module line", dir)
}

// --- the analysis ---------------------------------------------------------------

type moduleInfo struct {
	name     string
	dir      string // absolute
	shape    Shape
	packages []string // absolute directories of its Go packages
	deps     map[string]bool
	nameFile string // the file declaring its method Name, absolute
	nameLine int

	publishes, subscribes, jobs []string
}

// goRef is a table named by Go code or a query file of a module.
type goRef struct {
	module  string
	file    string
	line    int
	table   string
	keyword string // from, join, into, update or TableName
}

type importRef struct {
	module string
	file   string
	line   int
	path   string
}

type analysis struct {
	root       string
	modulePath string
	modules    map[string]*moduleInfo
	names      []string // of the modules, sorted
	packages   []string // the directories of internal/ with Go code that are not modules, sorted

	imports []importRef
	refs    []goRef
	schema  *schema

	// directives holds, per file, the lines with an archtest:allow
	// directive and its reason; commentOnly the lines that hold nothing but
	// a comment.
	directives  map[string]map[int]string
	commentOnly map[string]map[int]bool
	// registered are the modules in the order main.go registers them, with
	// the place of each.
	registered []registration
	violations []Violation
	notes      []Note
	facts      eventFacts
}

// registration is a module registered in the package of main.go.
type registration struct {
	module string
	file   string
	line   int
	// arg is the argument of Use as the source spells it, shortened:
	// orders.New(), orders.New(…), or a variable.
	arg string
	// variable: arg is a variable assigned the module.
	variable bool
}

func (a *analysis) rel(file string) string {
	r, err := filepath.Rel(a.root, file)
	if err != nil {
		return filepath.ToSlash(file)
	}
	return filepath.ToSlash(r)
}

// skipDir reports whether a directory holds no code of the project.
func skipDir(name string) bool {
	return name == "testdata" || name == "vendor" || name == "node_modules" ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// findModules finds the modules in internal/ and their packages.
func (a *analysis) findModules() error {
	entries, err := os.ReadDir(filepath.Join(a.root, "internal"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || skipDir(e.Name()) {
			continue
		}
		dir := filepath.Join(a.root, "internal", e.Name())
		nameFile, nameLine, err := declaresName(dir)
		if err != nil {
			return err
		}
		if nameFile == "" {
			if hasGoCode(dir) {
				a.packages = append(a.packages, e.Name())
			}
			continue
		}
		m := &moduleInfo{name: e.Name(), dir: dir, shape: Flat, deps: map[string]bool{}, nameFile: nameFile, nameLine: nameLine}
		err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if p != dir && (skipDir(d.Name()) || fileExists(filepath.Join(p, "go.mod"))) {
				return filepath.SkipDir
			}
			if hasGoFiles(p) {
				m.packages = append(m.packages, p)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if fileExists(filepath.Join(dir, "api.go")) {
			m.shape = Single
		}
		a.modules[m.name] = m
		a.names = append(a.names, m.name)
	}
	slices.Sort(a.names)
	slices.Sort(a.packages)
	return nil
}

// hasGoCode reports whether dir or a directory under it holds Go files.
func hasGoCode(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipDir
		}
		if d.IsDir() && p != dir && skipDir(d.Name()) {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".go") {
			found = true
		}
		return nil
	})
	return found
}

// declaresName finds the method named Name — the method of gosei.Module —
// in the Go package in dir: the file and the line that declare it, or ""
// when the package has none.
func declaresName(dir string) (string, int, error) {
	files, err := goFiles(dir)
	if err != nil {
		return "", 0, err
	}
	for _, f := range files {
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			continue // a file that does not parse does not build either
		}
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv != nil && fn.Name.Name == "Name" {
				return f, fset.Position(fn.Pos()).Line, nil
			}
		}
	}
	return "", 0, nil
}

// moduleName is the form of the name of a module.
var moduleName = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// suggestedName is a name of the right form close to name: order_lines is
// orderlines.
func suggestedName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' && b.Len() > 0 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// goFiles lists the Go files of the package in dir, tests left out.
func goFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
			continue
		}
		files = append(files, filepath.Join(dir, n))
	}
	return files, nil
}

func hasGoFiles(dir string) bool {
	files, err := goFiles(dir)
	return err == nil && len(files) > 0
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// --- Go -------------------------------------------------------------------------

// readGo reads the imports, the queries and the directives of the Go code
// of every module.
func (a *analysis) readGo() error {
	for _, name := range a.names {
		m := a.modules[name]
		for _, dir := range m.packages {
			files, err := goFiles(dir)
			if err != nil {
				return err
			}
			for _, f := range files {
				if err := a.readGoFile(m, f); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// notQueries are the functions whose string arguments are messages, not
// queries.
var notQueries = map[string]bool{
	"Errorf": true, "Error": true, "ErrorContext": true, "Warn": true, "WarnContext": true,
	"Info": true, "InfoContext": true, "Debug": true, "DebugContext": true, "Log": true, "LogAttrs": true,
	"Print": true, "Printf": true, "Println": true, "Fatal": true, "Fatalf": true, "Fatalln": true,
	"Panic": true, "Panicf": true, "Panicln": true,
}

func (a *analysis) readGoFile(m *moduleInfo, file string) error {
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("%s: %w", a.rel(file), err)
	}
	rel := a.rel(file)
	a.readEventFacts(m, file, fset, parsed)
	a.markCommentLines(rel, string(src), "//")
	for _, group := range parsed.Comments {
		for _, c := range group.List {
			text := strings.TrimPrefix(c.Text, "//")
			text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
			a.directive(rel, fset.Position(c.Pos()).Line, text)
		}
	}
	for _, imp := range parsed.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		a.imports = append(a.imports, importRef{module: m.name, file: rel, line: fset.Position(imp.Pos()).Line, path: p})
	}

	// String constants and concatenations of them that read as queries.
	seen := map[*ast.BasicLit]bool{}
	var stack []ast.Node
	ast.Inspect(parsed, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		var parent ast.Node
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncDecl:
			// The table of a GORM model: func (row) TableName() string { return "orders" }.
			if x.Recv != nil && x.Name.Name == "TableName" && x.Body != nil && len(x.Body.List) == 1 {
				if ret, ok := x.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							seen[lit] = true
							a.refs = append(a.refs, goRef{module: m.name, file: rel, line: fset.Position(lit.Pos()).Line, table: v, keyword: "TableName"})
						}
					}
				}
			}
		case *ast.CallExpr:
			a.templateRefs(m, rel, fset, x)
		case *ast.BinaryExpr:
			if x.Op != token.ADD || isConcat(parent) {
				return true
			}
			var pieces []*ast.BasicLit
			if !collectConcat(x, &pieces) || len(pieces) == 0 {
				return true
			}
			for _, p := range pieces {
				seen[p] = true
			}
			if !isMessage(stack) {
				a.queryInGo(m, rel, fset, pieces)
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING && !seen[x] && !isMessage(stack) {
				a.queryInGo(m, rel, fset, []*ast.BasicLit{x})
			}
		}
		return true
	})
	return nil
}

// templateName is the name of a page of a module's directory of
// templates as a handler spells it: orders/index, orders/index#list.
var templateName = regexp.MustCompile(`^([a-z][a-z0-9]*)/[A-Za-z0-9_./-]+(#[A-Za-z0-9_-]+)?$`)

// templateRefs reports the pages of other modules a call renders: a string
// constant handed to a function or method named Render or Fragment
// (c.Render("orders/index", …), view.Fragment(c, "orders/index", "list")).
// A name built at run time, or held in a variable, is not seen.
func (a *analysis) templateRefs(m *moduleInfo, rel string, fset *token.FileSet, call *ast.CallExpr) {
	var fn string
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		fn = f.Sel.Name
	case *ast.Ident:
		fn = f.Name
	}
	if fn != "Render" && fn != "Fragment" {
		return
	}
	for _, arg := range call.Args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			continue
		}
		match := templateName.FindStringSubmatch(v)
		if match == nil {
			continue
		}
		owner := match[1]
		if _, ok := a.modules[owner]; !ok || owner == m.name {
			continue
		}
		page, _, _ := strings.Cut(v, "#")
		a.violate(Violation{Rule: RuleForeignTemplate, File: rel, Line: fset.Position(lit.Pos()).Line, Module: m.name, Other: owner,
			Message: fmt.Sprintf("%s renders %q, a page of %s: the directory templates/%s/ belongs to %s, and a module renders only its own pages and those of the shell. "+
				"Have %s offer what %s needs through its contract (internal/%s/api.go), put a template both use into templates/partials/, or move the page to templates/%s/.",
				m.name, page, owner, owner, owner, owner, m.name, owner, m.name)})
	}
}

func isConcat(n ast.Node) bool {
	b, ok := n.(*ast.BinaryExpr)
	return ok && b.Op == token.ADD
}

// collectConcat collects the string constants of a concatenation; a nil
// entry stands for an operand that is not a constant. It returns false
// when the expression is not a concatenation of strings.
func collectConcat(e ast.Expr, pieces *[]*ast.BasicLit) bool {
	switch x := e.(type) {
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			*pieces = append(*pieces, nil)
			return true
		}
		return collectConcat(x.X, pieces) && collectConcat(x.Y, pieces)
	case *ast.ParenExpr:
		return collectConcat(x.X, pieces)
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return false
		}
		*pieces = append(*pieces, x)
		return true
	default:
		*pieces = append(*pieces, nil)
		return true
	}
}

// isMessage reports whether the expression on top of the stack is an
// argument of a function that takes a message rather than a query.
func isMessage(stack []ast.Node) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		switch x := stack[i].(type) {
		case *ast.BinaryExpr, *ast.ParenExpr:
			continue
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			if notQueries[sel.Sel.Name] {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			return ok && pkg.Name == "errors" && sel.Sel.Name == "New"
		default:
			return false
		}
	}
	return false
}

// queryInGo reads the tables named by a query made of string constants.
// Each piece starts on a line of its own in the text that is read, so that
// a table found in it is reported on its line in the source.
func (a *analysis) queryInGo(m *moduleInfo, rel string, fset *token.FileSet, pieces []*ast.BasicLit) {
	type span struct {
		start  int // line of the joined text where the piece starts
		line   int // line of the source where it starts
		raw    bool
		length int // lines it spans in the joined text
	}
	var (
		text  strings.Builder
		spans []span
		at    = 1
	)
	for _, p := range pieces {
		if p == nil {
			text.WriteString("?\n")
			at++
			continue
		}
		v, err := strconv.Unquote(p.Value)
		if err != nil {
			return
		}
		lines := strings.Count(v, "\n") + 1
		spans = append(spans, span{start: at, line: fset.Position(p.Pos()).Line, raw: strings.HasPrefix(p.Value, "`"), length: lines})
		text.WriteString(v)
		text.WriteString("\n")
		at += lines
	}
	toks, _ := lexSQL(text.String(), 1)
	if !looksLikeSQL(toks) {
		return
	}
	for _, r := range tableRefs(toks) {
		line := 0
		for _, s := range spans {
			if r.line >= s.start && r.line < s.start+s.length {
				line = s.line
				if s.raw {
					line += r.line - s.start
				}
			}
		}
		a.refs = append(a.refs, goRef{module: m.name, file: rel, line: line, table: r.table, keyword: r.keyword})
	}
}

// readRegistrations reads the order in which the package at the root of
// the project — main.go — registers the modules: the arguments of every
// call of a method Use, in the order of the source, each either a call of
// New of a module's package or a variable assigned one. What it cannot
// follow is left out: no order is reported for it.
func (a *analysis) readRegistrations() error {
	files, err := goFiles(a.root)
	if err != nil {
		return err
	}
	for _, file := range files {
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s: %w", a.rel(file), err)
		}
		pkgs := map[string]string{} // the name a module's root package has in the file → the module
		for _, imp := range parsed.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			name, ok := strings.CutPrefix(p, a.modulePath+"/internal/")
			if !ok || strings.Contains(name, "/") || a.modules[name] == nil {
				continue
			}
			local := name
			if imp.Name != nil {
				local = imp.Name.Name
			}
			pkgs[local] = name
		}
		if len(pkgs) == 0 {
			continue
		}
		rel := a.rel(file)
		a.markCommentLines(rel, string(src), "//")
		for _, group := range parsed.Comments {
			for _, c := range group.List {
				a.directive(rel, fset.Position(c.Pos()).Line, strings.TrimPrefix(c.Text, "//"))
			}
		}
		built := func(e ast.Expr) string {
			call, ok := e.(*ast.CallExpr)
			if !ok {
				return ""
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "New" {
				return ""
			}
			if x, ok := sel.X.(*ast.Ident); ok {
				return pkgs[x.Name]
			}
			return ""
		}
		vars := map[string]string{} // a variable → the module it holds
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for i, rhs := range n.Rhs {
					if m := built(rhs); m != "" && i < len(n.Lhs) {
						if id, ok := n.Lhs[i].(*ast.Ident); ok {
							vars[id.Name] = m
						}
					}
				}
			case *ast.ValueSpec:
				for i, v := range n.Values {
					if m := built(v); m != "" && i < len(n.Names) {
						vars[n.Names[i].Name] = m
					}
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Use" {
					return true
				}
				for _, arg := range n.Args {
					r := registration{module: built(arg), file: rel, line: fset.Position(arg.Pos()).Line}
					if r.module != "" {
						call := arg.(*ast.CallExpr)
						r.arg = call.Fun.(*ast.SelectorExpr).X.(*ast.Ident).Name + ".New()"
						if len(call.Args) > 0 {
							r.arg = strings.TrimSuffix(r.arg, ")") + "…)"
						}
					} else if id, ok := arg.(*ast.Ident); ok {
						r.module, r.arg, r.variable = vars[id.Name], id.Name, true
					}
					if r.module != "" {
						a.registered = append(a.registered, r)
					}
				}
			}
			return true
		})
	}
	return nil
}

// spelled names the argument of Use that registers r, as the message of a
// violation quotes it: the module of a variable, and the place when asked.
func spelled(r registration, place bool) string {
	var about []string
	if r.variable {
		about = append(about, r.module)
	}
	if place {
		about = append(about, fmt.Sprintf("%s:%d", r.file, r.line))
	}
	if len(about) == 0 {
		return r.arg
	}
	return fmt.Sprintf("%s (%s)", r.arg, strings.Join(about, ", "))
}

// directive records an archtest:allow directive found in a comment.
func (a *analysis) directive(file string, line int, text string) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), "archtest:allow")
	if !ok || rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return
	}
	reason := strings.TrimSpace(rest)
	if a.directives[file] == nil {
		a.directives[file] = map[int]string{}
	}
	a.directives[file][line] = reason
	if reason == "" {
		a.violations = append(a.violations, Violation{
			Rule: RuleDirective, File: file, Line: line,
			Message: "archtest:allow without a reason: write why the rule does not apply here, as in \"archtest:allow the report reads every table, by design\"",
		})
	}
}

// allowed reports whether a directive with a reason accepts what was found
// at the line.
func (a *analysis) allowed(file string, line int) bool {
	lines := a.directives[file]
	if reason, ok := lines[line]; ok && reason != "" {
		return true
	}
	// The comment lines right above.
	for l := line - 1; a.commentOnly[file][l]; l-- {
		if reason, ok := lines[l]; ok && reason != "" {
			return true
		}
	}
	return false
}

// markCommentLines records which lines of a file hold nothing but a line
// comment starting with prefix.
func (a *analysis) markCommentLines(file, src, prefix string) {
	marks := map[int]bool{}
	for i, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), prefix) {
			marks[i+1] = true
		}
	}
	a.commentOnly[file] = marks
}

// --- SQL files ------------------------------------------------------------------

var migrationFile = regexp.MustCompile(`^([0-9]+)_.*\.sql$`)

// migrationFiles lists the migrations in dir in the order goose applies
// them: by the number their name starts with.
func migrationFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type numbered struct {
		n    uint64
		name string
	}
	var files []numbered
	for _, e := range entries {
		m := migrationFile.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		n, err := strconv.ParseUint(m[1], 10, 63)
		if err != nil {
			continue
		}
		files = append(files, numbered{n, e.Name()})
	}
	slices.SortFunc(files, func(x, y numbered) int { return cmp.Or(cmp.Compare(x.n, y.n), strings.Compare(x.name, y.name)) })
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = filepath.Join(dir, f.name)
	}
	return out, nil
}

// readMigrations reads the migrations of the project, then those modules
// carry themselves, in the order of the modules' names.
func (a *analysis) readMigrations() error {
	type set struct{ dir, heldBy string }
	sets := []set{{filepath.Join(a.root, "migrations"), ""}}
	for _, name := range a.names {
		sets = append(sets, set{filepath.Join(a.modules[name].dir, "migrations"), name})
	}
	for _, s := range sets {
		files, err := migrationFiles(s.dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			rel := a.rel(f)
			a.sqlDirectives(rel, string(src))
			a.schema.apply(rel, string(src), s.heldBy)
		}
	}
	return nil
}

// sqlDirectives records the archtest:allow directives in the comments of
// SQL text.
func (a *analysis) sqlDirectives(rel, src string) {
	a.markCommentLines(rel, src, "--")
	_, comments := lexSQL(src, 1)
	for _, c := range comments {
		a.directive(rel, c.line, c.text)
	}
}

// readQueryFiles reads the .sql files of the modules outside migrations
// directories: the queries of sqlc and the like.
func (a *analysis) readQueryFiles() error {
	for _, name := range a.names {
		m := a.modules[name]
		err := filepath.WalkDir(m.dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != m.dir && (skipDir(d.Name()) || d.Name() == "migrations") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".sql") {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel := a.rel(p)
			a.sqlDirectives(rel, string(src))
			toks, _ := lexSQL(string(src), 1)
			for _, st := range splitStatements(toks, nil) {
				for _, r := range tableRefs(st) {
					a.refs = append(a.refs, goRef{module: name, file: rel, line: r.line, table: r.table, keyword: r.keyword})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// --- judgement ------------------------------------------------------------------

// ownerByName is the module a table belongs to by its name: the longest
// module name that is the table name or its prefix followed by "_". With
// names of the right form (moduleName) there is at most one: the part
// before the first "_".
func (a *analysis) ownerByName(table string) string {
	owner := ""
	for _, name := range a.names {
		if (table == name || strings.HasPrefix(table, name+"_")) && len(name) > len(owner) {
			owner = name
		}
	}
	return owner
}

// owner is the module a table of the schema belongs to.
func (a *analysis) owner(table string) string {
	if t, ok := a.schema.tables[table]; ok && t.heldBy != "" {
		return t.heldBy
	}
	return a.ownerByName(table)
}

func (a *analysis) violate(v Violation) {
	if a.allowed(v.File, v.Line) {
		return
	}
	a.violations = append(a.violations, v)
}

func (a *analysis) result() *Project {
	modulePrefix := a.modulePath + "/internal/"

	// Names of modules.
	for _, name := range a.names {
		if moduleName.MatchString(name) {
			continue
		}
		m := a.modules[name]
		a.violate(Violation{Rule: RuleModuleName, File: a.rel(m.nameFile), Line: m.nameLine, Module: name,
			Message: fmt.Sprintf("module %q: a module name is lower-case letters and digits, starting with a letter — a Go package name without underscores, "+
				"the path of its API (/v1/<name>) and the prefix of its tables (<name>, <name>_<anything>); with an underscore the owner of a table is ambiguous. "+
				"Rename internal/%s (to %s, say), and its tables in a new migration.",
				name, name, suggestedName(name))})
	}

	// Packages in a closed part.
	for _, name := range a.names {
		for _, dir := range a.closedParts(a.modules[name]) {
			file, line := packageClause(dir)
			a.violate(Violation{Rule: RuleClosedPart, File: a.rel(file), Line: line, Module: name,
				Message: fmt.Sprintf("the module %s has the package %s: a module is one package, internal/%s, with its contract in api.go. "+
					"Modules had a closed part below their own internal/ up to gosei v0.8.0; left there, the schemas of the API are named after that package (%s…), and so are the types generated for its clients. "+
					"Move its files into internal/%s — \"Upgrading from v0.8.0\" in the notes of v0.9.0 has the steps: https://github.com/ifZenElse-team/gosei/blob/main/CHANGELOG.md",
					name, a.rel(dir), name, exported(path.Base(a.rel(dir))), name)})
		}
	}

	// Imports: the dependencies, and what reaches past a contract.
	noted := map[[2]string]bool{}
	for _, imp := range a.imports {
		rest, ok := strings.CutPrefix(imp.path, modulePrefix)
		if !ok {
			continue
		}
		target, sub, _ := strings.Cut(rest, "/")
		other, ok := a.modules[target]
		if !ok || target == imp.module {
			continue
		}
		if sub == "" {
			a.modules[imp.module].deps[target] = true
			if other.shape == Flat && !noted[[2]string{imp.module, target}] {
				noted[[2]string{imp.module, target}] = true
				a.notes = append(a.notes, Note{File: imp.file, Line: imp.line, Module: imp.module, Other: target,
					Message: fmt.Sprintf("%s imports %s, a flat module: everything %s exports is reachable from %s. "+
						"Give %s a contract — internal/%s/api.go, which the check then keeps other modules to — as described in \"A module without a contract\" of docs/modules.md.",
						imp.module, target, target, imp.module, target, target)})
			}
			continue
		}
		if other.shape == Flat && !strings.HasPrefix(sub, "internal") {
			if !noted[[2]string{imp.module, imp.path}] {
				noted[[2]string{imp.module, imp.path}] = true
				a.notes = append(a.notes, Note{File: imp.file, Line: imp.line, Module: imp.module, Other: target,
					Message: fmt.Sprintf("%s imports %s, a package of the flat module %s rather than its root package.", imp.module, imp.path, target)})
			}
			continue
		}
		a.violate(Violation{Rule: RuleImport, File: imp.file, Line: imp.line, Module: imp.module, Other: target,
			Message: fmt.Sprintf("%s imports %s, which is not the root package of %s: only %s%s itself is its contract. "+
				"Use what internal/%s/api.go offers, or add what %s needs there.",
				imp.module, imp.path, target, modulePrefix, target, target, imp.module)})
	}

	// Tables and their owners.
	var tables []Table
	for _, name := range a.schema.order {
		t := a.schema.tables[name]
		owner := a.owner(name)
		tables = append(tables, Table{Name: name, Owner: owner, File: t.file, Line: t.line})
		if owner != "" {
			continue
		}
		modules := "the project has no modules"
		if len(a.names) > 0 {
			modules = "the modules are " + strings.Join(a.names, ", ")
		}
		a.violate(Violation{Rule: RuleTableOwner, File: t.file, Line: t.line,
			Message: fmt.Sprintf("table %q belongs to no module: a table belongs to the module it is named after (<module> or <module>_<anything>), and %s. "+
				"Rename it after the module that owns it in a new migration (ALTER TABLE %s RENAME TO <module>_%s), or create the module it is named after.",
				name, modules, name, name)})
	}
	slices.SortFunc(tables, func(x, y Table) int { return strings.Compare(x.Name, y.Name) })

	// Foreign keys to the tables of the framework.
	for _, k := range a.schema.keys {
		if !frameworkTable(k.to) || a.schema.tables[k.to] != nil {
			continue
		}
		a.violate(Violation{Rule: RuleFrameworkTable, File: k.file, Line: k.line, Module: a.owner(k.from),
			Message: fmt.Sprintf("foreign key %s(%s) → %s: the tables gosei_* are the framework's and change with its version. "+
				"Keep an ID of the framework as a plain column.",
				k.from, strings.Join(k.columns, ", "), k.to)})
	}

	// Foreign keys between modules.
	for _, k := range a.schema.keys {
		from, to := a.owner(k.from), a.owner(k.to)
		if from == "" || to == "" || from == to {
			continue
		}
		if !a.modules[from].deps[to] {
			a.violate(Violation{Rule: RuleForeignKeyDirection, File: k.file, Line: k.line, Module: from, Other: to,
				Message: fmt.Sprintf("foreign key %s(%s) → %s: %s does not depend on %s. A foreign key between modules may only point at a module "+
					"the table's module depends on (imports its root package), so that the database holds no dependency the code does not show. "+
					"If %s already takes %s in its constructor through an interface of its own whose methods name no type of %s, it never imports %s: "+
					"assert it with var _ %s = (*%s.Module)(nil) in internal/%s/module.go, which declares the dependency. "+
					"Make %s take the contract of %s in its constructor if it really depends on it; otherwise drop the key and keep the ID as a plain column.",
					k.from, strings.Join(k.columns, ", "), k.to, from, to,
					from, to, to, to, exported(to), to, from,
					from, to)})
		}
		for _, act := range []struct{ event, action string }{{"DELETE", k.onDelete}, {"UPDATE", k.onUpdate}} {
			if act.action == "no action" || act.action == "restrict" {
				continue
			}
			a.violate(Violation{Rule: RuleForeignKeyAction, File: k.file, Line: k.line, Module: from, Other: to,
				Message: fmt.Sprintf("foreign key %s(%s) → %s has ON %s %s: between modules only RESTRICT or NO ACTION (the default) are allowed, "+
					"so that a change in %s never deletes or rewrites rows of %s behind its back. Write ON %s RESTRICT or leave the action out, "+
					"and let %s handle it in its own code.",
					k.from, strings.Join(k.columns, ", "), k.to, act.event, strings.ToUpper(act.action), to, from, act.event, from)})
		}
	}

	// The order of the migrations: a key to a table created later.
	for _, k := range a.schema.keys {
		t := a.schema.tables[k.to]
		if !k.before || t == nil || frameworkTable(k.to) || !strings.HasPrefix(k.file, "migrations/") || !strings.HasPrefix(t.file, "migrations/") {
			continue
		}
		if t.file == k.file {
			a.violate(Violation{Rule: RuleMigrationOrder, File: k.file, Line: k.line, Module: a.owner(k.from), Other: a.owner(k.to),
				Message: fmt.Sprintf("foreign key %s(%s) → %s: %s is created further down in this migration, so the statement fails (relation %q does not exist). "+
					"Create %s first.", k.from, strings.Join(k.columns, ", "), k.to, k.to, k.to, k.to)})
			continue
		}
		a.violate(Violation{Rule: RuleMigrationOrder, File: k.file, Line: k.line, Module: a.owner(k.from), Other: a.owner(k.to),
			Message: fmt.Sprintf("foreign key %s(%s) → %s: %s creates %s, after this migration, so this one fails on an empty database (relation %q does not exist). "+
				"While neither migration is applied anywhere but on your machine, renumber them so that %s comes first and run \"gosei db reset\"; "+
				"otherwise add the key in a new migration, after both.",
				k.from, strings.Join(k.columns, ", "), k.to, t.file, k.to, k.to, path.Base(t.file))})
	}

	// The order of registration: a module after those it depends on.
	position := map[string]int{}
	for i, r := range a.registered {
		if _, ok := position[r.module]; !ok {
			position[r.module] = i
		}
	}
	for i, r := range a.registered {
		if position[r.module] != i {
			continue
		}
		deps := make([]string, 0, len(a.modules[r.module].deps))
		for d := range a.modules[r.module].deps {
			deps = append(deps, d)
		}
		slices.Sort(deps)
		for _, d := range deps {
			at, ok := position[d]
			if !ok || at < i {
				continue
			}
			other := a.registered[at]
			sameLine := other.file == r.file && other.line == r.line
			how := fmt.Sprintf("pass %s to Use before %s", spelled(other, !sameLine), spelled(r, !sameLine))
			if sameLine {
				how = fmt.Sprintf("at %s:%d, %s", r.file, r.line, how)
			}
			if r.variable || other.variable {
				how += " — the order of the arguments of Use counts, not where New is called"
			}
			a.violate(Violation{Rule: RuleRegistrationOrder, File: r.file, Line: r.line, Module: r.module, Other: d,
				Message: fmt.Sprintf("%s is registered before %s, which it depends on: modules start in the order of registration and stop in the reverse, "+
					"so %s would start before what it uses and stop after it. Register %s first: %s.",
					r.module, d, r.module, d, how)})
		}
	}

	for _, u := range a.schema.unknown {
		a.violate(Violation{Rule: RuleCannotTell, File: u.file, Line: u.line,
			Message: "the architecture check cannot tell what this statement does to tables: " + u.message + ". " +
				"Check by hand that it follows the rules of docs/modules.md (table ownership, foreign keys between modules), " +
				"then put \"-- archtest:allow <reason>\" on the line above it."})
	}

	// Tables named in the queries of a module.
	for _, r := range a.refs {
		if _, known := a.schema.tables[r.table]; !known {
			if frameworkTable(r.table) {
				a.violate(Violation{Rule: RuleFrameworkTable, File: r.file, Line: r.line, Module: r.module,
					Message: fmt.Sprintf("%s names the table %q of the framework: the tables gosei_* are read and written by the framework alone, "+
						"and may change with its version. Use its Go API (session.Module.User, Users, …) instead.", r.module, r.table)})
			}
			continue
		}
		owner := a.owner(r.table)
		if owner == "" || owner == r.module {
			continue
		}
		where := "after " + strings.ToUpper(r.keyword)
		if r.keyword == "TableName" {
			where = "as the table of a model (TableName)"
		}
		a.violate(Violation{Rule: RuleForeignTable, File: r.file, Line: r.line, Module: r.module, Other: owner,
			Message: fmt.Sprintf("%s names the table %q (%s), which belongs to %s: a module reads and writes only its own tables. "+
				"Get the data through the contract of %s (internal/%s/api.go) instead. If this is not a query, or it is deliberate, "+
				"put \"// archtest:allow <reason>\" on the line.",
				r.module, r.table, where, owner, owner, owner)})
	}

	events := a.events()
	p := &Project{Dir: a.root, Module: a.modulePath, Tables: tables, Events: events, Packages: orEmpty(a.packages)}
	if p.Tables == nil {
		p.Tables = []Table{}
	}
	for _, name := range a.names {
		m := a.modules[name]
		deps := make([]string, 0, len(m.deps))
		for d := range m.deps {
			deps = append(deps, d)
		}
		slices.Sort(deps)
		owned := []string{}
		for _, t := range tables {
			if t.Owner == name {
				owned = append(owned, t.Name)
			}
		}
		p.Modules = append(p.Modules, Module{Name: name, Path: path.Join(a.modulePath, "internal", name), Shape: m.shape, DependsOn: deps, Tables: owned,
			Publishes: orEmpty(m.publishes), Subscribes: orEmpty(m.subscribes), Jobs: orEmpty(m.jobs),
			Closed: a.closed(m)})
	}
	if p.Modules == nil {
		p.Modules = []Module{}
	}
	slices.SortStableFunc(a.violations, func(x, y Violation) int {
		return cmp.Or(strings.Compare(x.File, y.File), cmp.Compare(x.Line, y.Line))
	})
	p.Violations = a.violations
	if p.Violations == nil {
		p.Violations = []Violation{}
	}
	p.Notes = a.notes
	if p.Notes == nil {
		p.Notes = []Note{}
	}
	return p
}

// closedParts are the directories of the packages of a module below its own
// internal/.
func (a *analysis) closedParts(m *moduleInfo) []string {
	closed := filepath.Join(m.dir, "internal")
	var dirs []string
	for _, dir := range m.packages {
		if dir == closed || strings.HasPrefix(dir, closed+string(filepath.Separator)) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// closed are the closedParts relative to the project.
func (a *analysis) closed(m *moduleInfo) []string {
	var dirs []string
	for _, dir := range a.closedParts(m) {
		dirs = append(dirs, a.rel(dir))
	}
	return dirs
}

// packageClause is the place that stands for the package in dir: the
// package clause of its first Go file.
func packageClause(dir string) (file string, line int) {
	files, err := goFiles(dir)
	if err != nil || len(files) == 0 {
		return dir, 1
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, files[0], nil, parser.PackageClauseOnly)
	if err != nil {
		return files[0], 1
	}
	return files[0], fset.Position(parsed.Package).Line
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// frameworkTable reports whether a table is named like a table of the
// framework.
func frameworkTable(table string) bool { return strings.HasPrefix(table, "gosei_") }

// exported is a module name as the start of an exported Go identifier:
// orders is Orders.
func exported(name string) string {
	if name == "" {
		return name
	}
	return strings.ToUpper(name[:1]) + name[1:]
}
