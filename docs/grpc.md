# gRPC

An application serves its modules over gRPC next to its HTTP API, and calls
the gRPC services of other applications, through the module
`github.com/ifzenelse-team/gosei/rpc` (package `rpc`). It is a Go module of
its own: an application without gRPC carries none of its dependencies
(`google.golang.org/grpc`, `google.golang.org/protobuf`).

The package is named `rpc`, not `grpc`, so that it does not shadow
`google.golang.org/grpc` in a file that needs both — a streaming handler,
whose signature names `grpc.ServerStreamingServer`:

```go
import (
	"google.golang.org/grpc"

	"github.com/ifzenelse-team/gosei/rpc"
)
```

## When gRPC, when HTTP

- **HTTP** is the API of the application for browsers, frontends, partners
  and anything that is not written against generated code: it is
  documented by OpenAPI, typed by `schema.d.ts`, readable with `curl`.
- **gRPC** is for calls between services: a typed contract in a `.proto`
  file, generated clients in any language, deadlines that travel with the
  call, streaming.

One module may offer both. Both call the same service and return the same
errors; neither holds logic of its own.

Modules of one application never call each other over gRPC: they use each
other's contract in Go ([Modules and their boundaries](modules.md)).

## Setting it up

New projects have no gRPC unless asked — an application and a microservice
alike; the wizard asks both:

```sh
gosei new shop --db pgx --grpc     # or answer "yes" to the gRPC step of the wizard
gosei add grpc                     # in an existing project
```

Either writes:

```go
// config.go
type Config struct {
	App  gosei.Config
	Web  web.Config
	GRPC rpc.Config // GRPC__HOST, GRPC__PORT, …
}
```

```go
// main.go
app.Use(
	orders.New(db),
	// gosei:modules — `gosei gen module` adds new modules above this line
)

// The gRPC server serves the services of the modules (their Services
// method) on its own port, next to the HTTP API.
app.Use(rpc.New(cfg.GRPC))

// The server goes last: on shutdown it stops accepting requests before
// the modules it serves are stopped.
app.Use(web.New(cfg.Web, web.WithVersion("0.1.0")))
```

```sh
# .env.example
GRPC__HOST=127.0.0.1
GRPC__PORT=9090
GRPC__REFLECTION=true
```

