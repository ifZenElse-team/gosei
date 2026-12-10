package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
)

// The functions here change the Go sources of a project the generator
// wrote earlier. Each one looks for a specific place — the web.New call,
// the Config struct — and, when the place is not there any more because the
// file was reworked, returns an error and changes nothing: the caller then
// tells the user what to add by hand.

// addImport adds an import to the parenthesised import block of a file.
// It joins the group of imports that start with groupPrefix, and starts a
// new group at the end when there is none. An import that is already there
// is left alone.
func addImport(src []byte, importPath, groupPrefix string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	if len(file.Imports) == 0 {
		return nil, errors.New("the file has no import block")
	}
	var last, lastInGroup *ast.ImportSpec
	for _, imp := range file.Imports {
		value := strings.Trim(imp.Path.Value, `"`)
		if value == importPath {
			return src, nil
		}
		last = imp
		if strings.HasPrefix(value, groupPrefix) {
			lastInGroup = imp
		}
	}
	// The imports must be in one parenthesised block for a line to be added.
	decl, ok := file.Decls[0].(*ast.GenDecl)
	if !ok || !decl.Lparen.IsValid() {
		return nil, errors.New("the imports are not in a parenthesised block")
	}

	at, line := fset.Position(last.End()).Offset, "\n\n\t\""+importPath+"\""
	if lastInGroup != nil {
		at, line = fset.Position(lastInGroup.End()).Offset, "\n\t\""+importPath+"\""
	}
	return splice(src, at, line), nil
}

// addCallArgument appends an argument to the first call of pkg.fn in the
// file: addCallArgument(src, "web", "New", "web.WithFrontend(…)").
func addCallArgument(src []byte, pkg, fn, argument string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	var call *ast.CallExpr
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && call == nil && isSelector(c.Fun, pkg, fn) {
			call = c
		}
		return call == nil
	})
	if call == nil {
		return nil, fmt.Errorf("no call of %s.%s", pkg, fn)
	}
	if len(call.Args) == 0 {
		return splice(src, fset.Position(call.Rparen).Offset, argument), nil
	}
	// After the last argument; a call spread over several lines already
	// ends with a comma there, and gets one after the new argument too.
	end := fset.Position(call.Args[len(call.Args)-1].End()).Offset
	rparen := fset.Position(call.Rparen).Offset
	if between := bytes.TrimSpace(src[end:rparen]); bytes.HasPrefix(between, []byte(",")) {
		return splice(src, end+bytes.IndexByte(src[end:rparen], ',')+1, "\n"+argument+","), nil
	}
	return splice(src, end, ", "+argument), nil
}

// addAfterAssignment inserts statements right after the first statement
// that assigns the result of pkg.fn(…): after "app := gosei.New(cfg.App)".
func addAfterAssignment(src []byte, pkg, fn, statements string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	var stmt *ast.AssignStmt
	ast.Inspect(file, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || stmt != nil || len(a.Rhs) != 1 {
			return stmt == nil
		}
		if c, ok := a.Rhs[0].(*ast.CallExpr); ok && isSelector(c.Fun, pkg, fn) {
			stmt = a
		}
		return stmt == nil
	})
	if stmt == nil {
		return nil, fmt.Errorf("no assignment of %s.%s(…)", pkg, fn)
	}
	return splice(src, fset.Position(stmt.End()).Offset, "\n"+statements), nil
}

// addToAssembly inserts statements where the assembly of the application
// starts: at the top of func assemble, in a project whose main.go has one,
// and right after "app := gosei.New(…)" in one that assembles in main.
func addToAssembly(src []byte, statements string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "assemble" && fn.Body != nil {
			return splice(src, fset.Position(fn.Body.Lbrace).Offset+1, statements), nil
		}
	}
	return addAfterAssignment(src, "gosei", "New", statements)
}

// addBeforeAssemble inserts statements before the call of assemble in a
// test of the project: "\tcfg.Database = datatest.Config(t)\n" before
// "\tassemble(app, cfg)\n" in main_test.go.
func addBeforeAssemble(src []byte, statements string) ([]byte, error) {
	call := []byte("\tassemble(app, cfg)\n")
	at := bytes.Index(src, call)
	if at < 0 {
		return nil, errors.New("no call assemble(app, cfg)")
	}
	return splice(src, at, statements), nil
}

