package web

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// schemaRegistry is the registry of the schemas of the OpenAPI document:
// Huma's, with one check in front of it.
//
// Huma refuses nullable:"true" on a member whose type is an object (a
// struct that is a schema of its own): it panics while it builds the
// schema, with a message that names neither the type that declares the
// member nor what to write instead. The registry looks at every type an
// operation brings before Huma does and stops the start with an error
// that names both, and the supported way: a struct whose blank field says
// nullable:"true" (`_ struct{} nullable:"true"`), which makes the object
// "object or null" wherever it is used (docs/http.md, "An object that may
// be null").
type schemaRegistry struct {
	huma.Registry
	aliases map[reflect.Type]bool
	checked map[reflect.Type]bool
}

func newSchemaRegistry(prefix string, namer func(reflect.Type, string) string) *schemaRegistry {
	return &schemaRegistry{
		Registry: huma.NewMapRegistry(prefix, namer),
		aliases:  map[reflect.Type]bool{},
		checked:  map[reflect.Type]bool{},
	}
}

// Schema checks the types t brings, then gives Huma's schema of it.
func (r *schemaRegistry) Schema(t reflect.Type, allowRef bool, hint string) *huma.Schema {
	if err := r.check(t, nil); err != nil {
		panic(err)
	}
	return r.Registry.Schema(t, allowRef, hint)
}

// RegisterTypeAlias records that t is documented as alias: what a member of
// type t may say is decided by alias.
func (r *schemaRegistry) RegisterTypeAlias(t, alias reflect.Type) {
	r.aliases[t] = true
	r.Registry.RegisterTypeAlias(t, alias)
}

// MarshalJSON writes the schemas, as Huma's registry does.
func (r *schemaRegistry) MarshalJSON() ([]byte, error) { return json.Marshal(r.Map()) }

// MarshalYAML writes the schemas, as Huma's registry does.
func (r *schemaRegistry) MarshalYAML() (any, error) { return r.Map(), nil }

// nullableObjectError is what the server does not start with when a
// member whose type is an object says nullable:"true".
type nullableObjectError struct {
	Struct reflect.Type // the type that declares the member
	Field  string       // the Go name of the member
	Object reflect.Type // the type of the member's object
}

func (e *nullableObjectError) Error() string {
	return fmt.Sprintf("the member %s of %s says nullable:\"true\", but its type %s is an object, "+
		"which cannot be nullable as a member (Huma documents \"null\" on scalars and lists only): "+
		"remove the tag and declare the field _ struct{} `nullable:\"true\"` in %s, "+
		"so that every member of that type may be null (docs/http.md, \"An object that may be null\")",
		e.Field, e.Struct, e.Object, e.Object.Name())
}

// check looks for a member that says nullable:"true" on an object in t and
// in every type t holds, each type once.
func (r *schemaRegistry) check(t reflect.Type, visiting map[reflect.Type]bool) error {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || r.checked[t] || r.aliases[t] || visiting[t] {
		return nil
	}
	if visiting == nil {
		visiting = map[reflect.Type]bool{}
	}
	visiting[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == "-" {
			continue
		}
		if f.Tag.Get("nullable") == "true" && r.isObject(f.Type) {
			obj := f.Type
			for obj.Kind() == reflect.Pointer {
				obj = obj.Elem()
			}
			return &nullableObjectError{Struct: t, Field: f.Name, Object: obj}
		}
		if err := r.check(f.Type, visiting); err != nil {
			return err
		}
	}
	r.checked[t] = true
	return nil
}

var (
	schemaProvider  = reflect.TypeFor[huma.SchemaProvider]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// isObject reports whether Huma documents a member of type t as a
// reference to an object schema of its own: a struct that is not
// time.Time, not an alias, and does not describe itself (SchemaProvider)
// or come from text (encoding.TextUnmarshaler).
func (r *schemaRegistry) isObject(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() || r.aliases[t] {
		return false
	}
	p := reflect.PointerTo(t)
	return !t.Implements(schemaProvider) && !p.Implements(schemaProvider) &&
		!t.Implements(textUnmarshaler) && !p.Implements(textUnmarshaler)
}
