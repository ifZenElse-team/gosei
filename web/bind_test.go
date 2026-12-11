package web_test

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// noteRequest is the body of the operation that creates a note, and of the
// form of its page.
type noteRequest struct {
	Title    string     `json:"title" minLength:"1" maxLength:"20"`
	Stars    int        `json:"stars" minimum:"1" maximum:"5"`
	Public   bool       `json:"public"`
	Pinned   *bool      `json:"pinned,omitempty"`
	Tags     []string   `json:"tags" maxItems:"3"`
	Due      *time.Time `json:"due,omitempty"`
	Owner    *uuid.UUID `json:"owner,omitempty"`
	Summary  *string    `json:"summary,omitempty" maxLength:"10"`
	Location struct {
		City string `json:"city,omitempty"`
	} `json:"location"`
}

type noteInput struct {
	Body noteRequest
}

type listInput struct {
	web.PageQuery
	Sort   string   `query:"sort" enum:"title,-title" default:"-title"`
	Status []string `query:"status" enum:"open,done"`
}

// editRequest is the body of a form only a page has.
type editRequest struct {
	Title string `json:"title" minLength:"1"`
}

type editInput struct {
	ID   uuid.UUID `path:"id"`
	Body editRequest
}

// assignInput is the body of a form whose members may be set to null: each
// is required, so that its form always sends it, and nullable.
type assignInput struct {
	Body struct {
		Assignee *uuid.UUID `json:"assignee" nullable:"true"`
		Estimate *int       `json:"estimate" nullable:"true" minimum:"1"`
		Due      *time.Time `json:"due" nullable:"true"`
		Done     *bool      `json:"done" nullable:"true"`
		Note     *string    `json:"note" nullable:"true"`
	}
}

// memos is a module with an operation and a page that take one input.
type memos struct {
	got chan any
}

func (memos) Name() string { return "memos" }

func (n memos) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/notes"), "", func(_ context.Context, in *noteInput) (*struct{}, error) {
		return nil, nil
	})
	bind := func(in any) fiber.Handler {
		return func(c fiber.Ctx) error {
			v := reflect.New(reflect.TypeOf(in)).Interface()
			if err := web.Bind(c, v); err != nil {
				return err
			}
			n.got <- reflect.ValueOf(v).Elem().Interface()
			return c.SendStatus(http.StatusNoContent)
		}
	}
	r.Fiber().Post("/notes", bind(noteInput{}))
	r.Fiber().Get("/notes", bind(listInput{}))
	r.Fiber().Post("/notes/:id", bind(editInput{}))
	r.Fiber().Post("/assign", bind(assignInput{}))
}

func bound[T any](t *testing.T, got chan any) T {
	t.Helper()
	select {
	case v := <-got:
		return v.(T)
	default:
		t.Fatal("the handler did not bind")
	}
	panic("unreachable")
}

func notesApp(t *testing.T) (*webtest.Client, chan any) {
	got := make(chan any, 1)
	return webtest.New(t, []gosei.Module{memos{got: got}}), got
}

func form(pairs ...string) url.Values {
	v := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		v.Add(pairs[i], pairs[i+1])
	}
	return v
}

func TestAFormIsRefusedLikeTheBodyOfTheOperation(t *testing.T) {
	c, _ := notesApp(t)

	api := c.Post("/v1/notes", map[string]any{"title": "", "stars": 9, "public": true, "tags": []string{}, "location": map[string]any{}}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	page := c.PostForm("/notes", form("title", "", "stars", "9")).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)

	locate := func(p web.Problem) map[string]string {
		out := map[string]string{}
		for _, e := range p.Errors {
			out[e.Location] = e.Message
		}
		return out
	}
	if a, p := locate(api), locate(page); !reflect.DeepEqual(a, p) || len(a) != 2 {
		t.Fatalf("the API refused %v, the form %v", a, p)
	}

	// A value that is not a number is refused at its member, not lost.
	p := c.PostForm("/notes", form("title", "ok", "stars", "many")).RequireStatus(http.StatusUnprocessableEntity).Problem()
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.stars" {
		t.Fatalf("errors: %+v", p.Errors)
	}
}

