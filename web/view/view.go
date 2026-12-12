// Package view renders the pages of a gosei application on the server, with
// html/template.
//
// The templates of an application are one directory, templates/ at the
// root of the project, embedded by its package templates: the shell — the
// layout, shared partials, the pages that belong to no module (home, error)
// —, the pages of the accounts (auth/) and the pages of every module, each
// in the directory named after it (orders/). The static files come with the
// option WithStatic.
//
//	pages := view.New(cfg.View, templates.Files(), view.WithStatic(static))
//	app.Use(pages)
//	app.Use(orders.New(db))
//	app.Use(web.New(cfg.Web, web.WithViews(pages)))
//
// A handler renders a page by name, through Fiber:
//
//	func (m *Module) page(c fiber.Ctx) error {
//		return c.Render("orders/index", data)
//	}
//
// Names. A template is named after its path in the directory, without
// .html: home.html is "home", orders/index.html is "orders/index".
// layout.html is the layout, and partials/ holds the templates every page
// may use.
//
// The shell of a project generated before that layout is a file system
// with templates/ (the shell's templates) and static/, and its modules hand
// over their own templates (TemplateProvider), named after the module; New
// tells the two apart by where layout.html is.
//
// Layout. A page is rendered inside the layout — templates/layout.html of
// the shell — which lays out the blocks the page defines, by convention
// "title" and "content".
//
// Fragments. "orders/index#list" renders the block named "list" of that
// page on its own, without the layout: what a request made by htmx wants in
// return. Fragment picks the name for a handler that serves both kinds of
// request.
//
// The request. Every template — the layout, a page, a fragment, the error
// page — is rendered with the request at hand: the functions user, can,
// nav, path and link answer for it, and so does a function of WithFuncs
// whose first parameter is a fiber.Ctx. A page's data is its own.
package view

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
)

// Config is the configuration of the view engine. Embed it as a section of
// the application config:
//
//	type Config struct {
//		View view.Config // VIEW__LIVE_RELOAD
//	}
type Config struct {
	LiveReload bool `default:"false" doc:"make the page in the browser reload when the application restarts; for development"`
}

// TemplateProvider is implemented by modules that keep their pages
// themselves — the layout of projects generated before the templates went
// to one directory; a module of that directory needs nothing. Templates
// returns a file system with the .html files of the module; a file
// "index.html" of the module "orders" becomes the page "orders/index". A
// file system that holds nothing but a directory templates — the module's
// templates/ embedded as it is — is read from that directory:
//
//	//go:embed templates/*.html
//	var templates embed.FS
//
//	func (m *Module) Templates() fs.FS { return templates }
type TemplateProvider interface {
	Templates() fs.FS
}

// Link is an entry of the navigation of the site.
type Link struct {
	Title string
	Path  string
}

// NavProvider is implemented by modules that want their pages in the
// navigation. The layout lists the links of all modules with the "nav"
// template function, in module registration order: those the user of the
// request may follow (web.Allowed), so that a link to a page for a role
// is not shown to whom it would refuse.
type NavProvider interface {
	Nav() []Link
}

// Paths the engine serves.
const (
	// StaticPath is where the static files of the shell are served.
	StaticPath = "/static"
	livePath   = "/__gosei/live"
)

// layoutName is the name of the layout: templates/layout.html of the shell.
const layoutName = "layout"

// Option customises an Engine.
type Option func(*Engine)

// WithStatic gives the engine the static files it serves at /static: a
// file system of the files, or one that holds nothing but a directory
// static — the directory embedded as it is (//go:embed static). A shell of
// the earlier layout brings its static/ itself.
func WithStatic(fsys fs.FS) Option {
	return func(e *Engine) {
		if dir, ok := onlyDir(fsys, "static"); ok {
			fsys = dir
		}
		e.staticFS = fsys
	}
}

// WithFuncs adds template functions, available in every template. A
// function whose first parameter is a fiber.Ctx is given the request the
// template is rendered for, and is called in the template without it: the
// place of what every page shows of its request — the language and the
// time zone of the user, say:
//
//	view.WithFuncs(template.FuncMap{
//		"lang": func(c fiber.Ctx) string { return prefs(c).Lang },               // {{lang}}
//		"when": func(c fiber.Ctx, t time.Time) string { return prefs(c).Time(t) }, // {{when .CreatedAt}}
//	})
//
// Such a function is given a nil fiber.Ctx when a page is rendered outside
// a request (Render of fiber.Views, called directly).
func WithFuncs(funcs template.FuncMap) Option {
	return func(e *Engine) {
		for name, fn := range funcs {
			e.funcs[name] = fn
		}
	}
}

