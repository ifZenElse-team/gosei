package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// --- the media types of uploads ---------------------------------------------

type mediaForm struct {
	Either huma.FormFile   `form:"either" contentType:"image/png,text/plain" required:"false"`
	Binary huma.FormFile   `form:"binary" contentType:"application/octet-stream, application/zip" required:"false"`
	Images []huma.FormFile `form:"images" contentType:"image/*,text/plain" required:"false"`
	Any    huma.FormFile   `form:"any" required:"false"`
	Note   string          `form:"note" required:"false"`
}

type mediaInput struct {
	RawBody huma.MultipartFormFiles[mediaForm]
}

type media struct{}

func (media) Name() string { return "media" }

func (media) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/media", func(context.Context, *mediaInput) (*struct{}, error) { return nil, nil },
		func(op *huma.Operation) { op.OperationID = "media-create" })
	r.Fiber().Post("/media", func(c fiber.Ctx) error {
		var in mediaInput
		if err := web.Bind(c, &in); err != nil {
			return err
		}
		return c.SendStatus(http.StatusNoContent)
	})
}

// TestTheListOfMediaTypesHolds: also with text/plain or
// application/octet-stream in it, with which Huma accepts every file.
func TestTheListOfMediaTypesHolds(t *testing.T) {
	c := webtest.New(t, []gosei.Module{media{}})
	const html = "<!doctype html><script>alert(1)</script>"
	for name, tc := range map[string]struct {
		part, declared, content string
		message                 string // "" for accepted
	}{
		"in the list":             {"either", "text/plain", "hello", ""},
		"with a charset":          {"either", "Text/Plain; charset=utf-8", "hello", ""},
		"not in the list":         {"either", "text/html", html, "must be a file of the type image/png or text/plain, not text/html"},
		"undeclared, accepted":    {"either", "", "hello", ""},
		"undeclared, not":         {"either", "", html, "must be a file of the type image/png or text/plain, not text/html"},
		"octet-stream is a type":  {"binary", "text/html", html, "must be a file of the type application/octet-stream or application/zip, not text/html"},
		"declared octet-stream":   {"binary", "application/octet-stream", "x", ""},
		"a wildcard":              {"images", "image/webp", "x", ""},
		"not of the wildcard":     {"images", "imagexyz/webp", "x", "must be a file of the type image/* or text/plain, not imagexyz/webp"},
		"any file without a list": {"any", "text/html", html, ""},
	} {
		for _, path := range []string{"/v1/media", "/media"} {
			res := c.Upload(path, map[string]string{"note": "n"}, webtest.File{Field: tc.part, Name: "f", ContentType: tc.declared, Content: []byte(tc.content)})
			if tc.message == "" {
				if res.Status != http.StatusNoContent {
					t.Errorf("%s, %s: %d %s", name, path, res.Status, res.Body)
				}
				continue
			}
			p := res.RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
			if len(p.Errors) != 1 || p.Errors[0].Location != "body."+tc.part || p.Errors[0].Message != tc.message {
				t.Errorf("%s, %s: %+v", name, path, p.Errors)
			}
		}
	}
}

// --- inputs an operation would ignore ----------------------------------------

type hiddenPaging struct {
	Sort string `query:"sort" default:"-created"`
}

type Paging struct {
	Sort string `query:"sort" default:"-created"`
}

type (
	embedsHidden  struct{ hiddenPaging }
	embedsPointer struct{ *Paging }
	namesStruct   struct{ Paging Paging }
	hidesField    struct {
		sort string `query:"sort"` //nolint:unused // what the test is about
	}
	embedsExported struct{ Paging }
	deepHidden     struct{ Outer }
	Outer          struct{ hiddenPaging }
	embeddedBody   struct{ WithBody }
	WithBody       struct {
		Body struct {
			Name string `json:"name"`
		}
	}
)

