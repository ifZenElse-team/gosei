package view

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/web"
)

// Form is a form of a page as it is shown: the values in its fields and,
// when it was refused, why. A template reads it by the names of its
// fields, which are the JSON names of the members of the input:
//
//	<input name="name" value="{{.Form.Value "name"}}" required maxlength="200">
//	{{range .Form.Errors "name"}}<p class="error">{{.}}</p>{{end}}
//	{{with .Form.Message}}<p class="error">{{.}}</p>{{end}}
//
// The zero Form is an empty form, as a page first shows it; FormOf fills
// one with the values of an item to edit; Submit gives the refused one.
type Form struct {
	values  url.Values
	refusal *problem.Details
}

// FormOf is the form filled with v — the body of an input or the input
// itself (its Body is taken), or a response of the API, whose members have
// the same names: the value of each member under its JSON name, a list as
// one value per item, an object's members as "member.inner".
func FormOf(v any) Form {
	rv := reflect.Indirect(reflect.ValueOf(v))
	if rv.Kind() == reflect.Struct {
		// The Body of an input: a struct, not a member of JSON.
		if f, ok := rv.Type().FieldByName("Body"); ok && f.Tag.Get("json") == "" && reflect.Indirect(rv.FieldByIndex(f.Index)).Kind() == reflect.Struct {
			v = rv.FieldByIndex(f.Index).Interface()
		}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return Form{}
	}
	var members map[string]any
	if json.Unmarshal(data, &members) != nil {
		return Form{}
	}
	values := url.Values{}
	fill(values, "", members)
	return Form{values: values}
}

func fill(values url.Values, prefix string, members map[string]any) {
	for name, v := range members {
		switch v := v.(type) {
		case nil:
		case map[string]any:
			fill(values, prefix+name+".", v)
		case []any:
			for _, item := range v {
				values.Add(prefix+name, fmt.Sprint(item))
			}
		default:
			values.Set(prefix+name, fmt.Sprint(v))
		}
	}
}

// Value is the value of a field: what was typed, or what FormOf filled in.
// Of a name sent more than once, the last value counts, as for Bind.
func (f Form) Value(name string) string {
	vs := f.values[name]
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

// Values are the values of a field sent more than once: the options chosen
// of a select multiple, the boxes ticked of a group.
func (f Form) Values(name string) []string { return f.values[name] }

// Has reports whether value is among the values of a field: whether its
// option is selected or its box ticked.
//
//	<option value="{{.}}" {{if $.Form.Has "status" .}}selected{{end}}>
func (f Form) Has(name, value string) bool { return slices.Contains(f.values[name], value) }

// Error is the message of the refusal of a field — of a member of the body,
// "" when it was not refused: the message of the API (of a tag, or of an
// error of the service such as problem.FieldError("body.name", …)). Of a
// field refused more than once, it is the first; Errors has them all.
func (f Form) Error(name string) string {
	if errs := f.Errors(name); len(errs) > 0 {
		return errs[0]
	}
	return ""
}

// Errors are the messages of every refusal of a field, in the order of the
// problem — the lines of an imported file, say —, none when it was not
// refused:
//
//	{{range .Form.Errors "file"}}<p class="error">{{.}}</p>{{end}}
//
// A field holds the errors of its own location and of the locations within
// it ("lines[0].sku" of "lines", "address.city" of "address").
func (f Form) Errors(name string) []string {
	if f.refusal == nil {
		return nil
	}
	var out []string
	for _, fe := range f.refusal.Fields {
		loc := strings.TrimPrefix(fe.Location, "body.")
		if loc == name || strings.HasPrefix(loc, name+".") || strings.HasPrefix(loc, name+"[") {
			out = append(out, fe.Message)
		}
	}
	return out
}

// Message is what a refusal says that is not about one field — the detail
// of a conflict (409) —, "" for a form not refused and for invalid input,
// whose errors are those of its fields.
func (f Form) Message() string {
	if f.refusal == nil || len(f.refusal.Fields) > 0 || f.refusal.Code == problem.CodeInvalidArgument {
		return ""
	}
	return f.refusal.Detail
}

// Refused reports whether the form was refused.
func (f Form) Refused() bool { return f.refusal != nil }

// Submit handles a form posted to a page, the one way: it binds the
// request into a new I — the input of the operation of the API that does
// the same, so that its rules are written once (web.Bind) — and calls do
// with it. When do succeeds, the browser is sent where it says, with 303
// See Other: a reload does not post the form again (Post/Redirect/Get). A
// form refused — invalid input (422) or a conflict (409), of the binding or
// of do — is shown again: show is called with the form as it was sent and
// why, the status of the refusal already set. Any other error is returned,
// for the error page.
//
//	func (h *Handler) Create(c fiber.Ctx) error {
//		return view.Submit(c, func(in *CreateInput) (string, error) {
//			_, err := h.service.Create(c.Context(), in.Body.Name)
//			return "/orders", err
//		}, func(form view.Form) error {
//			return h.page(c, form) // c.Render(…), with the form in its data
//		})
//	}
//
// With htmx the same holds: htmx follows the redirect, and the page it is
// sent to answers it with a fragment (Fragment); a refusal is swapped in
// when the layout tells htmx to swap 409 and 422, as the generated one does.
// The place of a redirect is a path of this site (web.LocalPath), "/"
// otherwise.
func Submit[I any](c fiber.Ctx, do func(in *I) (string, error), show func(Form) error) error {
	var in I
	err := web.Bind(c, &in)
	if err == nil {
		var next string
		if next, err = do(&in); err == nil {
			return c.Redirect().Status(fiber.StatusSeeOther).To(web.LocalPath(next))
		}
	}
	d, ok := problem.From(err)
	if !ok || d.Status != http.StatusUnprocessableEntity && d.Status != http.StatusConflict {
		return err
	}
	c.Status(d.Status)
	return show(Form{values: sent(c), refusal: &d})
}

// sent are the values of the form of the request.
func sent(c fiber.Ctx) url.Values {
	ctype, _, _ := mime.ParseMediaType(c.Get(fiber.HeaderContentType))
	if ctype == fiber.MIMEMultipartForm {
		if form, err := c.MultipartForm(); err == nil {
			return form.Value
		}
		return url.Values{}
	}
	values, _ := url.ParseQuery(string(c.Body()))
	return values
}