// Engine is the view module. It implements fiber.Views, so pages are
// rendered with c.Render.
type Engine struct {
	cfg      Config
	shell    fs.FS // the shell as given to New
	tmpl     fs.FS // the directory of the templates
	root     bool  // tmpl holds the templates of the modules too
	staticFS fs.FS // the static files, from WithStatic or the shell
	funcs    template.FuncMap

	log    *slog.Logger
	app    string
	boot   string // changes with every start of the application
	pages  map[string]*page
	nav    []Link
	static fs.FS
	hashes map[string]string // static file → hash of its content
}

// New creates the view engine. templates is the directory of the
// templates: layout.html, the pages that belong to no module, partials/
// with the templates shared by all pages, and a directory of pages per
// module (orders/index.html is "orders/index"). A file system of the
// earlier layout — templates/ with the shell's templates and static/ with
// its static files, the modules' pages handed over by TemplateProvider — is
// read as such.
func New(cfg Config, templates fs.FS, opts ...Option) *Engine {
	e := &Engine{cfg: cfg, shell: templates, tmpl: templates, root: true, funcs: template.FuncMap{}, log: slog.New(slog.DiscardHandler)}
	if _, err := fs.Stat(templates, layoutName+".html"); err != nil {
		if sub, err := fs.Sub(templates, "templates"); err == nil {
			if _, err := fs.Stat(sub, layoutName+".html"); err == nil {
				e.tmpl, e.root = sub, false
				if static, err := fs.Sub(templates, "static"); err == nil {
					e.staticFS = static
				}
			}
		}
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// Name implements gosei.Module.
func (e *Engine) Name() string { return "view" }

// Init parses the templates of the shell and of every module.
func (e *Engine) Init(app *gosei.App) error {
	e.log = app.Logger()
	e.app = app.Config().Name

	id := make([]byte, 6)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	e.boot = hex.EncodeToString(id)

	if err := e.loadStatic(); err != nil {
		return err
	}
	for _, m := range app.Modules() {
		if p, ok := m.(NavProvider); ok {
			e.nav = append(e.nav, p.Nav()...)
		}
	}

	base, err := e.base()
	if err != nil {
		return err
	}
	e.pages = map[string]*page{}

	if e.root {
		// Every template of the directory but the layout and the partials,
		// named after its path.
		err := fs.WalkDir(e.tmpl, ".", func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".html") ||
				file == layoutName+".html" || strings.HasPrefix(file, partialsDir+"/") {
				return err
			}
			return e.addPage(base, e.tmpl, file, strings.TrimSuffix(file, ".html"))
		})
		if err != nil {
			return err
		}
	} else {
		// Pages of the shell: every template at the top of templates/ but
		// the layout itself.
		entries, err := fs.ReadDir(e.tmpl, ".")
		if err != nil {
			return fmt.Errorf("view: the shell has no templates directory: %w", err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".html") || entry.Name() == layoutName+".html" {
				continue
			}
			if err := e.addPage(base, e.tmpl, entry.Name(), strings.TrimSuffix(entry.Name(), ".html")); err != nil {
				return err
			}
		}
	}

	// Pages of the modules, each under the name of its module.
	for _, m := range app.Modules() {
		p, ok := m.(TemplateProvider)
		if !ok {
			continue
		}
		fsys := p.Templates()
		if fsys == nil {
			return fmt.Errorf("view: module %q returned no templates file system", m.Name())
		}
		if dir, ok := templatesDir(fsys); ok {
			fsys = dir
		}
		err := fs.WalkDir(fsys, ".", func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".html") {
				return err
			}
			return e.addPage(base, fsys, file, m.Name()+"/"+strings.TrimSuffix(file, ".html"))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// templatesDir returns the directory templates of a file system that
// holds nothing else: what //go:embed templates/*.html embeds.
func templatesDir(fsys fs.FS) (fs.FS, bool) { return onlyDir(fsys, "templates") }

// onlyDir returns the directory name of a file system that holds nothing
// else.
func onlyDir(fsys fs.FS, name string) (fs.FS, bool) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil || len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != name {
		return nil, false
	}
	dir, err := fs.Sub(fsys, name)
	return dir, err == nil
}

// partialsDir is the directory of the templates every page may use.
const partialsDir = "partials"

// base builds what every page starts from: the functions, the layout and
// the shared partials.
func (e *Engine) base() (*template.Template, error) {
	funcs := template.FuncMap{
		"appName": func() string { return e.app },
		"asset":   e.asset,
		// liveReload goes at the end of the layout's body.
		"liveReload": e.liveReloadScript,
	}
	for name, fn := range e.funcs {
		funcs[name] = fn
	}
	// The functions of the request: placeholders of the right type, for
	// the parser; each copy of a page that renders gets its own.
	for name, fn := range e.requestFuncs(&instance{}) {
		funcs[name] = fn
	}

	layout, err := fs.ReadFile(e.tmpl, layoutName+".html")
	if err != nil {
		return nil, fmt.Errorf("view: the templates need templates/%s.html: %w", layoutName, err)
	}
	base, err := template.New(layoutName).Funcs(funcs).Parse(string(layout))
	if err != nil {
		return nil, fmt.Errorf("view: templates/%s.html: %w", layoutName, err)
	}

	partials, err := fs.Glob(e.tmpl, partialsDir+"/*.html")
	if err != nil {
		return nil, err
	}
	for _, file := range partials {
		content, err := fs.ReadFile(e.tmpl, file)
		if err != nil {
			return nil, err
		}
		// Named as the earlier layout named them, for {{template}}.
		if _, err := base.New("templates/" + file).Parse(string(content)); err != nil {
			return nil, fmt.Errorf("view: templates/%s: %w", file, err)
		}
	}
	return base, nil
}

// page is a page: its templates as parsed, which are never executed, and
// the copies of them that render, one request at a time each.
//
// html/template knows its functions when it parses, and they are the same
// for every execution. The functions of the request differ from one
// request to the next, so a page renders with a copy of its templates
// whose functions are bound to a slot the request is put into for the
// duration of the rendering. Copies are kept for the next request: a copy
// costs as much as rendering the page once more, a request that finds one
// nothing.
type page struct {
	parsed *template.Template
	copies sync.Pool // *instance
}

// instance is a copy of the templates of a page and the request it is
// rendering, nil between two.
type instance struct {
	t *template.Template
	c fiber.Ctx
}

func (e *Engine) addPage(base *template.Template, fsys fs.FS, file, name string) error {
	if _, dup := e.pages[name]; dup {
		return fmt.Errorf("view: the page %q is defined twice", name)
	}
	content, err := fs.ReadFile(fsys, file)
	if err != nil {
		return err
	}
	parsed, err := base.Clone()
	if err != nil {
		return err
	}
	// The page defines the blocks the layout lays out; parsing it into the
	// clone overrides the defaults of the layout for this page alone.
	if _, err := parsed.New(name).Parse(string(content)); err != nil {
		return fmt.Errorf("view: page %q: %w", name, err)
	}
	e.pages[name] = &page{parsed: parsed}
	return nil
}

// instance returns a copy of the page to render with, a new one when no
// copy is free.
func (e *Engine) instance(p *page) (*instance, error) {
	if inst, ok := p.copies.Get().(*instance); ok {
		return inst, nil
	}
	t, err := p.parsed.Clone()
	if err != nil {
		return nil, err
	}
	inst := &instance{t: t}
	t.Funcs(e.requestFuncs(inst))
	return inst, nil
}

// Load implements fiber.Views. The templates are parsed in Init.
func (e *Engine) Load() error { return nil }

// Render implements fiber.Views: it writes the page called name, inside the
// layout, or — for a name like "orders/index#list" — one block of it on its
// own, outside a request: the functions of the request answer for nobody.
// Handlers render through c.Render, which the web module passes to
// RenderRequest.
func (e *Engine) Render(out io.Writer, name string, data any, _ ...string) error {
	return e.RenderRequest(nil, out, name, data)
}

// RenderRequest implements web.RequestViews: Render, for the request c.
func (e *Engine) RenderRequest(c fiber.Ctx, out io.Writer, name string, data any) error {
	pageName, fragment, _ := strings.Cut(name, "#")
	p, ok := e.pages[pageName]
	if !ok {
		return fmt.Errorf("view: no page %q; there are: %s", pageName, strings.Join(e.Pages(), ", "))
	}
	block := layoutName
	if fragment != "" {
		if p.parsed.Lookup(fragment) == nil {
			return fmt.Errorf("view: page %q has no block %q", pageName, fragment)
		}
		block = fragment
	}
	inst, err := e.instance(p)
	if err != nil {
		return err
	}
	// Rendered to memory first: a template that fails halfway must not
	// leave half a page in the response.
	var buf bytes.Buffer
	inst.c = c
	err = inst.t.ExecuteTemplate(&buf, block, data)
	inst.c = nil
	p.copies.Put(inst)
	if err != nil {
		return fmt.Errorf("view: %s: %w", name, err)
	}
	_, err = out.Write(buf.Bytes())
	return err
}

// Has reports whether there is a page with the name.
func (e *Engine) Has(name string) bool {
	_, ok := e.pages[name]
	return ok
}

// Pages returns the names of all pages, sorted.
func (e *Engine) Pages() []string {
	names := make([]string, 0, len(e.pages))
	for name := range e.pages {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// --- the functions of the request ----------------------------------------

var ctxType = reflect.TypeFor[fiber.Ctx]()

// requestFuncs are the functions of the request rendered by inst: those of
// the engine and those of WithFuncs that take a fiber.Ctx.
func (e *Engine) requestFuncs(inst *instance) template.FuncMap {
	funcs := template.FuncMap{
		// user is who is signed in, nil for nobody.
		"user": func() *auth.Identity {
			if inst.c == nil {
				return nil
			}
			if id, ok := auth.From(inst.c.Context()); ok {
				return &id
			}
			return nil
		},
		// can reports whether the user may call a route: "/people" (GET)
		// or "POST /issues/42/delete".
		"can": func(route string) bool {
			if inst.c == nil {
				return false
			}
			method, target, ok := strings.Cut(route, " ")
			if !ok {
				method, target = http.MethodGet, route
			}
			return web.Allowed(inst.c, method, strings.TrimSpace(target))
		},
		// nav is the links of the modules the user may follow.
		"nav": func() []Link {
			if inst.c == nil {
				return e.nav
			}
			links := make([]Link, 0, len(e.nav))
			for _, l := range e.nav {
				if web.Allowed(inst.c, http.MethodGet, l.Path) {
					links = append(links, l)
				}
			}
			return links
		},
		// path is the path of the request.
		"path": func() string {
			if inst.c == nil {
				return ""
			}
			return inst.c.Path()
		},
		// link is the URL of the request with the query parameters given
		// in pairs set — an empty value removes one — and the others kept:
		// a page of a list, its order, with its filters.
		"link": func(pairs ...any) (string, error) {
			if inst.c == nil {
				return "", errors.New("link: no request")
			}
			return QueryLink(inst.c, pairs...)
		},
	}
	for name, fn := range e.funcs {
		// A function of the application has its name, over one of the
		// engine's.
		delete(funcs, name)
		v := reflect.ValueOf(fn)
		t := v.Type()
		if t.Kind() != reflect.Func || t.NumIn() == 0 || t.In(0) != ctxType {
			continue
		}
		in := make([]reflect.Type, t.NumIn()-1)
		for i := range in {
			in[i] = t.In(i + 1)
		}
		out := make([]reflect.Type, t.NumOut())
		for i := range out {
			out[i] = t.Out(i)
		}
		bound := reflect.FuncOf(in, out, t.IsVariadic())
		funcs[name] = reflect.MakeFunc(bound, func(args []reflect.Value) []reflect.Value {
			c := reflect.Zero(ctxType)
			if inst.c != nil {
				c = reflect.ValueOf(inst.c)
			}
			if t.IsVariadic() {
				return v.CallSlice(append([]reflect.Value{c}, args...))
			}
			return v.Call(append([]reflect.Value{c}, args...))
		}).Interface()
	}
	return funcs
}

// QueryLink returns the URL of the request c with the query parameters
// given in pairs — name, value, name, value — set, and its other
// parameters kept; a value that is "" or nil removes the parameter. A path
// before the pairs replaces the path of the request: the same query on
// another page. A parameter of the request without a value is left out —
// web.Bind reads it as absent, and a form of filters sends one for every
// empty field. It is the "link" template function: the pager and the
// headers of a list keep its filters, and so does the link of its export.
//
//	<a href="{{link "page" .List.Next}}">Next</a>
//	<a href="{{link "sort" "title" "page" ""}}">Title</a>
//	<a href="{{link "/orders/export.csv" "page" ""}}">CSV</a>
func QueryLink(c fiber.Ctx, pairs ...any) (string, error) {
	target := c.Path()
	if len(pairs)%2 != 0 {
		p, ok := pairs[0].(string)
		if !ok || !strings.HasPrefix(p, "/") {
			return "", errors.New("link: give a path, then the parameters in pairs, name then value")
		}
		target, pairs = p, pairs[1:]
	}
	q := url.Values{}
	for k, v := range c.Request().URI().QueryArgs().All() {
		if len(v) > 0 {
			q.Add(string(k), string(v))
		}
	}
	for i := 0; i < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok {
			return "", fmt.Errorf("link: the name of a parameter is a string, not %T", pairs[i])
		}
		value := ""
		if pairs[i+1] != nil {
			value = fmt.Sprint(pairs[i+1])
		}
		if value == "" {
			q.Del(name)
		} else {
			q.Set(name, value)
		}
	}
	// Only a path of this site: a request for "//host/…" must not make a
	// link to another site.
	target = web.LocalPath(target)
	if len(q) == 0 {
		return target, nil
	}
	return target + "?" + q.Encode(), nil
}

// IsHTMX reports whether the request was made by htmx, which wants a
// fragment of a page in return rather than the page.
func IsHTMX(c fiber.Ctx) bool {
	return c.Get("HX-Request") == "true"
}

// Fragment picks what to render for a handler that serves both a person
// opening the page and htmx updating a part of it: the name of the page
// for the former, of its block for the latter.
//
//	return c.Render(view.Fragment(c, "orders/index", "list"), data)
func Fragment(c fiber.Ctx, page, block string) string {
	if IsHTMX(c) {
		return page + "#" + block
	}
	return page
}

// --- static files -----------------------------------------------------------

func (e *Engine) loadStatic() error {
	static := e.staticFS
	e.hashes = map[string]string{}
	if static == nil {
		return nil // no static files
	}
	err := fs.WalkDir(static, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		content, err := fs.ReadFile(static, file)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		e.hashes[file] = hex.EncodeToString(sum[:6])
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil // a shell without static files
	}
	if err != nil {
		return err
	}
	e.static = static
	return nil
}

// asset is the "asset" template function: the URL of a static file, with a
// hash of its content as the version. The versioned URL changes whenever
// the file does, which is what lets the browser keep the file forever.
func (e *Engine) asset(name string) (string, error) {
	hash, ok := e.hashes[name]
	if !ok {
		return "", fmt.Errorf("no static file %q", name)
	}
	return StaticPath + "/" + name + "?v=" + hash, nil
}

// Routes implements web.RouteProvider: the static files and, in
// development, the endpoint the page polls to learn about a restart. Both
// are public: the sign-in page needs its styles too.
func (e *Engine) Routes(r *web.Router) {
	if e.static != nil {
		r.Fiber().Get(StaticPath+"/*", web.Public(), e.serveStatic)
	}
	if e.cfg.LiveReload {
		r.Fiber().Get(livePath, web.Public(), func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			return c.SendString(e.boot)
		})
	}
}

func (e *Engine) serveStatic(c fiber.Ctx) error {
	name := path.Clean("/" + c.Params("*"))[1:]
	hash, ok := e.hashes[name]
	if !ok {
		return fiber.ErrNotFound
	}
	content, err := fs.ReadFile(e.static, name)
	if err != nil {
		return fiber.ErrNotFound
	}
	if ctype := mime.TypeByExtension(path.Ext(name)); ctype != "" {
		c.Set(fiber.HeaderContentType, ctype)
	}
	// A URL carrying the current hash names this very content for good.
	if c.Query("v") == hash {
		c.Set(fiber.HeaderCacheControl, "public, max-age=31536000, immutable")
	} else {
		c.Set(fiber.HeaderCacheControl, "no-cache")
	}
	return c.Send(content)
}

// liveReloadScript is the "liveReload" template function. In development it
// returns a script that reloads the page once the application has
// restarted — after a template or a Go file was saved — and nothing
// otherwise.
func (e *Engine) liveReloadScript() template.HTML {
	if !e.cfg.LiveReload {
		return ""
	}
	// The script asks for the id of the running application; a different
	// id means a restart has happened.
	return template.HTML(`<script>
(() => {
  const boot = ` + "`" + e.boot + "`" + `
  const check = async () => {
    try {
      const response = await fetch('` + livePath + `', { cache: 'no-store' })
      if (response.ok && (await response.text()) !== boot) return location.reload()
    } catch { /* the application is restarting */ }
    setTimeout(check, 700)
  }
  setTimeout(check, 700)
})()
</script>`)
}