// TestBindRefusesWhatAnOperationIgnores: a page does not read a parameter
// the operation with the same input would not.
func TestBindRefusesWhatAnOperationIgnores(t *testing.T) {
	var in any
	var got error
	c := webtest.New(t, []gosei.Module{routes(func(f fiber.Router) {
		f.All("/bind", func(c fiber.Ctx) error { got = web.Bind(c, in); return nil })
	})})
	for name, tc := range map[string]struct {
		in   any
		want string // of the error, "" for none
	}{
		"an embedded unexported struct": {&embedsHidden{}, "web_test.embedsHidden embeds web_test.hiddenPaging, an unexported type"},
		"the same, deeper":              {&deepHidden{}, "web_test.Outer embeds web_test.hiddenPaging"},
		"an embedded pointer":           {&embedsPointer{}, "embed web_test.Paging, not a pointer"},
		"a named struct":                {&namesStruct{}, "embed web_test.Paging"},
		"an unexported field":           {&hidesField{}, `the field sort of web_test.hidesField has the tag query:"sort" but is unexported`},
		"an embedded exported struct":   {&embedsExported{}, ""},
	} {
		in, got = tc.in, nil
		c.Get("/bind")
		if tc.want == "" && got != nil || tc.want != "" && (got == nil || !strings.Contains(got.Error(), tc.want)) {
			t.Errorf("%s: %v; want %q", name, got, tc.want)
		}
	}
	if v := in; v == nil {
		t.Fatal("no input")
	}
	// The body of an embedded struct is read, as the operation reads it.
	body := &embeddedBody{}
	in = body
	c.PostForm("/bind", url.Values{"name": {"lamp"}})
	if got != nil || body.Body.Name != "lamp" {
		t.Errorf("an embedded body: %q, %v", body.Body.Name, got)
	}
}

// routes is a module of plain routes.
type routes func(fiber.Router)

func (routes) Name() string           { return "routes" }
func (m routes) Routes(r *web.Router) { m(r.Fiber()) }

// --- a partial update that clears ------------------------------------------------

type patchIssue struct {
	Status   *string                 `json:"status,omitempty" enum:"open,done"`
	Assignee web.Optional[uuid.UUID] `json:"assignee,omitzero"`
	Estimate web.Optional[int]       `json:"estimate,omitzero" minimum:"1" doc:"Hours"`
	Due      web.Optional[time.Time] `json:"due,omitzero"`
	Labels   web.Optional[[]string]  `json:"labels,omitzero" maxItems:"2"`
	Note     web.Optional[string]    `json:"note,omitzero" maxLength:"5"`
}

type patchInput struct{ Body patchIssue }

// patches records what a PATCH, by the API and by a form, was bound to.
type patches struct{ got *patchIssue }

func (patches) Name() string { return "issues" }

func (m patches) Routes(r *web.Router) {
	huma.Patch(r.Group("/v1"), "/issues", func(_ context.Context, in *patchInput) (*struct{}, error) { *m.got = in.Body; return nil, nil },
		func(op *huma.Operation) { op.OperationID = "issues-update" })
	r.Fiber().Post("/issues", func(c fiber.Ctx) error {
		var in patchInput
		if err := web.Bind(c, &in); err != nil {
			return err
		}
		*m.got = in.Body
		return nil
	})
}

