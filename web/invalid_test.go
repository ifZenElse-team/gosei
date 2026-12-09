package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

type field struct {
	Key string `json:"key" minLength:"1"`
}

type taggedInput struct {
	Body struct {
		Slug   string  `json:"slug" maxLength:"5"`
		Fields []field `json:"fields,omitempty"`
		Min    int     `json:"min,omitempty" dependentRequired:"max"`
		Max    int     `json:"max,omitempty"`
	}
}

type codedInput struct {
	Body struct {
		Slug string `json:"slug"`
	}
}

// forms answers the same invalid input once from its tags and once from
// its own code, through an operation and through a plain route.
type forms struct{}

func (forms) Name() string { return "forms" }

func (forms) Routes(r *web.Router) {
	api := r.Group("/v1/forms")
	huma.Post(api, "/tagged", func(context.Context, *taggedInput) (*struct{}, error) {
		return nil, nil
	})
	huma.Post(api, "/coded", func(_ context.Context, in *codedInput) (*struct{}, error) {
		if len(in.Body.Slug) > 5 {
			return nil, web.Invalid(web.FieldError("body.slug", "expected length <= 5", in.Body.Slug))
		}
		return nil, nil
	})
	r.Fiber().Post("/forms/plain", func(c fiber.Ctx) error {
		var body struct {
			Slug string `json:"slug"`
		}
		if err := c.Bind().JSON(&body); err != nil {
			return err
		}
		return web.Invalid(web.FieldError("body.slug", "expected length <= 5", body.Slug))
	})
}

// shape is a problem without its request id, the one member that differs
// between two requests.
func shape(t *testing.T, res *webtest.Response) map[string]any {
	t.Helper()
	var m map[string]any
	res.JSON(&m)
	if m["requestId"] == "" || m["requestId"] == nil {
		t.Errorf("no requestId in %s", res.Body)
	}
	delete(m, "requestId")
	return m
}

// An application reports invalid input it finds in its own code exactly as
// a failed tag is reported: a client sees one shape of "invalid input".
func TestInvalidInputFromCodeLooksLikeATagFailure(t *testing.T) {
	c := webtest.New(t, []gosei.Module{forms{}})
	body := map[string]any{"slug": "toolong"}

	tagged := c.Post("/v1/forms/tagged", body).RequireStatus(http.StatusUnprocessableEntity)
	want := shape(t, tagged)
	if want["errorCode"] != "invalid_argument" {
		t.Fatalf("a tag failure: %s", tagged.Body)
	}
	for _, path := range []string{"/v1/forms/coded", "/forms/plain"} {
		res := c.Post(path, body).RequireStatus(http.StatusUnprocessableEntity)
		if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, web.ProblemContentType) {
			t.Errorf("%s: Content-Type %q", path, ct)
		}
		if got := shape(t, res); !reflect.DeepEqual(got, want) {
			t.Errorf("%s answers\n%s\nwhile a tag failure is\n%s", path, res.Body, tagged.Body)
		}
	}
	if code := web.ErrorCode(web.Invalid(web.FieldError("body.x", "m", 1))); code != "invalid_argument" {
		t.Errorf("ErrorCode(Invalid(…)) = %q", code)
	}
}

// Several field errors are reported together, in the order given.
func TestInvalidReportsEveryField(t *testing.T) {
	err := web.Invalid(
		web.FieldError("body.fields[3].key", "duplicate key", "email"),
		web.FieldError("body.fields[3].options", "a select needs options", nil),
	)
	data, mErr := json.Marshal(err)
	if mErr != nil {
		t.Fatal(mErr)
	}
	want := `{"title":"Unprocessable Entity","status":422,"detail":"validation failed","errors":[` +
		`{"message":"duplicate key","location":"body.fields[3].key","value":"email"},` +
		`{"message":"a select needs options","location":"body.fields[3].options"}],"errorCode":"invalid_argument"}`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
}

// A slice of field errors is reported as Invalid reports them; nil entries
// are skipped, and a slice without any is no error at all.
func TestInvalidAllTakesASlice(t *testing.T) {
	errs := []*web.ErrorDetail{
		web.FieldError("body.fields[3].key", "duplicate key", "email"),
		nil,
		web.FieldError("body.fields[3].options", "a select needs options", nil),
	}
	err := web.InvalidAll(errs)
	errs[0] = web.FieldError("body.other", "changed", nil) // the slice is not kept
	got, gErr := json.Marshal(err)
	want, wErr := json.Marshal(web.Invalid(
		web.FieldError("body.fields[3].key", "duplicate key", "email"),
		web.FieldError("body.fields[3].options", "a select needs options", nil),
	))
	if gErr != nil || wErr != nil || string(got) != string(want) {
		t.Fatalf("InvalidAll: %s, %v\nInvalid:    %s, %v", got, gErr, want, wErr)
	}
	for _, empty := range [][]*web.ErrorDetail{nil, {}, {nil}} {
		if err := web.InvalidAll(empty); err != nil {
			t.Errorf("InvalidAll(%v) = %v; want nil", empty, err)
		}
	}
	if code := web.ErrorCode(web.InvalidAll(errs)); code != "invalid_argument" {
		t.Errorf("ErrorCode(InvalidAll(…)) = %q", code)
	}
}

// A missing required member is reported at its own location, like a wrong
// value of the same member, not at the object that lacks it.
func TestMissingMemberIsReportedAtItsLocation(t *testing.T) {
	c := webtest.New(t, []gosei.Module{forms{}})

	for _, tc := range []struct {
		name string
		body string
		want []web.ErrorDetail
	}{
		{"top level", `{}`, []web.ErrorDetail{
			{Location: "body.slug", Message: "expected required property slug to be present"},
		}},
		{"nested", `{"slug":"a","fields":[{"key":"k"},{}]}`, []web.ErrorDetail{
			{Location: "body.fields[1].key", Message: "expected required property key to be present"},
		}},
		{"dependent", `{"slug":"a","min":1}`, []web.ErrorDetail{
			{Location: "body.max", Message: "expected property max to be present when min is present"},
		}},
		{"next to a wrong value", `{"slug":"toolong","fields":[{"key":""},{}]}`, []web.ErrorDetail{
			{Location: "body.fields[0].key", Message: "expected length >= 1", Value: ""},
			{Location: "body.fields[1].key", Message: "expected required property key to be present"},
			{Location: "body.slug", Message: "expected length <= 5", Value: "toolong"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := c.Post("/v1/forms/tagged", tc.body).RequireStatus(http.StatusUnprocessableEntity)
			p := res.Problem()
			var got []web.ErrorDetail
			for _, d := range p.Errors {
				got = append(got, *d)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("errors: %s", res.Body)
			}
		})
	}
}
