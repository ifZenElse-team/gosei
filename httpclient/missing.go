package httpclient

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// missing lists the members of data — JSON that decodes into t — that t
// needs and data lacks, by their paths below at: the fields that are neither
// a pointer nor tagged omitempty or omitzero. A type that decodes itself is
// not looked into.
func missing(t reflect.Type, data json.RawMessage, at string) []string {
	for t.Kind() == reflect.Pointer {
		if t.Implements(jsonUnmarshaler) {
			return nil
		}
		t = t.Elem()
	}
	if p := reflect.PointerTo(t); p.Implements(jsonUnmarshaler) || p.Implements(textUnmarshaler) || string(data) == "null" {
		return nil
	}
	var out []string
	switch t.Kind() {
	case reflect.Struct:
		var members map[string]json.RawMessage
		if json.Unmarshal(data, &members) != nil {
			return nil
		}
		for _, f := range fieldsOf(t) {
			path := f.name
			if at != "" {
				path = at + "." + f.name
			}
			if v, ok := member(members, f.name); ok {
				out = append(out, missing(f.typ, v, path)...)
			} else if f.needed {
				out = append(out, path)
			}
		}
	case reflect.Slice, reflect.Array:
		if !holdsStruct(t.Elem()) {
			return nil
		}
		var items []json.RawMessage
		if json.Unmarshal(data, &items) != nil {
			return nil
		}
		for i, item := range items {
			out = append(out, missing(t.Elem(), item, fmt.Sprintf("%s[%d]", at, i))...)
		}
	case reflect.Map:
		if !holdsStruct(t.Elem()) {
			return nil
		}
		var items map[string]json.RawMessage
		if json.Unmarshal(data, &items) != nil {
			return nil
		}
		for key, item := range items {
			out = append(out, missing(t.Elem(), item, fmt.Sprintf("%s[%q]", at, key))...)
		}
		slices.Sort(out)
	}
	return out
}

// holdsStruct reports whether a value of t may hold a struct: a list of
// numbers is not looked through.
func holdsStruct(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Struct:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return holdsStruct(t.Elem())
	}
	return false
}

// member finds the member encoding/json decodes into the field name: that
// name, or else one that differs in case only.
func member(members map[string]json.RawMessage, name string) (json.RawMessage, bool) {
	if v, ok := members[name]; ok {
		return v, true
	}
	for k, v := range members {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return nil, false
}

type field struct {
	name   string
	typ    reflect.Type
	needed bool
}

// fieldsOf returns the members encoding/json decodes into the struct t, in
// their order: its own, then those of the structs it embeds without a name,
// level by level — a member of an outer struct hides one of the same name
// below. What an embedded pointer holds is optional, like any pointer. Two
// members of one name at one level are nobody's; they are not needed.
func fieldsOf(t reflect.Type) []field {
	type level struct {
		t        reflect.Type
		optional bool
	}
	var out []field
	seen := map[reflect.Type]bool{t: true}
	at := map[string]int{} // name → its index in out
	for next := []level{{t: t}}; len(next) > 0; {
		var below []level
		outer := len(out)
		for _, l := range next {
			for i := range l.t.NumField() {
				f := l.t.Field(i)
				tag := f.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, opts, _ := strings.Cut(tag, ",")
				if f.Anonymous && name == "" {
					et, optional := f.Type, l.optional
					if et.Kind() == reflect.Pointer {
						et, optional = et.Elem(), true
					}
					if et.Kind() == reflect.Struct {
						if !seen[et] {
							seen[et] = true
							below = append(below, level{et, optional})
						}
						continue
					}
				}
				if !f.IsExported() {
					continue
				}
				if name == "" {
					name = f.Name
				}
				if n, taken := at[name]; taken {
					if n >= outer {
						out[n].needed = false
					}
					continue
				}
				options := strings.Split(opts, ",")
				at[name] = len(out)
				out = append(out, field{name: name, typ: f.Type, needed: !l.optional && f.Type.Kind() != reflect.Pointer &&
					!slices.Contains(options, "omitempty") && !slices.Contains(options, "omitzero")})
			}
		}
		next = below
	}
	return out
}
