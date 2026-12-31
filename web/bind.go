package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/valyala/fasthttp"
)

// Bind reads a request into in — a pointer to the input of an operation —
// the way the operation reads it, and validates it with the same rules: a
// page handler binds a form into the type its operation of the API takes,
// so that each rule of the input is written once, in the tags of that
// type.
//
//	var in core.CreateInput // {Body: CreateOrderRequest}, as huma.Post takes it
//	if err := web.Bind(c, &in); err != nil {
//		return err // *Problem: 422 invalid_argument, errors[] at "body.name", as from the API
//	}
//
// What it reads:
//
//   - a field tagged path:"name" from the path parameter of the route,
//     query:"name" from the query string; an absent or empty one takes the
//     default of its tag. Embedded structs, such as PageQuery, are read
//     through; an input with parameters an operation would ignore — in an
//     embedded struct of an unexported type, in an unexported field — is an
//     error that names the field, on every request. Header and cookie
//     parameters are not read.
//   - the field Body from the body: a form (urlencoded or multipart) or
//     JSON. The members of a form are the members of the body by their JSON
//     names; what the form sends is converted to what its schema says —
//     a number, a boolean ("on", "true", "1"), a list of every value sent
//     under the name, an object from the names "member.inner" — and a
//     member the schema does not know is ignored: a form carries buttons
//     and hidden fields. A value left empty is absent, except for a plain
//     string, which is the empty string, and for a member that may be null
//     (a pointer, or nullable:"true"), which is null — but a plain string. A
//     member left out is absent —
//     an update that names it as a pointer leaves it as it is —, except
//     that a required boolean is false and a required list empty, because a
//     browser sends nothing for a box not ticked and a list with nothing
//     chosen. A date and time without a zone (an input of type
//     datetime-local) is read in UTC, a date (type date) as its midnight in
//     UTC.
//   - the field RawBody of type huma.MultipartFormFiles[T] — the input of an
//     upload — from a multipart form, as Huma reads it for the operation:
//     its files with their media types (the contentType tag), its values by
//     their form tags, every part required unless it says
//     required:"false". The files are open for the handler.
//
// The answer of a refusal is the one of the API: 422 invalid_argument, its
// field errors at the location of the member (query.pageSize, body.name)
// with Huma's messages. Unknown query parameters are not refused: a page
// takes any. Bind works on requests of the web server only.
func Bind(c fiber.Ctx, in any) error {
	s := serverOf(c)
	if s == nil {
		return errors.New("web.Bind: the request is not served by the web module")
	}
	v := reflect.ValueOf(in)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("web.Bind: give a pointer to the input struct, not %T", in)
	}
	return s.binder.bind(c, v.Elem())
}

// binder reads inputs with the rules of their schemas. The schemas are
// those of the OpenAPI document, built in a registry of its own, so that a
// type only pages bind does not turn up in the document.
type binder struct {
	mu       sync.RWMutex
	registry huma.Registry
	inputs   map[reflect.Type]*boundInput
}

func newBinder() *binder {
	r := newSchemaRegistry("#/components/schemas/", schemaName)
	r.RegisterTypeAlias(reflect.TypeFor[uuid.UUID](), reflect.TypeFor[uuidString]())
	return &binder{registry: r, inputs: map[reflect.Type]*boundInput{}}
}

// boundInput is what Bind knows of the type of an input.
type boundInput struct {
	params []boundParam
	body   []int        // the index of Body, nil without one
	schema *huma.Schema // of Body
	files  *boundFiles  // RawBody huma.MultipartFormFiles[T], nil without one
}

// boundFiles is what Bind knows of a RawBody huma.MultipartFormFiles[T]:
// the media type Huma builds for the operation, and the members of T that
// are values, not files.
type boundFiles struct {
	index  []int
	media  *huma.MediaType
	checks map[string][]string // the files whose media types Huma does not check
	values []boundParam        // loc "form", index within T
}

type boundParam struct {
	index    []int
	loc      string // "path" or "query"
	name     string
	explode  bool
	required bool
	schema   *huma.Schema
}

