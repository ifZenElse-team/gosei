package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// The contract of a module is what api.go declares; module.go adds what
// assembles the module — New, the Module type, a Config. Outside the
// module's directory, a name of its root package — a package-level
// identifier, a method, a field — may be used only when it is declared in
// one of those two files. The rule applies to every module with an
// api.go: the modules of one package, where the compiler protects nothing
// exported, and the root packages of the modules with a closed part. A
// module without api.go (flat, gosei v0.4.0 and before) has no contract to
// keep.
//
// The check reads the code with go/types: the packages of the project from
// their sources, what they import from the export data the go command
// builds ("go list -export"). So it follows what the names resolve to, not
// how they are spelled: an alias of the import, a dot import, a method
// promoted through an embedded field, a field reached through a value of
// the contract and a value of a module converted to an interface (the
// methods that satisfy it) all count.

// contractFiles are the files of a module's root package whose
// declarations others may use.
var contractFiles = []string{"api.go", "module.go"}

// contractCheck is the state of the check of the contracts.
type contractCheck struct {
	a    *analysis
	fset *token.FileSet
	// providers are the modules with a contract, by the import path of
	// their root package.
	providers map[string]*moduleInfo
	// pkgs are the packages of the project checked from their sources, by
	// import path; checking marks those under way, against cycles.
	pkgs     map[string]*types.Package
	checking map[string]bool
	files    map[string][]*ast.File // the non-test files of a package, by import path
	exports  map[string]string      // the export data of the packages outside the project
	gc       types.Importer
	seen     map[string]bool // violations reported, file:line:name
}

// checkContracts runs the check of the contracts.
func (a *analysis) checkContracts() error {
	c := &contractCheck{a: a, fset: token.NewFileSet(), providers: map[string]*moduleInfo{},
		pkgs: map[string]*types.Package{}, checking: map[string]bool{}, files: map[string][]*ast.File{}, seen: map[string]bool{}}
	for _, name := range a.names {
		if m := a.modules[name]; fileExists(filepath.Join(m.dir, "api.go")) {
			c.providers[a.packagePath(m.dir)] = m
		}
	}
	if len(c.providers) == 0 {
		return nil
	}
	dirs, err := a.packageDirs()
	if err != nil {
		return err
	}
	// The packages, and their tests, that import a module with a contract
	// from outside it. Without any, there is nothing to check and the go
	// command is not run.
	type consumer struct {
		dir           string
		path          string
		files, tests  []*ast.File // the package's files; its tests in the package
		external      []*ast.File // the tests in package <name>_test
		usesInPackage bool        // the package or its own tests import a provider
		usesExternal  bool
	}
	var consumers []*consumer
	for _, dir := range dirs {
		pkgPath := a.packagePath(dir)
		cons := &consumer{dir: dir, path: pkgPath}
		names, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		var pkgName string
		for _, e := range names {
			n := e.Name()
			if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				continue
			}
			if ok, err := build.Default.MatchFile(dir, n); err != nil || !ok {
				continue
			}
			file := filepath.Join(dir, n)
			f, err := parser.ParseFile(c.fset, file, nil, parser.ParseComments)
			if err != nil {
				continue // a file that does not parse does not build either
			}
			test := strings.HasSuffix(n, "_test.go")
			switch {
			case !test:
				pkgName = f.Name.Name
				cons.files = append(cons.files, f)
			case strings.HasSuffix(f.Name.Name, "_test"):
				cons.external = append(cons.external, f)
			default:
				cons.tests = append(cons.tests, f)
			}
		}
		// A file of another package name (a stray one) is left to the compiler.
		cons.files = slices.DeleteFunc(cons.files, func(f *ast.File) bool { return f.Name.Name != pkgName })
		c.files[pkgPath] = cons.files
		for _, f := range append(slices.Clone(cons.files), cons.tests...) {
			if c.importsProvider(f) {
				cons.usesInPackage = true
			}
		}
		for _, f := range cons.external {
			if c.importsProvider(f) {
				cons.usesExternal = true
			}
		}
		if cons.usesInPackage || cons.usesExternal {
			consumers = append(consumers, cons)
		}
	}
	if len(consumers) == 0 {
		return nil
	}
	if err := c.loadExports(); err != nil {
		a.violate(Violation{Rule: RuleCannotTell, File: "go.mod", Line: 1,
			Message: fmt.Sprintf("the contracts of the modules cannot be checked: %v. The check reads the code with the go command "+
				"(go list -export): run it where the project builds, with go on the PATH.", err)})
		return nil
	}
	c.gc = importer.ForCompiler(c.fset, "gc", c.lookup)

	for _, cons := range consumers {
		if cons.usesInPackage {
			files := append(slices.Clone(cons.files), cons.tests...)
			info := newInfo()
			if _, err := c.typeCheck(cons.path, files, info); err == nil {
				c.inspect(files, info)
			}
		}
		if cons.usesExternal {
			info := newInfo()
			if _, err := c.typeCheck(cons.path+"_test", cons.external, info); err == nil {
				c.inspect(cons.external, info)
			}
		}
	}
	return nil
}

