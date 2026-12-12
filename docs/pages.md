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

## Where things are

```
templates/                  every template of the site, in one directory
  templates.go                embeds the directory (templates.Files)
  layout.html                 the layout every page is rendered in
  home.html                   the start page
  error.html                  how an error looks to a visitor
  partials/                   templates shared by all pages
  auth/                       the pages of the accounts: sign-in.html, account.html, …
  orders/index.html           the page "orders/index" of the module orders
internal/site/              the shell's Go code — what belongs to no module
  site.go                     the start page; Views, the view engine
  static/                     app.css, htmx.min.js, images — served at /static
internal/orders/            a module
  module.go                   registers the page routes, next to its operations
  pages.go                    its pages: handlers that render templates
  pages_test.go
```

The templates live in one directory at the root of the project, as in
most web frameworks: the layout and the page that uses it are next to each
other, a designer finds every page in one place, and a module's Go code
stays Go. `templates/templates.go` embeds the directory — Go embeds only
files under the package that embeds them, which is why the directory is a
package, like `migrations/`. The static files stay with the site, in
`internal/site/static/`: they are served by URL (`{{asset "app.css"}}`),
never by a path a template names, and the engine gets them from
`site.Views`.

**A module renders only its own pages** — `templates/<module>/`, the
directory named after it, which belongs to it as the tables named after
it do — **and those of the shell** (`home`, `error`, `partials/`). The
architecture check reports a page of another module's directory named
by a string constant in `c.Render` or `view.Fragment` of a module (rule
`foreign-template`, [Modules](modules.md#the-architecture-check)); a name
built at run time is not seen. A page two modules need is a partial, or
the other module offers what is on it through its contract.

## Wiring

```go
// main.go
pages := site.Views(cfg.View)   // the view engine of the site
app.Use(pages)

app.Use(site.New(), orders.New(db))

app.Use(web.New(cfg.Web, web.WithViews(pages)))
```

```go
// internal/site/site.go
//go:embed static
var static embed.FS

func Views(cfg view.Config) *view.Engine {
	// The templates of templates/, the static files of static/; options
	// of the engine go here.
	return view.New(cfg, templates.Files(), view.WithStatic(static))
}
```

`site.Views` is the one place the engine is built: `main.go` and the tests
of the pages call it, so that what is given to it — the functions of the
templates — is there in both.

`view.Engine` (package `github.com/ifzenelse-team/gosei/web/view`) is a
module. At startup it parses every template of the directory; **a template
that does not parse stops the application**, naming the page.

`view.Config`, as the `View` section:

| Variable | Default | Meaning |
|----------|---------|---------|
| `VIEW__LIVE_RELOAD` | `false` | the page in the browser reloads when the application restarts; for development |

## A page

A module's page is a file of its directory of templates,
`templates/orders/index.html`. The module needs nothing to ship it: it
registers plain routes for its pages, next to its operations, and renders
by name:

```go
func (m *Module) Routes(r *web.Router) {
	…
	r.Fiber().Get("/orders", web.SignedIn(), m.handler.page)
	r.Fiber().Post("/orders", web.SignedIn(), m.handler.submit)
}

// internal/orders/pages.go
func (h *handler) page(c fiber.Ctx) error {
	…
	return c.Render("orders/index", data)
}
```

**Names.** A template is named after its path in `templates/`, without
`.html`: `templates/orders/index.html` is the page `orders/index`,
`templates/home.html` is `home`, `templates/auth/sign-in.html` is
`auth/sign-in`.

**Layout.** A page is rendered inside `templates/layout.html`.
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

Files under `templates/partials/` are parsed into every page:
define shared markup there as `{{define "name"}}…{{end}}` and use it with
`{{template "name" .}}`.

`html/template` escapes every value for the place it is put in. Do not build
HTML by concatenating strings and do not mark input as `template.HTML`.

### htmx: a part of a page

htmx sends a request and swaps the answer into the page. The answer it wants
is not a page but a piece of one. Give that piece a block of its own and
name it after a `#`:

```go
c.Render("orders/index#list", data)     // the block "list" alone, no layout
```

One handler usually serves both a person opening the page and htmx
updating a part of it; `view.Fragment` picks the name, and `view.IsHTMX(c)`
tells the two kinds of request apart:

```go
return c.Render(view.Fragment(c, "orders/index", "list"), data)
```

Other htmx attributes are the page's choice: `hx-get` with
`hx-trigger="load"` loads a block after the page, `hx-trigger="every 5s"`
refreshes one, `hx-boost` on a pager swaps the next page of a list in place.

## A form

A form of a page is the input of an operation of the API: the page binds
what the browser sends into the same type and validates it with the same
rules — the tags of the type, then the errors of the service — so that
each rule is written once and the JSON API and the HTML form refuse alike.

```go
// dto.go: the input of the operation that creates an order, and of its form
type CreateOrderRequest struct {
	Name  string `json:"name" minLength:"1" maxLength:"200"`
	Count int    `json:"count" minimum:"1" maximum:"99"`
}

type createInput struct {
	Body CreateOrderRequest
}

// service.go: a rule the tags cannot express, at the member it is about
var errBlankName = problem.Invalid(problem.FieldError("body.name", "must not be blank", nil).WithCode("blank"))

// pages.go
func (h *handler) submit(c fiber.Ctx) error {
	return view.Submit(c, func(in *createInput) (string, error) {
		_, err := h.service.create(c.Context(), in.Body.Name, in.Body.Count)
		return "/orders", err // where the browser goes when it succeeded
	}, func(form view.Form) error {
		return h.render(c, form) // the page again, with the form as it was sent
	})
}

func (h *handler) render(c fiber.Ctx, form view.Form) error {
	data := pageData{Form: form}
	… // the rest of the page
	return c.Render(view.Fragment(c, "orders/index", "panel"), data)
}
```

```html
{{define "panel"}}
<section id="orders-panel">
  <form method="post" action="/orders" hx-post="/orders" hx-target="#orders-panel" hx-swap="outerHTML">
    {{with .Form.Message}}<p class="error">{{.}}</p>{{end}}
    <input name="name" value="{{.Form.Value "name"}}" required maxlength="200">
    {{range .Form.Errors "name"}}<p class="error">{{.}}</p>{{end}}
    <input name="count" type="number" value="{{.Form.Value "count"}}">
    {{range .Form.Errors "count"}}<p class="error">{{.}}</p>{{end}}
    <button type="submit">Add</button>
  </form>
  …
</section>
{{end}}
```

`view.Submit` does what every form does, one way:

| | plain form | htmx |
|---|---|---|
| accepted | `303` to the path `do` returns — a reload does not post again (Post/Redirect/Get) | the same `303`: htmx follows it with its headers, and the page answers with its fragment |
| refused: invalid input (422) or a conflict (409), of the binding or of the service | the page again, with that status, what was typed and why | the fragment again, with that status — the layout tells htmx to swap 409 and 422 |
| any other error | the error page | the error page |

The redirect goes to a path of this site only (`web.LocalPath`); a value
that is not one sends to `/`. The messages are those of the API: of a tag
(`expected length >= 1`) and of the service (`must not be blank`). The
browser's own checks (`required`, `maxlength`) come first and catch most;
a page that wants other words writes them beside `{{if .Form.Error "name"}}`.

`view.Form` is the form as it is shown: `.Form.Value "name"` (what was
typed, or what `FormOf` filled in), `.Form.Values "tags"` (a field sent more
than once), `.Form.Has "tags" "red"` (whether an option is selected or a box
ticked), `.Form.Error "name"` (the message of the refusal of that member;
the first, when it was refused more than once), `.Form.Errors "name"`
(every message of that member, in order — the lines of an imported file
each with its error: `{{range .Form.Errors "file"}}<p class="error">{{.}}</p>{{end}}`),
`.Form.Message` (what a refusal that is about no field says, such as a
conflict) and `.Form.Refused`. The zero `Form` is an empty form; the form
that edits an item is filled from it, by the JSON names of its members —
the input, or the response of the API, which has the same names:

```go
func (h *handler) edit(c fiber.Ctx) error {
	item, err := h.service.get(c.Context(), id)
	…
	return h.editPage(c, item, view.FormOf(toResponse(item)))
}

func (h *handler) update(c fiber.Ctx) error {
	return view.Submit(c, func(in *UpdateInput) (string, error) { // ID `path:"id"`, Body UpdateOrderRequest
		_, err := h.service.update(c.Context(), in.ID, in.Body.changes())
		return "/orders/" + in.ID.String(), err
	}, func(form view.Form) error { … })
}
```

### What a form binds to

`view.Submit` reads the request with `web.Bind`, which a handler may call
itself ([HTTP](http.md#the-input-of-an-operation-on-a-page)). The fields of
a form are the members of the body by their JSON names; what a browser
sends is turned into what the schema of the member says:

| The member | The form | Bound |
|---|---|---|
| `string` | a text field, a `<select>` | the text; an empty field is `""` |
| `int`, `float64` | `<input type="number">` | the number; empty is absent; not a number is refused at the member |
| `bool` | `<input type="checkbox">` | ticked (`on`, `true`, `1`) is `true`; a box not ticked sends nothing: `false` when the member is required |
| `[]string`, `[]int` | `<select multiple>`, boxes of one name | every value sent; nothing chosen is `[]` when the member is required |
| `time.Time` | `<input type="datetime-local">`, `type="date"` | read in UTC (a date is its midnight) |
| `uuid.UUID`, a string with a `format` | a `<select>` | empty is absent |
| a struct | fields named `member.inner` | its members, the same way |
| `*T` (`omitempty`) | | absent is `nil`: an update leaves the member as it is |
| `*uuid.UUID`, `*int`, `*time.Time`, `*bool` — a member that may be `null` (a pointer to a scalar, or `nullable:"true"`) | a `<select>` with an empty option, a field cleared | empty is `null`; but `*string`, whose empty field is `""` |

A member the form leaves out is absent — the form of an update changes the
members it shows and leaves the others.

**Setting a member to `null`.** A form cannot send `null`: an empty field
of a member that may be `null` is `null` — "nobody" of a `<select>` of an
assignee, a number or a date cleared. For a pointer, `null` and absent are
both `nil`, in JSON as in a form; an update that must tell "set to none"
from "leave as it is" makes the member required and nullable
(``AssigneeID *uuid.UUID `json:"assigneeId" nullable:"true"` ``): its form
always sends the field, empty is `null`, and a client of the API sends the
member, `null` or a key. The API type stays a `*uuid.UUID`; no member
becomes a string to suit a form. A box of an optional member
(`*bool`) is turned off with a hidden field before it:
`<input type="hidden" name="done" value="false"><input type="checkbox" name="done" value="true">`
— of a name sent twice, the last value counts. A field the schema does not
know (a button, a hidden `next`) is ignored. A multipart form binds the
same way, and its files too when the input is the one of an upload
operation (`RawBody huma.MultipartFormFiles[T]`, see
[Uploads](http.md#uploads)): the page and the API share the handler, the
parts, the accepted media types and the errors, which a form shows with
`.Form.Errors "file"`. A body over `WEB__BODY_LIMIT` is refused before the
handler, so it is the error page with the limit, not the form. Times are stored in UTC:
a page that shows them in the zone of the user does that with a function
of its own (below, "The layout and the request"); reading what a user
types in their zone is the handler's.

**Cross-site request forgery.** Where a cookie signs users in (own
accounts), every form that posts is protected without a token: an unsafe
request another site makes the browser send is refused with 403
`cross_site_request`, by its `Sec-Fetch-Site` and `Origin` headers. A
request that changes something is a form with `method="post"`, never a
link. See [Authentication](auth.md#cross-site-requests-csrf).

**Access.** A page declares who may open it, like an operation:
`r.Fiber().Get("/orders", web.SignedIn(), m.handler.page)`. With
`web.WithSignInPage`, a browser refused a page for signed-in users is sent
to the sign-in page, and comes back after signing in; own accounts serve
that page (`session.WithPages`, the template `sign-in` of the site), the
account page and the pages of the account flows. See
[Authentication](auth.md#pages).

## A list

A list is declared once, as the input of its operation: the query
parameters with their rules. The page of the list binds the same input, so
a filter, an order or a page the API refuses, the page refuses too, and
the page links to itself with `link`, which keeps the parameters of the
request.

```go
// dto.go
type listInput struct {
	web.PageQuery                                                        // page, pageSize
	Status string `query:"status" enum:"open,done"`                       // a filter
	Q      string `query:"q" maxLength:"200"`                             // a search
	Sort   string `query:"sort" enum:"created,-created,name,-name" default:"-created"` // the orders offered
}

func (in listInput) filter() Filter {
	return Filter{Status: in.Status, Query: in.Q, Sort: in.Sort, Limit: in.Limit(), Offset: in.Offset()}
}

// handler.go: the operation
func (h *handler) list(ctx context.Context, in *listInput) (*listOutput, error) {
	items, total, err := h.service.list(ctx, in.filter())
	…
	return &listOutput{Body: web.NewPage(out, total, in.PageQuery)}, nil
}

// pages.go: the page
func (h *handler) listPage(c fiber.Ctx) error {
	var in listInput
	if err := web.Bind(c, &in); err != nil {
		return err // 422, the error page — the same refusal as the API's
	}
	items, total, err := h.service.list(c.Context(), in.filter())
	if err != nil {
		return err
	}
	data := listPage{In: in, List: web.NewPage(items, total, in.PageQuery)}
	return c.Render(view.Fragment(c, "orders/list", "results"), data)
}
```

```html
{{define "content"}}
<form method="get" action="/orders" hx-get="/orders" hx-target="#results" hx-swap="outerHTML"
      hx-push-url="true" hx-trigger="change, keyup changed delay:300ms from:input[name=q], submit">
  <input type="hidden" name="sort" value="{{.In.Sort}}">
  <input type="search" name="q" value="{{.In.Q}}">
  <select name="status"><option value="">Any</option>
    {{range .Statuses}}<option {{if eq . $.In.Status}}selected{{end}}>{{.}}</option>{{end}}</select>
  <noscript><button>Filter</button></noscript>
</form>
{{template "results" .}}
{{end}}

{{define "results"}}
<section id="results" hx-boost="true" hx-target="#results" hx-swap="outerHTML">
  <table>
    <tr><th><a href="{{link "sort" "name" "page" ""}}">Name</a></th><th>Status</th></tr>
    {{range .List.Items}}<tr><td>{{.Name}}</td><td>{{.Status}}</td></tr>{{end}}
  </table>
  <nav class="pager">
    {{with .List.Prev}}<a href="{{link "page" .}}">← Previous</a>{{end}}
    Page {{.List.Page}} of {{.List.Pages}} · {{.List.Total}} in all
    {{with .List.Next}}<a href="{{link "page" .}}">Next →</a>{{end}}
  </nav>
  <a href="{{link "/orders/export.csv" "page" ""}}" hx-boost="false">CSV</a>
</section>
{{end}}
```

`link` is the URL of the request with the parameters given set — an empty
value removes one — and the others kept, empty ones left out; a path
first makes it the same query on another page. A link with a query is
given whole like that, or with each value in its place
(`href="/orders?status={{.In.Status}}"`); a query encoded in Go and put
after a `?` in the template is encoded twice, and `template.URL` would
switch off the check that keeps `javascript:` out of a link. `.List` is the `web.Page` the API answers with, with
`Pages`, `Prev` and `Next` (0 where there is none). The filters work with
and without JavaScript: a GET form is a link.

**The storage stays the application's.** gosei has no query builder: the
repository turns the filter into SQL. An optional filter is a condition
when it is given; the order is looked up in a map whose keys are the
values the input declares — the one place a key of a request becomes SQL,
so no column and no fragment a client sends ever reaches a query. With
pgx, named arguments spare the numbering:

```go
// orders are the orders of the list, by the keys of listInput.Sort; the ID
// breaks ties, so that a page is the same on every request.
var orders = map[string]string{
	"created": "created_at, id", "-created": "created_at DESC, id DESC",
	"name": "lower(name), id", "-name": "lower(name) DESC, id DESC",
}

func (r *repository) List(ctx context.Context, f Filter) ([]*Order, int64, error) {
	order, ok := orders[f.Sort]
	if !ok {
		return nil, 0, fmt.Errorf("orders: no order %q", f.Sort) // the input and the map disagree: a bug
	}
	where := []string{"deleted_at IS NULL"}
	args := pgx.NamedArgs{"status": f.Status, "q": f.Query, "limit": f.Limit, "offset": f.Offset}
	if f.Status != "" {
		where = append(where, "status = @status")
	}
	if f.Query != "" {
		where = append(where, "search @@ websearch_to_tsquery('simple', @q)")
	}
	cond := " WHERE " + strings.Join(where, " AND ")
	var total int64
	if err := r.db.Conn(ctx).QueryRow(ctx, "SELECT count(*) FROM orders"+cond, args).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.Conn(ctx).Query(ctx,
		"SELECT "+columns+" FROM orders"+cond+" ORDER BY "+order+" LIMIT @limit OFFSET @offset", args)
	…
}
```

With GORM the same map gives `.Order(order)`, and each filter a
`.Where("status = ?", f.Status)` when it is given; a filter several lists
share is a scope (`db.Scopes(live, byStatus(s))`). sqlc cannot leave a
condition out; a list with optional filters is written by hand next to the
queries sqlc generates.

**Search.** Full-text search is PostgreSQL's: a generated `tsvector`
column with a GIN index, in the module's migration, and
`websearch_to_tsquery` (quotes, `or`, `-word`) in the condition above:

```sql
ALTER TABLE orders ADD COLUMN search tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('simple', name), 'A') ||
    setweight(to_tsvector('simple', note), 'B')) STORED;
CREATE INDEX orders_search ON orders USING gin (search);
```

**Deep pages.** A list pages with `LIMIT` and `OFFSET` and counts with
`count(*)`. Both stay fast when every order the list offers is an index
with the condition of the list — the generated migration has the one of
newest first, `(created_at DESC, id DESC) WHERE deleted_at IS NULL`; an
order by name needs `(lower(name), id) WHERE deleted_at IS NULL`. With
100,000 rows, the page 2,000 of the generated module's list answers in
about 11 ms (3.7 ms of query, 7 ms of count), the last page in 22 ms. An
order without its index sorts the whole table on every page: 370 ms for
the same page by title in a tracker of 100,000 issues, 23 ms with the
index. For millions of rows or an endless feed, page by the last key seen
(`WHERE (created_at, id) < (@at, @id)`) instead of a number — the API then
carries that key instead of `page`.

## The layout and the request

Every template — the layout, a page, a fragment for htmx, the error page —
is rendered with the request it answers. The data of a page is its own;
what every page shows of the request comes from functions:

| Function | Result |
|---|---|
| `{{appName}}` | the name of the application |
| `{{asset "app.css"}}` | the URL of a static file, versioned by its content |
| `{{liveReload}}` | in development, the script that reloads the page; at the end of the layout's body |
| `{{user}}` | who is signed in (`*auth.Identity`: `.UserID`, `.Email`, `.Roles`, `.HasRole "admin"`), nil for nobody |
| `{{range nav}}` | the links of the modules (`view.NavProvider`) the user may follow: `.Title`, `.Path` |
| `{{can "/people"}}`, `{{can "POST /orders/42/delete"}}` | whether the user may call that route: what its declared access says |
| `{{path}}` | the path of the request |
| `{{link "page" 2}}` | the URL of the request with those query parameters ("A list" above) |

A module puts its pages into the navigation:

```go
func (m *Module) Nav() []view.Link {
	return []view.Link{{Title: "People", Path: "/people"}}
}
```

and `nav` lists a link only to a user its route lets in — `/people`
declared `web.Role("admin")` is not shown to a member, who would be
refused. `can` asks the same of any route, so a button is shown where it
works, from the access declared once on the route
([HTTP](http.md#what-a-page-may-show)). Neither decides anything: the
route checks its access when it is called, whatever a page shows.

The layout of a generated site:

```html
<!doctype html>
<html lang="en">
  <head>
    …
    <meta name="htmx-config" content='{"responseHandling":[{"code":"204","swap":false},{"code":"[23]..","swap":true},{"code":"409|422","swap":true},{"code":"[45]..","swap":false,"error":true}]}' />
    <script src="{{asset "htmx.min.js"}}" defer></script>
  </head>
  <body>
    <nav class="top">
      <a class="brand" href="/">{{appName}}</a>
      {{range nav}}<a href="{{.Path}}"{{if eq .Path path}} aria-current="page"{{end}}>{{.Title}}</a>{{end}}
      {{with user}}
      <span class="who">{{or .Email .UserID}}</span>
      {{if can "POST /sign-out"}}<form method="post" action="/sign-out"><button type="submit" class="link">Sign out</button></form>{{end}}
      {{else}}{{if can "/sign-in"}}<a href="/sign-in">Sign in</a>{{end}}{{end}}
    </nav>
    <main>{{block "content" .}}{{end}}</main>
    {{liveReload}}
  </body>
</html>
```

`htmx-config` makes htmx swap a refused form (409, 422) as it swaps a
success; without it, htmx swaps no answer of an error status.

**Your own values of the request.** `view.WithFuncs` adds template
functions. A function whose first parameter is a `fiber.Ctx` is given the
request the template is rendered for, and is called without it — the
place where a project hangs what every page shows of its user, such as
their language and their time zone. gosei ships no translations; this is
where they go:

```go
// internal/site/site.go: main.go and the page tests both build the engine here
func Views(cfg view.Config) *view.Engine {
	return view.New(cfg, templates.Files(), view.WithStatic(static), view.WithFuncs(template.FuncMap{
		"lang": func(c fiber.Ctx) string { return viewer(c).Lang },                          // <html lang="{{lang}}">
		"t":    func(c fiber.Ctx, s string, args ...any) string { return viewer(c).T(s, args...) }, // {{t "Orders"}}, {{t .Title}}
		"when": func(c fiber.Ctx, at time.Time) string { return viewer(c).When(at) },        // {{when .CreatedAt}}
	}))
}

// viewer finds the language and the zone of the user once per request.
func viewer(c fiber.Ctx) View {
	if v, ok := c.Locals(viewerKey{}).(View); ok {
		return v
	}
	v := people.ViewOf(c.Context()) // their profile, or Accept-Language; English and UTC for nobody
	c.Locals(viewerKey{}, v)
	return v
}
```

A function of the request is given a nil `fiber.Ctx` only when a page is
rendered outside a request (`Render` of `fiber.Views`, called directly);
pages a handler renders with `c.Render` always have one. A page renders
with a copy of its templates bound to its request, kept for the next one:
the functions of the request cost nothing once the page has been shown
(about 1% of rendering a page of 25 rows, against a third for copying the
templates for every request).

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

- a browser (`Accept: text/html`) gets `templates/error.html`,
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

Errors of the handler itself — invalid input, a conflict — are shown in
the form by `view.Submit` (above). The sign-in form of own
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
`pages_test.go` (package `orders_test`), and builds the module with its
`New` — which hands the templates to the engine, so the test needs no path
to them. The generated one starts the
module as `handler_test.go` does, with the engine first:

```go
func pages(t *testing.T) *webtest.Client {
	engine := site.Views(view.Config{}) // the engine of main.go, with its functions
	return start(t, []gosei.Module{engine}, web.WithViews(engine)) // start: handler_test.go
}

func TestPage(t *testing.T) {
	c := pages(t)

	page := string(c.PostForm("/orders", url.Values{"name": {"first"}}).RequireStatus(http.StatusOK).Body) // follows the redirect
	panel := string(c.With("HX-Request", "true").PostForm("/orders", url.Values{"name": {"second"}}).Body) // the block alone
	refused := string(c.PostForm("/orders", url.Values{"name": {"  "}}).RequireStatus(http.StatusUnprocessableEntity).Body)
	…
}
```

`PostForm` sends a form as a browser does. Check both ways a form is used:
plain, and with the `HX-Request` header.

## Giving a module pages

A module created before the project had pages has only an API. To give it
pages:

1. Generate a reference: `gosei gen module scratch --resource` creates a module with
   `pages.go` and `pages_test.go`, and its page `templates/scratch/index.html`.
2. Copy those three to the same places for your module
   (`templates/<module>/index.html`), with `start` of
   its `handler_test.go`, and rename `scratch` to its name; make
   `pageData` and the template show your entity; the form binds the
   `createInput` of your `dto.go`, the list its `listInput`. (A module
   generated by v0.5.0 or earlier lists oldest first and has integer IDs:
   its page does the same.) (In a module with a closed part, of v0.5.0 to
   v0.8.0, they go into `internal/core/`, with its exported names:
   `Handler`, `CreateInput`, `ListInput`, `package core_test`.)
3. In `module.go`: add `Nav()` and the two page routes, as
   `internal/scratch/module.go` does.
4. Remove `internal/scratch`, `templates/scratch` and its line in
   `main.go`.

## Templates of the earlier layout

A site generated by gosei v0.8.0 and before keeps the shell's templates in
`internal/site/templates/` (the pages of the accounts among them, as
`sign-in.html`), embedded with the static files by `internal/site`, and
each module's in its own `templates/`, which its `module.go` embeds and
hands over with `Templates()` (`view.TemplateProvider`). It keeps working:
the engine tells the layouts apart by where `layout.html` is, the pages of
the accounts are found under either name, and `gosei gen module` writes the
page of a new module into the module there. A project has the layout of one
directory when it has `templates/templates.go`. To move one by hand:

1. Move the project to this version of gosei (`gosei pin <version>`).
2. `mkdir -p templates/auth`; `git mv` the shell's templates —
   `internal/site/templates/{layout,home,error}.html` and `partials/` — to
   `templates/`, and the pages of the accounts (`sign-in.html`,
   `account.html`, `sign-up.html`, `verify.html`, `invitation.html`,
   `forgot-password.html`, `reset-password.html`, those the site has) to
   `templates/auth/`.
3. For each module with pages: `mkdir templates/<module>` and
   `git mv internal/<module>/templates/*.html templates/<module>/`; in its
   `module.go` delete `//go:embed templates/*.html`, `var templates
   embed.FS` and the method `Templates`, and the imports `embed` and
   `io/fs` left unused (`goimports -w`).
4. Write `templates/templates.go` — the one of a new project
   (`gosei new` in a scratch directory with `--frontend templates`), its
   `//go:embed *` and `Files()`.
5. In `internal/site/site.go`, embed `static` alone
   (`//go:embed static` / `var static embed.FS`), delete `Files()`, build
   the engine with `view.New(cfg, templates.Files(), view.WithStatic(static))`
   and import `<module path>/templates`. A page test or `main.go` that
   called `site.Files()` calls `site.Views` instead.
6. Run `go vet ./...`, `go test ./...` and `gosei docs`: the documents now
   describe the one directory, and `gosei gen module` writes there.

## Values of a request

Fiber hands out strings that point into the buffer of the request and reuses
the buffer afterwards. gosei turns that off (`Immutable`): a form value, a
path or query parameter can be kept — stored, passed to a goroutine — after
the handler returns. This holds for API handlers as well.
