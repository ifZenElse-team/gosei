# HTTP

Module `github.com/ifzenelse-team/gosei/web`: a server built on
[Fiber v3](https://gofiber.io) and [Huma v2](https://huma.rocks).

```go
// main.go
import "github.com/ifzenelse-team/gosei/web"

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
| `WEB__DRAIN_DELAY` | `0s` | on shutdown, time the server keeps serving with `/readyz` answering 503 before it stops accepting requests (see [Shutdown](#shutdown)) |
| `WEB__TRUST_PROXY` | `false` | take the client address from `X-Forwarded-For` (read from the right) or `X-Real-Ip` (see [Client address](#client-address)) |
| `WEB__TRUSTED_PROXIES` | — | with `WEB__TRUST_PROXY`, the networks of the proxies (`10.0.0.0/8,fd00::/8`); forwarding headers from another peer are ignored |
| `WEB__ALLOWED_ORIGINS` | — | origins of a frontend served from another host than the API (`https://app.example.com`): their pages may call it with the session cookie ([Frontend](frontend.md#on-a-host-of-its-own)) |
| `WEB__DOCS` | `false` | serve `/docs`, `/openapi.yaml`, `/openapi.json` |

Options: `web.WithTitle`, `web.WithVersion`, `web.WithServers` (OpenAPI
metadata), `web.WithMiddleware`, and `web.WithClock` (the clock of rate
limits and signed requests, for tests).

## Routes

A module exposes its API by implementing `web.RouteProvider`:

```go
func (m *Module) Routes(r *web.Router) {
	api := r.Group("/v1/orders")

	huma.Get(api, "", m.handler.list)
	huma.Get(api, "/{id}", m.handler.get)
	huma.Post(api, "", m.handler.create, func(op *huma.Operation) {
		op.DefaultStatus = http.StatusCreated
	})
}
```

In a generated module `Routes` is in `module.go` and the handlers are
methods of the unexported `handler`, in `internal/orders/handler.go` (see
[Modules and their boundaries](modules.md)).

A generated module has the five operations of a resource:

| Operation | Method and path | Success | Its own codes |
|-----------|-----------------|---------|---------------|
| `orders-list` | `GET /v1/orders?page=&pageSize=` | 200, a page, newest first | — |
| `orders-get` | `GET /v1/orders/{id}` | 200 | 404 `order_not_found` |
| `orders-create` | `POST /v1/orders` | 201 | — |
| `orders-update` | `PATCH /v1/orders/{id}` | 200 | 404 `order_not_found`, 409 `no_changes` |
| `orders-delete` | `DELETE /v1/orders/{id}` | 204, no body | 404 `order_not_found` |

`{id}` is a UUID. The update is partial: a member that is absent (or
`null`) is left as it is, and an update that gives no member at all is a
valid request refused — 409 `no_changes`, not invalid input. The delete is
soft (see [Data](data.md#keys-and-soft-delete)): afterwards the item is
not found, not listed, and cannot be updated or deleted again (404).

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
	ID     uuid.UUID `path:"id"`
	Expand string    `query:"expand" enum:"items,customer"`
	Tenant string    `header:"X-Tenant"`
}

type orderOutput struct {
	Body OrderResponse
}

func (h *handler) get(ctx context.Context, in *getInput) (*orderOutput, error) {
	order, err := h.service.get(ctx, in.ID)
	if err != nil {
		return nil, err // errNotFound carries its answer: 404 order_not_found
	}
	return &orderOutput{Body: toResponse(order)}, nil
}
```

Input fields are bound by tag: `path`, `query`, `header`, and `Body` for the
JSON body. Validation tags (`minLength`, `maximum`, `enum`, `format`,
`pattern`, `required`, …) are Huma's — see its documentation. What an
operation does not declare is refused, as invalid input (422
`invalid_argument`): an unknown member of the body, and a query parameter
it has no `query` field for — `?pagesize=5` (for `pageSize`) or `?limit=0`
is reported at `query.pagesize`, `query.limit` with the message `unknown
query parameter` and the value sent (`"5"`, `"0"`; none for `?limit`),
rather than silently answered with the first page. Plain
routes (`r.Fiber()`), the probes, `/metrics` and the documentation take
any query.

Parameters several inputs share go into a struct they embed, as
`web.PageQuery` is. **Its type must be exported**: Huma reads exported fields
only, and silently ignores the parameters of an embedded `paging` — they
are missing in the document, refused as unknown, and their defaults are not
applied. The operation cannot be refused at the start for it, since Huma
does not say what type it registers; `web.Bind` refuses such an input on a
page, naming the field, and the parameters of an operation are worth a
look in `/docs`. A named field of a struct type with parameters
(`Paging Paging`) is ignored the same way: embed it.

A member that is a pointer to a struct (``Context *ContextRequest
`json:"context,omitempty"` ``) is optional, and `null` is taken as absent;
the document says it is an object.

#### An object that may be null

To say in the document that an object may be `null`, the struct says it,
with a blank field:

```go
type ContextRequest struct {
	_         struct{} `nullable:"true"`
	Placement string   `json:"placement,omitempty" pattern:"^[a-z_]{1,64}$"`
}

type CreateSubmissionRequest struct {
	Context *ContextRequest `json:"context,omitempty"` // absent or null: none
	Origin  *ContextRequest `json:"origin"`            // required; null allowed
}
```

The schema of the object is then `type: [object, "null"]`, and every
member of that type refers to it: a client generated from the document
gets `ContextRequest | null` (`openapi-typescript`:
`components["schemas"]["…ContextRequest"] | null`). A request may send
`null` for such a member whether it is required or not; a required one
must still be present. An error inside the object is reported at its own
location (`body.context.placement`). In a response, a nil pointer is sent
as `null`. The rule is the type's, not the member's: a type that must not
be `null` somewhere — a response that always has the object — is a type of
its own.

`nullable:"true"` on the member itself works on scalars and lists, not on
an object: Huma cannot document it there, and the server does not start,
naming the member, the type that declares it and the struct to put the
blank field into.

#### A partial update

In the body of a `PATCH`, a member left out stays as it is. For most
members that is a pointer with `omitempty`, where `null` is taken as absent.
A member that may also be **cleared** — nobody, no date — is a
`web.Optional`, tagged `omitzero`:

```go
type UpdateIssueRequest struct {
	Status     *string                 `json:"status,omitempty" enum:"open,done"`
	AssigneeID web.Optional[uuid.UUID] `json:"assigneeId,omitzero"`
	Estimate   web.Optional[int]       `json:"estimate,omitzero" minimum:"1"`
}
```

| Sent | `AssigneeID` | Means |
|---|---|---|
| `{"status": "done"}` | `Set` false, `Value` nil | leave it |
| `{"assigneeId": null}` | `Set` true, `Value` nil | nobody |
| `{"assigneeId": "7c1f…"}` | `Set` true, `Value` the ID | that user |

```go
if in.AssigneeID.Set {
	issue.AssigneeID = in.AssigneeID.Value // *uuid.UUID, nil for nobody
}
```

The document has the member as optional and of the type or `null`
(`assigneeId?: string | null` in `schema.d.ts`), and the tags of the member
are the rules of its value. A form binds the same way: a field sent empty is
`null` ([Server-rendered pages](pages.md#what-a-form-binds-to)). It is for
scalars, times, UUIDs and lists; whether an object may be `null` is said by
its struct (above).

### Lists

A slice is an array in the OpenAPI document, never `null`, unless its member
says `nullable:"true"`. In a request, `null` for a required list is invalid
input like any other wrong type — it does not get past `minItems`. An
optional member (`omitempty`) that is `null` is taken as absent, as Huma
takes every optional member, a list or not:

```go
type CreateFormRequest struct {
	Fields []FieldRequest `json:"fields" minItems:"1"`            // null: 422 at body.fields
	Tags   []string       `json:"tags,omitempty"`                 // absent or null: none
}
```

In a response, a nil slice is sent as `[]` wherever the document says the
member is an array — in the body, in the items of a list, behind a pointer,
in the values of a map — so a client generated from the document (with
`items: T[]`, not `T[] | null`) can rely on it. A member tagged
`nullable:"true"` is sent as `null`, one tagged `omitempty` is left out;
a type that writes its own JSON (`MarshalJSON`) is written as it says.
The value the handler returned is not changed.

`omitempty` leaves out an empty slice too, not only a nil one (that is
what `encoding/json` does), so a response cannot tell a member that is
absent from one that is empty. Where the two mean different things — a
node of a rule language, where `"any": []` is a group without rules and
no `any` is no group — tag the member `omitzero`: a nil slice is left
out, an empty one is sent as `[]`. A request decodes the same way (absent
is nil, `[]` is empty), so a node sent back as it was answered keeps its
shape. In the document both tags make the member optional, an array,
never `null` (`any?: Node[]` in `schema.d.ts`):

```go
type Node struct {
	Any    []*Node  `json:"any,omitzero"`   // absent: nil; []: empty
	Tags   []string `json:"tags,omitempty"` // nil and empty: both absent
	Status string   `json:"status,omitempty"`
}
```

Keep API types separate from domain types, and keep them together: by
convention a module has a `dto.go` with its request bodies
(`CreateOrderRequest`), its responses (`OrderResponse`), the input and
output structs of its operations (`createInput`, unexported: they name no
schema) and the conversions from domain types (`toResponse`). The bodies
and responses are exported because their names are the names of the
schemas; they are still not the contract with other modules (`api.go`),
and the architecture test reports another module that uses them. The API is a contract with clients and changes on its own
schedule; `handler.go` then holds only the handlers. The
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
web.Invalid(fieldErrors…)       // 422 invalid_argument, see below
web.InvalidAll(errs)            // the same for a []*web.ErrorDetail; nil when it is empty
```

Each of them but `web.Invalid` and `web.InvalidAll` takes field errors after the detail, for a
refusal about particular members of the request (below, [A refusal about
a member](#a-refusal-about-a-member)).

What the client gets in each case:

| Situation | Status | `errorCode` |
|-----------|--------|-------------|
| `web.Error` and friends | as given | as given; derived from the status when empty |
| request fails validation | 422 | `invalid_argument`, with `errors[]` naming each field |
| `web.Invalid` | 422 | `invalid_argument`, with `errors[]` as given |
| `web.Conflict` and friends with field errors | as given | as given, with `errors[]` as given |
| malformed JSON body | 400 | `bad_request` |
| unknown route / wrong method | 404 / 405 | `not_found` / `method_not_allowed` |
| any other error returned by a handler | 500 | `internal_error` |
| panic in a handler | 500 | `internal_error` |

The codes derived from a status are constants: `web.CodeUnauthenticated`
(401), `web.CodeForbidden` (403), `web.CodeNotFound` (404),
`web.CodeConflict`, `web.CodeTooManyRequests`, `web.CodeInternalError` and
the others — the same in package `problem`, for code that does not import
`web` — so that a client or a test compares with a name:
`res.RequireProblem(http.StatusForbidden, web.CodeForbidden)`.

For 5xx responses the cause is written to the log (with the request id) and
never sent to the client.

The convention for a module is that the errors its service returns
carry their answer: each is declared once, in the service, with its status
and code, and the handlers return them as they are. Anything else is an
internal error.

```go
// internal/orders/service.go
var (
	errNotFound    = problem.NotFound("order_not_found", "no such order")
	errAlreadyPaid = problem.Conflict("order_already_paid", "the order is already paid")
)
```

`errors.Is(err, errNotFound)` works as with any sentinel error, and
the operation declares them by the errors themselves, `web.Errors`
([below](#declaring-the-codes-of-an-operation)). A module whose service
has errors of another kind — those of a library it wraps — translates them
in its handler, in a function of its own.

`web.ErrorCode(err)` returns the code an error is (or would be) reported
with.

### One error model, two packages

There is one error model: package `github.com/ifzenelse-team/gosei/problem`
of the core holds it — `problem.Details` (status, errorCode, detail, field
errors), the interface `problem.Carrier` of every error that has them, the
constructors and the table of the codes derived from a status. The web
module builds on it, and its constructors have the same names there:
`Error`, `BadRequest`, `Unauthorized`, `Forbidden`, `NotFound`, `Conflict`,
`Invalid`, `InvalidAll` and `FieldError` (`problem.New` is `problem.Error`).
`problem.At` is for the errors of both:

| Kind of application or code | Return | Why |
|---|---|---|
| a handler or a service of an application with the web module | `web.NotFound`, `web.Conflict`, `web.Invalid`, … | they are `problem.New`… as a `*web.Problem`, the type `errors.As`, `webtest`'s `Problem()` and `web.ErrorCodes` work with |
| code that must not depend on the web module (a shared library) | `problem.NotFound`, `problem.Conflict`, `problem.Invalid`, … | it does not import Fiber or Huma |

Both are answered alike: the HTTP server answers an
error of package `problem` exactly like the error of `web` with the same
status, code, detail and field errors — from an operation and from a
plain route, in the response, the access log and the metrics: a
`problem.NotFound("item_not_found", …)` is a 404 with that `errorCode`, not
a 500.

Note: importing `web` sets two package-level settings of Huma: the
`huma.NewError` hook, so that validation errors and the error schema in the
OpenAPI document use this shape, and `huma.DefaultArrayNullable = false`
(below, [Lists](#lists)). Both are stateless, but process-wide: they apply
to every Huma API of the process.

### Invalid input

A request that fails the validation of its tags is answered with every
failure in `errors[]`: what is wrong, where, and the value found there.

```json
{
  "title": "Unprocessable Entity",
  "status": 422,
  "detail": "validation failed",
  "errors": [
    {"message": "must be at most 200 characters long", "location": "body.name", "value": "…"},
    {"message": "is required", "location": "body.email"}
  ],
  "errorCode": "invalid_argument",
  "requestId": "7bee4de5-01f6-4caa-85eb-6fde82693bbb"
}
```

`location` is the part of the request and the path of the member:
`body.name`, `body.fields[3].key`, `query.pageSize`, `path.id`,
`header.X-Tenant`. A member that is missing is reported at its own
location (`body.email`), without `value`, like a wrong value of the same
member — also one that `dependentRequired` asks for. Read the location,
never the message.

The message is for the person who typed the value, the same from the API
and in a form: `is required`, `must not be empty`, `must be at least 10
characters long`, `must be at most 99`, `must be one of open, done`, `must
be an e-mail address`, `must be a whole number`. A `pattern` is shown as it
is unless the member says what it stands for:
``Code string `json:"code" pattern:"^[A-Z]{3}$" patternDescription:"a currency, like EUR"` ``
answers `must be a currency, like EUR`.

A rule the tags cannot express — a format with a business meaning, "at
least one of these fields", a rule across fields — is checked in code and
reported with `web.Invalid`, which produces exactly the same answer:

```go
if !slugPattern.MatchString(in.Body.Slug) {
	return nil, web.Invalid(web.FieldError("body.slug", "must be lower-case letters, digits and dashes", in.Body.Slug))
}
```

`web.FieldError(location, message, value)` is one entry of `errors[]`; a
`nil` value is left out, and a rule about the body as a whole is at
`body`. `web.Invalid` takes one or more entries and keeps their order.
It works the same returned from an operation and from a plain route.

A check that collects its errors in a slice — every duplicate key, every
line of an import that fails — ends with `web.InvalidAll`: the same answer
for the entries of the slice, and `nil` when there are none, like
`errors.Join`, so the check needs no `len` of its own:

```go
var errs []*web.ErrorDetail
seen := map[string]bool{}
for i, f := range in.Body.Fields {
	if seen[f.Key] {
		errs = append(errs, web.FieldError(fmt.Sprintf("body.fields[%d].key", i), "is used twice", f.Key).WithCode("duplicate_key"))
	}
	seen[f.Key] = true
}
if err := web.InvalidAll(errs); err != nil {
	return nil, err
}
```

When the service is the one that finds the problem, it returns an error of
invalid input itself — `problem.Invalid(problem.FieldError("body.name",
"must not be blank", nil).WithCode("blank"))` in a generated module —,
answered like a failed tag.

**A code per rule.** Where one member can break several rules — a key
malformed or used twice, an answer missing or out of its bounds — a client
that reacts per rule needs more than the location. Give the entry the
stable code of its rule with `WithCode` (lower snake_case), and declare the
codes of the operation with `web.FieldCodes` (below):

```go
return nil, web.Invalid(web.FieldError("body.fields[2].key", "is used twice", key).WithCode("duplicate_key"))
```

```json
"errors": [{"message": "is used twice", "location": "body.fields[2].key", "value": "email", "code": "duplicate_key"}]
```

A failed tag has no code; a client tells its errors apart by location. The
message stays for people, never for branching.

**Which code.** Invalid input — a value, a missing member, a combination
of members of the request — is always 422 `invalid_argument` with
`errors[]` saying where. A refusal of a valid request because of the state
of things — the order is already paid, the update changes nothing — has a
code of its own and a status other than 422, usually 409:
`web.Conflict("no_changes", "the update changes nothing")`.

### A refusal about a member

A refusal of a valid request may concern one member of it — one
subscription of a list names a form that is not live. The refusal keeps
its own status and code, and names the member in `errors[]`, with the code
of the rule when there are several:

```go
return nil, web.Conflict("form_unknown", "a subscription names a form that is not live",
	web.FieldError(fmt.Sprintf("body.subscriptions[%d].formId", i), "the form is not live", id).WithCode("form_not_live"))
```

```json
{
  "status": 409,
  "detail": "a subscription names a form that is not live",
  "errors": [{"message": "the form is not live", "location": "body.subscriptions[2].formId", "value": "…", "code": "form_not_live"}],
  "errorCode": "form_unknown"
}
```

`errors[]` may come with any status below 500, always with the same
shape; a client reads the location from it, never from `detail`. The
errors of package `problem` take field errors the same way
(`problem.Conflict(code, detail, problem.FieldError(…).WithCode(…))`).

### Declaring the codes of an operation

`web.ErrorCodes(status, codes…)` declares, where the operation is
registered, the problems it answers with at a status — once per status:

```go
huma.Get(api, "/{id}", m.handler.get, func(op *huma.Operation) {
	op.OperationID, op.Summary = "orders-get", "Get one by ID"
}, web.ErrorCodes(http.StatusNotFound, "order_not_found"))

huma.Post(api, "/{id}/pay", m.handler.pay, func(op *huma.Operation) {
	op.OperationID, op.Summary = "orders-pay", "Pay"
},
	web.ErrorCodes(http.StatusNotFound, "order_not_found"),
	web.ErrorCodes(http.StatusConflict, "order_already_paid", "order_cancelled"),
)
```

The OpenAPI document then has a response per declared status whose body is
a `Problem` with `errorCode` restricted to the declared codes:

```yaml
"409":
  description: Conflict
  content:
    application/problem+json:
      schema:
        allOf:
          - $ref: "#/components/schemas/Problem"
          - type: object
            required: [errorCode]
            properties:
              errorCode:
                type: string
                enum: [order_already_paid, order_cancelled]
```

A client generated from the document gets a union of the codes per status
(`"order_already_paid" | "order_cancelled"`), so it can branch on every one
of them. What the framework itself answers is in the document of every
operation without being declared: 422 `invalid_argument` when the
operation has parameters or a body, 500 `internal_error`, and the
refusals of its access — 401 `unauthenticated`, 403 `forbidden` for a
role, 403 `cross_site_request` for an unsafe operation where a cookie
signs in (see below). The
response `default` stays — a `Problem` with any code — for what no
operation declares: a refusal of a middleware, a body over the limit.

Declare every code the operation can answer with. A generated module
declares them by its errors, `web.Errors(errNotFound,
errNoChanges)`: each error declares its status and code as
`web.ErrorCodes` does, and the codes of its field errors as
`web.FieldCodes` does, so that a code is written once, where its error is
declared. Without codes,
`web.ErrorCodes(http.StatusForbidden)` declares the code derived from the
status (`forbidden`). `web.ErrorCodes` panics, when the operation is
registered, on a status that is not 4xx or 5xx, on a code that is not
lower snake_case, and on 422 with a code other than `invalid_argument`.

`web.FieldCodes(status, codes…)` declares the codes of the field errors
(`errors[].code`) the operation answers with at a status, next to its
`ErrorCodes`:

```go
huma.Post(api, "", m.handler.create, func(op *huma.Operation) {
	op.OperationID, op.Summary = "forms-create", "Create"
},
	web.FieldCodes(http.StatusUnprocessableEntity, ruleDuplicateKey, ruleOptionsRequired),
	web.ErrorCodes(http.StatusConflict, codeFormUnknown),
	web.FieldCodes(http.StatusConflict, ruleFormNotLive),
)
```

The response of the status then restricts `errors[].code` to them —
`errors: {type: array, items: {properties: {code: {enum: […]}}}}` next to
the enum of `errorCode` — and a generated client gets a union of the rules
as it gets one of the codes. A status other than 422 needs its
`ErrorCodes` too; `web.FieldCodes` panics without them, on a status that
is not 4xx or 5xx, on no codes and on a code that is not lower
snake_case. With `web.Errors`, the codes of the rules are those of the
field errors of the errors it is given.

A rule about a member whose place is known only at run time — the key of
the third field of a body, `body.fields[2].key` — is still declared once,
with its code and a location that names the member in general; the
service returns it at the place it found with `problem.At(rule, location,
value)`:

```go
// internal/forms/service.go
var (
	errDuplicateKey = problem.Invalid(
		problem.FieldError("body.fields[].key", "duplicate key", nil).WithCode("duplicate_key"))
	errOptionsRequired = problem.Invalid(
		problem.FieldError("body.fields[].options", "a choice needs options", nil).WithCode("options_required"))
)

func checkFields(fields []Field) error {
	seen := map[string]bool{}
	for i, f := range fields {
		if seen[f.Key] {
			return problem.At(errDuplicateKey, fmt.Sprintf("body.fields[%d].key", i), f.Key)
		}
		seen[f.Key] = true
		if f.Type == "select" && len(f.Options) == 0 {
			return problem.At(errOptionsRequired, fmt.Sprintf("body.fields[%d].options", i), nil)
		}
	}
	return nil
}

// internal/forms/module.go
huma.Post(api, "", m.handler.create, func(op *huma.Operation) {
	op.OperationID, op.Summary = "forms-create", "Create"
}, web.Errors(errDuplicateKey, errOptionsRequired))
```

The answer is the declared rule at that place — 422 `invalid_argument`,
one field error with the code `duplicate_key`, the location
`body.fields[2].key` and the value found there —, and
`errors.Is(err, errDuplicateKey)` holds, so a test or a caller
compares with the rule as with any other. The rule may be declared with
`web.Invalid` or a refusal of another status (`problem.Conflict` with a
field error) alike; every field error of the rule moves to the place.
An error type of one's own that wraps the rule (`Unwrap`) is not the way:
where the rule is a `*web.Problem`, the server finds the rule in the
chain and answers its general location. `problem.At` does not unwrap to
the rule; it only answers `errors.Is` for it.

### Declaring who may call an operation

Next to its error codes, an operation declares its access:
`web.Public()`, `web.SignedIn()` or `web.Role("admin", …)` (any of the
roles). A plain route takes the same value before its handlers:

```go
huma.Post(api, "", m.handler.create, func(op *huma.Operation) {
	op.OperationID, op.Summary = "orders-create", "Create"
}, web.SignedIn(), web.ErrorCodes(http.StatusConflict, "order_exists"))

r.Fiber().Get("/orders", web.SignedIn(), m.handler.page)
```

The access is checked before the handler and before the input is
validated; a refusal is 401 `unauthenticated` or 403 `forbidden`, and the
operation's `security` in the OpenAPI document says which ways of signing
in it accepts. An operation that declares nothing requires a signed-in
user in an application with an authenticator, and is public in one
without. `web.Unauthorized` and `web.Forbidden` stay for refusals of the
application's own (`auth.RequireRole` in a service is answered the same
way as a declaration). See [Authentication and access](auth.md).

### Rate limits

A public endpoint — a form, a sign-up, a link in an e-mail, a webhook —
declares how often a client may call it, next to its access:

```go
huma.Post(api, "/subscribe", m.handler.subscribe, func(op *huma.Operation) {
	op.OperationID, op.Summary = "newsletter-subscribe", "Subscribe to the newsletter"
}, web.Public(), web.RateLimit(10, time.Minute, web.ByIP()))

r.Fiber().Post("/contact", web.Public(), web.RateLimit(5, time.Hour, web.ByIP()), m.handler.contact)
```

`web.RateLimit(n, per, key)` serves at most `n` requests per window of the
length `per` (a second or more) to each client, as the key tells clients
apart:

| Key | Counts the requests of |
|-----|------------------------|
| `web.ByIP()` | each client address — the peer, or behind a proxy the address it reports (see [Client address](#client-address)) |
| `web.ByUser()` | each signed-in user; a caller without an identity by its address |
| `web.ByHeader("X-Client-Id")` | each value of the header; a request without it by its address. A client chooses a header's value: count by one only where something else checks it |

- **Several limits** on one operation all hold — a burst and a day:
  `web.RateLimit(10, time.Second, web.ByIP()), web.RateLimit(1000,
  24*time.Hour, web.ByIP())`. A limit among the handlers of a `Group` of
  plain routes applies to each route of the group, counted per route.
- **The answer** to a request over a limit is 429 with errorCode
  `rate_limited` and `Retry-After`, the seconds until its window ends.
- **The algorithm is a fixed window.** Time is cut into windows of the
  length `per`, aligned on the Unix epoch (a limit per minute counts from
  `:00` to `:59`), and a request counts in the window it arrives in. The
  guarantee: **in each window, at most `n` requests of a client are
  served.** Across the edge of two windows a client may get up to `2n` in
  less than `per` — `n` at the end of one, `n` at the start of the next;
  choose `n` with that in mind. A refused request counts too, so a client
  that keeps sending stays refused until its window ends, and no longer.
- **Order.** The limit is checked before the access, the signature and the
  input: a request over it costs no verification of a signature, no
  decoding and no validation of its body. (The identity `ByUser` needs is
  established for every request before.)
- **Where it is counted.** In the cache store of the application (see
  [Cache](cache.md#counting)): with the Redis store, every instance shares
  the count — `n` is for the whole application; with the in-memory store,
  or without a cache store, each instance counts on its own and `n` is per
  instance. An application with a limit and no cache store says so once at
  start (`web.ratelimit.local`, warn).
- **When the store fails**, the API stays up: each instance counts in its
  own memory until the store works again — the limit holds per instance
  (fail open). The failure is logged and counted like any failure of the
  cache (`cache.unavailable`, `cache_errors_total{namespace="ratelimit"}`).
- **Where it shows.** In the OpenAPI document — the 429 response with its
  `Retry-After` header, and the extension `x-gosei-rate-limits`
  (`[{"limit": 10, "perSeconds": 60, "by": "ip"}]`) — and in the `LIMIT`
  column of `gosei routes` (`10/1m(ip)`).

In a test, move the clock of the server instead of sleeping:

```go
clock := cachetest.NewClock()
c := webtest.New(t, []gosei.Module{newsletter.New()}, web.WithClock(clock.Now))
for range 10 {
	c.Post("/v1/newsletter/subscribe", body).RequireStatus(http.StatusAccepted)
}
c.Post("/v1/newsletter/subscribe", body).RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
clock.Advance(time.Minute)
c.Post("/v1/newsletter/subscribe", body).RequireStatus(http.StatusAccepted)
```

Every request of such a test comes from one address, the test's. To count
clients by address as a deployment behind a proxy does
([Client address](#client-address)), run the server with
`webtest.NewBehindProxy`: it is configured with `WEB__TRUST_PROXY` and the
loopback network in `WEB__TRUSTED_PROXIES`, so the test is the proxy, and
the address it writes as the rightmost entry of `X-Forwarded-For` is the
client's:

```go
c := webtest.NewBehindProxy(t, []gosei.Module{newsletter.New()}, web.WithClock(clock.Now))
visitor := c.With("X-Forwarded-For", "203.0.113.7")
// … 10 subscriptions, then:
visitor.Post("/v1/newsletter/subscribe", body).RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
// A forged entry on the left changes nothing; another address is another client.
c.With("X-Forwarded-For", "198.51.100.1, 203.0.113.7").Post("/v1/newsletter/subscribe", body).
	RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
c.With("X-Forwarded-For", "203.0.113.8").Post("/v1/newsletter/subscribe", body).RequireStatus(http.StatusAccepted)
```

### Idempotency-Key

A client that sends a `POST` and does not get the answer — a timeout, a
broken connection, a crash of the instance — does not know whether it was
applied. With an `Idempotency-Key` it sends it again: an operation declared
`web.Idempotent` applies a request with a key once, and answers a repeat
with the first answer.

```go
import "github.com/ifzenelse-team/gosei/data/idemstore"

// main.go: the answers are kept in PostgreSQL
app.Use(db, idemstore.New(db))
```

```go
// module.go
huma.Post(api, "", m.handler.create, func(op *huma.Operation) {
	op.OperationID, op.Summary = "orders-create", "Place an order"
	op.DefaultStatus = http.StatusCreated
}, web.SignedIn(), web.Idempotent(24*time.Hour))
```

```http
POST /v1/orders
Idempotency-Key: 7c1f0e7e-5d2a-4a59-9b0e-2f3f6d1c9a40

201 Created                       ← applied
201 Created                       ← the same request again: not applied, the first answer
Idempotency-Replayed: true
```

| Request | Answer |
|---|---|
| no `Idempotency-Key` | the operation runs, as any other |
| a new key | the operation runs; a 2xx answer is kept for the TTL |
| the key again, the same request (method, path, query, body) | the kept answer, with `Idempotency-Replayed: true`; the handler does not run |
| the key again, another request | 422 `idempotency_key_reused` |
| the key again while the first has not ended | 409 `idempotency_key_in_use`: repeat it later |
| the key again after an answer that is not a 2xx | the operation runs again: nothing was kept — unless the handler had committed something in the database; then its answer is kept like a 2xx |
| the key again, after a crash between the commit of the effect and the record of its answer | 409 `idempotency_answer_lost`: it was applied; read what it made |

- **A key is the caller's.** It is kept per signed-in user (per client
  address for an anonymous caller) and per operation: no caller ever gets
  the answer kept for another.
- **The effect is applied once.** `idemstore` holds no transaction and no
  connection while the handler runs, so a handler may wait for another
  service: a service that hangs costs waiting requests, not the pool of
  connections. It claims the key before the handler; what the handler
  commits marks the claim as applied *in the handler's own transaction*
  (`db.Tx`, `orm.Tx`, or the single statement run through `db.Conn` or
  `orm.Conn`); and it records the answer right after the handler. What a
  repeat finds:

  | The first request | A repeat |
  |---|---|
  | crashed before its effect committed | runs the operation, as soon as the claim is free: a minute after the crash (409 `idempotency_key_in_use` until then) |
  | committed, and its answer was recorded | gets the answer |
  | committed, and crashed before its answer was recorded — the milliseconds between the two | is refused, 409 `idempotency_answer_lost`; never applied again |
  | is still running | is refused, 409 `idempotency_key_in_use`; the claim is renewed for as long as the handler runs |
  | was frozen for longer than its claim, and wakes up after a repeat took over | the late one cannot commit: its transaction fails, 500 |

- **Write the effect in one `db.Tx`**, after the calls to other services.
  The guarantee is about commits: of a handler that commits twice, a crash
  in between leaves the first half, and a repeat is told
  `idempotency_answer_lost`. A handler that commits and then answers with an
  error has its error kept, since running it again would commit again:
  refuse first, or inside the transaction, which rolls back. Not covered
  are writes past the context: `db.Pool()`, and GORM's `Raw("INSERT …")`
  outside `orm.Tx`.
- **What it costs**: with a key, three short statements more (the claim,
  the answer, the removal of old ones), one more in each transaction, and a
  transaction around each single statement. A request without a key costs
  nothing.
- Without `idemstore` each instance keeps the answers in its memory, after
  the effect — the start says so (`web.idempotency.local`); right for
  tests and an application without a database.
- **The key of the effect goes on.** A handler that asks another service
  for an effect makes the key of that request from `web.IdempotencyKey(ctx)`
  and the caller, so that a repeat after a crash, which runs the handler
  again, asks for the same effect. The other service refuses that key with
  another body (422 `idempotency_key_reused`): everything the body is made
  of must be the same on a repeat too, such as an ID you generate.

  ```go
  key := "orders:" + customer + ":" + web.IdempotencyKey(ctx) // "" without a key: use the ID of the order
  req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/v1/authorizations", authorizeRequest{…})
  …
  req.Header.Set(httpclient.HeaderIdempotencyKey, key)
  ```

It is checked after the rate limits and the access, before the input is
read; the header and the refusals are in the OpenAPI document. A streamed
answer is not kept: do not declare it on a streaming operation. The HTTP
client of gosei retries a request with an `Idempotency-Key` whatever its
method ([Calling other services](httpclient.md)).

### Signed requests: webhooks

A request from another system that proves a shared secret — the webhook of
a payment or mail provider, a call of a partner — is declared
`web.Signed(verifier)`. It is the access of the operation, like
`web.Public()`: no user is needed, `gosei routes` lists it as `signed`, and
the signature is checked before anything else of the request is read —
before its body is decoded and validated, so an unsigned request gets 401
`invalid_signature`, never a 422 telling it what the body should be.

The scheme of gosei is `web.HMAC`. The sender puts the time of signing and
an HMAC-SHA256 of the time and the body under the secret into one header:

```
Webhook-Signature: t=1767225600,v1=5257a869e7ecebeda32affa62cdca3fa51cad7e77a0e56ff536d0ce8e108d8bd
```

`t` is Unix seconds, `v1` the hex of `HMAC-SHA256(secret, t + "." + body)`;
`web.HMAC.Sign(at, body)` computes the header, for a sender written in Go
and for tests. A request is accepted when `t` is within `Tolerance` (5
minutes by default) of the time of the server and a `v1` matches under
`Secret` or one of `PreviousSecrets`, compared in constant time. Several
`v1` are accepted, so a sender rotating its secret signs with both.
`Header` names another header (`X-Billing-Signature`). The server refuses
to start while a signed operation has no secret (or one shorter than 16
characters): a missing setting never opens a webhook; the commands of the
binary run without it.

A replay of a captured request is refused once its time is outside the
tolerance; **within it, the same request is accepted again** — and a
provider retries on its own. Take each event once by its ID: a unique key
on the provider's event ID in the table the handler writes.

A webhook end to end — the module `billing` takes the events of a payment
provider, stores each once and processes it in a job:

```go
// internal/billing/api.go
type Config struct {
	WebhookSecret string `required:"true" secret:"true" doc:"secret shared with the payment provider: it signs every request of the webhook (HMAC-SHA256); at least 16 characters"`
}

// internal/billing/dto.go
type Event struct {
	ID   string `json:"id" minLength:"1" doc:"The ID of the event at the provider"`
	Type string `json:"type" enum:"payment.succeeded,payment.failed"`
}

type WebhookInput struct {
	Body    Event  // decoded and validated after the signature was checked
	RawBody []byte // the same bytes as they came, for an audit or a second check
}

type WebhookOutput struct {
	Status int
}

// internal/billing/handler.go
func (h *handler) webhook(ctx context.Context, in *WebhookInput) (*WebhookOutput, error) {
	// Stored with its job in one transaction; ON CONFLICT (provider_id) DO
	// NOTHING takes a retry or a replay once.
	if err := h.service.take(ctx, in.Body.ID, in.Body.Type, in.RawBody); err != nil {
		return nil, err
	}
	return &WebhookOutput{Status: http.StatusAccepted}, nil
}

// internal/billing/module.go
func (m *Module) Routes(r *web.Router) {
	api := r.Group("/v1/billing")
	huma.Post(api, "/webhook", m.handler.webhook, func(op *huma.Operation) {
		op.OperationID, op.Summary = "billing-webhook", "Take an event of the payment provider (signed)"
		op.DefaultStatus = http.StatusAccepted
	}, web.Signed(web.HMAC{Secret: m.cfg.WebhookSecret}), web.RateLimit(600, time.Minute, web.ByIP()))
}
```

and its test:

```go
hook := web.HMAC{Secret: "a secret of the tests, 16+"}
c := webtest.New(t, []gosei.Module{billing.New(billing.Config{WebhookSecret: hook.Secret}, db)})
event := map[string]string{"id": "evt_1", "type": "payment.succeeded"}
c.SignedWith(hook).Post("/v1/billing/webhook", event).RequireStatus(http.StatusAccepted)
c.Post("/v1/billing/webhook", event).RequireProblem(http.StatusUnauthorized, web.CodeInvalidSignature)
```

`c.SignedWith(h)` signs every request of the client at the time it is sent;
a test of a late signature sends its own header:
`c.With(web.DefaultSignatureHeader, hook.Sign(time.Now().Add(-time.Hour), body))`.

**The scheme of a provider** is a `web.VerifierFunc`: it gets the method,
the URI, the headers, the raw body and the time of the server
(`web.SignedRequest`) and returns nil or what is wrong (logged as
`web.signature.refused`, never sent to the client). GitHub's, for one:

```go
web.Signed(web.VerifierFunc(func(r *web.SignedRequest) error {
	mac := hmac.New(sha256.New, []byte(m.cfg.WebhookSecret))
	mac.Write(r.Body())
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(r.Header("X-Hub-Signature-256")), []byte(want)) {
		return errors.New("the signature does not match")
	}
	return nil
}))
```

Compare with `hmac.Equal`, never with `==`, and check a time window when
the scheme has one. The OpenAPI document gives a signed operation the 401
`invalid_signature` and the extension `x-gosei-signature` (the scheme of an
`HMAC`; a `VerifierFunc` is "a scheme of the application").

**The raw body.** `RawBody []byte` next to `Body` holds the bytes Huma
decoded `Body` from — what a signature is computed over (a
`Content-Encoding` decoded). Never tag `RawBody` with a JSON content type
(`contentType:"application/json"`): Huma would validate every JSON body
against the schema of `RawBody`, a binary string, and answer 422 to every
request; the server refuses such an operation at start. `RawBody` alone,
untagged, takes any body.

Signed tokens of the application itself — the link to unsubscribe in an
e-mail, a confirmation — are another tool: [Signed tokens](sign.md).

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
	items, total, err := m.service.list(ctx, in.Limit(), in.Offset())
	…
	return &listOutput{Body: web.NewPage(out, total, in.PageQuery)}, nil
}
```

`page` starts at 1; `pageSize` defaults to 20 and is capped at 100 (a larger
value is a validation error). The response is
`{"items": […], "total": 57, "page": 1, "pageSize": 20}`; `items` is `[]`,
never `null` — also for a `web.Page` built without `NewPage` — and the
schema of the page in the OpenAPI document says so: every member is
required and `items` is an array, so a generated TypeScript type has
`items: T[]`. `Pages()`, `Prev()` and `Next()` of a `web.Page` are for the
pager of a page that shows it (0 where there is none).

Filters and the orders a list offers are parameters of its input, and their
tags are their rules: `enum` on the order is the list of the orders a
client may ask for, so no other value reaches the handler. How a list turns
them into SQL — named arguments, a map from the key of an order to its
`ORDER BY`, the index each order needs — is in
[Server-rendered pages](pages.md#a-list), which shows the page and the
operation of one list.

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
already starts with the package name as a word is kept as it is: the
package name capitalised (or all upper-case, like an acronym), followed by
an upper-case letter or nothing — `OrdersListResponse` and `APIKey` in
packages `orders` and `api` stay, while `OrderSummaryResponse`, which
starts with "Orders" only letter by letter, becomes
`OrdersOrderSummaryResponse`.

A `uuid.UUID` (of `github.com/google/uuid`) is a string of format `uuid` in
the document — a member, an item of a list, a path or query parameter. A
malformed one is invalid input at its own location (`body.targetId`,
`body.related[1]`, `path.id`), checked before the body is decoded. A
`*uuid.UUID` member is nullable only with `nullable:"true"`, like any other
member.

The error body is always in the document: the schema `Problem`, referenced
by the reusable response `#/components/responses/Problem` — also when no
operation is registered yet, because every error of the server is a
`Problem`. A client generated from the document gets its error type from it
(a JavaScript frontend does, see [Frontend](frontend.md#talking-to-the-backend)).
The probes and `/metrics` are plain routes and are not in the document.

Huma names an operation after its method and path (`get-v1-orders-by-id`)
unless it is given an ID. The resources `gosei gen module --resource` writes give theirs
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

1. **Request id.** `X-Request-Id` from the client is kept when it is 1–128
   characters of ASCII letters, digits, `-` and `_` (`saga-1`); otherwise
   one is generated, and the first replacement of each instance is logged
   (`http.request_id.replaced`, with the reason, never the value the client
   sent — what a log record never carries). The ID in use is in the
   response header, in the context (so in every log record) and in error
   bodies. The trace ID of a valid W3C `traceparent` goes into the
   context as well (`trace_id`); without one the request has no trace ID.
   A call to another service through [the client](httpclient.md) forwards
   both.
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
   that matched no route. The calls to other services have metrics of their
   own ([below](#probes-and-metrics)).
4. **Recovery.** A panic becomes a logged 500 — counted in the metrics and
   recorded in the access log as one.
5. **Your middleware** from `web.WithMiddleware`.

## Probes and metrics

| Path | Purpose |
|------|---------|
| `/healthz` | liveness: 200 while the process serves |
| `/readyz` | readiness: 200 when every module implementing `gosei.HealthChecker` is healthy; 503 with per-module details otherwise, and 503 `{"status":"down","reason":"shutting down"}` from the moment the application is asked to stop |
| `/metrics` | Prometheus metrics, including Go runtime and process collectors; the calls to other services ([HTTP client](httpclient.md#what-every-call-gets)): `http_client_requests_total{client,outcome}`, `http_client_request_duration_seconds{client}`, `http_client_retries_total{client}`; the caches ([Cache](cache.md)), the outbox ([Events](events.md#metrics)) and the queue of jobs ([Jobs](jobs.md#metrics)) of the application |

They are registered ahead of application middleware — the orchestrator and
the scraper come without credentials, so none of the three asks for any:
keep them, `/metrics` above all, from the internet at the proxy
([Deployment](deployment.md#probes)) — and are left out of the access log
and of the HTTP metrics. What is ahead of the middleware is the routes:
`GET` and `HEAD`. Another method on those paths (`POST /healthz`) matches no
route and goes through `web.WithMiddleware` like any other request, to the
`405`; the access log and the metrics leave it out all the same, as they go
by the path. `server.Registerer()` is the registry, for modules
to add their own collectors.

The binary asks its own server with the `health` command — what the
`HEALTHCHECK` of an image without a shell or `curl` runs:

```sh
shop health            # GET /healthz of the server this configuration describes; fails unless 200
shop health --ready    # GET /readyz
```

It runs in another process next to the server, with the same
configuration: it asks `127.0.0.1` when `WEB__HOST` is every address, on
`WEB__PORT`, and fails within `--timeout` (3s).

### Shutdown

Asked to stop — SIGTERM, Ctrl-C — the server

1. **drains** for `WEB__DRAIN_DELAY`: `/readyz` answers 503 at once, while
   every request, new ones included, is still served, each response with
   `Connection: close` so that a client keeping its connection alive opens
   the next one elsewhere. That is the time a load balancer or Kubernetes
   needs to see the instance leave and stop sending it requests;
2. **stops accepting** connections and waits for the requests in flight
   for what is left of `APP__SHUTDOWN_TIMEOUT`;
3. returns, and the application stops the modules registered before it —
   which is why the server is registered last.

The drain delay is taken from the shutdown timeout and must be shorter: the
server refuses to start otherwise. It is `0s` by default — locally nothing
routes by readiness; behind a load balancer set it to a few seconds, such
as `5s` ([Deployment](deployment.md#shutdown)).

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
a page while programs keep getting the problem. An engine that implements
`web.RequestViews` (the view package's does) renders with the request, so
that its templates know who asks. The engine and everything around it —
templates owned by modules, the layout, forms, lists, htmx fragments,
static files — are in [Server-rendered pages](pages.md).

### The input of an operation on a page

A page and an operation that do the same take the same input, so that its
rules are written once. `web.Bind` reads a request into the input of an
operation the way the operation reads it, and validates it the same way:

```go
var in createInput // {Body: CreateOrderRequest}, the input of huma.Post
if err := web.Bind(c, &in); err != nil {
	return err // *web.Problem: 422 invalid_argument, errors[] at body.name, as the API answers
}
```

It reads the path parameters (`path:"id"`), the query (`query:"…"`, also
through an embedded `web.PageQuery`, with the defaults of the tags) and the
`Body` from a form — urlencoded or multipart — or from JSON. A form is read
by the JSON names of the members of the body, each value turned into what
its schema says; the table is in
[Server-rendered pages](pages.md#what-a-form-binds-to). The refusal is the
API's: the same status, code, locations and messages. Unlike an operation,
it does not refuse a query parameter the input does not declare (a page
takes any) and does not read headers and cookies. The types it reads only
for pages are not put into the OpenAPI document. `view.Submit` is the whole
of a form built on it. An input with a `RawBody huma.MultipartFormFiles[T]`
— an [upload](#uploads) — is read the same way, files included: one handler
serves the page and the operation, with the same parts, media types and
errors at `body.<part>` (on a page, `.Form.Errors "file"`). The limit of a
page is `WEB__BODY_LIMIT`: `op.MaxBodyBytes` is the operation's own.

### What a page may show

`web.Allowed(c, method, path)` reports whether the identity of the request
may call the route or operation that answers there — what its declared
access (`web.Public`, `SignedIn`, `Role`, the default) says of this
identity, without calling it:

```go
if web.Allowed(c, http.MethodPost, "/issues/"+id+"/restore") { … } // the button is shown
```

A path no route answers and a route declared `Signed` are not allowed; the
documentation, when it is served, is. The templates of the view package ask
it with `can`, and their navigation lists only the links it allows. It
decides nothing: the route checks its access when it is called.

## Uploads

A file comes in a `multipart/form-data` body, as a browser sends a form
with a file. The operation declares the parts in a struct and takes it as
`RawBody huma.MultipartFormFiles[T]`:

```go
// internal/imports/dto.go
type ImportForm struct {
	File   huma.FormFile `form:"file" contentType:"text/csv" required:"true" doc:"The CSV file of the subscribers"`
	ListID string        `form:"listId" required:"false" doc:"The list to import into"`
}

type ImportInput struct {
	RawBody huma.MultipartFormFiles[ImportForm]
}
```

```go
// module.go
huma.Post(api, "", m.handler.importAddresses, func(op *huma.Operation) {
	op.OperationID, op.Summary = "imports-create", "Import a CSV file"
	op.MaxBodyBytes = 8 << 20 // at most WEB__BODY_LIMIT
}, web.SignedIn(), web.FieldCodes(http.StatusUnprocessableEntity, ruleNotAnEmail))
```

The handler reads the file as an `io.Reader` — `huma.FormFile` embeds a
`multipart.File` — with its `Filename`, `ContentType` and `Size`:

```go
func (h *handler) importAddresses(ctx context.Context, in *ImportInput) (*ImportOutput, error) {
	form := in.RawBody.Data()
	rows := csv.NewReader(form.File)
	…
	// a rule the file breaks is invalid input at the part:
	return nil, web.Invalid(web.FieldError("body.file", fmt.Sprintf("line %d is not an e-mail address", line), nil).WithCode(ruleNotAnEmail))
}
```

- **Parts.** A `huma.FormFile` is one file, `[]huma.FormFile` several in
  one part; `contentType` lists the media types accepted
  (`"text/csv,text/plain"`, `"image/*"`), any by default. A value part is a
  string or a number with a `form` tag; every part is required unless it
  says `required:"false"`.
- **The media type is what the client says it is.** A file declared as a
  type that is not in the list is refused; one *declared* `image/png` may
  still hold anything. Where it matters, look at the content in the handler
  — `http.DetectContentType` of the first 512 bytes, or better the decoder
  of the format —, and never serve a file of a user under the origin of the
  site other than with `web.Attachment`
  ([Streaming responses](#streaming-responses)).
- **Limits.** The whole body is read before the handler runs and must fit
  `WEB__BODY_LIMIT` (4 MiB by default): raise it for larger files.
  `op.MaxBodyBytes` lowers the limit for one operation, never raises it. A
  body over the limit is 413 `payload_too_large`. Over `WEB__BODY_LIMIT`
  the server refuses the body before any handler sees it — the page of a
  form cannot show itself again —, so a person gets the error page, whose
  detail says the limit ("at most 4 MiB"); a page that takes large files
  says the limit beside its field (`accept`, and a line of text).
- **Errors** are field errors at `body.<part>`, 422 `invalid_argument`,
  like every invalid input: a missing file or value, a file of a media
  type not accepted, two files where one is expected — and the rules of
  the application, reported with `web.Invalid` at the same location.
- **The document** describes the body as `multipart/form-data` with the
  file as `type: string, format: binary` and its accepted media types in
  `encoding`.

A test sends the form with `webtest`'s `Upload`:

```go
c.Upload("/v1/imports", map[string]string{"listId": id},
	webtest.File{Field: "file", Name: "people.csv", ContentType: "text/csv", Content: []byte("a@example.com\n")}).
	RequireStatus(http.StatusOK)
```

## Streaming responses

A response that is large, or long — an export of every row, a download of
a stored file, a stream of events — is written while it is sent, not built
in memory first. On a plain route, the handler sets the body with
`c.SendStreamWriter` (a function writing to a `*bufio.Writer`) or
`c.SendStream` (an `io.Reader`) and returns; the server runs the writer or
reads the reader *after* the handler has returned, while it sends the
response:

```go
// internal/issues/pages.go
import (
	"bufio"
	"encoding/csv"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/web"
)

func (p *Pages) Export(c fiber.Ctx) error {
	// The writer runs after the handler has returned, when c is no longer
	// valid: take what it needs from c before — here the context, with the
	// request ID and the identity of the caller.
	ctx := c.Context()
	web.Attachment(c, "issues.csv")
	return c.SendStreamWriter(func(w *bufio.Writer) {
		out := csv.NewWriter(w)
		err := p.service.EachIssue(ctx, func(i Issue) error {
			if err := out.Write([]string{i.ID.String(), i.Title}); err != nil {
				return err
			}
			out.Flush()
			return out.Error() // the client went away: stop reading rows
		})
		if err != nil {
			p.log.WarnContext(ctx, "issues.export.failed", "err", err)
		}
	})
}
```

- **Rows as they come.** Read the rows with a cursor — pgx's `Query`
  and `rows.Next()`, or GORM's `Rows()` —, not into a slice: the memory of
  the instance stays flat whatever the size of the export.
- **The status and headers are sent first.** Once the first bytes are
  out, an error cannot become a problem response any more: check what can
  fail (access, input, that the thing exists) before `SendStreamWriter`,
  and log what fails later. A write that fails — the client went away —
  returns an error to the writer: stop there.
- **The write timeout** (`WEB__WRITE_TIMEOUT`, 30 s) bounds how long one
  write of the stream may stall, not the whole response: a download that
  keeps sending runs as long as it needs.
- **The log and the metrics** follow the stream: the record
  `http.request.completed` is written when the stream ends, with the whole
  duration, the bytes sent, `streamed=true` and, when the stream was cut
  short, `stream_error`; the request is in `http_requests_in_flight` until
  then. A stream set on fasthttp's response directly
  (`c.Response().SetBodyStream`) is not followed: it is logged when the
  handler returns, with `bytes=-1`, and must be sent within the write
  timeout — use the methods of `c`.

**Downloads.** `web.Attachment(c, name)` makes the response a download:
`Content-Disposition: attachment` with the name reduced to its base and
encoded, the `Content-Type` of its extension (set another after it when the
application knows better), and the two headers that keep a browser from
running what it downloads — `X-Content-Type-Options: nosniff` and
`Content-Security-Policy: sandbox`. A file the users uploaded is always
sent so: an HTML file shown inline would run in the origin of the site.

```go
web.Attachment(c, a.Filename)
c.Set(fiber.HeaderContentType, a.ContentType)
return c.SendStream(bytes.NewReader(a.Data), len(a.Data)) // or an io.Reader of a store, with its size or -1
```

**Server-sent events.** An operation sends a stream of events with Huma's
`sse` package; each event goes out when it is sent, and the access log
records the stream when it ends:

```go
// internal/notifications/module.go
import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"

	"github.com/ifzenelse-team/gosei/web"
)

func (m *Module) Routes(r *web.Router) {
	op := huma.Operation{
		OperationID: "notifications-stream", Method: http.MethodGet, Path: "/stream",
		Summary: "The notifications of the user, as they come",
	}
	web.SignedIn()(&op) // sse.Register takes no options: declare the access on the operation
	sse.Register(r.Group("/v1/notifications"), op, map[string]any{"notification": Notification{}},
		func(ctx context.Context, _ *struct{}, send sse.Sender) {
			for n := range m.service.follow(ctx) { // ends when the client goes away
				if send.Data(n) != nil {
					return
				}
			}
		})
}
```

The connection stays open for as long as the stream does; behind a proxy,
turn its buffering off for the path (`X-Accel-Buffering: no` for nginx)
and let its read timeout exceed the time between two events. A page that
only needs a counter every few seconds is simpler with htmx polling
(`hx-trigger="every 10s"`), which needs nothing of the server.

## Path parameters

An operation receives its path parameters percent-decoded:
`GET /v1/files/by-name/a%20b` gives the handler `"a b"`, and `%2F` gives
`/`. Routes are matched on the path as it was sent, before anything is
decoded, so an encoded slash stays inside its segment:
`/by-slug/a%2Fb/notes` is the route `/by-slug/{slug}/notes` with `slug`
`"a/b"`, never another route. A segment that is not valid
percent-encoding (`%zz`) is answered with 400 `bad_request` before the
handler runs.

Paths match case-insensitively and with or without a trailing slash —
`/V1/Orders/7/` is `/v1/orders/{id}` — and a value keeps its case.

A plain route of `r.Fiber()` is Fiber's: `c.Params("name")` is the
segment as it was sent; decode it with `url.PathUnescape` when it may hold
an escape.

## Values of a request

A string taken from a request — a path or query parameter, a header, a form
value — can be kept after the handler returns: stored, or passed to a
goroutine. Fiber by default hands out strings that point into a buffer it
reuses for the next request; gosei turns that off (`Immutable`).

## What an event handler needs of the request

A handler of an event gets the request, trace and user IDs of the request
that published it, and nothing else of the request. When a subscriber
needs more — a header the browser sends for analytics — the operation
declares it as a `header` field of its input, so it is validated and in
the OpenAPI document, the handler passes it to the service, and the
service carries it in the event:

```go
type createInput struct {
	ClientID string `header:"X-Analytics-Client-Id" maxLength:"256" doc:"The analytics client ID of the browser. Optional."`
	Body     CreateRequest
}
```

Only what the subscribers need, and never a secret: no `Authorization`,
cookie or token goes into an event. [Events](events.md#what-a-handler-needs-of-the-request)
has the whole recipe.

## Client address

The client address is what the access log records, what `web.ClientIP(ctx)`
returns, and what the limits of sign-in and the rate limits by IP count.

- **`WEB__TRUST_PROXY=false`** (the default): the address of the
  connection. Forwarding headers are ignored.
- **`WEB__TRUST_PROXY=true`**: the address the proxy in front reports.
  `X-Forwarded-For` is read **from the right**: every proxy appends the
  address it received the request from, so the entries on the left are
  whatever the client sent. With one proxy, the client is the rightmost
  entry. `X-Real-Ip` is read only when there is no `X-Forwarded-For`.
  Without `WEB__TRUSTED_PROXIES`, any peer is trusted: enable it only when
  the application is reachable solely through a proxy you control.
- **`WEB__TRUSTED_PROXIES=10.0.0.0/8,…`**, with `WEB__TRUST_PROXY=true`:
  the headers are read only from a peer in those networks, and the client
  is the rightmost address of `X-Forwarded-For` that is not in them — the
  setting for several proxies in a row (a CDN, then a load balancer) or an
  application that can also be reached around its proxy.

An entry that is not an address is never taken (the walk stops there), so
a client cannot put anything but its own address into the log or a limit.
