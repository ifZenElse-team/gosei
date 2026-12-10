package events

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

// The contract of the public events of a service is a JSON file its
// repository commits — events.json, written by "gosei events contract
// --write" — that holds the JSON Schema of the data of every event it
// publishes through the broker, derived from the Go types:
//
//	{
//	  "source": "billing",
//	  "events": {
//	    "payments.captured": {
//	      "type": "object",
//	      "properties": {"orderId": {"type": "string", "format": "uuid"}},
//	      "required": ["orderId"]
//	    }
//	  }
//	}
//
// A service that consumes those events keeps a copy of the file and checks
// in its tests that the types it decodes them into read nothing the
// publisher does not send (eventstest.CheckContract). The publisher's
// check (--check) fails when the file is behind the code, and writing it
// refuses a change that breaks a consumer: an event only gains fields.

// ErrUndecodable is the error of a delivery whose payload does not decode
// into the type of its handler — a field missing that the handler reads,
// or of another type. Retrying cannot help: the payload stays what it is.
// The outbox parks such a delivery at once; retry it (events retry) once
// the handler reads what the publisher sends.
var ErrUndecodable = errors.New("events: the payload does not decode into the type of the handler")

// undecodable is an ErrUndecodable with what is wrong first: the first line
// of an error is what the status of the outbox shows.
type undecodable struct{ msg string }

func (e *undecodable) Error() string { return e.msg }

func (e *undecodable) Is(target error) bool { return target == ErrUndecodable }

// contractFile is the shape of a contract.
type contractFile struct {
	Comment string             `json:"$comment,omitempty"`
	Source  string             `json:"source"`
	Events  map[string]*schema `json:"events"`
}

const contractComment = "The public events of this service and the JSON Schema of their data: its contract with the services that consume them. Generated from the Go types by `gosei events contract --write`; an event only gains fields — a change of another kind is a new event name."