and `buf.yaml` and `buf.gen.yaml` at the root of the project (see
[Contracts and generated code](#contracts-and-generated-code)).

`gosei add grpc` does not rewrite the existing modules; a module gets a gRPC
service with `gosei gen module <name> --resource --grpc`, or by hand as below.

The gRPC server listens on a port of its own. HTTP and gRPC on one port is
not supported: that takes an HTTP/2 server that hands gRPC streams and plain
requests to different handlers, and the HTTP server of gosei (Fiber, on
fasthttp) speaks HTTP/1.1 only — there is no cleartext HTTP/2 (h2c) to
share. Two ports are also what a mesh or a load balancer expects.

### Configuration

| Variable (section `GRPC`) | Default | |
|---|---|---|
| `GRPC__HOST` | `0.0.0.0` | address to listen on |
| `GRPC__PORT` | `9090` | port; `0` picks a free one |
| `GRPC__MAX_RECV_MSG_SIZE` | `4194304` | largest message received, in bytes; a larger one is refused with `RESOURCE_EXHAUSTED` |
| `GRPC__MAX_SEND_MSG_SIZE` | `4194304` | largest message sent, in bytes |
| `GRPC__KEEPALIVE_MIN_TIME` | `1m` | shortest interval between the keep-alive pings of a client; a client pinging more often is disconnected |
| `GRPC__KEEPALIVE_TIME` | `2h` | idle time after which the server pings a client |
| `GRPC__KEEPALIVE_TIMEOUT` | `20s` | time the server waits for the answer to its ping |
| `GRPC__SLOW_THRESHOLD` | `2s` | calls slower than this get `slow=true` in the access log |
| `GRPC__HEALTH_TIMEOUT` | `2s` | time allowed for the checks of one health check |
| `GRPC__REFLECTION` | `false` | serve server reflection (see [Health and reflection](#health-and-reflection)) |

The zero value of `rpc.Config` listens on a free port with the limits of
grpc-go, which is what a test wants. The server has no TLS, like the HTTP
server: TLS is terminated in front of it (a proxy, an ingress, a mesh).

## A module that serves gRPC

`gosei gen module orders --resource --grpc` generates the whole of it; this is what it
writes. A module serves gRPC by implementing `rpc.ServiceProvider`. The
server finds such modules among those of the application and hands each a
registrar — a `grpc.ServiceRegistrar` — to register the generated services
on:

```go
// internal/orders/grpc.go
package orders

import (
	"github.com/ifzenelse-team/gosei/rpc"

	"example.com/shop/internal/orders/internal/core"
	ordersv1 "example.com/shop/proto/orders/v1"
)

// Services implements rpc.ServiceProvider.
func (m *Module) Services(r *rpc.Registrar) {
	ordersv1.RegisterOrderServiceServer(r, core.NewGRPCHandler(m.handler))
}
```

The handler sits in the closed part next to `handler.go`, and is to gRPC
what `handler.go` is to HTTP: it translates and calls the **same service**.
It is the one place that maps between the messages of the contract and the
domain model:

```go
// internal/orders/internal/core/grpc.go
type GRPCHandler struct {
	ordersv1.UnimplementedOrderServiceServer

	service *Service
}

func NewGRPCHandler(h *Handler) *GRPCHandler {
	return &GRPCHandler{service: h.service}
}

func (g *GRPCHandler) Get(ctx context.Context, in *ordersv1.GetRequest) (*ordersv1.GetResponse, error) {
	id, err := parseID(in.GetId()) // web.Invalid at "id" when it is not a UUID
	if err != nil {
		return nil, err
	}
	item, err := g.service.Get(ctx, id)
	if err != nil {
		return nil, err // the errors of the service carry their answer: ErrNotFound is NOT_FOUND
	}
	return &ordersv1.GetResponse{Item: toMessage(item)}, nil
}

// Update: a field the request does not set is left as it is.
func (g *GRPCHandler) Update(ctx context.Context, in *ordersv1.UpdateRequest) (*ordersv1.UpdateResponse, error) {
	id, err := parseID(in.GetId())
	if err != nil {
		return nil, err
	}
	var changes Changes
	if in.Name != nil {
		if err := checkName(in.GetName()); err != nil {
			return nil, err
		}
		changes.Name = in.Name
	}
	item, err := g.service.Update(ctx, id, changes) // ErrNoChanges: no_changes
	if err != nil {
		return nil, err
	}
	return &ordersv1.UpdateResponse{Item: toMessage(item)}, nil
}

func toMessage(item *Order) *ordersv1.Order {
	return &ordersv1.Order{
		Id:         item.ID.String(),
		Name:       item.Name,
		CreateTime: timestamppb.New(item.CreatedAt),
		UpdateTime: timestamppb.New(item.UpdatedAt),
	}
}
```

A message has no struct tags, so what the tags of `dto.go` check for HTTP
(`minLength`, the format of a UUID, …) the handler checks itself, with the
same rules and the same answer, `web.Invalid`, naming the field of the
message: an ID that is not a UUID is `INVALID_ARGUMENT` with a field
violation at `id`, as over HTTP it is 422 at `path.id`.

Without the generator, the same three steps: a `.proto` in
`proto/<module>/v1/`, `gosei gen proto`, and a `Services` method.

### Contracts and generated code

The contracts live in `proto/` at the root of the project, one directory per
module and major version, and their generated code next to them:

```
buf.yaml                          the module of contracts: proto/, lint and breaking rules
buf.gen.yaml                      the generation: protoc-gen-go and protoc-gen-go-grpc
proto/orders/v1/orders.proto      the contract of the orders module
proto/orders/v1/orders.pb.go      generated: the messages
proto/orders/v1/orders_grpc.pb.go generated: the client and the server interface
```

```proto
syntax = "proto3";

package orders.v1;

import "google/protobuf/timestamp.proto";

option go_package = "example.com/shop/proto/orders/v1;ordersv1";

service OrderService {
  rpc List(ListRequest) returns (ListResponse);       // newest first, paged
  rpc Get(GetRequest) returns (GetResponse);
  rpc Create(CreateRequest) returns (CreateResponse);
  rpc Update(UpdateRequest) returns (UpdateResponse); // partial
  rpc Delete(DeleteRequest) returns (DeleteResponse); // soft
}

message Order {
  string id = 1; // a UUID
  string name = 2;
  google.protobuf.Timestamp create_time = 3;
  google.protobuf.Timestamp update_time = 4;
}

message UpdateRequest {
  string id = 1;
  optional string name = 2; // not set: left as it is
}
```

The generated contract mirrors the HTTP API of the module: the same five
operations over the same service, IDs as strings holding a UUID, times as
`google.protobuf.Timestamp`. An update is partial through proto3
`optional` fields: a field the request does not set is left as it is —
the generated Go field is a pointer, exactly the `Changes` of the service —
and a request that sets none is refused like an HTTP `PATCH` without
members, `FAILED_PRECONDITION` with the errorCode `no_changes`. A field
mask (`google.protobuf.FieldMask`) would say the same in two places, the
mask and the message, which a client can make disagree.

The contracts are not in `internal/`, on purpose: the generated package is
imported by the module itself and by **the clients in other applications**.
Another service gets the stubs by requiring the Go module of this
application and importing the package:

```sh
go get example.com/shop@v1.4.0
```

```go
import ordersv1 "example.com/shop/proto/orders/v1"
```

Only the imported package and what it imports are compiled into the
client, but its `go.mod` requires the whole service — its dependencies,
its versions. The lighter way is a **module of contracts**: `proto/` gets
a `go.mod` of its own, which holds the generated code and requires only
grpc-go and protobuf:

```sh
cd proto && go mod init example.com/shop/proto && go mod tidy && cd ..
go mod edit -require example.com/shop/proto@v0.0.0 -replace example.com/shop/proto=./proto
go mod tidy
```

The import paths do not change, `gosei gen proto` generates into it as
before (the plugins stay tools of the service's module), and a client
requires `example.com/shop/proto` — tagged `proto/v1.4.0` with the
service, since it is a module of its own. A service in another language
generates its own code from the `.proto` files.

The generation is `buf generate` with the project's `buf.gen.yaml`:

```sh
gosei gen proto           # regenerate the code of every contract
gosei gen proto --check   # in CI: fail when the committed code is stale
buf lint                  # the standard rules of buf
buf breaking --against '.git#branch=main'   # refuse a change that breaks a client
```

The generated code is committed, like `schema.d.ts`. Never edit it. A change
that would break clients is a new version — `proto/orders/v2` next to `v1` —
not an edit of `v1`.

Only `buf` is installed (`go install github.com/bufbuild/buf/cmd/buf@v1.76.0`,
or see [its installation](https://buf.build/docs/cli/installation/)). The
plugins are tools of the project's own Go module — the `tool` lines of
`go.mod`, run as `go tool protoc-gen-go` — so their versions are pinned in
`go.mod` and `go.sum`, `protoc-gen-go` is always the version of the protobuf
runtime the project builds with, and generation works offline once the
modules are in the Go module cache.

## Errors

A gRPC handler returns the same errors as an HTTP handler, and the server
answers them in one error model:

| What the handler returns | gRPC code | message | details |
|---|---|---|---|
| `web.BadRequest` (400) | `INVALID_ARGUMENT` | the detail | `ErrorInfo` |
| `web.Unauthorized` (401), `auth.ErrUnauthenticated` | `UNAUTHENTICATED` | the detail | `ErrorInfo` |
| `web.Forbidden` (403) | `PERMISSION_DENIED` | the detail | `ErrorInfo` |
| `web.NotFound` (404), 410 | `NOT_FOUND` | the detail | `ErrorInfo` |
| 405, 501 | `UNIMPLEMENTED` | the detail | `ErrorInfo` |
| `web.Conflict` (409), 412 | `FAILED_PRECONDITION` | the detail | `ErrorInfo` |
| 413, 429 | `RESOURCE_EXHAUSTED` | the detail | `ErrorInfo` |
| `web.Invalid` (422) | `INVALID_ARGUMENT` | `validation failed` | `ErrorInfo`, `BadRequest` |
| 499, `context.Canceled` | `CANCELLED` | the detail | `ErrorInfo` |
| 503 | `UNAVAILABLE` | the detail | `ErrorInfo` |
| 504, `context.DeadlineExceeded` | `DEADLINE_EXCEEDED` | the detail | `ErrorInfo` |
| any other 4xx | `UNKNOWN` | the detail | `ErrorInfo` |
| any other 5xx | `INTERNAL` | `internal error` | `ErrorInfo` |
| any other error | `INTERNAL` | `internal error` | `ErrorInfo` |
| a `status.Error` of grpc-go | as it is | as it is | as they are |

- **`ErrorInfo`** (`google.rpc.ErrorInfo`) carries the `errorCode` as its
  `reason` — `order_not_found`, or the code derived from the status —, the
  name of the application as its `domain`, and the HTTP status of the
  problem in its metadata, `httpStatus` (`"400"`): several statuses share a
  gRPC code, and `rpc.Problem` reads the problem back as it left. A client
  branches on the reason, as a frontend branches on `errorCode`.
- **`BadRequest`** (`google.rpc.BadRequest`) has one field violation per
  field error — of `web.Invalid`, or of a refusal about a member such as
  `web.Conflict(code, detail, web.FieldError(…))`, at any status below 500:
  `field` is its location, `description` its message, `reason` the code
  of its rule (`WithCode`), when it has one. `rpc.Problem` reads them back
  into `Fields`, the code included.
- **`RequestInfo`** (`google.rpc.RequestInfo`) carries the request ID.
- The text of an error that is not a problem, and the detail of a server
  error, stay in the log; the client gets `internal error`.
- A call whose deadline passed, or that its client cancelled, is answered
  and logged as `DEADLINE_EXCEEDED` or `CANCELLED` even when the handler
  returns the error of an interrupted query.

409 is a valid request refused because of the current state of things —
what `FAILED_PRECONDITION` means; whether that state is "already exists" or
"already shipped" is told by the `errorCode`, not by the gRPC code.

`rpc.CodeFor(httpStatus)` is the table; `rpc.StatusOf(err, domain,
requestID)` the status an error is answered with.

### One error model, two packages

There is one error model: package `github.com/ifzenelse-team/gosei/problem`
of the core holds it — `problem.Details` (status, errorCode, detail, field
errors), the interface `problem.Carrier` of every error that has them, the
constructors and the table of the codes derived from a status. The web
module builds on it:

| Kind of application or code | Return | Why |
|---|---|---|
| a handler or a service of an application with the web module | `web.NotFound`, `web.Conflict`, `web.Invalid`, … | they are `problem.New`… as a `*web.Problem`, the type `errors.As`, `webtest`'s `Problem()` and `web.ErrorCodes` work with |
| a service that serves gRPC alone, without the web module | `problem.NotFound`, `problem.Conflict`, `problem.Invalid`, … | no Fiber or Huma in the binary |
| code that must not depend on the web module (a shared library) | `problem.…` | the same |

Both are answered alike by both transports. The HTTP server answers an
error of package `problem` exactly like the error of `web` with the same
status, code, detail and field errors — from an operation and from a
plain route, in the response, the access log and the metrics: a
`problem.NotFound("item_not_found", …)` is a 404 with that `errorCode`, not
a 500. The gRPC server reads nothing but `problem.Carrier`, so `rpc` does not
depend on `web`.

```go
problem.NotFound("order_not_found", "no such order")
problem.Conflict("order_already_paid", "the order is already paid")
problem.Invalid(problem.FieldError("name", "expected length >= 1", ""))
problem.InvalidAll(fields) // a []problem.Field collected beforehand; nil when it is empty
```

## What every call gets

The interceptors of the server mirror the middleware of the HTTP server, in
the same order, for unary calls and for every kind of stream:

1. **Request ID and trace ID.** `x-request-id` and `traceparent` of the
   incoming metadata — the HTTP headers of package `logger`, lower-cased as
   metadata keys are (`rpc.MetadataRequestID`, `rpc.MetadataTraceparent`) —
   go into the context of the call, so every log record carries
   `request_id` and `trace_id`. A missing or malformed request ID is
   replaced by a new one; the trace ID of a valid W3C traceparent is taken,
   and none is made up. The request ID is answered in the response header
   `x-request-id`.
2. **Access log.** One record per call, `grpc.request.completed`:
   `grpc_service`, `grpc_method`, `type` (`unary`, `server_stream`,
   `client_stream`, `bidi_stream`), `code`, `latency_ms`, `peer`,
   `user_agent`, `slow` past the threshold, and `error` — never messages or
   metadata. `INTERNAL`, `UNKNOWN`, `DATA_LOSS` and `UNAVAILABLE` are
   errors, `DEADLINE_EXCEEDED` a warning, everything else — a refused
   request, a cancelled call — information.
3. **Metrics.** `grpc_requests_total{grpc_service, grpc_method, code}`,
   `grpc_request_duration_seconds{grpc_service, grpc_method}`,
   `grpc_requests_in_flight` and `grpc_panics_recovered_total`, with the
   label `service` like the HTTP metrics. They are on the `/metrics` of the
   HTTP server of the same application: the gRPC server finds a module
   with `Registerer() prometheus.Registerer` (`rpc.MetricsRegisterer`, which
   `web.Server` has) and registers with it when it starts. Without a web
   server they are counted and not served.
4. **Recovery.** A panic in a handler is logged (`grpc.panic.recovered`,
   with the stack), counted, and answered `INTERNAL`; the server goes on.
5. **Identity and access** (see [Access](#access)): the identity of the
   call from the authenticators of the application, and the access of its
   method checked before the handler.

`rpc.WithUnaryInterceptors` and `rpc.WithStreamInterceptors` add
interceptors that run after the built-in chain, see the IDs and the
identity in the context, and have their errors answered in the error model
(`web.Unauthorized` is `UNAUTHENTICATED`), logged and counted.

```go
app.Use(rpc.New(cfg.GRPC, rpc.WithUnaryInterceptors(tenantFromMetadata)))
```

### Access

A gRPC method declares who may call it, as an HTTP operation does, where
its service is registered: `Registrar.With` takes the access of the
service — `rpc.Public()`, `rpc.SignedIn()` or `rpc.Role("admin", …)` (any
of the roles) — and `rpc.Method` the methods that differ from it, by their
name in the `.proto`:

```go
func (m *Module) Services(r *rpc.Registrar) {
	ordersv1.RegisterOrderServiceServer(r.With(rpc.SignedIn(),
		rpc.Method("Get", rpc.Public()),
		rpc.Method("Delete", rpc.Role("admin")),
	), m.grpc)
}
```

A method of a service registered without `With` gets the **secure
default** of HTTP: it requires a signed-in caller as soon as the
application has an authenticator, and is public in one without. A method
named in `rpc.Method` that the service does not have fails the start of
the application. `gosei grpc-methods` prints the access of every method.

The identity is established by the **same authenticators** as the HTTP
requests (`auth.Resolve`), from the metadata of the call — a header is a
metadata key, lower-cased — and the address of its peer: the gateway's
`x-user-id` and `x-user-roles` arrive as metadata and are trusted under
the same conditions as over HTTP; the session cookie of own accounts does
not apply to gRPC, and its authenticator finds none — with own accounts
alone, a method for signed-in callers cannot be called; register the
gateway too, or declare the method public. The handler reads the identity
with `auth.From(ctx)`, as everywhere. A refusal is `UNAUTHENTICATED` with
the reason `unauthenticated`, or `PERMISSION_DENIED` with `forbidden`, in
the `ErrorInfo`; a credential an authenticator refuses (a malformed
`x-user-id`) is `UNAUTHENTICATED` on every method; an authenticator that
cannot decide is `INTERNAL`, never anonymity. The health service and
reflection are never checked. There is no protection against cross-site
requests: it concerns cookies, which gRPC calls do not carry.

**A call to another service carries the identity of the service, never
the one of its user.** With `KEY` in its configuration the client signs in
as this service ([Calls between services](auth.md#calls-between-services)),
and the method declares `rpc.Role("service:orders")`. It forwards the
request ID and the trace, never the identity of the caller:
the gateway headers are trusted only from the gateway, and a service
forwarding them would ask the next one to trust every service of the
network as a gateway. When another service needs to know the user, pass the
user ID in the request message, as data the other service decides about;
when it must be called *as* the user, it has to sit behind the gateway as
well.

Tests call as a user with the authenticator of tests (package `authtest`,
the one of `webtest`):

```go
c := rpctest.New(t, []gosei.Module{rpctest.Auth(), orders.New()})
client := ordersv1.NewOrderServiceClient(c.ConnAs(userID, "admin")) // every call as the user
_, err := ordersv1.NewOrderServiceClient(c.Conn).List(t.Context(), req)  // anonymous: UNAUTHENTICATED
_, err = client.Delete(c.As(t.Context(), otherID), req)                  // one call as another user
```

See [Authentication](auth.md).

### Health and reflection

The standard health service `grpc.health.v1.Health` is always served. It is
fed by the modules that implement `gosei.HealthChecker`, the checks of
`/readyz`:

| `service` asked for | Status |
|---|---|
| `""` | the application: `SERVING` when every check passes |
| a module name (`db`) | that module's check; a module without one is `SERVING` |
| a served gRPC service (`orders.v1.OrderService`) | the application |
| anything else | `NOT_FOUND` |

`Check`, `List` and `Watch` (which checks again every five seconds) are
served; while the server stops, everything is `NOT_SERVING`.

Server reflection — the list of services and their messages, for `grpcurl`
and similar tools — is served when `GRPC__REFLECTION` is on. It is off by
default, like the API documentation of the HTTP server (`WEB__DOCS`), and
`.env.example` turns both on for local development:

```sh
grpcurl -plaintext 127.0.0.1:9090 list
grpcurl -plaintext -d '{"id": 1}' 127.0.0.1:9090 orders.v1.OrderService/Get
grpcurl -plaintext 127.0.0.1:9090 grpc.health.v1.Health/Check
```

`gosei grpc-methods` lists the methods the application serves, with the
module of each.

### Lifecycle

`Init` builds the server and collects the services; `Start` binds the port
(a busy port fails the start of the application) and logs `grpc.listening`
with the address, which `gosei dev` shows in its banner; `Run` serves. On
shutdown the server refuses new calls, waits for the calls in flight for as
long as the shutdown timeout of the application (`APP__SHUTDOWN_TIMEOUT`)
allows, and cancels what is left. Register it after the modules it serves,
so that it stops before them.

## Calling another service

A module calls the gRPC service of another application through an
`rpc.Client`, the sibling of `httpclient.Client`:

```go
// config.go
type Config struct {
	App    gosei.Config
	Web    web.Config
	Orders rpc.ClientConfig // ORDERS__TARGET, ORDERS__INSECURE, …
}
```

```go
// main.go
orders := rpc.NewClient("orders", cfg.Orders)
app.Use(orders) // before the modules that call it: it stops after them
app.Use(shipping.New(db, ordersv1.NewOrderServiceClient(orders)))
```

```sh
# .env
ORDERS__TARGET=orders:9090
ORDERS__INSECURE=true
```

The client is a `grpc.ClientConnInterface`, so a generated client takes it
as it is; the module declares what it uses as an interface, the generated
client's or a narrower one of its own. Every call:

- **forwards the IDs of its context** as `x-request-id` and `traceparent` —
  from an HTTP handler, a gRPC handler or an event handler alike, since all
  of them have the IDs in their context; the logs of both services join on
  `request_id`;
- **has one deadline**, `ORDERS__TIMEOUT` (`10s`), for all its attempts,
  or the deadline of its context when that is earlier — when it is unary;
  a stream lives as long as its context;
- **carries the key of this application** at the other service,
  `ORDERS__KEY`, when it is set ([Calls between services](auth.md#calls-between-services));
- **is logged** — `grpc.client.completed`, or `grpc.client.failed` for
  `INTERNAL`, `UNKNOWN`, `DATA_LOSS`, `UNAVAILABLE` and
  `DEADLINE_EXCEEDED` (errors) and `CANCELLED` (a warning) — with `client`,
  `grpc_service`, `grpc_method`, `code`, `latency_ms`, `attempt`, never
  messages or metadata. A `NOT_FOUND` is an answer like any other;
- **is counted** in `grpc_client_requests_total{client, grpc_service,
  grpc_method, code}` and `grpc_client_request_duration_seconds` on the
  `/metrics` of the HTTP server.

**TLS is the default**, verified against the certificate authorities of the
system or of `CA_FILE`. Plaintext is the deliberate setting `INSECURE=true`
— for a server on the same machine or in the same pod, or behind a mesh
that encrypts the traffic itself — and a client configured both ways is
refused when the configuration loads (`ORDERS__CA_FILE is TLS, and
INSECURE of the section is plaintext; …`). A TLS client never falls back to
plaintext.

| Variable (section `Orders`) | Default | |
|---|---|---|
| `ORDERS__TARGET` | none | `host:port`, or one target of a resolver of grpc-go: `dns:///orders:9090`, `unix:…`; not a list of addresses (see [Several instances](#options-of-grpc-go)) |
| `ORDERS__TIMEOUT` | `10s` | total time of a unary call, every attempt included; the context's deadline when earlier |
| `ORDERS__MAX_ATTEMPTS` | `3` | attempts of a call of a method declared with `rpc.Retry`; `1` turns retries off |
| `ORDERS__KEY` | none | the key of this application at the other service (secret), sent as `x-service-key` |
| `ORDERS__INSECURE` | `false` | plaintext, without TLS |
| `ORDERS__CA_FILE` | none | PEM of the authorities that sign the server's certificate |

Registered with `app.Use`, the client logs through the application logger,
refuses to start with a CA file it cannot read, and closes its connection
when the application stops. An empty target is "not configured", like an
empty base URL of [`httpclient`](httpclient.md#configuration): the client
starts and every call fails, saying what to set; a service the application
cannot do without is ``Orders rpc.ClientConfig `required:"TARGET"` ``. Not registered — in a unit test — it works the same,
logs nothing and is closed with `Close`. Its module name is
`grpcclient.orders`.

### Retries

**A call is retried only when its method is declared safe to retry.**
Whether applying a method twice is applying it once is known to its
caller, not to a client of every method: a read is safe, and so is a write
whose request carries a key of idempotency the other service honours.
Declare them in `main.go`, by the full names the generated code declares:

```go
billing := rpc.NewClient("billing", cfg.Billing, rpc.Retry(
	billingv1.BillingService_Quote_FullMethodName,
	billingv1.BillingService_Authorize_FullMethodName, // its request carries a key
))
```

A call of such a method answered `UNAVAILABLE` — the server is not there,
is stopping, or says so — is tried again, up to `BILLING__MAX_ATTEMPTS`
(`3`) attempts, after a backoff drawn between 50 and 100 ms that doubles up
to 2 s — the backoff of [`httpclient`](httpclient.md) —, and never when the
wait would pass the deadline. Every attempt is logged; one that is tried
again is a warning with `retry_in_ms`. No other code is retried: an
`INVALID_ARGUMENT` or a `FAILED_PRECONDITION` does not get better, a
`DEADLINE_EXCEEDED` has no time left, an `INTERNAL` may have been applied.
A method not declared is never repeated; grpc-go itself resends only what
never reached the server (transparent retry).

Why an interceptor and not grpc-go's retry policy of the service config:
the attempts are logged and counted like the rest of the client, the
backoff and the budget are those of the HTTP client, and the declaration
is a list of names in Go rather than JSON.

### The connection

**A call never waits for a connection**: while the other service cannot be
reached, a call fails `UNAVAILABLE` at once (503 to the client of this
service), and is retried only as above. The client connects again with a
backoff that grows from 100 ms to at most 5 s — not grpc-go's default of two
minutes, which left a caller answering 503 for tens of seconds after the
other service was back — and **at once when a call finds the connection
failed** (at most every 100 ms, so that a service that stays down is not
dialled at the rate of the calls). After an outage, the calls reach the
service as soon as it is back: the next call, or the next attempt of a
call of a method declared with `rpc.Retry`.

Waiting for a connection (`grpc.WaitForReady`) would turn the fast 503 of a
service that is down into a wait for the whole deadline and a 504. Another
backoff or keep-alive pings are options of grpc-go
(`grpc.WithConnectParams`, `grpc.WithKeepaliveParams`), given with
`rpc.WithDialOptions`; pings more often than the other server allows
(`GRPC__KEEPALIVE_MIN_TIME` of a gosei server, 1 minute; 5 minutes for
grpc-go by default) close the connection.

### Options of grpc-go

`rpc.WithDialOptions` hands options to grpc-go, for what the client does
not cover; they apply after the client's own, and interceptors given
there run inside the client's — once per attempt, within its deadline:

```go
billing := rpc.NewClient("billing", cfg.Billing,
	rpc.WithDialOptions(
		// round_robin over the addresses of a headless service (dns:///billing:9090)
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
		grpc.WithChainUnaryInterceptor(breaker.Unary), // an interceptor of your own
	),
)
```

**Several instances** of the other service are one name that resolves to
each of them — a headless service of Kubernetes, `dns:///billing:9090` —
with `round_robin`, as above. `TARGET` is one target of a resolver of
grpc-go (`host:port`, `dns:///…`, `unix:…`): grpc-go has no `ipv4:` scheme
and takes no list of addresses, so a client whose target is such a list
does not start. Without DNS — several instances on one machine — give the
client a resolver of grpc-go's `resolver/manual` with the addresses, and a
target of its scheme:

```go
r := manual.NewBuilderWithScheme("billing")
r.InitialState(resolver.State{Addresses: []resolver.Address{
	{Addr: "127.0.0.1:18192"}, {Addr: "127.0.0.1:18193"},
}})
billing := rpc.NewClient("billing", cfg.Billing, // BILLING__TARGET=billing:///
	rpc.WithDialOptions(
		grpc.WithResolvers(r),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
	),
)
```

A client certificate (mTLS) or a token per call are options of the same
kind — `grpc.WithTransportCredentials`, `grpc.WithPerRPCCredentials` —:
the infrastructure that issues them is not gosei's.

### Errors of the other service

The error of a unary call is a problem: **a handler returns it as it is**,
and the HTTP server answers what the other service's answer means to the
client of this one:

```go
res, err := m.billing.Quote(ctx, req)
if err != nil {
	return nil, err // 400 unknown_sku as billing says it, 503 while billing is down, …
}
```

| The other service answered | This service answers |
|---|---|
| a refusal: `INVALID_ARGUMENT`, `NOT_FOUND`, `FAILED_PRECONDITION`, `ALREADY_EXISTS`, `ABORTED`, `RESOURCE_EXHAUSTED`, `OUT_OF_RANGE`, and `UNKNOWN` carrying a 4xx gRPC has no code for (`402`) | its problem: the status it carries (of a gosei server) or of the class, its errorCode, its detail, its field errors (named as that service names them) |
| `UNAVAILABLE`, `DEADLINE_EXCEEDED` | 503, 504 — with that service's errorCode and detail when a gosei server said so; otherwise `unavailable` / `internal_error` and a detail of this service, never what grpc-go says of the connection (an address, a port) |
| `CANCELLED` | 499 |
| `INTERNAL`, any other `UNKNOWN`, `DATA_LOSS`, `UNIMPLEMENTED`, `UNAUTHENTICATED`, `PERMISSION_DENIED` | 502 `internal_error`, without its message: a fault between the services — a refusal of this service's key is not the user's fault |

Declare the codes the operation passes on (`web.ErrorCodes(http.StatusBadRequest,
"unknown_sku")`). To answer otherwise, read the error with `rpc.Problem`:

```go
res, err := m.billing.Authorize(ctx, req)
if d, ok := rpc.Problem(err); ok && d.Code == "payment_declined" {
	return nil, web.Error(http.StatusPaymentRequired, "payment_declined", "the payment was declined")
}
if err != nil {
	return nil, err
}
```

`d.Code` is the reason of the `ErrorInfo` (or, from a server that sends
none, the code derived from the gRPC code), `d.Status` the HTTP status the
`ErrorInfo` carries — a problem of a gosei server comes back with the
status and the code it left with: `400 unknown_sku` with its field errors,
`410`, `402` — or, from another server, the status of the class of the code
(`404` for `NOT_FOUND`, `409` for `FAILED_PRECONDITION`, `400` for
`INVALID_ARGUMENT`; `422` when it has field violations and no reason but
`invalid_argument`, since 422 has that one code), `d.Detail` the message
and `d.Fields` the field violations. `rpc.CallProblem(err)` is the problem of the table above,
`rpc.RequestID(err)` the request ID of the other service's answer.
`status.Code(err)` works on the error as on any gRPC error.

### A service that only calls

`--grpc` of `gosei new` — the question "Serve gRPC?" — is a server: the
proto files and generation of a service that serves gRPC. A service that
only calls another answers no: it needs none of it, and generates nothing —
the client code is in the other service's proto module, which it requires
like any Go module. It needs the section `rpc.ClientConfig` in `config.go`,
`rpc.NewClient` in `main.go`, and that module (below).

## Testing

`rpctest.New` runs an application with a gRPC server for the duration of a
test and gives it a connection — the sibling of `webtest.New`:

```go
func grpcClient(t *testing.T) ordersv1.OrderServiceClient {
	db := datatest.DB(t, migrations.Files())
	c := rpctest.New(t, []gosei.Module{db, orders.New(db)})
	return ordersv1.NewOrderServiceClient(c.Conn)
}

func TestGRPCErrors(t *testing.T) {
	client := grpcClient(t)
	_, err := client.Get(t.Context(), &ordersv1.GetRequest{Id: uuid.NewString()})
	if d, _ := rpc.Problem(err); status.Code(err) != codes.NotFound || d.Code != "order_not_found" {
		t.Fatalf("%v (%+v)", err, d)
	}
}
```

To test both transports of one application, add its web server to the
modules and connect to it with `webtest.Connect` — the application runs
once, so `webtest.New` or `webtest.Run` on it would start it again (and
fail the test, saying so):

```go
server := web.New(web.Config{Host: "127.0.0.1"})
g := rpctest.New(t, []gosei.Module{db, orders.New(db), server})
h := webtest.Connect(t, g.App, server)

h.Post("/v1/orders", map[string]any{"name": "lamp"}).RequireStatus(http.StatusCreated)
_, err := ordersv1.NewOrderServiceClient(g.Conn).Get(t.Context(), req)
```

`rpctest.Dial(t, addr)` connects to any gRPC server in plaintext — the one
of an application `webtest.New` runs, say.

For a module that calls another service, `rpctest.NewFake` is a fake of
that service — the sibling of `httpclienttest`. It needs no generated code
of the service: it takes any method, answers as scripted and records every
call:

```go
remote := rpctest.NewFake(t)
remote.On(ordersv1.OrderService_Get_FullMethodName,
	rpctest.Reply(&ordersv1.GetResponse{Item: &ordersv1.Order{Id: orderID, Name: "lamp"}}),
)
remote.On(ordersv1.OrderService_Create_FullMethodName,
	rpctest.Fail(web.Invalid(web.FieldError("name", "expected length >= 1", ""))),
)

client := rpc.NewClient("orders", remote.Config())
c := webtest.New(t, []gosei.Module{client, shipping.New(ordersv1.NewOrderServiceClient(client))})
c.Post("/v1/shipments", map[string]any{"orderId": orderID}).RequireStatus(http.StatusCreated)

call := remote.Wait(t, 1)[0]
var req ordersv1.GetRequest
call.Decode(t, &req)
// call.Method, call.Metadata.Get("x-request-id"), req.GetId()
```

`rpctest.Fail` answers an error the way the server of an application does:
`web.NotFound("order_not_found", …)` arrives as `NOT_FOUND` with its
`ErrorInfo`. A `Response` with a `Delay` holds the answer back to test
deadlines. `remote.SetDown(true)` takes the fake away — its connections
closed, a new one refused — and `SetDown(false)` brings it back at the same
address, to test what the module does while the service is down and after
it returns. The fake answers unary calls.

## What is not supported

- gRPC and HTTP on one port (see [Setting it up](#setting-it-up)).
- grpc-gateway, transcoding of gRPC to JSON, gRPC-Web and Connect.
- TLS on the server, xDS, OpenTelemetry; a policy of load balancing is an
  option of grpc-go (see [Options of grpc-go](#options-of-grpc-go)).
- An `Idempotency-Key` of a method: a method that applies a write once
  takes a key in its request, as `Authorize` above does.
- Helpers for streams beyond the interceptors, which handle every kind of
  stream; the fake of `rpctest` answers unary calls only.
