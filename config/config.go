// Package config loads application configuration from the environment into a
// typed struct.
//
// The variable name is derived from the path of the field: nested structs are
// joined with a double underscore and every segment is written in upper snake
// case.
//
//	type Config struct {
//		HTTP struct {
//			Port        int           `default:"8080"`
//			ReadTimeout time.Duration `default:"10s"`
//		}
//		Database struct {
//			Host     string `required:"true"`
//			Password string `secret:"true"`
//		}
//	}
//
// reads HTTP__PORT, HTTP__READ_TIMEOUT, DATABASE__HOST and DATABASE__PASSWORD.
//
// Supported field tags:
//
//	env:"NAME"       override the segment derived from the field name; "-" skips the field
//	default:"value"  value used when the variable is unset or empty
//	required:"true"  loading fails when the variable is unset or empty
//	required:"KEY,…" on a section: its variables KEY, … are required too
//	secret:"true"    marks the value as sensitive (see Describe)
//	doc:"text"       human description (see Describe)
//	example:"value"  a value to show in the description and in a problem
//	                 of the variable ("e.g. value"), when the default is none
//	doc.KEY:"text", example.KEY:"value"
//	                 on a section: replace the description or the example of
//	                 its variable KEY — an application's words for a
//	                 section of the framework
//
// Supported field types: string, bool, integers, floats, time.Duration, any
// type implementing encoding.TextUnmarshaler, slices of those (comma
// separated) and nested structs.
//
// Values come from the process environment and from .env files. The process
// environment wins; among files the later one wins, so with the default
// [".env", ".env.local"] a local file overrides the shared one. Files are
// never written into the process environment. A variable that is set but
// empty counts as unset.
//
// After the values are set, Validate is called on every struct in the tree
// that implements Validator: it checks the shape of the values given (is it
// a URL at all), never whether enough is given — see Validator. All
// problems are reported together — required variables that are not set,
// values that do not parse, what the Validate methods find — each naming
// its variable: a Validate names a field with Invalid.
package config

