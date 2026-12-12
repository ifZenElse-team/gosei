package view_test

import (
	"context"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func file(body string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(body)} }

// shell is the part of a site that belongs to no module.
var shell = fstest.MapFS{
	"templates/layout.html": file(`<!doctype html><title>{{block "title" .}}{{appName}}{{end}}</title>
<link rel="stylesheet" href="{{asset "app.css"}}">
<nav>{{range nav}}<a href="{{.Path}}">{{.Title}}</a>{{end}}</nav>
<main>{{block "content" .}}{{end}}</main>{{template "footer" .}}{{liveReload}}`),
	"templates/partials/footer.html": file(`{{define "footer"}}<footer>{{shout "made with gosei"}}</footer>{{end}}`),
	"templates/home.html":            file(`{{define "content"}}<h1>Welcome</h1>{{end}}`),
	"templates/error.html":           file(`{{define "title"}}{{.Status}}{{end}}{{define "content"}}<h1>{{.Title}}</h1><p>{{.Detail}}</p><code>{{.Code}}</code>{{end}}`),
	"static/app.css":                 file(`body{margin:0}`),
	"static/img/logo.svg":            file(`<svg/>`),
}

type order struct{ Name string }

// orders is a module with a page of its own.
type orders struct{}

func (orders) Name() string { return "orders" }

func (orders) Templates() fs.FS {
	return fstest.MapFS{"index.html": file(`{{define "title"}}Orders{{end}}
{{define "content"}}<h1>Orders</h1>{{template "list" .}}{{end}}
{{define "list"}}<ul id="list">{{range .}}<li>{{.Name}}</li>{{end}}</ul>{{end}}`)}
}

func (orders) Nav() []view.Link { return []view.Link{{Title: "Orders", Path: "/orders"}} }

func (orders) Routes(r *web.Router) {
	data := []order{{"first"}, {"<script>alert(1)</script>"}}
	r.Fiber().Get("/", func(c fiber.Ctx) error { return c.Render("home", nil) })
	// One handler for a person opening the page and for htmx updating a
	// part of it.
	r.Fiber().Get("/orders", func(c fiber.Ctx) error {
		return c.Render(view.Fragment(c, "orders/index", "list"), data)
	})
	r.Fiber().Get("/orders/missing", func(fiber.Ctx) error { return web.NotFound("order_not_found", "no such order") })
	r.Fiber().Get("/orders/broken", func(c fiber.Ctx) error { return c.Render("orders/nope", nil) })
	// Two forms limited to one post a minute: one shows the error page when
	// it refuses, the other its own page again.
	limit := web.RateLimit(1, time.Minute, web.ByIP())
	r.Fiber().Post("/orders", web.Public(), limit, func(c fiber.Ctx) error { return c.Redirect().To("/orders") })
	r.Fiber().Post("/orders/note", web.Public(), limit, web.OnRefusal(func(c fiber.Ctx, p *web.Problem) error {
		return c.Status(p.Status).Render("orders/index", []order{{"refused: " + p.Code + " " + c.FormValue("name")}})
	}), func(c fiber.Ctx) error { return c.Redirect().To("/orders") })
}

func site(t *testing.T, cfg view.Config) *webtest.Client {
	t.Helper()
	pages := view.New(cfg, shell, view.WithFuncs(template.FuncMap{"shout": strings.ToUpper}))
	return webtest.New(t, []gosei.Module{pages, orders{}}, web.WithViews(pages))
}

func TestPagesOfTheShellAndOfModulesShareTheLayout(t *testing.T) {
	c := site(t, view.Config{})

	home := c.Get("/").RequireStatus(http.StatusOK)
	if ct := home.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	for _, want := range []string{
		"<title>test</title>", // the default of the layout: the application name
		"<h1>Welcome</h1>",
		`<a href="/orders">Orders</a>`,     // the navigation, from the modules
		"<footer>MADE WITH GOSEI</footer>", // a shared partial and a custom function
		`href="/static/app.css?v=`,         // a versioned asset
	} {
		if !strings.Contains(string(home.Body), want) {
			t.Errorf("the home page lacks %q:\n%s", want, home.Body)
		}
	}

	page := string(c.Get("/orders").RequireStatus(http.StatusOK).Body)
	for _, want := range []string{"<title>Orders</title>", "<h1>Orders</h1>", "<li>first</li>", "<nav>", "<footer>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the module page lacks %q:\n%s", want, page)
		}
	}
	// Values are escaped for the place they are put in.
	if strings.Contains(page, "<script>alert") || !strings.Contains(page, "&lt;script&gt;") {
		t.Errorf("values must be escaped:\n%s", page)
	}
}

// invoices hands over its templates/ directory as it is embedded.
type invoices struct{}

func (invoices) Name() string { return "invoices" }

func (invoices) Templates() fs.FS {
	return fstest.MapFS{"templates/index.html": file(`{{define "content"}}<h1>Invoices</h1>{{end}}`)}
}