func TestAPartialUpdateTellsAbsentFromNull(t *testing.T) {
	m := patches{got: &patchIssue{}}
	c := webtest.New(t, []gosei.Module{m})
	id := uuid.New()
	for name, tc := range map[string]struct {
		json string
		form url.Values
		want string // the body encoded again: absent members left out
	}{
		"absent": {`{"status":"done"}`, url.Values{"status": {"done"}}, `{"status":"done"}`},
		"null":   {`{"assignee":null,"estimate":null,"due":null}`, url.Values{"assignee": {""}, "estimate": {""}, "due": {""}}, `{"assignee":null,"estimate":null,"due":null}`},
		"a value": {`{"assignee":"` + id.String() + `","estimate":3,"due":"2026-12-31T00:00:00Z","labels":["a"],"note":"x"}`,
			url.Values{"assignee": {id.String()}, "estimate": {"3"}, "due": {"2026-12-31"}, "labels": {"a"}, "note": {"x"}},
			`{"assignee":"` + id.String() + `","estimate":3,"due":"2026-12-31T00:00:00Z","labels":["a"],"note":"x"}`},
		"an empty text": {`{"note":""}`, url.Values{"note": {""}}, `{"note":""}`},
	} {
		check := func(way string) {
			t.Helper()
			got, err := json.Marshal(m.got)
			if err != nil || string(got) != tc.want {
				t.Errorf("%s, %s: %s, %v; want %s", name, way, got, err, tc.want)
			}
			*m.got = patchIssue{}
		}
		c.With("Content-Type", "application/json").Patch("/v1/issues", tc.json).RequireStatus(http.StatusNoContent)
		check("the API")
		c.PostForm("/issues", tc.form).RequireStatus(http.StatusOK)
		check("a form")
	}

	// The rules of the member hold for its value.
	p := c.Patch("/v1/issues", map[string]any{"estimate": 0, "assignee": "me", "note": "too long", "labels": []string{"a", "b", "c"}}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 4 {
		t.Errorf("%+v", p.Errors)
	}
}

func TestAnOptionalInTheDocument(t *testing.T) {
	props := document(t, patches{got: &patchIssue{}})["components"].(map[string]any)["schemas"].(map[string]any)["WebtestPatchIssue"]
	if props == nil {
		for name, s := range document(t, patches{got: &patchIssue{}})["components"].(map[string]any)["schemas"].(map[string]any) {
			if strings.HasSuffix(name, "PatchIssue") {
				props = s
			}
		}
	}
	s, _ := json.Marshal(props)
	for _, want := range []string{
		`"assignee":{"format":"uuid","type":["string","null"]}`,
		`"estimate":{"description":"Hours","format":"int64","minimum":1,"type":["integer","null"]}`,
		`"labels":{"items":{"type":"string"},"maxItems":2,"type":["array","null"]}`,
	} {
		if !strings.Contains(string(s), want) {
			t.Errorf("the document lacks %s: %s", want, s)
		}
	}
	if strings.Contains(string(s), `"required"`) {
		t.Errorf("a member is required: %s", s)
	}
}

// --- the wording ------------------------------------------------------------------

type wordyInput struct {
	Page int    `query:"page" minimum:"1"`
	Need string `query:"need" required:"true"`
	Body struct {
		Name   string    `json:"name" minLength:"1"`
		Key    string    `json:"key" minLength:"3" maxLength:"4"`
		Code   string    `json:"code" pattern:"^[A-Z]{3}$"`
		Money  string    `json:"money" pattern:"^[A-Z]{3}$" patternDescription:"a currency, like EUR"`
		Count  int       `json:"count" maximum:"9"`
		Ratio  float64   `json:"ratio" exclusiveMinimum:"0"`
		State  string    `json:"state" enum:"open,done"`
		Mail   string    `json:"mail" format:"email"`
		Site   string    `json:"site" format:"uri"`
		At     time.Time `json:"at"`
		ID     uuid.UUID `json:"id"`
		Tags   []string  `json:"tags" minItems:"1"`
		Pairs  []string  `json:"pairs" maxItems:"2" uniqueItems:"true"`
		Whole  int       `json:"whole"`
		Yes    bool      `json:"yes"`
		Absent string    `json:"absent"`
	}
}

type wordy struct{}

func (wordy) Name() string { return "wordy" }

func (wordy) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/wordy", func(context.Context, *wordyInput) (*struct{}, error) { return nil, nil },
		func(op *huma.Operation) { op.OperationID = "wordy-create" })
	r.Fiber().Post("/wordy", func(c fiber.Ctx) error { return web.Bind(c, &wordyInput{}) })
}

// TestFieldErrorsAreForPeople: what the errors of failed tags say, the
// same from the API and a page.
func TestFieldErrorsAreForPeople(t *testing.T) {
	c := webtest.New(t, []gosei.Module{wordy{}})
	body := map[string]any{
		"name": "", "key": "12345", "code": "eur", "money": "eur", "count": 10, "ratio": 0, "state": "closed", "mail": "me", "site": ":",
		"at": "today", "id": "7", "tags": []string{}, "pairs": []string{"a", "a", "b"}, "whole": "x", "yes": "x",
	}
	want := map[string]string{
		"query.page": "must be at least 1", "query.need": "is required",
		"body.name": "must not be empty", "body.key": "must be at most 4 characters long",
		"body.code": "must match the pattern ^[A-Z]{3}$", "body.money": "must be a currency, like EUR",
		"body.count": "must be at most 9", "body.ratio": "must be more than 0", "body.state": "must be one of open, done",
		"body.mail": "must be an e-mail address", "body.site": "must be a URL", "body.at": "must be a date and time, like 2026-12-31T10:30:00Z",
		"body.id": "must be a UUID", "body.tags": "must have at least 1 item", "body.whole": "must be a whole number",
		"body.yes": "must be true or false", "body.absent": "is required",
	}
	for _, path := range []string{"/v1/wordy", "/wordy"} {
		p := c.Post(path+"?page=0", body).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		got := map[string]string{}
		pairs := 0
		for _, e := range p.Errors {
			if e.Location == "body.pairs" {
				pairs++
				if e.Message != "must have at most 2 items" && e.Message != "must not have an item twice" {
					t.Errorf("%s: pairs: %q", path, e.Message)
				}
				continue
			}
			got[e.Location] = e.Message
		}
		if pairs != 2 {
			t.Errorf("%s: %d errors of pairs", path, pairs)
		}
		for loc, msg := range want {
			if got[loc] != msg {
				t.Errorf("%s: %s: %q, want %q", path, loc, got[loc], msg)
			}
		}
	}
}