// input returns what Bind knows of t, learning it the first time.
func (b *binder) input(t reflect.Type) (*boundInput, error) {
	b.mu.RLock()
	in, ok := b.inputs[t]
	b.mu.RUnlock()
	if ok {
		return in, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if in, ok := b.inputs[t]; ok {
		return in, nil
	}
	in = &boundInput{}
	var err error
	func() {
		// The registry panics on a type it cannot describe; an operation
		// with such an input would not have started.
		defer func() {
			if v := recover(); v != nil {
				err = fmt.Errorf("web.Bind: %v", v)
			}
		}()
		if err = ignoredInput(t); err != nil {
			err = fmt.Errorf("web.Bind: %w", err)
			return
		}
		b.collect(t, nil, in)
		// As Huma finds them: also in an embedded struct.
		if f, ok := t.FieldByName("RawBody"); ok {
			if form, ok := multipartFormFiles(f.Type); ok {
				in.files = b.files(form, f.Index)
			}
		}
		if f, ok := t.FieldByName("Body"); ok {
			in.body = f.Index
			in.schema = b.registry.Schema(f.Type, true, t.Name()+"Body")
		}
	}()
	if err != nil {
		return nil, err
	}
	b.inputs[t] = in
	return in, nil
}

var inputTags = []string{"path", "query", "header", "cookie"}

// hasParams reports whether a struct declares parameters of a request, in
// its fields or in those of what it embeds, a few levels deep.
func hasParams(t reflect.Type, depth int) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || depth == 0 {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if paramOf(f) != "" || f.Anonymous && hasParams(f.Type, depth-1) {
			return true
		}
	}
	return false
}

// paramOf is the tag that makes a field a parameter, as it is written, or "".
func paramOf(f reflect.StructField) string {
	for _, name := range inputTags {
		if v, ok := f.Tag.Lookup(name); ok {
			return name + ":" + strconv.Quote(v)
		}
	}
	return ""
}