func (invoices) Routes(r *web.Router) {
	r.Fiber().Get("/invoices", func(c fiber.Ctx) error { return c.Render("invoices/index", nil) })
}

func TestAModuleMayHandOverItsTemplatesDirectory(t *testing.T) {
	pages := view.New(view.Config{}, shell, view.WithFuncs(template.FuncMap{"shout": strings.ToUpper}))
	c := webtest.New(t, []gosei.Module{pages, invoices{}}, web.WithViews(pages))
	if page := string(c.Get("/invoices").RequireStatus(http.StatusOK).Body); !strings.Contains(page, "<h1>Invoices</h1>") {
		t.Fatalf("the page of the module:\n%s", page)
	}
}

func TestFragmentIsOneBlockWithoutTheLayout(t *testing.T) {
	c := site(t, view.Config{})
	fragment := string(c.With("HX-Request", "true").Get("/orders").RequireStatus(http.StatusOK).Body)
	if !strings.HasPrefix(fragment, `<ul id="list">`) || !strings.Contains(fragment, "<li>first</li>") {
		t.Errorf("htmx must get the block alone:\n%s", fragment)
	}
	for _, unwanted := range []string{"<title>", "<nav>", "<h1>", "<footer>"} {
		if strings.Contains(fragment, unwanted) {
			t.Errorf("a fragment must not carry %q:\n%s", unwanted, fragment)
		}
	}
}

func TestStaticFilesAreCachedByVersion(t *testing.T) {
	c := site(t, view.Config{})
	home := string(c.Get("/").Body)
	start := strings.Index(home, "/static/app.css?v=")
	url := home[start : start+strings.Index(home[start:], `"`)]

	versioned := c.Get(url).RequireStatus(http.StatusOK)
	if string(versioned.Body) != "body{margin:0}" || !strings.HasPrefix(versioned.Header.Get("Content-Type"), "text/css") {
		t.Errorf("got %q %q", versioned.Header.Get("Content-Type"), versioned.Body)
	}
	if got := versioned.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("a versioned URL is cached for good, Cache-Control = %q", got)
	}
	// Without the version, or with a stale one, the browser must ask again.
	for _, u := range []string{"/static/app.css", "/static/app.css?v=stale", "/static/img/logo.svg"} {
		if got := c.Get(u).RequireStatus(http.StatusOK).Header.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q", u, got)
		}
	}
	c.Get("/static/nope.css").RequireStatus(http.StatusNotFound)
	c.Get("/static/..%2ftemplates/layout.html").RequireStatus(http.StatusNotFound)
}

func TestErrorsAreAPageForBrowsersAndAProblemForPrograms(t *testing.T) {
	c := site(t, view.Config{})
	browser := c.With("Accept", "text/html,*/*;q=0.8")

	// An error a handler returned, and a route that does not exist.
	for path, want := range map[string][]string{
		"/orders/missing": {"<title>404</title>", "<h1>Not Found</h1>", "<p>no such order</p>", "<code>order_not_found</code>", "<nav>"},
		"/nowhere":        {"<title>404</title>", "<code>not_found</code>"},
	} {
		res := browser.Get(path).RequireStatus(http.StatusNotFound)
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: Content-Type = %q", path, res.Header.Get("Content-Type"))
		}
		for _, w := range want {
			if !strings.Contains(string(res.Body), w) {
				t.Errorf("%s: the error page lacks %q:\n%s", path, w, res.Body)
			}
		}
	}

	// The same errors for a program.
	p := c.Get("/orders/missing").RequireStatus(http.StatusNotFound).Problem()
	if p.Code != "order_not_found" || p.Detail != "no such order" || p.RequestID == "" {
		t.Errorf("problem: %+v", p)
	}

	// A page that does not exist is a bug: a 500 that names nothing to the
	// visitor.
	res := browser.Get("/orders/broken").RequireStatus(http.StatusInternalServerError)
	if strings.Contains(string(res.Body), "orders/nope") || !strings.Contains(string(res.Body), "internal error") {
		t.Errorf("a server error must not expose its cause:\n%s", res.Body)
	}
}

// A form a browser posts and the server refuses before its handler — here
// over a rate limit — is answered with the error page, or with what the
// route's OnRefusal renders; a program gets the problem either way.
func TestARefusedFormIsAPage(t *testing.T) {
	c := site(t, view.Config{}).WithoutRedirects()
	browser := c.With("Accept", "text/html,*/*;q=0.8").With("Content-Type", "application/x-www-form-urlencoded")
	browser.Post("/orders", "name=a").RequireStatus(http.StatusSeeOther)
	res := browser.Post("/orders", "name=b").RequireStatus(http.StatusTooManyRequests)
	for _, w := range []string{"<title>429</title>", "<code>rate_limited</code>", "try again in"} {
		if !strings.Contains(string(res.Body), w) || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("the error page lacks %q:\n%s", w, res.Body)
		}
	}
	if res.Header.Get("Retry-After") == "" {
		t.Error("the page has no Retry-After")
	}
	c.With("Content-Type", "application/x-www-form-urlencoded").Post("/orders", "name=c").
		RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)

	browser.Post("/orders/note", "name=a").RequireStatus(http.StatusSeeOther)
	res = browser.Post("/orders/note", "name=Ann").RequireStatus(http.StatusTooManyRequests)
	if !strings.Contains(string(res.Body), "<li>refused: rate_limited Ann</li>") || !strings.Contains(string(res.Body), "<h1>Orders</h1>") {
		t.Errorf("OnRefusal did not render the page of the form:\n%s", res.Body)
	}
}