func newInfo() *types.Info {
	return &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
}

// packageDirs lists the directories of the project with Go files, nested
// Go modules (a frontend's stub) and what the go command skips left out.
func (a *analysis) packageDirs() ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(a.root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != a.root && (skipDir(d.Name()) || fileExists(filepath.Join(p, "go.mod"))) {
			return filepath.SkipDir
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
				dirs = append(dirs, p)
				break
			}
		}
		return nil
	})
	return dirs, err
}

// importsProvider reports whether a file imports the root package of a
// module with a contract other than its own.
func (c *contractCheck) importsProvider(f *ast.File) bool {
	file := c.fset.Position(f.Pos()).Filename
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if m, ok := c.providers[p]; ok && !inside(file, m.dir) {
			return true
		}
	}
	return false
}

// inside reports whether file is in dir or under it.
func inside(file, dir string) bool {
	return strings.HasPrefix(file, dir+string(filepath.Separator))
}

// loadExports asks the go command for the export data of every package
// the project and its tests import.
func (c *contractCheck) loadExports() error {
	goTool := "go"
	if root := runtime.GOROOT(); root != "" {
		if p := filepath.Join(root, "bin", "go"); fileExists(p) {
			goTool = p
		}
	}
	cmd := exec.Command(goTool, "list", "-e", "-export", "-deps", "-test", "-json=ImportPath,Export", "./...")
	cmd.Dir = c.a.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(stderr.String())
		if i := strings.IndexByte(said, '\n'); i > 0 {
			said = said[:i]
		}
		if said == "" {
			return fmt.Errorf("go list: %w", err)
		}
		return fmt.Errorf("go list: %s", said)
	}
	c.exports = map[string]string{}
	dec := json.NewDecoder(&stdout)
	for {
		var p struct{ ImportPath, Export string }
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("go list: %w", err)
		}
		// A test variant ("p [q.test]") is not what other packages import.
		if p.Export != "" && !strings.Contains(p.ImportPath, " ") {
			c.exports[p.ImportPath] = p.Export
		}
	}
	return nil
}

func (c *contractCheck) lookup(importPath string) (io.ReadCloser, error) {
	file, ok := c.exports[importPath]
	if !ok {
		return nil, fmt.Errorf("no export data for %s", importPath)
	}
	return os.Open(file)
}

// Import implements types.Importer: a package of the project from its
// sources, any other from its export data.
func (c *contractCheck) Import(importPath string) (*types.Package, error) {
	if p, ok := c.pkgs[importPath]; ok {
		return p, nil
	}
	if files, ok := c.files[importPath]; ok && len(files) > 0 {
		if c.checking[importPath] {
			return nil, fmt.Errorf("import cycle through %s", importPath)
		}
		c.checking[importPath] = true
		p, err := c.typeCheck(importPath, files, nil)
		delete(c.checking, importPath)
		if err != nil {
			return nil, err
		}
		c.pkgs[importPath] = p
		return p, nil
	}
	return c.gc.Import(importPath)
}

// typeCheck checks the files of one package. Errors are tolerated — what
// does not resolve is not judged, a miss rather than a false alarm; the
// compiler reports them — unless nothing could be checked.
func (c *contractCheck) typeCheck(importPath string, files []*ast.File, info *types.Info) (*types.Package, error) {
	conf := types.Config{Importer: c, Error: func(error) {}}
	p, err := conf.Check(importPath, c.fset, files, info)
	if p == nil {
		return nil, err
	}
	return p, nil
}

// inspect judges every use of a name of a module with a contract in files.
func (c *contractCheck) inspect(files []*ast.File, info *types.Info) {
	for _, f := range files {
		file := c.fset.Position(f.Pos()).Filename
		rel := c.a.rel(file)
		if _, ok := c.a.commentOnly[rel]; !ok {
			// The directives of a file outside the modules, or of a test.
			src, err := os.ReadFile(file)
			if err == nil {
				c.a.markCommentLines(rel, string(src), "//")
				for _, group := range f.Comments {
					for _, cm := range group.List {
						text := strings.TrimPrefix(cm.Text, "//")
						text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
						c.a.directive(rel, c.fset.Position(cm.Pos()).Line, text)
					}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if obj := info.Uses[x]; obj != nil {
					c.judge(file, x.Pos(), obj, c.spell(obj, x, info))
				}
			case *ast.SelectorExpr:
				// The embedded fields a promoted field or method is reached
				// through.
				if s := info.Selections[x]; s != nil && len(s.Index()) > 1 {
					t := s.Recv()
					for _, i := range s.Index()[:len(s.Index())-1] {
						st, ok := deref(t).Underlying().(*types.Struct)
						if !ok || i >= st.NumFields() {
							break
						}
						field := st.Field(i)
						c.judge(file, x.Sel.Pos(), field, typeName(t)+"."+field.Name())
						t = field.Type()
					}
				}
			}
			return true
		})
		var funcs []*types.Signature // the enclosing functions, for return statements
		ast.Inspect(f, func(n ast.Node) bool { return c.conversions(file, n, info, &funcs) })
	}
}

