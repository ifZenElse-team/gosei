package web

import (
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
)

const (
	humaPkg = "github.com/danielgtaylor/huma"
	webPkg  = "github.com/ifzenelse-team/gosei/web"
)

func (s *Server) humaConfig() huma.Config {
	cfg := huma.DefaultConfig(s.title, s.version)
	cfg.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", schemaName)
	// uuid.UUID is a byte array to reflection; in the API it is a string of
	// format uuid, which Huma checks before the body is decoded.
	cfg.Components.Schemas.RegisterTypeAlias(reflect.TypeFor[uuid.UUID](), reflect.TypeFor[uuidString]())
	// No "$schema" member injected into response bodies.
	cfg.CreateHooks = nil
	// A query parameter the operation does not declare is invalid input,
	// like an unknown member of a body: "pagesize" or an obsolete "limit"
	// must not silently return the first page. It concerns operations
	// only; the probes, the documentation and plain routes take any query.
	cfg.RejectUnknownQueryParameters = true
	cfg.Transformers = append(cfg.Transformers, s.finishProblem, s.lists.transform)
	for _, url := range s.servers {
		cfg.Servers = append(cfg.Servers, &huma.Server{URL: url})
	}
	if !s.cfg.Docs {
		cfg.OpenAPIPath = ""
		cfg.DocsPath = ""
		cfg.SchemasPath = ""
	}
	return cfg
}

// documentProblem puts the error response into the components of the
// document, as the reusable response "Problem". Every error response is a
// Problem, of an operation or not (an unknown path, a method that is not
// allowed), so the document describes it even when no operation refers to
// it: clients take their error type from it. Huma leaves out schemas nothing
// refers to; the response is what refers to this one.
func documentProblem(doc *huma.OpenAPI) {
	if doc.Components.Responses == nil {
		doc.Components.Responses = map[string]*huma.Response{}
	}
	doc.Components.Responses["Problem"] = &huma.Response{
		Description: "Error",
		Content: map[string]*huma.MediaType{
			ProblemContentType: {Schema: doc.Components.Schemas.Schema(reflect.TypeFor[Problem](), true, "Problem")},
		},
	}
}

// schemaName names a type in the OpenAPI document.
//
// Huma uses the bare Go type name and panics when two packages declare the
// same one — which is the normal state of a modular monolith, where every
// module has its own CreateRequest. So the name is prefixed with the package
// name, unless it already starts with it as a word (withPackage):
// orders.CreateRequest becomes OrdersCreateRequest, while
// template.TemplateResponse stays as it is.
//
// A package in the closed part of a module — an import path of the form
// …/internal/orders/internal/core — is named after the module, orders: every
// module's closed part may be called core, and the module is what tells
// their types apart.
//
// Type arguments of generics are named by the same rule, so Page[a.Ref] and
// Page[b.Ref] are different schemas. Types of Huma and of this package keep
// their bare names.
func schemaName(t reflect.Type, hint string) string {
	name := huma.DefaultSchemaNamer(t, hint)
	base := t
	for base.Kind() == reflect.Pointer || base.Kind() == reflect.Slice {
		base = base.Elem()
	}
	pkgPath := base.PkgPath()
	if pkgPath == "" || strings.HasPrefix(pkgPath, humaPkg) {
		return name
	}
	if strings.Contains(base.Name(), "[") && name == huma.DefaultSchemaNamer(base, hint) {
		name = genericSchemaName(base.Name())
	}
	if pkgPath == webPkg {
		return name
	}
	return withPackage(packageName(pkgPath), name)
}

// packageName is the name a schema of the package is prefixed with: the
// module for a package in its closed part (…/internal/orders/internal/core
// is orders), otherwise the last element of the import path, skipping a
// major version suffix ("github.com/gofiber/fiber/v3" → "fiber").
func packageName(pkgPath string) string {
	if module := closedModule(pkgPath); module != "" {
		return module
	}
	return lastElement(pkgPath)
}

// closedModule is the module whose closed part holds the package: the
// element after the first "internal" of the import path, when another
// "internal" follows it; "" otherwise.
func closedModule(pkgPath string) string {
	parts := strings.Split(pkgPath, "/")
	for i, part := range parts {
		if part != "internal" {
			continue
		}
		if i+2 < len(parts) && slices.Contains(parts[i+2:], "internal") {
			return parts[i+1]
		}
		return ""
	}
	return ""
}

// lastElement is the last element of an import path, skipping a major
// version suffix: "github.com/gofiber/fiber/v3" → "fiber".
func lastElement(pkgPath string) string {
	base := path.Base(pkgPath)
	if isMajorVersion(base) {
		if dir := path.Dir(pkgPath); dir != "." && dir != "/" {
			return path.Base(dir)
		}
	}
	return base
}

func isMajorVersion(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	_, err := strconv.Atoi(s[1:])
	return err == nil
}

// withPackage prefixes a schema name with the capitalised package name,
// unless the name already starts with it as a word: the package name
// capitalised, or all upper-case as acronyms are, compared case-sensitively
// and followed by an upper-case letter or nothing. In package forms,
// FormsListResponse stays as it is, while FormSummaryResponse — which starts
// with "Forms" only letter by letter — becomes FormsFormSummaryResponse.
func withPackage(pkg, name string) string {
	for _, prefix := range []string{capitalize(pkg), strings.ToUpper(pkg)} {
		rest, ok := strings.CutPrefix(name, prefix)
		if ok && (rest == "" || rest[0] >= 'A' && rest[0] <= 'Z') {
			return name
		}
	}
	return capitalize(pkg) + name
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// genericSchemaName turns the reflect name of a generic instance into a
// schema name: "Page[example.com/x/items.Ref,int]" → "PageItemsRefInt".
func genericSchemaName(typeName string) string {
	open := strings.IndexByte(typeName, '[')
	if open < 0 || !strings.HasSuffix(typeName, "]") {
		return capitalize(typeName)
	}
	name := typeName[:open]
	for _, arg := range splitTypeArgs(typeName[open+1 : len(typeName)-1]) {
		name += typeArgName(arg)
	}
	return name
}

func typeArgName(arg string) string {
	prefix := ""
	for {
		switch {
		case strings.HasPrefix(arg, "*"):
			arg = arg[1:]
			continue
		case strings.HasPrefix(arg, "[]"):
			arg, prefix = arg[2:], prefix+"List"
			continue
		}
		break
	}
	head := arg
	if i := strings.IndexByte(arg, '['); i >= 0 {
		head = arg[:i]
	}
	dot := strings.LastIndexByte(head, '.')
	if dot < 0 {
		return prefix + capitalize(genericSchemaName(arg))
	}
	pkgPath, typ := arg[:dot], genericSchemaName(arg[dot+1:])
	return prefix + withPackage(packageName(pkgPath), typ)
}

// splitTypeArgs splits a type argument list at top-level commas.
func splitTypeArgs(s string) []string {
	var args []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				args = append(args, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	return append(args, strings.TrimSpace(s[start:]))
}

// uuidString is how a uuid.UUID is described in the document: a string of
// format uuid. It stands for uuid.UUID in the schema registry (humaConfig),
// so the schema of a member, a parameter or an item of that type has the
// format, and a malformed value is invalid input at that member —
// "body.targetId", "path.id" — rather than a failure to decode the body.
//
// The registry looks the alias up by the type without its pointer, so a
// *uuid.UUID gets the same schema: like any member, it is nullable only
// when its tag says nullable:"true".
type uuidString string

// Schema implements huma.SchemaProvider.
func (uuidString) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Format: "uuid"}
}
