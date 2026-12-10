# Server-rendered pages

A gosei application can render its pages itself: `html/template` on the
server, [htmx](https://htmx.org) for the parts that change without a reload.
There is no JavaScript build and no `node_modules`; the binary is the site.

```sh
gosei new shop --frontend templates    # or pick "Go templates + htmx" in the wizard
gosei add frontend templates           # in a project created without a frontend
```

It is the alternative to a [single-page frontend](frontend.md): choose it
for sites and back offices where pages, forms and lists are the product,
and a single-page application where the interface is an application of its
own.

## Layout

```
internal/site/              the shell of the site — what belongs to no module
  site.go                     the start page; Files() for the view engine
  templates/layout.html       the layout every page is rendered in
  templates/home.html         the start page
  templates/error.html        how an error looks to a visitor
  templates/partials/         templates shared by all pages
  static/                     app.css, htmx.min.js, images — served at /static
internal/orders/            a module
  module.go                   embeds templates/ and registers the page routes
  templates/index.html        the page "orders/index"
  internal/core/pages.go      its pages: handlers that render templates
  internal/core/pages_test.go
```

Pages are owned the way routes are: **a module ships its
pages, the application ships the shell around them.**

The templates of a module stay next to its `module.go`, not in its closed
part (`internal/core`, see [Modules and their boundaries](modules.md)):
templates are edited all the time, and they are in the same place in every
module and in `internal/site`. The closed part holds the Go code — the page
handlers render a template by its name and never need the files.

## Wiring

```go
// main.go
import (
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"

	"example.com/shop/internal/site"
)

pages := view.New(cfg.View, site.Files())   // the view engine, given the shell
app.Use(pages)

app.Use(site.New(), orders.New(db))

app.Use(web.New(cfg.Web, web.WithViews(pages)))
```

`view.Engine` (package `github.com/ifzenelse-team/gosei/web/view`) is a
module. At startup it parses the templates of the shell and of every module
that implements `view.TemplateProvider`; **a template that does not parse
stops the application**, naming the page.

`view.Config`, as the `View` section:

| Variable | Default | Meaning |
|----------|---------|---------|
| `VIEW__LIVE_RELOAD` | `false` | the page in the browser reloads when the application restarts; for development |

## A page

A module ships its templates:

```go
//go:embed templates/*.html
var templates embed.FS

// Templates implements view.TemplateProvider: templates/index.html is the
// page "orders/index".
func (m *Module) Templates() fs.FS { return templates }
```

The view engine reads a file system that holds nothing but a directory
`templates` from that directory — the embedded `templates/` as it is; one
with the `.html` files at its root (`fs.Sub(templates, "templates")`) is
read as it is.

registers plain routes for them, next to its API routes:

```go
func (m *Module) Routes(r *web.Router) {
	…
	r.Fiber().Get("/orders", m.handler.Page)
	r.Fiber().Post("/orders", m.handler.Submit)
}
```

and renders by name:

```go
// internal/orders/internal/core/pages.go
func (h *Handler) Page(c fiber.Ctx) error {
	data, err := h.pageData(c.Context())
	if err != nil {
		return err
	}
	return c.Render("orders/index", data)
}
```

The page of a generated module lists the newest five items — the first
page of the service's list, which is newest first — and has the form that
creates one. An item shows the start of its UUID, the whole of it in the
`title` (`{{printf "%.8s" .ID}}`). It neither updates nor deletes; the API
of the module does both (`PATCH` and `DELETE /v1/orders/{id}`).

**Names.** `templates/index.html` of the module `orders` is the page
`orders/index`. A template of the shell is named after its file:
`templates/home.html` is `home`.

**Layout.** A page is rendered inside `templates/layout.html` of the shell.
The layout declares blocks — `{{block "title" .}}`, `{{block "content" .}}`
— and a page fills them:

```html
{{define "title"}}Orders · {{appName}}{{end}}

{{define "content"}}
<h1>Orders</h1>
{{template "list" .}}
{{end}}

{{define "list"}}
<ul id="list">{{range .Items}}<li>{{.Name}}</li>{{end}}</ul>
{{end}}
```

**Template functions**, available everywhere:

| Function | Result |
|----------|--------|
| `{{appName}}` | the name of the application |
| `{{asset "app.css"}}` | the URL of a static file, versioned by its content |
| `{{range nav}}` | the navigation links of the modules: `.Title`, `.Path` |
| `{{liveReload}}` | in development, the script that reloads the page; put it at the end of the layout's body |

`view.WithFuncs` adds your own. Files under `templates/partials/` of the
shell are parsed into every page: define shared markup there as
`{{define "name"}}…{{end}}` and use it with `{{template "name" .}}`.

**Navigation.** A module puts its pages into the navigation by implementing
`view.NavProvider`:

```go
func (m *Module) Nav() []view.Link {
	return []view.Link{{Title: "Orders", Path: "/orders"}}
}
```

`html/template` escapes every value for the place it is put in. Do not build
HTML by concatenating strings and do not mark input as `template.HTML`.

### Links with a query

`html/template` escapes a value by where it stands. A link with a query —
a filter, a page of a list — is written either with each value in its
place, or whole:

```html
<a href="/issues?status={{.Status}}&q={{.Search}}&page={{.Next}}">Next</a>
<a href="{{.NextLink}}">Next</a>
```

```go
import (
	"net/url"
	"strconv"
)

// NextLink is the link of the next page, with the filters of this one.
func (p IssuesPage) NextLink() string {
	q := url.Values{"status": {p.Status}, "q": {p.Search}, "page": {strconv.Itoa(p.Next)}}
	return "/issues?" + q.Encode()
}
```

Both come out right: each value is encoded once, and a link given whole
keeps its `?`, `=` and `&`. What does not work is a query string encoded
in Go and put *after* the `?` in the template (`href="/issues?{{.Query}}"`):
the template takes it for one value and encodes its `=` and `&` again.
Never reach for `template.URL` to get around it — it switches off the
check that keeps `javascript:` out of a link.

## htmx: a part of a page

htmx sends a request and swaps the answer into the page. The answer it wants
is not a page but a piece of one. Give that piece a block of its own and
name it after a `#`:

```go
c.Render("orders/index#list", data)     // the block "list" alone, no layout
```

One handler usually serves both a person opening the page and htmx
updating a part of it; `view.Fragment` picks the name:

```go
return c.Render(view.Fragment(c, "orders/index", "list"), data)
```

`view.IsHTMX(c)` tells the two kinds of request apart.

### Forms that work either way

```html
<form method="post" action="/orders"
      hx-post="/orders" hx-target="#orders-panel" hx-swap="outerHTML">
  <input name="name" value="{{.Name}}" />
  <button type="submit">Add</button>
</form>
```

With htmx the form is sent in the background and the block is swapped;
without JavaScript it is an ordinary form. The handler answers each in its
own way:

| | plain form | htmx |
|---|---|---|
| accepted | `303` redirect to the page — a reload does not send the form again | `200`, the block |
| refused | `422`, the page again with the message and what was typed | `200`, the block with the message — htmx swaps only successful answers |

```go
func (m *Module) submit(c fiber.Ctx) error {
	name := strings.TrimSpace(c.FormValue("name"))
	refused := validate(name)
	if refused == "" {
		if _, err := m.service.Create(c.Context(), name); err != nil {
			return err
		}
		if !view.IsHTMX(c) {
			return c.Redirect().Status(fiber.StatusSeeOther).To("/orders")
		}
	}
	data, err := m.pageData(c.Context())
	…
	data.Name, data.Error = name, refused
	if refused != "" && !view.IsHTMX(c) {
		c.Status(fiber.StatusUnprocessableEntity)
	}
	return c.Render(view.Fragment(c, "orders/index", "panel"), data)
}
```

Page handlers call the same service as the API handlers of the module. They
validate what a person typed and convert it; decisions stay in the service.

Other htmx attributes are the page's choice: `hx-get` with
`hx-trigger="load"` loads a block after the page, `hx-trigger="every 5s"`
refreshes one.

**Cross-site request forgery.** Where a cookie signs users in (own
accounts), every form that posts is protected without a token: an unsafe
request another site makes the browser send is refused with 403
`cross_site_request`, by its `Sec-Fetch-Site` and `Origin` headers. A
request that changes something is a form with `method="post"`, never a
link. See [Authentication](auth.md#cross-site-requests-csrf).

**Access.** A page declares who may open it, like an operation:
`r.Fiber().Get("/orders", web.SignedIn(), m.handler.Page)`. With
`web.WithSignInPage`, a browser refused a page for signed-in users is sent
to the sign-in page, and comes back after signing in; own accounts serve
that page (`session.WithPages`, the template `sign-in` of the site). See
[Authentication](auth.md#pages).

## Static files

Files in `static/` of the shell are served at `/static`. Refer to them with
`asset`:

```html
<link rel="stylesheet" href="{{asset "app.css"}}" />
```

The URL carries a hash of the content (`/static/app.css?v=3f9a2c1b0d4e`).
A request with the current hash is answered with
`Cache-Control: public, max-age=31536000, immutable`; without it, `no-cache`.
The file is cached for good and replaced the moment it changes, with no
build step. `asset` with the name of a file that does not exist fails the
rendering of the page.

htmx itself is one of those files, `static/htmx.min.js`: to upgrade it,
replace the file.

## Errors

A handler returns errors as everywhere else — `web.NotFound(code, detail)`,
`web.Conflict(…)`. What the client gets depends on who asks:

- a browser (`Accept: text/html`) gets `templates/error.html` of the shell,
  rendered in the layout, with the status. The template receives the
  problem: `.Status`, `.Title`, `.Detail`, `.Code`, `.RequestID`, and
  `.Errors`, the field errors of a refused input (`web.Invalid`), each with
  `.Location`, `.Message` and `.Code`;
- a program gets the problem as JSON, as from the API.

The page shows the field errors where there are some — what an import of a
file refused line by line has to say:

```html
{{with .Errors}}
<ul class="errors">
  {{range .}}<li>{{.Message}}</li>{{end}}
</ul>
{{end}}
```

The same holds for a route that does not exist, for a panic, and for a
form a browser posts: a form refused before its handler runs — over a rate
limit (429 with `Retry-After`), cross-site (403), too large (413) — shows
the error page, not JSON. For 5xx the cause stays in the log.

A form that should rather show itself again with a message declares how,
among the handlers of its route, with `web.OnRefusal`: it gets the problem
of a refusal of the route's guard — its rate limit, its access, its
signature — and answers in place of the error page. `Retry-After` is
already set on the response.

```go
r.Fiber().Post("/subscribe", web.Public(), web.RateLimit(5, time.Minute, web.ByIP()),
	web.OnRefusal(func(c fiber.Ctx, p *web.Problem) error {
		return c.Status(p.Status).Render("subscribe", form{Email: c.FormValue("email"), Error: p.Detail})
	}), h.Subscribe)
```

Errors of the handler itself (a 422 of the form) are the handler's to
render, as the generated module's page does. The sign-in form of own
accounts uses `OnRefusal`: over its limit, it is the sign-in page again
with "Too many sign-ins from this address. Try again in 45 seconds."
([Authentication](auth.md#pages)).

## Development

```sh
gosei dev
```

Templates and static files are embedded into the binary, so a change of one
is a change of the binary: `gosei dev` rebuilds and restarts the application
when an `.html`, `.css`, `.js`, `.svg` or `.go` file is saved, and with
`VIEW__LIVE_RELOAD=true` (the generated `.env`) the page in the browser
reloads itself once the new process answers. Keep the setting off in
production.

Production needs nothing special: `gosei build`, or `go build`.

## Testing

A page test runs the module with the view engine and the shell, as `main.go`
does, and reads HTML. It lives next to the page handlers, in
`internal/core/pages_test.go` (package `core_test`), and builds the module
with its `New` from the root package — which hands the templates to the
engine, so the test needs no path to them:

```go
func pages(t *testing.T) *webtest.Client {
	engine := view.New(view.Config{}, site.Files())
	db := data.New(datatest.Config(t))
	return webtest.New(t, []gosei.Module{engine, db, orders.New(db)}, web.WithViews(engine))
}

func TestPage(t *testing.T) {
	c := pages(t).With("Content-Type", "application/x-www-form-urlencoded")

	page := string(c.Post("/orders", "name=first").RequireStatus(http.StatusOK).Body) // follows the redirect
	panel := string(c.With("HX-Request", "true").Post("/orders", "name=second").Body)   // the block alone
	…
}
```

Check both ways a form is used: plain, and with the `HX-Request` header.

## Giving a module pages

A module created before the project had pages has only an API. To give it
pages:

1. Generate a reference: `gosei gen module scratch` creates a module with
   `internal/core/pages.go`, `templates/index.html` and
   `internal/core/pages_test.go`.
2. Copy those three to the same places in your module and rename `scratch`
   to its name; make `pageData` and the template show your entity. (A
   module generated by v0.5.0 or earlier lists oldest first and has
   integer IDs: take the newest from the end of its list, and show the ID
   as it is.) (In a
   flat module, put `pages.go` and `pages_test.go` next to `module.go`, as
   methods of `Module`.)
3. In `module.go`: embed `templates/*.html` and add `Templates()`, `Nav()`
   and the two page routes, as `internal/scratch/module.go` does.
4. Remove `internal/scratch` and its line in `main.go`.

## Values of a request

Fiber hands out strings that point into the buffer of the request and reuses
the buffer afterwards. gosei turns that off (`Immutable`): a form value, a
path or query parameter can be kept — stored, passed to a goroutine — after
the handler returns. This holds for API handlers as well.