// Contract returns the contract of the events evs, published by the
// application source (APP__NAME): the JSON document of the file
// events.json, indented, the events and their members in alphabetical
// order, so that the same code writes the same bytes.
//
// The schema of an event follows encoding/json: a member per exported
// field, named by its json tag; required unless it is tagged omitempty or
// omitzero; a time.Time is a string of format date-time, a type with a
// MarshalText method (uuid.UUID) a string — of format uuid when it is a
// [16]byte —, a type with its own MarshalJSON anything.
func Contract(source string, evs ...Event) ([]byte, error) {
	f := contractFile{Comment: contractComment, Source: source, Events: map[string]*schema{}}
	for _, e := range evs {
		if e == nil {
			return nil, errors.New("events: a nil event in the contract")
		}
		t := reflect.TypeOf(e)
		name := e.EventName()
		if err := checkName(t, name); err != nil {
			return nil, err
		}
		if _, dup := f.Events[name]; dup {
			return nil, fmt.Errorf("events: %q is twice in the contract", name)
		}
		f.Events[name] = schemaOf(t, false)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// CheckContract reports what the events evs — the types a consuming
// service decodes the events of another service into — read and the
// contract of that service does not promise: an event it does not publish,
// a member it does not send (renamed or removed), a member of another type,
// a member the handler requires — a field neither a pointer nor tagged
// omitempty — that the publisher may leave out. It returns nil when every
// event is read safely, and otherwise an error naming every problem.
func CheckContract(contract []byte, evs ...Event) error {
	f, err := parseContract(contract)
	if err != nil {
		return err
	}
	var problems []string
	for _, e := range evs {
		name := e.EventName()
		have, ok := f.Events[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s does not publish %s (its contract has %s)", f.Source, name, strings.Join(sortedKeys(f.Events), ", ")))
			continue
		}
		for _, p := range compare(schemaOf(reflect.TypeOf(e), true), have, "") {
			problems = append(problems, fmt.Sprintf("%s (%v): %s", name, reflect.TypeOf(e), p))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("events: what this service reads of the events of %s is not in their contract:\n  %s", f.Source, strings.Join(problems, "\n  "))
	}
	return nil
}

// CompareContracts reports what of the contract old the contract new no
// longer promises: a member of an event that is gone or renamed, one of
// another type, one that was required and may be left out now. An event
// that is no longer published is not a problem: it is retired. It returns
// nil when new keeps every promise of old.
func CompareContracts(old, new []byte) error {
	o, err := parseContract(old)
	if err != nil {
		return err
	}
	n, err := parseContract(new)
	if err != nil {
		return err
	}
	var problems []string
	for _, name := range sortedKeys(o.Events) {
		have, ok := n.Events[name]
		if !ok {
			continue
		}
		for _, p := range compare(o.Events[name], have, "") {
			problems = append(problems, name+": "+promised.Replace(p))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("events: the change breaks the contract with the consumers:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

// promised words a problem of compare for a contract compared with the one
// before it.
var promised = strings.NewReplacer(
	" is read and not sent: renamed or removed by the publisher", " is not sent any more: renamed or removed",
	" is required and the publisher may leave it out: make the field a pointer or tag it omitempty", " was always sent and may be left out now",
	", and the publisher sends ", ", and is now ",
)

func parseContract(data []byte) (*contractFile, error) {
	var f contractFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("events: the contract is not JSON: %w", err)
	}
	if f.Events == nil {
		return nil, errors.New(`events: the contract has no "events"; write it with gosei events contract --write`)
	}
	if f.Source == "" {
		f.Source = "the publisher"
	}
	return &f, nil
}

func sortedKeys(m map[string]*schema) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// schema is the subset of JSON Schema a contract uses. An empty schema is
// any value.
type schema struct {
	Type                 string             `json:"type,omitempty"`
	Format               string             `json:"format,omitempty"`
	Properties           map[string]*schema `json:"properties,omitempty"`
	Required             []string           `json:"required,omitempty"`
	Items                *schema            `json:"items,omitempty"`
	AdditionalProperties *schema            `json:"additionalProperties,omitempty"`
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	timeType      = reflect.TypeFor[time.Time]()
)

// schemaOf is the schema of the JSON of t. reader says whose view it is:
// the publisher requires a member it always writes (no omitempty); a
// reader requires a member it cannot do without (no omitempty, not a
// pointer).
func schemaOf(t reflect.Type, reader bool) *schema {
	return (&schemaBuilder{reader: reader, seen: map[reflect.Type]bool{}}).of(t)
}

type schemaBuilder struct {
	reader bool
	seen   map[reflect.Type]bool // the structs being described: a recursive type is any value below itself
}

func (b *schemaBuilder) of(t reflect.Type) *schema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == timeType:
		return &schema{Type: "string", Format: "date-time"}
	case t.Implements(jsonMarshaler) || reflect.PointerTo(t).Implements(jsonMarshaler):
		return &schema{}
	case t.Implements(textMarshaler) || reflect.PointerTo(t).Implements(textMarshaler):
		if t.Kind() == reflect.Array && t.Len() == 16 && t.Elem().Kind() == reflect.Uint8 {
			return &schema{Type: "string", Format: "uuid"}
		}
		return &schema{Type: "string"}
	}
	switch t.Kind() {
	case reflect.Bool:
		return &schema{Type: "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return &schema{Type: "integer"}
	case reflect.Float32, reflect.Float64:
		return &schema{Type: "number"}
	case reflect.String:
		return &schema{Type: "string"}
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return &schema{Type: "string", Format: "byte"}
		}
		return &schema{Type: "array", Items: b.of(t.Elem())}
	case reflect.Map:
		return &schema{Type: "object", AdditionalProperties: b.of(t.Elem())}
	case reflect.Struct:
		if b.seen[t] {
			return &schema{}
		}
		b.seen[t] = true
		defer delete(b.seen, t)
		s := &schema{Type: "object", Properties: map[string]*schema{}}
		b.fields(t, s)
		sort.Strings(s.Required)
		return s
	}
	return &schema{}
}

// fields adds the members of the struct t to s, those of embedded structs
// without a name of their own as if they were its own, as encoding/json
// does; a member of the outer struct wins over one of the same name below.
func (b *schemaBuilder) fields(t reflect.Type, s *schema) {
	var embedded []reflect.Type
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		ft := f.Type
		if f.Anonymous && name == "" {
			et := ft
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				embedded = append(embedded, et)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if _, taken := s.Properties[name]; taken {
			continue
		}
		member := b.of(ft)
		if hasOption(opts, "string") && (member.Type == "integer" || member.Type == "number" || member.Type == "boolean") {
			member = &schema{Type: "string"}
		}
		s.Properties[name] = member
		optional := hasOption(opts, "omitempty") || hasOption(opts, "omitzero")
		if b.reader {
			optional = optional || ft.Kind() == reflect.Pointer
		}
		if !optional {
			s.Required = append(s.Required, name)
		}
	}
	for _, et := range embedded {
		b.fields(et, s)
	}
}

func hasOption(opts, name string) bool {
	for o := range strings.SplitSeq(opts, ",") {
		if o == name {
			return true
		}
	}
	return false
}

// compare lists what want — what a reader reads, or what a contract
// promised — needs and have does not give. at is the path of the member.
func compare(want, have *schema, at string) []string {
	if want.Type == "" || have.Type == "" {
		// Any value on either side: nothing to tell.
		return nil
	}
	where := at
	if where == "" {
		where = "the event"
	}
	if !compatible(want, have) {
		return []string{fmt.Sprintf("%s is %s, and the publisher sends %s", where, describe(want), describe(have))}
	}
	var out []string
	switch want.Type {
	case "object":
		for _, name := range sortedKeys(want.Properties) {
			path := name
			if at != "" {
				path = at + "." + name
			}
			h, ok := have.Properties[name]
			if !ok {
				if have.AdditionalProperties != nil {
					continue
				}
				out = append(out, fmt.Sprintf("%q is read and not sent: renamed or removed by the publisher", path))
				continue
			}
			if slices.Contains(want.Required, name) && !slices.Contains(have.Required, name) {
				out = append(out, fmt.Sprintf("%q is required and the publisher may leave it out: make the field a pointer or tag it omitempty", path))
			}
			out = append(out, compare(want.Properties[name], h, path)...)
		}
		if want.AdditionalProperties != nil && have.AdditionalProperties != nil {
			out = append(out, compare(want.AdditionalProperties, have.AdditionalProperties, at+"[…]")...)
		}
	case "array":
		if want.Items != nil && have.Items != nil {
			out = append(out, compare(want.Items, have.Items, at+"[]")...)
		}
	}
	return out
}

// compatible reports whether a value the publisher sends as have decodes
// into what want reads.
func compatible(want, have *schema) bool {
	if want.Type != have.Type {
		return want.Type == "number" && have.Type == "integer"
	}
	return want.Format == "" || want.Format == have.Format
}

func describe(s *schema) string {
	if s.Format != "" {
		return s.Type + " (" + s.Format + ")"
	}
	return s.Type
}

// absent lists the members s requires that the JSON data does not carry,
// by their paths.
func absent(s *schema, data json.RawMessage, at string) []string {
	if s == nil || len(data) == 0 || string(data) == "null" {
		return nil
	}
	var out []string
	switch s.Type {
	case "object":
		if len(s.Properties) == 0 {
			return nil
		}
		var members map[string]json.RawMessage
		if json.Unmarshal(data, &members) != nil {
			return nil // the decoder said what was wrong
		}
		for _, name := range sortedKeys(s.Properties) {
			path := name
			if at != "" {
				path = at + "." + name
			}
			v, ok := members[name]
			if !ok {
				if slices.Contains(s.Required, name) {
					out = append(out, path)
				}
				continue
			}
			out = append(out, absent(s.Properties[name], v, path)...)
		}
	case "array":
		var items []json.RawMessage
		if s.Items == nil || json.Unmarshal(data, &items) != nil {
			return nil
		}
		for i, item := range items {
			out = append(out, absent(s.Items, item, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return out
}
