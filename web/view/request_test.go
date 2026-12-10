package view_test

import (
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// office is a site with pages for everybody, for the signed-in and for
// admins; its layout shows who is signed in and the navigation they may
// follow.
var officeShell = fstest.MapFS{
	"templates/layout.html": file(`<html lang="{{lang}}"><nav>{{range nav}}<a href="{{.Path}}"{{if eq .Path path}} aria-current="page"{{end}}>{{.Title}}</a>{{end}}</nav>` +
		`{{with user}}<p id="me">{{.UserID}}</p>{{else}}<p id="me">nobody</p>{{end}}{{block "content" .}}{{end}}</html>`),
	"templates/home.html":  file(`{{define "content"}}<h1>Home</h1>{{if can "POST /people"}}<button>Invite</button>{{end}}{{end}}`),
	"templates/error.html": file(`{{define "content"}}<h1>{{.Status}}</h1>{{end}}`),
}

type office struct{}

func (office) Name() string { return "office" }

func (office) Templates() fs.FS {
	return fstest.MapFS{"list.html": file(`{{define "content"}}<h1>List</h1>{{template "rows" .}}{{end}}
{{define "rows"}}<div id="rows">{{range .Items}}<i>{{.}}</i>{{end}}<a id="next" href="{{link "page" .Next}}">next</a><a id="sort" href="{{link "sort" "name" "page" ""}}">by name</a><a id="csv" href="{{link "/issues.csv" "page" ""}}">csv</a> {{when "now"}}</div>{{end}}`)}
}

func (office) Nav() []view.Link {
	return []view.Link{{Title: "Issues", Path: "/issues"}, {Title: "People", Path: "/people"}, {Title: "Help", Path: "/"}}
}

func (office) Routes(r *web.Router) {
	f := r.Fiber()
	f.Get("/", web.Public(), func(c fiber.Ctx) error { return c.Render("home", nil) })
	f.Get("/issues", web.SignedIn(), func(c fiber.Ctx) error {
		return c.Render(view.Fragment(c, "office/list", "rows"), map[string]any{"Items": []string{"a", "b"}, "Next": 2})
	})
	f.Get("/people", web.Role("admin"), func(c fiber.Ctx) error { return c.Render("office/list", map[string]any{"Next": 2}) })
	f.Post("/people", web.Role("admin"), func(c fiber.Ctx) error { return c.SendStatus(http.StatusCreated) })
}

func officeSite(t *testing.T) *webtest.Client {
	t.Helper()
	pages := view.New(view.Config{}, officeShell, view.WithFuncs(template.FuncMap{
		// The language of the request: what a project hangs its own
		// per-request values on.
		"lang": func(c fiber.Ctx) string {
			if l := c.Query("lang"); l != "" {
				return l
			}
			return "en"
		},
		"when": func(c fiber.Ctx, what string) string { return what + "@" + c.Path() },
	}))
	return webtest.New(t, []gosei.Module{webtest.Auth(), pages, office{}}, web.WithViews(pages))
}

func TestTheLayoutShowsWhatTheUserMayOpen(t *testing.T) {
	c := officeSite(t)

	for who, tc := range map[string]struct {
		client      *webtest.Client
		me          string
		shown, gone []string
	}{
		"anonymous": {c, "nobody", []string{`href="/"`}, []string{`href="/issues"`, `href="/people"`, "Invite"}},
		"member":    {c.As("ann"), "ann", []string{`href="/issues"`, `href="/"`}, []string{`href="/people"`, "Invite"}},
		"admin":     {c.As("bob", "admin"), "bob", []string{`href="/issues"`, `href="/people"`, "<button>Invite</button>"}, nil},
	} {
		home := string(tc.client.Get("/").RequireStatus(http.StatusOK).Body)
		if !strings.Contains(home, `<p id="me">`+tc.me+`</p>`) || !strings.Contains(home, `<html lang="en">`) {
			t.Errorf("%s: the layout does not know the request:\n%s", who, home)
		}
		for _, want := range tc.shown {
			if !strings.Contains(home, want) {
				t.Errorf("%s: %s is not shown:\n%s", who, want, home)
			}
		}
		for _, unwanted := range tc.gone {
			if strings.Contains(home, unwanted) {
				t.Errorf("%s: %s is shown:\n%s", who, unwanted, home)
			}
		}
		if !strings.Contains(home, `<a href="/" aria-current="page">Help</a>`) {
			t.Errorf("%s: the current page is not marked:\n%s", who, home)
		}
	}

	// The error page, too, is rendered for the request.
	refused := string(c.As("ann").With("Accept", "text/html").Get("/people").RequireStatus(http.StatusForbidden).Body)
	if !strings.Contains(refused, `<p id="me">ann</p>`) || !strings.Contains(refused, "<h1>403</h1>") {
		t.Errorf("the error page:\n%s", refused)
	}
}

func TestLinksKeepTheQueryOfTheRequest(t *testing.T) {
	c := officeSite(t).As("ann")

	page := string(c.Get("/issues?status=open&q=a%26b&page=1&lang=lv&label=").RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`<html lang="lv">`,
		`id="next" href="/issues?lang=lv&amp;page=2&amp;q=a%26b&amp;status=open"`,
		`id="sort" href="/issues?lang=lv&amp;q=a%26b&amp;sort=name&amp;status=open"`,
		`id="csv" href="/issues.csv?lang=lv&amp;q=a%26b&amp;status=open"`,
		`now@/issues`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s:\n%s", want, page)
		}
	}

	// A fragment for htmx is rendered with the request as well.
	rows := string(c.With("HX-Request", "true").Get("/issues?q=x").RequireStatus(http.StatusOK).Body)
	if !strings.HasPrefix(rows, `<div id="rows">`) || !strings.Contains(rows, `href="/issues?page=2&amp;q=x"`) {
		t.Errorf("the fragment:\n%s", rows)
	}
}

