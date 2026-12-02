# HTTP

Module `github.com/ifzenelse-team/gosei/web`: a server built on
[Fiber v3](https://gofiber.io) and [Huma v2](https://huma.rocks).

```go
app.Use(orders.New(db), users.New(db))
app.Use(web.New(cfg.Web, web.WithVersion("1.4.0")))   // last
```

The server finds the modules that have routes by itself. Register it last,
so that on shutdown it stops accepting requests before the modules it serves
are stopped.

## Configuration

`web.Config`, shown as the `Web` section:

| Variable | Default | Meaning |
|----------|---------|---------|
| `WEB__HOST` | `0.0.0.0` | address to listen on |
| `WEB__PORT` | `8080` | port; `0` picks a free one |
| `WEB__READ_TIMEOUT` | `10s` | time allowed to read a request |
| `WEB__WRITE_TIMEOUT` | `30s` | time allowed to write a response |
| `WEB__IDLE_TIMEOUT` | `60s` | keep-alive timeout |
| `WEB__BODY_LIMIT` | `4194304` | maximum request body, bytes |
| `WEB__SLOW_THRESHOLD` | `2s` | slower requests are flagged `slow` in the access log |
| `WEB__HEALTH_TIMEOUT` | `2s` | time allowed for all readiness checks |
| `WEB__TRUST_PROXY` | `false` | take the client address from `X-Real-Ip` / `X-Forwarded-For` |
| `WEB__DOCS` | `false` | serve `/docs`, `/openapi.yaml`, `/openapi.json` |

Options: `web.WithTitle`, `web.WithVersion`, `web.WithServers` (OpenAPI
metadata) and `web.WithMiddleware`.

## Routes

A module exposes its API by implementing `web.RouteProvider`:

```go
func (m *Module) Routes(r *web.Router) {
	api := r.Group("/v1/orders")

	huma.Get(api, "", m.handler.List)
	huma.Get(api, "/{id}", m.handler.Get)
	huma.Post(api, "", m.handler.Create, func(op *huma.Operation) {
		op.DefaultStatus = http.StatusCreated
	})
}
```

In a generated module `Routes` is in `module.go` and the handlers are
methods of `core.Handler`, in the closed part of the module
(`internal/orders/internal/core/handler.go`; see [Modules and their
boundaries](modules.md)).

- `r.Group(prefix)` — the API under a path prefix. `r.API()` — without one.
- Operations are tagged with the module name unless they set `Tags`.
- `r.Fiber()` — the raw Fiber router, for what is not an API operation
  (static files, websockets). Such routes are not in the OpenAPI document.

## Operations

A handler is a function of a typed input and a typed output. The same
structs validate the request, shape the response and generate the OpenAPI
document, so the three cannot drift apart.

```go
type createInput struct {
	Body struct {
		Name  string `json:"name" minLength:"1" maxLength:"200"`
		Email string `json:"email" format:"email"`
	}
}

type getInput struct {
	ID     int64  `path:"id" minimum:"1"`
	Expand string `query:"expand" enum:"items,customer"`
	Tenant string `header:"X-Tenant"`
}

type orderOutput struct {
	Body OrderResponse
}

func (h *Handler) Get(ctx context.Context, in *getInput) (*orderOutput, error) {
	order, err := h.service.Get(ctx, in.ID)
	if err != nil {
		return nil, mapErr(err)
	}
	return &orderOutput{Body: toResponse(order)}, nil
}
```

Input fields are bound by tag: `path`, `query`, `header`, and `Body` for the
JSON body. Validation tags (`minLength`, `maximum`, `enum`, `format`,
`pattern`, `required`, …) are Huma's — see its documentation. Unknown body
fields are rejected.

Keep API types separate from domain types, and keep them together: by
convention a module has a `dto.go` (in `internal/core/`) with its request
bodies (`CreateOrderRequest`), its responses (`OrderResponse`), the input
and output structs of its operations and the conversions from domain types
(`toResponse`). The API is a contract with clients and changes on its own
schedule; `handler.go` then holds only the handlers and `mapErr`. The
contract with the other modules of the application is a different one, the
module's `api.go`.

## Errors

Every error response, whatever produced it, is an
[RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem with two
extension members:

```json
{
  "title": "Not Found",
  "status": 404,
  "detail": "no such order",
  "errorCode": "order_not_found",
  "requestId": "7bee4de5-01f6-4caa-85eb-6fde82693bbb"
}
```

- `errorCode` — a stable machine-readable code. Clients branch on it; nobody
  parses `detail`.
- `requestId` — the same value as the `X-Request-Id` response header.

Return errors from handlers with:

```go
web.Error(http.StatusPaymentRequired, "card_declined", "the card was declined")
web.BadRequest(code, detail)    // 400
web.Unauthorized(code, detail)  // 401
web.Forbidden(code, detail)     // 403
web.NotFound(code, detail)      // 404
web.Conflict(code, detail)      // 409
```

What the client gets in each case:

| Situation | Status | `errorCode` |
|-----------|--------|-------------|
| `web.Error` and friends | as given | as given; derived from the status when empty |
| request fails validation | 422 | `invalid_argument`, with `errors[]` naming each field |
| malformed JSON body | 400 | `bad_request` |
| unknown route / wrong method | 404 / 405 | `not_found` / `method_not_allowed` |
| any other error returned by a handler | 500 | `internal_error` |
| panic in a handler | 500 | `internal_error` |

For 5xx responses the cause is written to the log (with the request id) and
never sent to the client.

The convention for a module is one `mapErr` function that translates the
errors of its service into API errors and lets everything else through as an
internal error:

```go
func mapErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return web.NotFound("order_not_found", "no such order")
	case errors.Is(err, ErrAlreadyPaid):
		return web.Conflict("order_already_paid", "the order is already paid")
	default:
		return err
	}
}
```

`web.ErrorCode(err)` returns the code an error is (or would be) reported
with.

Note: importing `web` sets Huma's package-level `huma.NewError` hook, so
that validation errors and the error schema in the OpenAPI document use this
shape. The hook is stateless, but it is process-wide.

## Pagination

```go
type listInput struct {
	web.PageQuery            // ?page=1&pageSize=20
	Status string `query:"status"`
}

type listOutput struct {
	Body web.Page[OrderResponse]
}

func (m *Module) list(ctx context.Context, in *listInput) (*listOutput, error) {
	items, total, err := m.service.List(ctx, in.Limit(), in.Offset())
	…
	return &listOutput{Body: web.NewPage(out, total, in.PageQuery)}, nil
}
```

`page` starts at 1; `pageSize` defaults to 20 and is capped at 100 (a larger
value is a validation error). The response is
`{"items": […], "total": 57, "page": 1, "pageSize": 20}`; `items` is `[]`,
never `null`.

## OpenAPI

The document is OpenAPI 3.1, generated from the registered operations.

```sh
go run . openapi                  # YAML to the standard output
go run . openapi -json -o api.json
go run . routes                   # METHOD PATH OPERATION TAGS
```

These commands do not start the application, so they need no database and
are safe in CI.

Schema names are prefixed with the package name — `orders.CreateRequest`
becomes `OrdersCreateRequest` — because every module of a monolith has its
own `CreateRequest`, and the document needs them distinct. A name that
already starts with the package name is kept as it is. A package in the
closed part of a module — `…/internal/orders/internal/core` — is named
after the module, `orders`: `core.CreateRequest` there is
`OrdersCreateRequest` too. `uuid.UUID` is a string in the document.

The error body is always in the document: the schema `Problem`, referenced
by the reusable response `#/components/responses/Problem` — also when no
operation is registered yet, because every error of the server is a
`Problem`. A client generated from the document gets its error type from it
(a JavaScript frontend does, see [Frontend](frontend.md#talking-to-the-backend)).
The probes and `/metrics` are plain routes and are not in the document.

Huma names an operation after its method and path (`get-v1-orders-by-id`)
unless it is given an ID. The modules `gosei gen module` writes give theirs
— `orders-list`, `orders-get`, `orders-create` — with short summaries; the
document, and every client generated from it, then does not change when a
path does:

```go
huma.Get(api, "/{id}", m.get, func(op *huma.Operation) {
	op.OperationID, op.Summary = "orders-get", "Get one by ID"
})
```

With `WEB__DOCS=true` the server also serves the document at `/openapi.yaml`
and `/openapi.json` and an interactive page at `/docs`. Keep it off in
production unless the API is public.

## What every request gets

In this order:

1. **Request id.** `X-Request-Id` from the client is kept when it is 8–128
   characters of letters, digits, `-` and `_`; otherwise one is generated.
   It is in the response header, in the context (so in every log record) and
   in error bodies.
2. **Access log.** One `http.request.completed` record per request: method,
   path, status, latency, size, client address, user agent, `slow` when over
   the threshold. 5xx are logged as errors, everything else as info. An
   error a handler returns is answered here, so `status` and `bytes` are
   those of the response the client gets — the problem or the error page
   included. `bytes` is the size of the body; for a streamed body it is the
   `Content-Length`, `-1` when that is not known in advance (the stream is
   not read to count it).
3. **Metrics.** `http_requests_total{method,path,status}`,
   `http_request_duration_seconds{method,path}`, `http_requests_in_flight`.
   `path` is the route pattern (`/v1/orders/:id`), or `unknown` for requests
   that matched no route.
4. **Recovery.** A panic becomes a logged 500 — counted in the metrics and
   recorded in the access log as one.
5. **Your middleware** from `web.WithMiddleware`.

## Probes and metrics

| Path | Purpose |
|------|---------|
| `/healthz` | liveness: 200 while the process serves |
| `/readyz` | readiness: 200 when every module implementing `gosei.HealthChecker` is healthy; 503 with per-module details otherwise |
| `/metrics` | Prometheus metrics, including Go runtime and process collectors |

They are registered ahead of application middleware — the orchestrator and
the scraper come without credentials — and are left out of the access log
and of the HTTP metrics. What is ahead of the middleware is the routes:
`GET` and `HEAD`. Another method on those paths (`POST /healthz`) matches no
route and goes through `web.WithMiddleware` like any other request, to the
`405`; the access log and the metrics leave it out all the same, as they go
by the path. `server.Registerer()` is the registry, for modules
to add their own collectors.

## Serving a frontend

`web.WithFrontend(fsys)` serves a built frontend next to the API — a
single-page application or a multi-page static site: files of the build as
they are, `<path>/index.html` for a page, and for a page navigation to
anything else the build's `404.html` with status 404 or, without one,
`index.html` for client-side routes; the usual 404 for everything else. API
routes and the probes always win. See [Frontend](frontend.md).

## Rendering pages

`web.WithViews(engine)` gives the server a template engine, so that plain
handlers render pages with `c.Render`, and errors are shown to a browser as
a page while programs keep getting the problem. The engine and everything
around it — templates owned by modules, the layout, htmx fragments, static
files — are in [Server-rendered pages](pages.md).

## Values of a request

A string taken from a request — a path or query parameter, a header, a form
value — can be kept after the handler returns: stored, or passed to a
goroutine. Fiber by default hands out strings that point into a buffer it
reuses for the next request; gosei turns that off (`Immutable`).

## Client address

With `WEB__TRUST_PROXY=false` the client address is the address of the
connection. Forwarding headers can be written by anyone; enable the option
only when the application is reachable solely through a proxy you control.

## Keeping an existing contract

Everything above is how gosei shapes a new API: operations under `/v1`,
problems with an `errorCode`, `web.Page[T]` for lists. An application that
replaces a service whose clients cannot change keeps that service's HTTP
contract instead, and builds it from the same parts:

- **Paths.** `r.API()` registers operations without a prefix, so
  `huma.Get(r.API(), "/feedback/{id}", …)` serves `/feedback/7`. What an
  operation cannot express is a plain route on `r.Fiber()`, which takes any
  path and any body; plain routes are not in the OpenAPI document.
- **Error bodies.** Errors of operations are always problems (see the note
  under [Errors](#errors)). A plain handler returns an error as usual, and
  one middleware of `web.WithMiddleware` writes it in the shape of the
  contract. It answers the errors of unknown routes and wrong methods too —
  `POST /healthz` included, see [Probes and metrics](#probes-and-metrics) —
  and the access log and the metrics record the response it wrote:

  ```go
  func legacyErrors(c fiber.Ctx) error {
  	err := c.Next()
  	if err == nil {
  		return nil
  	}
  	status, message := http.StatusInternalServerError, "Internal Server Error"
  	var fe *fiber.Error
  	if errors.As(err, &fe) {
  		status, message = fe.Code, fe.Message
  	}
  	return c.Status(status).JSON(fiber.Map{"error": message})
  }

  web.New(cfg.Web, web.WithMiddleware(legacyErrors))
  ```

  A panic is recovered outside that middleware and answered as a problem;
  a middleware that must answer it in the contract's shape recovers it
  itself, before gosei does.
- **Bodies and lists** are the types of the contract, not `web.Page[T]`.
- **Tests** assert on what the contract fixes — the status, the body, and the
  text of an error when clients read it.

What does not change: modules, their boundaries and the architecture test.