// ignoredInput is the error of an input with parameters that an operation
// with the same input ignores without a word — Huma reads exported fields
// and embedded structs only —, so that a page and an operation never read
// one input differently.
func ignoredInput(t reflect.Type) error {
	for i := range t.NumField() {
		f := t.Field(i)
		typ := f.Type
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch param := paramOf(f); {
		case param != "" && !f.IsExported():
			return fmt.Errorf("the field %s of %s has the tag %s but is unexported: an operation ignores it; export it", f.Name, t, param)
		case param != "" || f.Name == "Body" || f.Name == "RawBody" || !hasParams(typ, 8):
		case !f.Anonymous:
			return fmt.Errorf("the field %s of %s is a struct with parameters: neither an operation nor a page reads them there; embed %s", f.Name, t, typ)
		case !f.IsExported():
			return fmt.Errorf("%s embeds %s, an unexported type: an operation ignores the parameters it declares, and answers them \"unknown query parameter\"; "+
				"export the type, or declare its fields in %s", t, typ, t)
		case f.Type.Kind() == reflect.Pointer:
			return fmt.Errorf("%s embeds *%s: embed %s, not a pointer to it", t, typ, typ)
		default:
			if err := ignoredInput(typ); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *binder) collect(t reflect.Type, index []int, in *boundInput) {
	for i := range t.NumField() {
		f := t.Field(i)
		idx := append(append([]int(nil), index...), i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("path") == "" && f.Tag.Get("query") == "" {
			b.collect(f.Type, idx, in)
			continue
		}
		if !f.IsExported() {
			continue
		}
		for _, loc := range []string{"path", "query"} {
			tag, ok := f.Tag.Lookup(loc)
			if !ok {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" {
				name = f.Name
			}
			in.params = append(in.params, boundParam{
				index: idx, loc: loc, name: name,
				explode:  strings.Contains(opts, "explode"),
				required: loc == "path" || f.Tag.Get("required") == "true",
				schema:   huma.SchemaFromField(b.registry, f, ""),
			})
		}
	}
}

var (
	formFileType  = reflect.TypeFor[huma.FormFile]()
	formFilesType = reflect.TypeFor[[]huma.FormFile]()
)

// multipartFormFiles returns T of a huma.MultipartFormFiles[T].
func multipartFormFiles(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != formFileType.PkgPath() || !strings.HasPrefix(t.Name(), "MultipartFormFiles[") {
		return nil, false
	}
	data, ok := t.FieldByName("data")
	if !ok || data.Type.Kind() != reflect.Pointer || data.Type.Elem().Kind() != reflect.Struct {
		return nil, false
	}
	return data.Type.Elem(), true
}

// files learns the multipart form T the way Huma documents and reads it:
// a part is named by its form tag, or the name of its field; it is required
// unless its tag says required:"false"; a file has the content types of its
// contentType tag.
func (b *binder) files(t reflect.Type, index []int) *boundFiles {
	bf := &boundFiles{index: index, checks: map[string][]string{}, media: &huma.MediaType{
		Schema:   &huma.Schema{Type: huma.TypeObject, Properties: map[string]*huma.Schema{}},
		Encoding: map[string]*huma.Encoding{},
	}}
	for i := range t.NumField() {
		f := t.Field(i)
		name := f.Name
		if tag := f.Tag.Get("form"); tag != "" {
			name = tag
		}
		required := f.Tag.Get("required") != "false"
		if required {
			bf.media.Schema.Required = append(bf.media.Schema.Required, name)
		}
		contentType := f.Tag.Get("contentType")
		if f.Type == formFileType || f.Type == formFilesType {
			if contentType == "" {
				contentType = anyMedia
			} else if list := acceptedMedia(&huma.Encoding{ContentType: contentType}); list != nil {
				bf.checks[name] = list
			}
		} else {
			if contentType == "" {
				contentType = "text/plain"
			}
			bf.values = append(bf.values, boundParam{index: []int{i}, loc: "form", name: name, required: required,
				schema: huma.SchemaFromField(b.registry, f, name)})
		}
		bf.media.Encoding[name] = &huma.Encoding{ContentType: contentType}
	}
	bf.media.Schema.PrecomputeMessages()
	return bf
}

// bindFiles reads a multipart form into the huma.MultipartFormFiles of the
// input with Huma's own decoding of files, and its values as the operation
// reads them.
func (b *binder) bindFiles(c fiber.Ctx, bf *boundFiles, field reflect.Value, res *huma.ValidateResult) error {
	form, err := c.MultipartForm()
	if err != nil {
		if errors.Is(err, fasthttp.ErrNoMultipartForm) {
			form = &multipart.Form{Value: map[string][]string{}, File: map[string][]*multipart.FileHeader{}}
			values, perr := url.ParseQuery(string(c.Body()))
			if perr == nil {
				form.Value = values
			}
		} else {
			return BadRequest("", "the body is not a multipart form: "+err.Error())
		}
	}
	pb := huma.NewPathBuffer(make([]byte, 0, 64), 0)
	parse := func(v reflect.Value) {
		for _, p := range bf.values {
			pb.Reset()
			pb.Push(p.loc)
			pb.Push(p.name)
			raw := form.Value[p.name]
			if len(raw) == 0 || raw[0] == "" {
				if p.required {
					res.Add(pb, "", "required "+p.loc+" parameter is missing")
				}
				continue
			}
			schema := b.resolve(p.schema)
			value, ok := b.convert(schema, raw)
			if !ok {
				continue
			}
			before := len(res.Errors)
			huma.Validate(b.registry, schema, pb, huma.ModeWriteToServer, value, res)
			if len(res.Errors) == before {
				if err := set(v.Elem().FieldByIndex(p.index), value); err != nil {
					res.Add(pb, value, err.Error())
				}
			}
		}
	}
	res.Errors = append(res.Errors, checkUploads(form, bf.checks)...)
	field.FieldByName("Form").Set(reflect.ValueOf(form))
	out := field.Addr().MethodByName("Decode").Call([]reflect.Value{reflect.ValueOf(bf.media), reflect.ValueOf(parse)})
	for _, err := range out[0].Interface().([]error) {
		if d, ok := err.(huma.ErrorDetailer); ok {
			res.Errors = append(res.Errors, d.ErrorDetail())
		} else {
			res.Errors = append(res.Errors, err)
		}
	}
	return nil
}

// resolve follows a reference to the schema it names.
func (b *binder) resolve(s *huma.Schema) *huma.Schema {
	if s != nil && s.Ref != "" {
		return b.registry.SchemaFromRef(s.Ref)
	}
	return s
}

func (b *binder) bind(c fiber.Ctx, v reflect.Value) error {
	in, err := b.input(v.Type())
	if err != nil {
		return err
	}
	b.mu.RLock()
	defer b.mu.RUnlock()

	pb := huma.NewPathBuffer(make([]byte, 0, 64), 0)
	res := &huma.ValidateResult{}
	for _, p := range in.params {
		raw, present, err := paramValues(c, p)
		if err != nil {
			return err
		}
		schema := b.resolve(p.schema)
		if !present && schema != nil && schema.Default != nil {
			raw, present = defaultValues(schema), true
		}
		pb.Reset()
		pb.Push(p.loc)
		pb.Push(p.name)
		if !present {
			if p.required {
				res.Add(pb, "", "required "+p.loc+" parameter is missing")
			}
			continue
		}
		value, ok := b.convert(schema, raw)
		if !ok {
			continue
		}
		before := len(res.Errors)
		huma.Validate(b.registry, schema, pb, huma.ModeWriteToServer, value, res)
		if len(res.Errors) == before {
			if err := set(v.FieldByIndex(p.index), value); err != nil {
				res.Add(pb, value, err.Error())
			}
		}
	}

	if in.files != nil {
		if err := b.bindFiles(c, in.files, v.FieldByIndex(in.files.index), res); err != nil {
			return err
		}
	}
	if in.body != nil {
		body, err := b.body(c, b.resolve(in.schema))
		if err != nil {
			return err
		}
		pb.Reset()
		pb.Push("body")
		before := len(res.Errors)
		huma.Validate(b.registry, in.schema, pb, huma.ModeWriteToServer, body, res)
		if len(res.Errors) == before {
			if err := set(v.FieldByIndex(in.body), body); err != nil {
				res.Add(pb, nil, err.Error())
			}
		}
	}
	if len(res.Errors) > 0 {
		return huma.NewError(http.StatusUnprocessableEntity, validationFailed, res.Errors...)
	}
	return nil
}

// paramValues are the values of a parameter in the request, and whether
// it has any.
func paramValues(c fiber.Ctx, p boundParam) ([]string, bool, error) {
	if p.loc == "path" {
		raw := c.Params(p.name)
		if raw == "" {
			return nil, false, nil
		}
		value, err := url.PathUnescape(raw)
		if err != nil {
			return nil, false, fiber.NewError(http.StatusBadRequest, "path parameter "+p.name+" is not valid percent-encoding")
		}
		return []string{value}, true, nil
	}
	args := c.Request().URI().QueryArgs()
	var values []string
	for _, v := range args.PeekMulti(p.name) {
		if len(v) > 0 {
			values = append(values, string(v))
		}
	}
	if len(values) == 0 {
		return nil, false, nil
	}
	if !p.explode {
		values = strings.Split(values[0], ",")
	}
	return values, true, nil
}

// defaultValues are the values a default of a schema stands for.
func defaultValues(s *huma.Schema) []string {
	if list, ok := s.Default.([]any); ok {
		out := make([]string, len(list))
		for i, v := range list {
			out[i] = fmt.Sprint(v)
		}
		return out
	}
	return []string{fmt.Sprint(s.Default)}
}

// body reads the body of the request as the value its schema describes.
func (b *binder) body(c fiber.Ctx, schema *huma.Schema) (any, error) {
	ctype := strings.ToLower(strings.TrimSpace(strings.Split(c.Get(fiber.HeaderContentType), ";")[0]))
	switch {
	case ctype == fiber.MIMEApplicationJSON || strings.HasSuffix(ctype, "+json"):
		var body any
		if err := json.Unmarshal(c.Body(), &body); err != nil {
			return nil, BadRequest("", "the body is not JSON: "+err.Error())
		}
		return body, nil
	case ctype == fiber.MIMEMultipartForm:
		form, err := c.MultipartForm()
		if err != nil {
			return nil, BadRequest("", "the body is not a multipart form: "+err.Error())
		}
		return b.object(schema, form.Value, ""), nil
	case ctype == fiber.MIMEApplicationForm, ctype == "" && len(c.Body()) == 0:
		values, err := url.ParseQuery(string(c.Body()))
		if err != nil {
			return nil, BadRequest("", "the body is not a form: "+err.Error())
		}
		return b.object(schema, values, ""), nil
	}
	return nil, Error(http.StatusUnsupportedMediaType, "", "send a form (application/x-www-form-urlencoded or multipart/form-data) or JSON, not "+ctype)
}

// object is the object a schema describes, made of the values of a form.
func (b *binder) object(schema *huma.Schema, values url.Values, prefix string) map[string]any {
	out := map[string]any{}
	if schema == nil {
		return out
	}
	required := map[string]bool{}
	for _, name := range schema.Required {
		required[name] = true
	}
	for name, prop := range schema.Properties {
		prop = b.resolve(prop)
		key := prefix + name
		if prop.Type == huma.TypeObject && prop.Properties != nil {
			if inner := b.object(prop, values, key+"."); len(inner) > 0 || required[name] {
				out[name] = inner
			}
			continue
		}
		raw, sent := values[key]
		if !sent && required[name] {
			// What a browser leaves out when nothing is chosen.
			switch prop.Type {
			case huma.TypeBoolean:
				out[name] = false
				continue
			case huma.TypeArray:
				out[name] = []any{}
				continue
			}
		}
		if !sent {
			continue
		}
		if emptyIsNull(prop, raw) {
			out[name] = nil
			continue
		}
		if value, ok := b.convert(prop, raw); ok {
			out[name] = value
		}
	}
	return out
}

// emptyIsNull reports whether the values sent under one name are null: an
// empty field of a member that may be null and is not a plain string or a
// list, since a form cannot send null otherwise.
func emptyIsNull(s *huma.Schema, raw []string) bool {
	if s == nil || !s.Nullable || len(raw) == 0 || raw[len(raw)-1] != "" {
		return false
	}
	switch s.Type {
	case huma.TypeArray, huma.TypeObject:
		return false
	case huma.TypeString:
		return s.Format != ""
	}
	return true
}

// convert makes the values sent under one name the value of its schema:
// what the JSON of the API would have held. It reports false for none.
func (b *binder) convert(s *huma.Schema, raw []string) (any, bool) {
	if s == nil {
		if len(raw) == 0 {
			return nil, false
		}
		return raw[len(raw)-1], true
	}
	if s.Type == huma.TypeArray {
		items := b.resolve(s.Items)
		out := []any{}
		for _, r := range raw {
			if item, ok := b.convert(items, []string{r}); ok {
				out = append(out, item)
			}
		}
		return out, true
	}
	if len(raw) == 0 {
		return nil, false
	}
	// The last value counts: a hidden "false" before a box "true".
	v := raw[len(raw)-1]
	switch s.Type {
	case huma.TypeString:
		if v == "" && s.Format != "" {
			return nil, false
		}
		if s.Format == "date-time" {
			return dateTime(v), true
		}
		return v, true
	case huma.TypeInteger:
		if v == "" {
			return nil, false
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return n, true
		}
	case huma.TypeNumber:
		if v == "" {
			return nil, false
		}
		if n, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return n, true
		}
	case huma.TypeBoolean:
		switch strings.ToLower(v) {
		case "on", "true", "1", "yes":
			return true, true
		case "", "off", "false", "0", "no":
			return false, true
		}
	default:
		if v == "" {
			return nil, false
		}
	}
	// What cannot be converted is left as it was sent, for the validation
	// to refuse with its message.
	return v, true
}

// dateTime reads what the inputs of a date and of a date and time send —
// "2026-12-11", "2026-12-11T10:30" — as a time in UTC; anything else is
// left as it is.
func dateTime(v string) string {
	switch len(v) {
	case len("2006-01-02"):
		return v + "T00:00:00Z"
	case len("2006-01-02T15:04"), len("2006-01-02T15:04:05"):
		if !strings.ContainsAny(v[len("2006-01-02T15:04"):], "Z+-") {
			if len(v) == len("2006-01-02T15:04") {
				v += ":00"
			}
			return v + "Z"
		}
	}
	return v
}

// set puts a value of JSON into a field, the way a JSON body is decoded.
func set(field reflect.Value, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, field.Addr().Interface())
}
