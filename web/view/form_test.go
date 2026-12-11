package view_test

import (
	"context"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// The body of the operation that creates a book, and of the form of its
// page: the rules are its tags, and the service's own errors.
type bookRequest struct {
	Title  string   `json:"title" minLength:"1" maxLength:"20"`
	Year   int      `json:"year" minimum:"1450"`
	Genres []string `json:"genres,omitempty" enum:"poetry,prose"`
	Next   string   `json:"next,omitempty"`
}

type bookInput struct {
	Body bookRequest
}

var (
	errTaken = problem.Conflict("title_taken", "there is a book with this title already")
	errDull  = problem.Invalid(problem.FieldError("body.title", "must not be dull", nil).WithCode("dull"))
	errGone  = problem.NotFound("shelf_gone", "the shelf is gone")
	errTwice = problem.Invalid(problem.FieldError("body.title", "line 2 is not a title", nil), problem.FieldError("body.year", "too late", nil),
		problem.FieldError("body.title", "line 3 is not a title", nil))
)

type books struct {
	mu    sync.Mutex
	shelf []string
}

func (*books) Name() string { return "books" }

func (*books) Templates() fs.FS {
	return fstest.MapFS{"index.html": file(`{{define "content"}}<h1>Books</h1>{{template "panel" .}}{{end}}
{{define "panel"}}<section id="panel">
<form method="post" action="/books">
<input name="title" value="{{.Form.Value "title"}}">{{with .Form.Error "title"}}<p class="error" data-for="title">{{.}}</p>{{end}}
<input name="year" value="{{.Form.Value "year"}}">{{with .Form.Error "year"}}<p class="error" data-for="year">{{.}}</p>{{end}}
{{range .Form.Errors "title"}}<li class="all">{{.}}</li>{{end}}
<input type="checkbox" name="genres" value="poetry"{{if .Form.Has "genres" "poetry"}} checked{{end}}>
{{with .Form.Message}}<p class="error">{{.}}</p>{{end}}
</form>
<ul>{{range .Shelf}}<li>{{.}}</li>{{end}}</ul></section>{{end}}`)}
}

type booksPage struct {
	Shelf []string
	Form  view.Form
}

func (b *books) page(c fiber.Ctx, form view.Form) error {
	b.mu.Lock()
	data := booksPage{Shelf: append([]string(nil), b.shelf...), Form: form}
	b.mu.Unlock()
	return c.Render(view.Fragment(c, "books/index", "panel"), data)
}

// add is the service: a rule of its own beyond the tags.
func (b *books) add(title string) error {
	switch title {
	case "taken":
		return errTaken
	case "dull":
		return errDull
	case "gone":
		return errGone
	case "twice":
		return errTwice
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.shelf = append(b.shelf, title)
	return nil
}

func (b *books) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/books"), "", func(_ context.Context, in *bookInput) (*struct{}, error) {
		return nil, b.add(in.Body.Title)
	}, web.Errors(errTaken, errDull, errGone, errTwice))
	r.Fiber().Get("/books", func(c fiber.Ctx) error { return b.page(c, view.Form{}) })
	r.Fiber().Get("/books/response", func(c fiber.Ctx) error {
		// A response of the API, whose member body is not a Body.
		return b.page(c, view.FormOf(struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}{Title: "Odes", Body: "text"}))
	})
	r.Fiber().Get("/books/edit", func(c fiber.Ctx) error {
		return b.page(c, view.FormOf(bookInput{Body: bookRequest{Title: "Odes", Year: 1819, Genres: []string{"poetry"}}}))
	})
	r.Fiber().Post("/books", func(c fiber.Ctx) error {
		return view.Submit(c, func(in *bookInput) (string, error) {
			if in.Body.Next != "" {
				return in.Body.Next, b.add(in.Body.Title)
			}
			return "/books", b.add(in.Body.Title)
		}, func(form view.Form) error { return b.page(c, form) })
	})
}

func library(t *testing.T) *webtest.Client {
	t.Helper()
	pages := view.New(view.Config{}, shell, view.WithFuncs(map[string]any{"shout": strings.ToUpper}))
	return webtest.New(t, []gosei.Module{pages, &books{}}, web.WithViews(pages))
}

