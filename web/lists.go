package web

import (
	"encoding"
	"encoding/json"
	"reflect"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// A list is an array in the OpenAPI document, never null, unless its member
// says nullable:"true" (huma.DefaultArrayNullable, set in problem.go). The
// JSON encoder writes a nil slice as null all the same, so a response would
// say what its schema forbids, and a client generated from the document
// would fail on it. listFiller closes the gap: right before a response body
// is written, every nil slice that the document declares an array is
// replaced with an empty one.
//
// What it leaves alone: a member tagged nullable:"true" (null is allowed
// there) or omitempty (a nil slice is left out, not written as null); a
// []byte, which is a base64 string; maps and interfaces as a whole; a type
// that writes its own JSON (json.Marshaler, encoding.TextMarshaler) — except
// Page, whose items are filled like any other member. The value a handler
// returned is never changed: what needs filling is copied.
type listFiller struct {
	// mayHold caches, per type, whether a value of it can hold a nil list
	// to fill; most response types cannot, and are passed through as they
	// are.
	mayHold sync.Map // reflect.Type → bool
}

// transform is a huma.Transformer.
func (f *listFiller) transform(_ huma.Context, _ string, v any) (any, error) {
	if v == nil {
		return v, nil
	}
	rv := reflect.ValueOf(v)
	if !f.canHold(rv.Type()) {
		return v, nil
	}
	if out, changed := f.fillMember(rv, true); changed {
		return out.Interface(), nil
	}
	return v, nil
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// writesItself reports whether values of t are written by a method of
// their own, which the filler must not look into. Page is the exception:
// its MarshalJSON only fills its own items, so the items are filled here.
func writesItself(t reflect.Type) bool {
	if t.PkgPath() == webPkg && strings.HasPrefix(t.Name(), "Page[") {
		return false
	}
	p := reflect.PointerTo(t)
	return t.Implements(jsonMarshaler) || p.Implements(jsonMarshaler) ||
		t.Implements(textMarshaler) || p.Implements(textMarshaler)
}

// isList reports whether t is a slice the document declares an array.
func isList(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() != reflect.Uint8
}

// canHold reports whether a value of type t can hold a nil list to fill.
func (f *listFiller) canHold(t reflect.Type) bool {
	if known, ok := f.mayHold.Load(t); ok {
		return known.(bool)
	}
	result := canHold(t, map[reflect.Type]bool{})
	f.mayHold.Store(t, result)
	return result
}

func canHold(t reflect.Type, visiting map[reflect.Type]bool) bool {
	if visiting[t] {
		// A type that refers to itself: whatever it holds is found where
		// the recursion started.
		return false
	}
	visiting[t] = true
	defer delete(visiting, t)

	switch t.Kind() {
	case reflect.Pointer, reflect.Array, reflect.Map:
		return canHold(t.Elem(), visiting)
	case reflect.Slice:
		return isList(t)
	case reflect.Struct:
		if writesItself(t) {
			return false
		}
		for i := range t.NumField() {
			field := t.Field(i)
			if _, ok := member(field); ok && canHold(field.Type, visiting) {
				return true
			}
		}
	}
	return false
}

// member reports whether a field of a struct is written to JSON, and
// whether a nil list in it must be filled.
func member(field reflect.StructField) (fill, ok bool) {
	if !field.IsExported() {
		return false, false
	}
	name, opts, _ := strings.Cut(field.Tag.Get("json"), ",")
	if name == "-" && opts == "" {
		return false, false
	}
	omitempty := false
	for opt := range strings.SplitSeq(opts, ",") {
		if opt == "omitempty" || opt == "omitzero" {
			omitempty = true
		}
	}
	return !omitempty && field.Tag.Get("nullable") != "true", true
}

// fill returns v with its nil lists filled, and whether anything was: when
// nothing was, v itself is returned, and when something was, a copy.
func (f *listFiller) fill(v reflect.Value) (reflect.Value, bool) {
	t := v.Type()
	if !f.canHold(t) {
		return v, false
	}
	switch t.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v, false
		}
		inner, changed := f.fill(v.Elem())
		if !changed {
			return v, false
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(inner)
		return p, true

	case reflect.Slice:
		if v.IsNil() {
			return v, false // the caller decides whether this one is filled
		}
		var out reflect.Value
		for i := range v.Len() {
			item, changed := f.fillMember(v.Index(i), true)
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.MakeSlice(t, v.Len(), v.Len())
				reflect.Copy(out, v)
			}
			out.Index(i).Set(item)
		}
		return out, out.IsValid()

	case reflect.Array:
		var out reflect.Value
		for i := range v.Len() {
			item, changed := f.fillMember(v.Index(i), true)
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.New(t).Elem()
				out.Set(v)
			}
			out.Index(i).Set(item)
		}
		return out, out.IsValid()

	case reflect.Map:
		if v.IsNil() {
			return v, false
		}
		var out reflect.Value
		iter := v.MapRange()
		for iter.Next() {
			if _, changed := f.fillMember(iter.Value(), true); changed {
				out = reflect.MakeMapWithSize(t, v.Len())
				break
			}
		}
		if !out.IsValid() {
			return v, false
		}
		iter = v.MapRange()
		for iter.Next() {
			value, _ := f.fillMember(iter.Value(), true)
			out.SetMapIndex(iter.Key(), value)
		}
		return out, true

	case reflect.Struct:
		var out reflect.Value
		for i := range t.NumField() {
			fill, ok := member(t.Field(i))
			if !ok {
				continue
			}
			value, changed := f.fillMember(v.Field(i), fill)
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.New(t).Elem()
				out.Set(v)
			}
			out.Field(i).Set(value)
		}
		return out, out.IsValid()
	}
	return v, false
}

// fillMember fills a member, an item or a value of a map: a nil list
// becomes an empty one when fill says so, anything else is filled inside.
func (f *listFiller) fillMember(v reflect.Value, fill bool) (reflect.Value, bool) {
	if fill && isList(v.Type()) && v.IsNil() {
		return reflect.MakeSlice(v.Type(), 0, 0), true
	}
	return f.fill(v)
}