// conversions judges the values of modules converted to an interface in
// n: an argument, an assignment, a variable, a result, a value sent, an
// element of a composite literal, an explicit conversion. It returns true
// to go on into n, false for a function, which it inspects itself.
func (c *contractCheck) conversions(file string, n ast.Node, info *types.Info, funcs *[]*types.Signature) bool {
	to := func(e ast.Expr, target types.Type) {
		if target != nil {
			c.converted(file, e, info.TypeOf(e), target)
		}
	}
	switch x := n.(type) {
	case *ast.FuncLit:
		sig, _ := info.TypeOf(x).(*types.Signature)
		*funcs = append(*funcs, sig)
		ast.Inspect(x.Body, func(m ast.Node) bool { return c.conversions(file, m, info, funcs) })
		*funcs = (*funcs)[:len(*funcs)-1]
		return false
	case *ast.FuncDecl:
		if x.Body == nil {
			return false
		}
		var sig *types.Signature
		if obj := info.Defs[x.Name]; obj != nil {
			sig, _ = obj.Type().(*types.Signature)
		}
		*funcs = append(*funcs, sig)
		ast.Inspect(x.Body, func(m ast.Node) bool { return c.conversions(file, m, info, funcs) })
		*funcs = (*funcs)[:len(*funcs)-1]
		return false
	case *ast.CallExpr:
		fun := info.Types[x.Fun]
		if fun.IsType() {
			if len(x.Args) == 1 {
				to(x.Args[0], fun.Type)
			}
			return true
		}
		if fun.IsBuiltin() {
			return true
		}
		sig, ok := types.Unalias(fun.Type).(*types.Signature)
		if !ok {
			if fun.Type != nil {
				sig, ok = fun.Type.Underlying().(*types.Signature)
			}
			if !ok {
				return true
			}
		}
		params := sig.Params()
		for i, arg := range x.Args {
			switch {
			case sig.Variadic() && i >= params.Len()-1 && x.Ellipsis == token.NoPos:
				if s, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
					to(arg, s.Elem())
				}
			case i < params.Len():
				to(arg, params.At(i).Type())
			}
		}
	case *ast.AssignStmt:
		if x.Tok == token.ASSIGN && len(x.Lhs) == len(x.Rhs) {
			for i := range x.Lhs {
				to(x.Rhs[i], info.TypeOf(x.Lhs[i]))
			}
		}
	case *ast.ValueSpec:
		if x.Type != nil && len(x.Names) == len(x.Values) {
			for _, v := range x.Values {
				to(v, info.TypeOf(x.Type))
			}
		}
	case *ast.ReturnStmt:
		if len(*funcs) == 0 {
			return true
		}
		if sig := (*funcs)[len(*funcs)-1]; sig != nil && sig.Results().Len() == len(x.Results) {
			for i, r := range x.Results {
				to(r, sig.Results().At(i).Type())
			}
		}
	case *ast.SendStmt:
		if ch, ok := typeUnder(info.TypeOf(x.Chan)).(*types.Chan); ok {
			to(x.Value, ch.Elem())
		}
	case *ast.CompositeLit:
		switch t := typeUnder(deref(info.TypeOf(x))).(type) {
		case *types.Struct:
			for i, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						for j := 0; j < t.NumFields(); j++ {
							if t.Field(j).Name() == key.Name {
								to(kv.Value, t.Field(j).Type())
							}
						}
					}
				} else if i < t.NumFields() {
					to(el, t.Field(i).Type())
				}
			}
		case *types.Slice:
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					el = kv.Value
				}
				to(el, t.Elem())
			}
		case *types.Array:
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					el = kv.Value
				}
				to(el, t.Elem())
			}
		case *types.Map:
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					to(kv.Key, t.Key())
					to(kv.Value, t.Elem())
				}
			}
		}
	}
	return true
}