func TestAFormAcceptedRedirectsToItsPage(t *testing.T) {
	c := library(t)

	// Post/Redirect/Get: a 303 to the page.
	res := c.WithoutRedirects().PostForm("/books", url.Values{"title": {"Ulysses"}, "year": {"1922"}}).RequireStatus(http.StatusSeeOther)
	if res.Header.Get("Location") != "/books" {
		t.Fatalf("Location = %q", res.Header.Get("Location"))
	}
	page := string(c.Get("/books").RequireStatus(http.StatusOK).Body)
	if !strings.Contains(page, "<li>Ulysses</li>") || !strings.Contains(page, "<h1>Books</h1>") {
		t.Fatalf("the page:\n%s", page)
	}

	// htmx follows the redirect with its header, and the page answers it
	// with the panel alone.
	panel := string(c.With("HX-Request", "true").PostForm("/books", url.Values{"title": {"Dubliners"}, "year": {"1914"}}).
		RequireStatus(http.StatusOK).Body)
	if !strings.HasPrefix(panel, `<section id="panel">`) || !strings.Contains(panel, "<li>Dubliners</li>") {
		t.Fatalf("the panel:\n%s", panel)
	}

	// Only to a path of this site.
	res = c.WithoutRedirects().PostForm("/books", url.Values{"title": {"Away"}, "year": {"1999"}, "next": {"//evil.example/"}}).
		RequireStatus(http.StatusSeeOther)
	if res.Header.Get("Location") != "/" {
		t.Fatalf("Location = %q", res.Header.Get("Location"))
	}
}

func TestARefusedFormIsShownAgainWithWhatWasTyped(t *testing.T) {
	c := library(t)

	for name, tc := range map[string]struct {
		form   url.Values
		status int
		want   []string
	}{
		"a tag": {url.Values{"title": {""}, "year": {"1200"}, "genres": {"poetry"}}, http.StatusUnprocessableEntity,
			[]string{`<p class="error" data-for="title">expected length &gt;= 1</p>`, `value="1200"`, `<p class="error" data-for="year">expected number &gt;= 1450</p>`, `value="poetry" checked`}},
		"not a number": {url.Values{"title": {"Ok"}, "year": {"soon"}}, http.StatusUnprocessableEntity,
			[]string{`value="soon"`, `data-for="year"`}},
		"a rule of the service": {url.Values{"title": {"dull"}, "year": {"2001"}}, http.StatusUnprocessableEntity,
			[]string{`value="dull"`, `<p class="error" data-for="title">must not be dull</p>`}},
		"every error of a field": {url.Values{"title": {"twice"}, "year": {"2001"}}, http.StatusUnprocessableEntity,
			[]string{`<p class="error" data-for="title">line 2 is not a title</p>`, `<li class="all">line 2 is not a title</li><li class="all">line 3 is not a title</li>`}},
		"a conflict": {url.Values{"title": {"taken"}, "year": {"2001"}}, http.StatusConflict,
			[]string{`value="taken"`, `<p class="error">there is a book with this title already</p>`}},
	} {
		page := string(c.PostForm("/books", tc.form).RequireStatus(tc.status).Body)
		panel := string(c.With("HX-Request", "true").PostForm("/books", tc.form).RequireStatus(tc.status).Body)
		if !strings.Contains(page, "<h1>Books</h1>") || strings.Contains(panel, "<h1>") {
			t.Errorf("%s: the page must come whole, the panel alone:\n%s\n%s", name, page, panel)
		}
		for _, want := range tc.want {
			if !strings.Contains(page, want) || !strings.Contains(panel, want) {
				t.Errorf("%s: lacks %s:\n%s", name, want, page)
			}
		}
		if strings.Contains(page, "<li>") {
			t.Errorf("%s: a refused form stored a book:\n%s", name, page)
		}
	}

	// The API refuses the same input with the same field error.
	p := c.Post("/v1/books", map[string]any{"title": "", "year": 1200}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 2 || p.Errors[0].Message != "expected length >= 1" {
		t.Errorf("the API: %+v", p.Errors)
	}

	// An error the person cannot fix in the form is the error page.
	c.With("Accept", "text/html").PostForm("/books", url.Values{"title": {"gone"}, "year": {"2001"}}).RequireStatus(http.StatusNotFound)
}

func TestFormOfFillsAFormToEdit(t *testing.T) {
	page := string(library(t).Get("/books/edit").RequireStatus(http.StatusOK).Body)
	for _, want := range []string{`value="Odes"`, `value="1819"`, `value="poetry" checked`} {
		if !strings.Contains(page, want) {
			t.Errorf("lacks %s:\n%s", want, page)
		}
	}
	if strings.Contains(page, `class="error"`) {
		t.Errorf("a form to edit is not refused:\n%s", page)
	}
	if page := string(library(t).Get("/books/response").RequireStatus(http.StatusOK).Body); !strings.Contains(page, `value="Odes"`) {
		t.Errorf("a response fills the form:\n%s", page)
	}
}
