package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Event is an event of the project: a type with a method EventName
// declared in the contract of a module, which is where the module that
// publishes an event declares it — the api.go of a module of one package,
// the root package of one with a closed part —; or declared in the closed
// part of the module, where its service publishes it, and named in the
// contract by a type alias (type Created = core.Created).
//
// Who publishes, subscribes and handles is read from the sources by
// convention, not by running the application: an event in the contract of
// a module is published by that module; a module subscribes to an event
// when it has a method Subscribe and a function of it takes the event as
// in a handler, func(ctx, E) error — an event the module declares and
// handles itself is one of another service; an event is public when main.go lists
// a value of it in outbox.WithBroker. What runs is in "events status" of
// the application.
type Event struct {
	Name        string   `json:"name"`        // its EventName, e.g. "orders.created"
	Type        string   `json:"type"`        // the Go type, e.g. "orders.Created"
	Publisher   string   `json:"publisher"`   // the module that declares it in its contract
	Subscribers []string `json:"subscribers"` // the modules that handle it, sorted
	Public      bool     `json:"public"`      // relayed to a broker: listed in outbox.WithBroker
	File        string   `json:"file"`        // where its EventName is declared
	Line        int      `json:"line"`
}

// named is a type of a module with a method EventName or JobName
// returning a constant.
type named struct {
	module string
	pkg    string // the import path of its package
	root   bool   // declared in the root package of the module
	typ    string
	name   string // what the method returns
	file   string
	line   int
}

// handlerRef is a function of a module that takes a named type of a
// package the way a handler does: func(ctx, E) error.
type handlerRef struct {
	module string
	pkg    string // the import path of the package of the type
	typ    string
}

// alias is a type alias in the root package of a module of a type of one
// of its own packages: type Created = core.Created.
type alias struct {
	pkg, typ             string // the root package and the name of the alias
	targetPkg, targetTyp string // the aliased type
}

// eventFacts is what readGoFile collects for the events and the jobs.
type eventFacts struct {
	events     []named
	aliases    []alias
	jobs       []named
	handlers   []handlerRef
	subscriber map[string]bool // modules with a method Subscribe
	public     map[[2]string]bool
	// typeFile is the file that declares a type, by package and name.
	typeFile map[[2]string]string
}

// packagePath is the import path of the package in the absolute dir.
func (a *analysis) packagePath(dir string) string {
	return path.Join(a.modulePath, filepath.ToSlash(a.rel(dir)))
}

// importNames maps the names a file refers to its imports by to their
// paths.
func importNames(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		out[name] = p
	}
	return out
}

// readEventFacts collects the events, the jobs, the handlers and the
// method Subscribe of one file of a module.
func (a *analysis) readEventFacts(m *moduleInfo, file string, fset *token.FileSet, f *ast.File) {
	dir := filepath.Dir(file)
	pkg := a.packagePath(dir)
	imports := importNames(f)
	ast.Inspect(f, func(n ast.Node) bool {
		var fn *ast.FuncType
		switch x := n.(type) {
		case *ast.TypeSpec:
			if a.facts.typeFile == nil {
				a.facts.typeFile = map[[2]string]string{}
			}
			a.facts.typeFile[[2]string{pkg, x.Name.Name}] = filepath.Base(file)
			// The contract names a type of the module's closed part.
			if sel, ok := x.Type.(*ast.SelectorExpr); ok && x.Assign.IsValid() && dir == m.dir {
				if id, ok := sel.X.(*ast.Ident); ok && strings.HasPrefix(imports[id.Name], pkg+"/") {
					a.facts.aliases = append(a.facts.aliases, alias{pkg: pkg, typ: x.Name.Name, targetPkg: imports[id.Name], targetTyp: sel.Sel.Name})
				}
			}
		case *ast.FuncDecl:
			fn = x.Type
			if x.Recv != nil && len(x.Recv.List) == 1 {
				switch x.Name.Name {
				case "Subscribe":
					a.facts.subscriber[m.name] = true
				case "EventName", "JobName":
					if lit, ok := returnsConstant(x); ok {
						d := named{module: m.name, pkg: pkg, root: dir == m.dir, typ: receiverType(x.Recv.List[0].Type),
							name: lit, file: a.rel(file), line: fset.Position(x.Pos()).Line}
						if x.Name.Name == "EventName" {
							a.facts.events = append(a.facts.events, d)
						} else {
							a.facts.jobs = append(a.facts.jobs, d)
						}
					}
				}
			}
		case *ast.FuncLit:
			fn = x.Type
		}
		if fn == nil || fn.Params == nil || fn.Results == nil || len(fn.Results.List) != 1 {
			return true
		}
		var params []ast.Expr
		for _, p := range fn.Params.List {
			for range max(len(p.Names), 1) {
				params = append(params, p.Type)
			}
		}
		if len(params) != 2 {
			return true
		}
		switch t := params[1].(type) {
		case *ast.Ident:
			a.facts.handlers = append(a.facts.handlers, handlerRef{module: m.name, pkg: pkg, typ: t.Name})
		case *ast.SelectorExpr:
			if x, ok := t.X.(*ast.Ident); ok && imports[x.Name] != "" {
				a.facts.handlers = append(a.facts.handlers, handlerRef{module: m.name, pkg: imports[x.Name], typ: t.Sel.Name})
			}
		}
		return true
	})
}