// Pages rendered at once for different users each show their own user.
func TestRequestsRenderedAtOnceKeepTheirOwnUser(t *testing.T) {
	c := officeSite(t)
	var wg sync.WaitGroup
	errs := make(chan string, 200)
	for i := range 200 {
		wg.Go(func() {
			who := fmt.Sprintf("user%d", i)
			home := string(c.As(who).Get("/?lang=" + who).Body)
			if !strings.Contains(home, `<p id="me">`+who+`</p>`) || !strings.Contains(home, `lang="`+who+`"`) {
				errs <- home
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("a page shows another request:\n%s", e)
	}
}

// A function of the application keeps a name the engine also has.
func TestAFunctionOfTheApplicationKeepsItsName(t *testing.T) {
	shell := fstest.MapFS{"templates/layout.html": file(`{{path}}|{{user}}`), "templates/home.html": file(``)}
	pages := view.New(view.Config{}, shell, view.WithFuncs(template.FuncMap{"path": func() string { return "mine" }}))
	c := webtest.New(t, []gosei.Module{pages, homeOnly{}}, web.WithViews(pages))
	if got := string(c.Get("/").RequireStatus(http.StatusOK).Body); got != "mine|&lt;nil&gt;" {
		t.Fatalf("got %q", got)
	}
}

type homeOnly struct{}

func (homeOnly) Name() string { return "home" }

func (homeOnly) Routes(r *web.Router) {
	r.Fiber().Get("/", func(c fiber.Ctx) error { return c.Render("home", nil) })
}

type anyPath struct{}

func (anyPath) Name() string { return "any" }

func (anyPath) Routes(r *web.Router) {
	r.Fiber().Get("/*", func(c fiber.Ctx) error { return c.Render("home", nil) })
}

// A link is to this site, whatever the path of the request.
func TestALinkStaysOnTheSite(t *testing.T) {
	shell := fstest.MapFS{"templates/layout.html": file(`{{link "page" 2}}`), "templates/home.html": file(``)}
	pages := view.New(view.Config{}, shell)
	c := webtest.New(t, []gosei.Module{pages, anyPath{}}, web.WithViews(pages))
	if got := string(c.Get("/orders?q=a").RequireStatus(http.StatusOK).Body); got != "/orders?page=2&amp;q=a" {
		t.Errorf("got %q", got)
	}
	if got := string(c.Get("//evil.example/x").RequireStatus(http.StatusOK).Body); got != "/?page=2" {
		t.Errorf("a request for //evil.example/x links to %q", got)
	}
}