import (
	"encoding"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Separator joins the segments of a variable name.
const Separator = "__"

// Validator is implemented by config structs that check their own invariants.
// It is called with a pointer receiver after all values are loaded, also
// when some variables are missing or do not parse (then their fields hold
// their zero value).
//
// A Validate checks the shape of what is given: a value that is set must
// be well-formed (a URL, host:port, a role, a range). It does not decide
// whether the configuration is enough to serve — a base URL left empty, a
// gateway without trust —: commands such as routes or openapi run without
// that. A variable an application cannot do without is marked required;
// what a module needs only to serve is checked where it is used, in its
// Start (or the command that uses it, like migrate).
type Validator interface {
	Validate() error
}

// Var describes one configuration variable.
type Var struct {
	Name     string // full variable name, e.g. HTTP__PORT
	Type     string // Go type of the field, e.g. "int", "time.Duration", "[]string"
	Default  string
	Required bool
	Secret   bool
	Doc      string
	Example  string // a value for the description, e.g. "http://analytics:8080"
}

// Option configures Load and Describe.
type Option func(*options)

type options struct {
	files  []string
	lookup func(string) (string, bool)
	prefix string
}

// WithFiles replaces the list of .env files (default: ".env", ".env.local").
// Missing files are skipped. Call it without arguments to read no files.
func WithFiles(paths ...string) Option {
	return func(o *options) { o.files = paths }
}

// WithLookup replaces os.LookupEnv as the source of the process environment.
func WithLookup(lookup func(string) (string, bool)) Option {
	return func(o *options) { o.lookup = lookup }
}

// WithPrefix puts a leading segment before every variable name:
// WithPrefix("SHOP") turns HTTP__PORT into SHOP__HTTP__PORT.
func WithPrefix(prefix string) Option {
	return func(o *options) { o.prefix = prefix }
}

func newOptions(opts []Option) options {
	o := options{files: []string{".env", ".env.local"}, lookup: os.LookupEnv}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// RequiredError is the problem of a required variable that is not set.
// Load returns one per such variable, joined with the other problems.
type RequiredError struct {
	Name string // the variable, e.g. NOTIFIER__BASE_URL
}

func (e *RequiredError) Error() string { return e.Name + " is required" }

// Missing returns the variables err — an error of Load — reports as
// required and not set, when that is all it reports. It returns nil when err
// is nil or reports anything else: a value that does not parse, a failed
// Validate. A configuration that only misses values is complete enough for
// what reads none of them: printing the routes of an application, say.
func Missing(err error) []string {
	if err == nil {
		return nil
	}
	var names []string
	var walk func(error) bool
	walk = func(err error) bool {
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range j.Unwrap() {
				if !walk(e) {
					return false
				}
			}
			return true
		}
		r, ok := err.(*RequiredError)
		if ok {
			names = append(names, r.Name)
		}
		return ok
	}
	if !walk(err) {
		return nil
	}
	return names
}

// InvalidError is the problem a Validate reports about one field of its
// section (see Invalid).
type InvalidError struct {
	Field   string // the Go name of the field in the section, e.g. BaseURL
	Message string
}

func (e *InvalidError) Error() string { return e.Field + " " + e.Message }

// Invalid is the problem of the field of a section that a Validate checks:
// Load reports it with the name of its variable, which only it knows —
// "NOTIFIER__BASE_URL is not an absolute http or https URL" for
//
//	func (c *Config) Validate() error {
//		if !absolute(c.BaseURL) {
//			return config.Invalid("BaseURL", "is not an absolute http or https URL")
//		}
//		return nil
//	}
//
// field is the Go name of a field of the struct whose Validate returns it;
// message follows the name and must not quote a secret value. Several
// problems are returned with errors.Join.
func Invalid(field, message string) error {
	return &InvalidError{Field: field, Message: message}
}

// Load fills dst, a pointer to a struct, from the environment.
func Load(dst any, opts ...Option) error {
	o := newOptions(opts)

	root, err := structValue(dst)
	if err != nil {
		return err
	}
	fromFiles, err := readFiles(o.files)
	if err != nil {
		return err
	}
	fields, err := collect(root, o.prefix)
	if err != nil {
		return err
	}

	var errs []error
	reported := map[string]bool{}
	examples := map[string]string{}
	for _, f := range fields {
		examples[f.Name] = f.Example
		raw, ok := o.lookup(f.Name)
		if !ok || raw == "" {
			raw = fromFiles[f.Name]
		}
		if raw == "" {
			raw = f.Default
		}
		if raw == "" {
			if f.Required {
				errs = append(errs, &RequiredError{Name: f.Name})
				reported[f.Name] = true
			}
			continue
		}
		if err := setValue(f.value, raw); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.Name, err))
			reported[f.Name] = true
		}
	}
	// The Validate methods run on what did load, so that every problem is
	// reported at once; a variable already reported is not reported again.
	for _, err := range flatten(validate(root, o.prefix, examples)) {
		if n, ok := err.(*namedError); ok && reported[n.name] {
			continue
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// flatten returns the errors err joins, or err itself.
func flatten(err error) []error {
	if err == nil {
		return nil
	}
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	var out []error
	for _, e := range j.Unwrap() {
		out = append(out, flatten(e)...)
	}
	return out
}

// Describe lists the variables dst is loaded from, in declaration order.
// It reads nothing from the environment.
func Describe(dst any, opts ...Option) ([]Var, error) {
	o := newOptions(opts)
	root, err := structValue(dst)
	if err != nil {
		return nil, err
	}
	fields, err := collect(root, o.prefix)
	if err != nil {
		return nil, err
	}
	vars := make([]Var, len(fields))
	for i, f := range fields {
		vars[i] = f.Var
	}
	return vars, nil
}

type field struct {
	Var
	value reflect.Value
}

func structValue(dst any) (reflect.Value, error) {
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return reflect.Value{}, fmt.Errorf("config: want a non-nil pointer to a struct, got %T", dst)
	}
	return v.Elem(), nil
}

var (
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	durationType        = reflect.TypeFor[time.Duration]()
)

func collect(root reflect.Value, prefix string) ([]field, error) {
	var (
		fields []field
		errs   []error
		seen   = map[string]string{}
	)
	var path []string
	if prefix != "" {
		path = append(path, prefix)
	}

	var walk func(v reflect.Value, path []string, goPath string)
	walk = func(v reflect.Value, path []string, goPath string) {
		t := v.Type()
		for i := range t.NumField() {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			tag := sf.Tag.Get("env")
			if tag == "-" {
				continue
			}
			fv := v.Field(i)
			fieldPath := goPath + "." + sf.Name

			if isSection(sf.Type) {
				sub := path
				switch {
				case tag != "":
					sub = join(path, tag)
				case !sf.Anonymous:
					sub = join(path, envName(sf.Name))
				}
				first := len(fields)
				walk(fv, sub, fieldPath)
				errs = append(errs, require(fields[first:], sub, sf.Tag.Get("required"), fieldPath, sf.Type)...)
				errs = append(errs, override(fields[first:], sub, sf.Tag, fieldPath, sf.Type)...)
				continue
			}

			segment := tag
			if segment == "" {
				segment = envName(sf.Name)
			}
			name := strings.Join(join(path, segment), Separator)
			if !supported(sf.Type) {
				errs = append(errs, fmt.Errorf("config: field %s (%s) has unsupported type %s", fieldPath, name, sf.Type))
				continue
			}
			if prev, dup := seen[name]; dup {
				errs = append(errs, fmt.Errorf("config: fields %s and %s both read %s", prev, fieldPath, name))
				continue
			}
			seen[name] = fieldPath
			fields = append(fields, field{
				Var: Var{
					Name:     name,
					Type:     sf.Type.String(),
					Default:  sf.Tag.Get("default"),
					Required: sf.Tag.Get("required") == "true",
					Secret:   sf.Tag.Get("secret") == "true",
					Doc:      sf.Tag.Get("doc"),
					Example:  sf.Tag.Get("example"),
				},
				value: fv,
			})
		}
	}
	walk(root, path, strings.TrimPrefix(root.Type().String(), "*"))

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return fields, nil
}

// require makes the variables a section field lists in its required tag
// ("BASE_URL,TIMEOUT") required: a framework section the application needs
// more of than the framework does. fields are the variables of the section.
func require(fields []field, path []string, tag, fieldPath string, t reflect.Type) []error {
	if tag == "" {
		return nil
	}
	var errs []error
	for _, key := range strings.Split(tag, ",") {
		key = strings.TrimSpace(key)
		name := strings.Join(join(path, key), Separator)
		found := false
		for i := range fields {
			if fields[i].Name == name {
				fields[i].Required, found = true, true
			}
		}
		if !found {
			errs = append(errs, fmt.Errorf("config: field %s requires %s, which %s does not read; list the variables of the section without its prefix, e.g. required:\"BASE_URL\"", fieldPath, name, t))
		}
	}
	return errs
}

// override applies the tags doc.KEY and example.KEY of a section field to
// the variables of the section: the application's description and example
// of a variable of a framework section. fields are the variables of the
// section; an outer section's tag is applied after an inner one's, so the
// application, outermost, has the last word.
func override(fields []field, path []string, tag reflect.StructTag, fieldPath string, t reflect.Type) []error {
	var errs []error
	for _, kv := range tagPairs(tag) {
		attr, key, ok := strings.Cut(kv[0], ".")
		if !ok || attr != "doc" && attr != "example" {
			continue
		}
		name := strings.Join(join(path, key), Separator)
		found := false
		for i := range fields {
			if fields[i].Name != name {
				continue
			}
			found = true
			if attr == "doc" {
				fields[i].Doc = kv[1]
			} else {
				fields[i].Example = kv[1]
			}
		}
		if !found {
			errs = append(errs, fmt.Errorf("config: field %s has the tag %s for %s, which %s does not read; name a variable of the section without its prefix, e.g. doc.BASE_URL", fieldPath, kv[0], name, t))
		}
	}
	return errs
}

// tagPairs returns the key-value pairs of a struct tag, in order, the way
// reflect.StructTag.Get reads them.
func tagPairs(tag reflect.StructTag) [][2]string {
	var out [][2]string
	s := string(tag)
	for s != "" {
		i := 0
		for i < len(s) && s[i] == ' ' {
			i++
		}
		s = s[i:]
		if s == "" {
			break
		}
		i = 0
		for i < len(s) && s[i] > ' ' && s[i] != ':' && s[i] != '"' && s[i] != 0x7f {
			i++
		}
		if i == 0 || i+1 >= len(s) || s[i] != ':' || s[i+1] != '"' {
			break
		}
		key := s[:i]
		s = s[i+1:]
		i = 1
		for i < len(s) && s[i] != '"' {
			if s[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(s) {
			break
		}
		value, err := strconv.Unquote(s[:i+1])
		if err != nil {
			break
		}
		s = s[i+1:]
		out = append(out, [2]string{key, value})
	}
	return out
}

func join(path []string, segment string) []string {
	out := make([]string, len(path), len(path)+1)
	copy(out, path)
	return append(out, segment)
}

// isSection reports whether t is a nested group of variables rather than a
// single value: a struct that does not parse itself from text.
func isSection(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && !reflect.PointerTo(t).Implements(textUnmarshalerType)
}

func supported(t reflect.Type) bool {
	if t.Kind() == reflect.Slice {
		return supportedScalar(t.Elem())
	}
	return supportedScalar(t)
}

func supportedScalar(t reflect.Type) bool {
	if reflect.PointerTo(t).Implements(textUnmarshalerType) {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func setValue(v reflect.Value, raw string) error {
	if v.Kind() == reflect.Slice && !reflect.PointerTo(v.Type()).Implements(textUnmarshalerType) {
		parts := strings.Split(raw, ",")
		out := reflect.MakeSlice(v.Type(), 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			elem := reflect.New(v.Type().Elem()).Elem()
			if err := setScalar(elem, part); err != nil {
				return err
			}
			out = reflect.Append(out, elem)
		}
		v.Set(out)
		return nil
	}
	return setScalar(v, raw)
}

func setScalar(v reflect.Value, raw string) error {
	if u, ok := v.Addr().Interface().(encoding.TextUnmarshaler); ok {
		if err := u.UnmarshalText([]byte(raw)); err != nil {
			return fmt.Errorf("invalid value %q: %w", raw, err)
		}
		return nil
	}

	t := v.Type()
	switch {
	case t == durationType:
		d, err := time.ParseDuration(raw)
		if err != nil {
			return fmt.Errorf("invalid duration %q (want e.g. 500ms, 10s, 5m)", raw)
		}
		v.SetInt(int64(d))
	case t.Kind() == reflect.String:
		v.SetString(raw)
	case t.Kind() == reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("invalid bool %q (want true or false)", raw)
		}
		v.SetBool(b)
	case v.CanInt():
		n, err := strconv.ParseInt(raw, 10, t.Bits())
		if err != nil {
			return fmt.Errorf("invalid %s %q", t.Kind(), raw)
		}
		v.SetInt(n)
	case v.CanUint():
		n, err := strconv.ParseUint(raw, 10, t.Bits())
		if err != nil {
			return fmt.Errorf("invalid %s %q", t.Kind(), raw)
		}
		v.SetUint(n)
	case v.CanFloat():
		n, err := strconv.ParseFloat(raw, t.Bits())
		if err != nil {
			return fmt.Errorf("invalid %s %q", t.Kind(), raw)
		}
		v.SetFloat(n)
	default:
		return fmt.Errorf("unsupported type %s", t)
	}
	return nil
}

// validate calls Validate on nested sections first, then on the struct
// itself. examples are the examples of the variables, by name.
func validate(v reflect.Value, prefix string, examples map[string]string) error {
	var path []string
	if prefix != "" {
		path = append(path, prefix)
	}
	errs, own := validateSection(v, path, examples)
	if own != nil {
		errs = append(errs, nameFields(own, v, path, examples))
	}
	return errors.Join(errs...)
}

// namedError is the problem of one variable that a Validate reported with
// Invalid.
type namedError struct {
	name, message string
}

func (e *namedError) Error() string { return e.name + " " + e.message }

// nameFields replaces the Invalid problems of err — the Validate of the
// section v at path — with ones that name the variable of the field, and
// give its example when it has one.
func nameFields(err error, v reflect.Value, path []string, examples map[string]string) error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts := j.Unwrap()
		out := make([]error, len(parts))
		for i, e := range parts {
			out[i] = nameFields(e, v, path, examples)
		}
		return errors.Join(out...)
	}
	inv, ok := err.(*InvalidError)
	if !ok {
		return err
	}
	sf, ok := v.Type().FieldByName(inv.Field)
	if !ok || !sf.IsExported() {
		return err
	}
	segment := sf.Tag.Get("env")
	if segment == "" || segment == "-" {
		segment = envName(sf.Name)
	}
	// A field promoted from an embedded section has the same path: an
	// embedded struct adds no segment.
	name := strings.Join(join(path, segment), Separator)
	message := inv.Message
	if ex := examples[name]; ex != "" {
		message += "; e.g. " + ex
	}
	return &namedError{name: name, message: message}
}

// validateSection returns the problems of the nested sections of v and,
// separately, the one of v's own Validate.
//
// A struct that embeds a section with a Validate gets that method promoted:
// calling it on the struct runs the same check on the same values again.
// Its problem is then the one the embedded section already reported, and is
// left out, so that every problem is reported once. A struct that declares
// its own Validate returns its own problems, which are kept.
func validateSection(v reflect.Value, path []string, examples map[string]string) (nested []error, own error) {
	var embedded []string
	t := v.Type()
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("env")
		if !sf.IsExported() || tag == "-" || !isSection(sf.Type) {
			continue
		}
		sub := path
		switch {
		case tag != "":
			sub = join(path, tag)
		case !sf.Anonymous:
			sub = join(path, envName(sf.Name))
		}
		errs, subErr := validateSection(v.Field(i), sub, examples)
		nested = append(nested, errs...)
		if subErr != nil {
			nested = append(nested, nameFields(subErr, v.Field(i), sub, examples))
			if sf.Anonymous {
				embedded = append(embedded, subErr.Error())
			}
		}
	}
	if val, ok := v.Addr().Interface().(Validator); ok {
		if err := val.Validate(); err != nil && !slices.Contains(embedded, err.Error()) {
			own = err
		}
	}
	return nested, own
}

// envName converts a Go field name to upper snake case:
// ReadTimeout → READ_TIMEOUT, HTTPPort → HTTP_PORT, OAuth2URL → O_AUTH2_URL.
func envName(name string) string {
	runes := []rune(name)
	var b strings.Builder
	for i, r := range runes {
		if i > 0 && isUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && isLower(runes[i+1])
			if isLower(prev) || isDigit(prev) || (isUpper(prev) && nextLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}

func isUpper(r rune) bool { return r >= 'A' && r <= 'Z' }
func isLower(r rune) bool { return r >= 'a' && r <= 'z' }
func isDigit(r rune) bool { return r >= '0' && r <= '9' }