// addBeforeStatement inserts text before the first statement of a function
// body that contains a call of pkg.fn — before "app.Use(web.New(…))" — and
// before the comment lines right above that statement, which belong to it.
// text is inserted at the start of the first of those lines, after its
// indentation, so it ends with the indentation of the next line.
func addBeforeStatement(src []byte, pkg, fn, text string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	var stmt ast.Stmt
	ast.Inspect(file, func(n ast.Node) bool {
		block, ok := n.(*ast.BlockStmt)
		if !ok || stmt != nil {
			return stmt == nil
		}
		for _, s := range block.List {
			found := false
			ast.Inspect(s, func(m ast.Node) bool {
				if c, ok := m.(*ast.CallExpr); ok && isSelector(c.Fun, pkg, fn) {
					found = true
				}
				return !found
			})
			if found {
				if _, nested := s.(*ast.BlockStmt); !nested {
					stmt = s
				}
				break
			}
		}
		return stmt == nil
	})
	if stmt == nil {
		return nil, fmt.Errorf("no statement with a call of %s.%s", pkg, fn)
	}
	at := fset.Position(stmt.Pos()).Offset
	// Up over the comment lines that sit right above the statement.
	for {
		lineStart := bytes.LastIndexByte(src[:at], '\n') + 1
		prevEnd := lineStart - 1
		if prevEnd <= 0 {
			break
		}
		prevStart := bytes.LastIndexByte(src[:prevEnd], '\n') + 1
		line := bytes.TrimSpace(src[prevStart:prevEnd])
		if !bytes.HasPrefix(line, []byte("//")) {
			break
		}
		at = prevStart + bytes.Index(src[prevStart:prevEnd], []byte("//"))
	}
	return splice(src, at, text), nil
}

// addStructField adds a field at the end of the struct type named typeName.
func addStructField(src []byte, typeName, field string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	var body *ast.StructType
	ast.Inspect(file, func(n ast.Node) bool {
		if spec, ok := n.(*ast.TypeSpec); ok && spec.Name.Name == typeName {
			body, _ = spec.Type.(*ast.StructType)
		}
		return body == nil
	})
	if body == nil {
		return nil, fmt.Errorf("no struct type %s", typeName)
	}
	return splice(src, fset.Position(body.Fields.Closing).Offset, field+"\n"), nil
}

// declares reports whether the file declares a variable with the name, with
// ":=" or "var".
func declares(src []byte, name string) bool {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return false
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			if v.Tok == token.DEFINE {
				for _, lhs := range v.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
						found = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, id := range v.Names {
				if id.Name == name {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func splice(src []byte, at int, text string) []byte {
	out := make([]byte, 0, len(src)+len(text))
	out = append(out, src[:at]...)
	out = append(out, text...)
	return append(out, src[at:]...)
}

// formatted runs gofmt over the result of a chain of edits, so that an edit
// that produced something that does not parse is caught before it is
// written.
func formatted(src []byte) ([]byte, error) {
	out, err := format.Source(src)
	if err != nil {
		return nil, fmt.Errorf("the edited file does not parse: %w", err)
	}
	return out, nil
}

// addAfterUse inserts statements right after the first statement that
// registers the variable name as a module: after "app.Use(db)".
func addAfterUse(src []byte, name, statements string) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, err
	}
	var stmt *ast.ExprStmt
	ast.Inspect(file, func(n ast.Node) bool {
		e, ok := n.(*ast.ExprStmt)
		if !ok || stmt != nil {
			return stmt == nil
		}
		c, ok := e.X.(*ast.CallExpr)
		if !ok || !isSelector(c.Fun, "app", "Use") || len(c.Args) != 1 {
			return true
		}
		if id, ok := c.Args[0].(*ast.Ident); ok && id.Name == name {
			stmt = e
		}
		return stmt == nil
	})
	if stmt == nil {
		return nil, fmt.Errorf("no app.Use(%s)", name)
	}
	return splice(src, fset.Position(stmt.End()).Offset, "\n"+statements), nil
}

// addAfterModules inserts statements right after the statement that
// registers the modules — the app.Use call holding the line
// "// gosei:modules".
func addAfterModules(src []byte, statements string) ([]byte, error) {
	marker := bytes.Index(src, []byte(modulesMarker))
	if marker < 0 {
		return nil, fmt.Errorf("no %q marker", modulesMarker)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var stmt *ast.ExprStmt
	ast.Inspect(file, func(n ast.Node) bool {
		e, ok := n.(*ast.ExprStmt)
		if !ok || stmt != nil {
			return stmt == nil
		}
		c, ok := e.X.(*ast.CallExpr)
		if ok && isSelector(c.Fun, "app", "Use") &&
			fset.Position(e.Pos()).Offset < marker && marker < fset.Position(e.End()).Offset {
			stmt = e
		}
		return stmt == nil
	})
	if stmt == nil {
		return nil, fmt.Errorf("the %q marker is not inside an app.Use call", modulesMarker)
	}
	return splice(src, fset.Position(stmt.End()).Offset, "\n"+statements), nil
}

// callsFunction reports whether the file calls pkg.fn anywhere.
func callsFunction(src []byte, pkg, fn string) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "", src, 0)
	if err != nil {
		return false
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && isSelector(c.Fun, pkg, fn) {
			found = true
		}
		return !found
	})
	return found
}