// readPublic finds the events main.go makes public: the values listed in
// a call of WithBroker, as in outbox.WithBroker(broker, orders.Created{}).
func (a *analysis) readPublic() error {
	files, err := goFiles(a.root)
	if err != nil {
		return err
	}
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			continue // a file that does not parse does not build either
		}
		imports := importNames(f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "WithBroker" {
				return true
			}
			for _, arg := range call.Args {
				lit, ok := arg.(*ast.CompositeLit)
				if !ok {
					continue
				}
				if sel, ok := lit.Type.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && imports[x.Name] != "" {
						a.facts.public[[2]string{imports[x.Name], sel.Sel.Name}] = true
					}
				}
			}
			return true
		})
	}
	return nil
}

// returnsConstant reports the string constant a method returns when its
// body is just that: return "orders.created".
func returnsConstant(fn *ast.FuncDecl) (string, bool) {
	if fn.Body == nil || len(fn.Body.List) != 1 || fn.Type.Params.NumFields() != 0 {
		return "", false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return "", false
	}
	lit, ok := ret.Results[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	return v, err == nil
}

// receiverType is the name of the type of a receiver: T of (T) or (*T).
func receiverType(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// events resolves the facts into the events of the project and what each
// module publishes, subscribes to and handles. An event published with
// no subscriber, and not public, is a note.
func (a *analysis) events() []Event {
	type key struct{ pkg, typ string }
	// An event of a closed part named in the contract by an alias is an
	// event of the contract, under the name of the alias.
	aliased := map[key]alias{}
	for _, al := range a.facts.aliases {
		aliased[key{al.targetPkg, al.targetTyp}] = al
	}
	for i, d := range a.facts.events {
		if al, ok := aliased[key{d.pkg, d.typ}]; ok {
			d.pkg, d.typ, d.root = al.pkg, al.typ, true
			a.facts.events[i] = d
		}
	}
	// In a module of one package, the contract is api.go: an event
	// declared elsewhere in the package is the module's own.
	for i, d := range a.facts.events {
		if d.root && a.modules[d.module].shape == Single && a.facts.typeFile[[2]string{d.pkg, d.typ}] != "api.go" {
			a.facts.events[i].root = false
		}
	}
	declared := map[key]named{}
	for _, d := range a.facts.events {
		declared[key{d.pkg, d.typ}] = d
	}
	subscribers := map[key]map[string]bool{}
	for _, h := range a.facts.handlers {
		d, ok := declared[key{h.pkg, h.typ}]
		if !ok || !a.facts.subscriber[h.module] {
			continue
		}
		if !d.root && d.module != h.module {
			continue // the internal type of another module cannot be named
		}
		k := key{d.pkg, d.typ}
		if subscribers[k] == nil {
			subscribers[k] = map[string]bool{}
		}
		subscribers[k][h.module] = true
	}

	out := []Event{}
	for _, d := range a.facts.events {
		k := key{d.pkg, d.typ}
		subs := sortedKeys(subscribers[k])
		info := a.modules[d.module]
		if slices.Contains(subs, d.module) {
			// An event a module declares and handles itself is one of
			// another service, which it subscribes to (events.OnExternal).
			info.external = append(info.external, d.name)
			continue
		}
		if !d.root {
			continue // not in the contract: nobody else can publish or handle it
		}
		e := Event{Name: d.name, Type: path.Base(d.pkg) + "." + d.typ, Publisher: d.module, Subscribers: subs,
			Public: a.facts.public[[2]string{d.pkg, d.typ}], File: d.file, Line: d.line}
		out = append(out, e)
		info.publishes = append(info.publishes, d.name)
		for _, s := range subs {
			a.modules[s].subscribes = append(a.modules[s].subscribes, d.name)
		}
		if len(subs) == 0 && !e.Public {
			a.notes = append(a.notes, Note{File: d.file, Line: d.line, Module: d.module,
				Message: fmt.Sprintf("%s publishes %s (%s) and no module subscribes to it: the outbox does not store an event nobody subscribes to, "+
					"so what is published before the first subscriber is deployed is never delivered to it. "+
					"\"events status\" counts how often it was published.", d.module, d.name, e.Type)})
		}
	}
	for _, d := range a.facts.jobs {
		a.modules[d.module].jobs = append(a.modules[d.module].jobs, d.name)
	}
	slices.SortFunc(out, func(x, y Event) int { return strings.Compare(x.Name, y.Name) })
	for _, m := range a.modules {
		for _, l := range []*[]string{&m.publishes, &m.subscribes, &m.external, &m.jobs} {
			slices.Sort(*l)
			*l = slices.Compact(*l)
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