func TestAFormIsReadAsItsSchemaSays(t *testing.T) {
	c, got := notesApp(t)

	c.PostForm("/notes", form(
		"title", "Shopping", "stars", " 4 ", "tags", "home", "tags", "food",
		"due", "2026-12-11T10:30", "owner", "", "summary", "", "location.city", "Riga",
		"submit", "Save", // a button: not a member, ignored
	)).RequireStatus(http.StatusNoContent)
	in := bound[noteInput](t, got).Body
	if in.Title != "Shopping" || in.Stars != 4 || in.Public || in.Pinned != nil || in.Location.City != "Riga" {
		t.Fatalf("bound %+v", in)
	}
	if !reflect.DeepEqual(in.Tags, []string{"home", "food"}) {
		t.Fatalf("tags %q", in.Tags)
	}
	if in.Due == nil || !in.Due.Equal(time.Date(2026, 12, 11, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("due %v", in.Due)
	}
	// An empty value of a UUID is no value; of a plain string, the empty
	// string.
	if in.Owner != nil || in.Summary == nil || *in.Summary != "" {
		t.Fatalf("owner %v, summary %v", in.Owner, in.Summary)
	}

	// A box ticked; a hidden "false" before a box lets an optional one be
	// set to false, and the box that is ticked wins.
	c.PostForm("/notes", form("title", "a", "stars", "1", "public", "on", "pinned", "false")).RequireStatus(http.StatusNoContent)
	in = bound[noteInput](t, got).Body
	if !in.Public || in.Pinned == nil || *in.Pinned || in.Tags == nil || len(in.Tags) != 0 {
		t.Fatalf("bound %+v", in)
	}
	c.PostForm("/notes", form("title", "a", "stars", "1", "pinned", "false", "pinned", "true")).RequireStatus(http.StatusNoContent)
	if in = bound[noteInput](t, got).Body; in.Pinned == nil || !*in.Pinned {
		t.Fatalf("pinned %v", in.Pinned)
	}

	// A multipart form is read alike.
	c.Upload("/notes", map[string]string{"title": "Upload", "stars": "2"}).RequireStatus(http.StatusNoContent)
	if in = bound[noteInput](t, got).Body; in.Title != "Upload" || in.Stars != 2 {
		t.Fatalf("bound %+v", in)
	}
	// And JSON, as the API reads it.
	c.Post("/notes", map[string]any{"title": "JSON", "stars": 3, "public": true, "tags": []string{}, "location": map[string]any{}}).RequireStatus(http.StatusNoContent)
	if in = bound[noteInput](t, got).Body; in.Title != "JSON" || !in.Public {
		t.Fatalf("bound %+v", in)
	}
}

func TestAQueryIsReadLikeTheParametersOfTheOperation(t *testing.T) {
	c, got := notesApp(t)

	c.Get("/notes").RequireStatus(http.StatusNoContent)
	in := bound[listInput](t, got)
	if in.Page != 1 || in.PageSize != web.DefaultPageSize || in.Sort != "-title" || in.Status != nil {
		t.Fatalf("the defaults: %+v", in)
	}

	c.Get("/notes?page=3&pageSize=50&sort=title&status=open,done&unknown=1").RequireStatus(http.StatusNoContent)
	in = bound[listInput](t, got)
	if in.Page != 3 || in.PageSize != 50 || in.Sort != "title" || !reflect.DeepEqual(in.Status, []string{"open", "done"}) {
		t.Fatalf("bound %+v", in)
	}

	// The order is one of those declared: anything else, a column or a
	// fragment of SQL, never reaches the handler.
	for _, q := range []string{"sort=created_at", "sort=title;DROP%20TABLE%20notes", "pageSize=1000", "page=0", "status=gone"} {
		p := c.Get("/notes?"+q).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		if len(p.Errors) != 1 || p.Errors[0].Location[:6] != "query." {
			t.Errorf("%s: %+v", q, p.Errors)
		}
		select {
		case v := <-got:
			t.Errorf("%s reached the handler: %+v", q, v)
		default:
		}
	}
}

func TestAPathParameterIsRead(t *testing.T) {
	c, got := notesApp(t)
	id := uuid.New()

	c.PostForm("/notes/"+id.String(), form("title", "a", "stars", "1")).RequireStatus(http.StatusNoContent)
	if in := bound[editInput](t, got); in.ID != id || in.Body.Title != "a" {
		t.Fatalf("bound %+v", in)
	}
	p := c.PostForm("/notes/42", form("title", "a", "stars", "1")).RequireStatus(http.StatusUnprocessableEntity).Problem()
	if len(p.Errors) != 1 || p.Errors[0].Location != "path.id" {
		t.Fatalf("errors: %+v", p.Errors)
	}
}

// A type that only a page binds is not put into the OpenAPI document.
func TestATypeOnlyAPageBindsIsNotDocumented(t *testing.T) {
	c, _ := notesApp(t)
	c.PostForm("/notes/"+uuid.NewString(), form("title", "a", "stars", "1")).RequireStatus(http.StatusNoContent)
	for _, m := range c.App.Modules() {
		if server, ok := m.(*web.Server); ok {
			if _, ok := server.API().OpenAPI().Components.Schemas.Map()["Web_testEditRequest"]; ok {
				t.Fatal("the document has the body of the page")
			}
			if _, ok := server.API().OpenAPI().Components.Schemas.Map()["Web_testNoteRequest"]; !ok {
				t.Fatalf("the operation's body is not documented: %v", server.API().OpenAPI().Components.Schemas.Map())
			}
			return
		}
	}
	t.Fatal("no web server")
}

// TestAnEmptyFieldOfANullableMemberIsNull: a form cannot send null; an
// empty field of a member that may be null is null — "nobody" of a
// <select> of a key, a number or a date cleared —, except a plain string,
// whose empty field is "".
func TestAnEmptyFieldOfANullableMemberIsNull(t *testing.T) {
	c, got := notesApp(t)
	c.PostForm("/assign", form("assignee", "", "estimate", "", "due", "", "done", "", "note", "")).RequireStatus(http.StatusNoContent)
	in := bound[assignInput](t, got)
	if in.Body.Assignee != nil || in.Body.Estimate != nil || in.Body.Due != nil || in.Body.Done != nil || in.Body.Note == nil || *in.Body.Note != "" {
		t.Fatalf("%+v", in.Body)
	}

	id := uuid.New()
	c.PostForm("/assign", form("assignee", id.String(), "estimate", "3", "due", "2026-12-11", "done", "on", "note", "n")).RequireStatus(http.StatusNoContent)
	in = bound[assignInput](t, got)
	if *in.Body.Assignee != id || *in.Body.Estimate != 3 || in.Body.Due.Day() != 11 || !*in.Body.Done || *in.Body.Note != "n" {
		t.Fatalf("%+v", in.Body)
	}

	// Left out, a required member is still missing — but a box, which a
	// browser does not send when it is not ticked.
	p := c.PostForm("/assign", form("estimate", "")).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 3 {
		t.Fatalf("%+v", p.Errors)
	}
}