func TestLiveReloadIsThereOnlyWhenAskedFor(t *testing.T) {
	off := site(t, view.Config{})
	if strings.Contains(string(off.Get("/").Body), "<script>") {
		t.Error("no script without live reload")
	}
	off.Get("/__gosei/live").RequireStatus(http.StatusNotFound)

	on := site(t, view.Config{LiveReload: true})
	boot := string(on.Get("/__gosei/live").RequireStatus(http.StatusOK).Body)
	if len(boot) != 12 {
		t.Fatalf("boot id = %q", boot)
	}
	if home := string(on.Get("/").Body); !strings.Contains(home, "<script>") || !strings.Contains(home, boot) {
		t.Errorf("the page must carry the script with the id of this run:\n%s", home)
	}
	// Another run of the application has another id: that is what the
	// page notices.
	if again := string(site(t, view.Config{LiveReload: true}).Get("/__gosei/live").Body); again == boot {
		t.Error("every run must have its own id")
	}
}

func TestBrokenTemplatesFailTheStartup(t *testing.T) {
	layout := `{{block "content" .}}{{end}}`
	for name, tc := range map[string]struct {
		shell fs.FS
		want  string
	}{
		"no layout":    {fstest.MapFS{"templates/home.html": file("x")}, "need templates/layout.html"},
		"syntax error": {fstest.MapFS{"templates/layout.html": file(layout), "templates/home.html": file("{{if}}")}, `page "home"`},
		"unknown func": {fstest.MapFS{"templates/layout.html": file(layout), "templates/home.html": file("{{nope}}")}, `function "nope" not defined`},
	} {
		// A broken template must stop the application at startup, not
		// surprise the first visitor of the page.
		app := goseitest.New()
		app.Use(view.New(view.Config{}, tc.shell))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := app.Run(ctx)
		cancel()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// The templates of one directory — the layout, the shell's pages, the
// partials and a directory per module — with the static files given apart:
// the pages are named after their paths, and a module needs no Templates.
func TestOneDirectoryOfTemplates(t *testing.T) {
	templates := fstest.MapFS{}
	for name, f := range shell {
		if rest, ok := strings.CutPrefix(name, "templates/"); ok {
			templates[rest] = f
		}
	}
	templates["templates.go"] = file("package templates") // what embeds them, ignored
	templates["orders/index.html"] = file(`{{define "content"}}<h1>Orders</h1>{{template "list" .}}{{end}}
{{define "list"}}<ul id="list">{{range .}}<li>{{.Name}}</li>{{end}}</ul>{{end}}`)
	templates["auth/sign-in.html"] = file(`{{define "content"}}<h1>Sign in</h1>{{end}}`)
	static := fstest.MapFS{"static/app.css": shell["static/app.css"], "static/img/logo.svg": shell["static/img/logo.svg"]}

	pages := view.New(view.Config{}, templates, view.WithStatic(static), view.WithFuncs(template.FuncMap{"shout": strings.ToUpper}))
	routes := routesOnly{}
	c := webtest.New(t, []gosei.Module{pages, routes}, web.WithViews(pages))
	if got := strings.Join(pages.Pages(), " "); got != "auth/sign-in error home orders/index" {
		t.Fatalf("pages: %s", got)
	}
	home := string(c.Get("/").RequireStatus(http.StatusOK).Body)
	if !strings.Contains(home, "<h1>Welcome</h1>") || !strings.Contains(home, "MADE WITH GOSEI") || !strings.Contains(home, "/static/app.css?v=") {
		t.Errorf("the start page:\n%s", home)
	}
	list := string(c.With("HX-Request", "true").Get("/orders").RequireStatus(http.StatusOK).Body)
	if !strings.HasPrefix(list, `<ul id="list">`) {
		t.Errorf("the fragment:\n%s", list)
	}
	c.Get("/static/img/logo.svg").RequireStatus(http.StatusOK)
}

// routesOnly is a module with pages in the directory of the templates: it
// has routes and no Templates.
type routesOnly struct{}

func (routesOnly) Name() string { return "orders" }

func (routesOnly) Routes(r *web.Router) {
	r.Fiber().Get("/", func(c fiber.Ctx) error { return c.Render("home", nil) })
	r.Fiber().Get("/orders", func(c fiber.Ctx) error {
		return c.Render(view.Fragment(c, "orders/index", "list"), []order{{"first"}})
	})
}