// converted judges a value of type from converted to the type target:
// when target is an interface and from is a type of a module, the methods
// of from that satisfy the interface are used.
func (c *contractCheck) converted(file string, e ast.Expr, from, target types.Type) {
	if from == nil || target == nil {
		return
	}
	iface, ok := target.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 || types.IsInterface(from) {
		return
	}
	named, ok := types.Unalias(deref(from)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return
	}
	if _, ok := c.providers[named.Obj().Pkg().Path()]; !ok {
		return
	}
	for i := 0; i < iface.NumMethods(); i++ {
		m := iface.Method(i)
		obj, _, _ := types.LookupFieldOrMethod(from, true, m.Pkg(), m.Name())
		if obj == nil {
			continue
		}
		c.judgeAs(file, e.Pos(), obj, "its method "+m.Name(), typeString(from), typeString(target))
	}
}

// judge reports the use of obj at pos in file when obj is a name of a
// module with a contract, the file is outside that module and obj is
// declared neither in its api.go nor in its module.go.
func (c *contractCheck) judge(file string, pos token.Pos, obj types.Object, name string) {
	c.judgeAs(file, pos, obj, name, "", "")
}

// judgeAs is judge for a method of a value of type from converted to the
// interface as.
func (c *contractCheck) judgeAs(file string, pos token.Pos, obj types.Object, name, from, as string) {
	if _, ok := obj.(*types.PkgName); ok {
		return
	}
	switch o := obj.(type) {
	case *types.Func:
		obj = o.Origin()
	case *types.Var:
		obj = o.Origin()
	}
	if obj.Pkg() == nil || !obj.Pos().IsValid() {
		return
	}
	m, ok := c.providers[obj.Pkg().Path()]
	if !ok || inside(file, m.dir) {
		return
	}
	decl := c.fset.Position(obj.Pos())
	if filepath.Dir(decl.Filename) == m.dir && slices.Contains(contractFiles, filepath.Base(decl.Filename)) {
		return
	}
	at := c.fset.Position(pos)
	rel := c.a.rel(file)
	// One finding per line and module: a type and its fields on one line
	// have one fix.
	key := fmt.Sprintf("%s:%d:%s", rel, at.Line, m.name)
	if c.seen[key] {
		return
	}
	c.seen[key] = true

	user, who := c.a.moduleOf(file), rel
	if user != "" {
		who = user
	}
	what := fmt.Sprintf("%s uses %s (%s:%d)", who, name, c.a.rel(decl.Filename), decl.Line)
	if as != "" {
		what = fmt.Sprintf("%s converts %s to %s, which uses %s (%s:%d)", who, from, as, name, c.a.rel(decl.Filename), decl.Line)
	}
	c.a.violate(Violation{Rule: RuleContract, File: rel, Line: at.Line, Module: user, Other: m.name,
		Message: fmt.Sprintf("%s, which is not in the contract of %s: outside internal/%s, only what internal/%s/api.go declares may be used, "+
			"and what internal/%s/module.go declares to assemble the module (New, Module). "+
			"Declare what is needed in internal/%s/api.go — a type of the contract, a method of Module mapped from the service — or stop using it.",
			what, m.name, m.name, m.name, m.name, m.name)})
}

// moduleOf is the module whose directory holds file, or "".
func (a *analysis) moduleOf(file string) string {
	for _, name := range a.names {
		if inside(file, a.modules[name].dir) {
			return name
		}
	}
	return ""
}

// spell is how a name is written in a message: users.UserResponse,
// users.Module.Rename, users.User.Name.
func (c *contractCheck) spell(obj types.Object, id *ast.Ident, info *types.Info) string {
	pkg := ""
	if obj.Pkg() != nil {
		pkg = obj.Pkg().Name() + "."
	}
	switch o := obj.(type) {
	case *types.Func:
		if sig, ok := o.Type().(*types.Signature); ok && sig.Recv() != nil {
			return typeName(sig.Recv().Type()) + "." + o.Name()
		}
	case *types.Var:
		if o.IsField() {
			for sel, s := range info.Selections {
				if sel.Sel == id {
					return typeName(s.Recv()) + "." + o.Name()
				}
			}
			if owner := fieldOwner(o); owner != "" {
				return owner + "." + o.Name()
			}
			return pkg + o.Name()
		}
	}
	return pkg + obj.Name()
}

// fieldOwner is the named type of the package of field that declares it,
// or "".
func fieldOwner(field *types.Var) string {
	scope := field.Pkg().Scope()
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		if st, ok := tn.Type().Underlying().(*types.Struct); ok {
			for i := 0; i < st.NumFields(); i++ {
				if st.Field(i) == field {
					return typeName(tn.Type())
				}
			}
		}
	}
	return ""
}

// typeName is the name of a named type, or of the type a pointer points
// to, with its package: users.Module.
func typeName(t types.Type) string {
	if n, ok := types.Unalias(deref(t)).(*types.Named); ok {
		if p := n.Obj().Pkg(); p != nil {
			return p.Name() + "." + n.Obj().Name()
		}
		return n.Obj().Name()
	}
	return typeString(t)
}

func typeString(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return path.Base(p.Path()) })
}

func deref(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func typeUnder(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	return t.Underlying()
}
