# Authentication and access

Who sends a request, and what they may do. A gosei application declares, at
every operation and page, who may call it; the framework establishes who
the caller is, checks the declaration before the handler, and answers the
refusals itself.

```go
// internal/orders/module.go
import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei/web"

	"example.com/shop/internal/access"
)

huma.Get(api, "/{id}", m.handler.Get, func(op *huma.Operation) {
	op.OperationID, op.Summary = "orders-get", "Get one by ID"
}, web.SignedIn(), web.ErrorCodes(http.StatusNotFound, "order_not_found"))

huma.Delete(api, "/{id}", m.handler.Delete, func(op *huma.Operation) { … }, web.Role(access.Admin))
```

Two ways of signing in are provided:

- **gateway headers** (`auth/gateway`, in the core): a gateway in front of
  the service authenticates the user and passes the identity in trusted
  request headers — for services behind a gateway;
- **own users** (`auth/session`, a Go module of its own, and
  `internal/users`, a module of the project): the application has its
  users, decides how they prove who they are, and keeps them signed in with
  a server-side session in a cookie — for an application that is its own
  product.

```sh
gosei new shop --db pgx --auth session --frontend react
gosei new feedback --auth gateway
gosei add auth session        # in an existing project
```

Without `--auth` an application (`--kind app`, the default) signs nobody
in, and a microservice (`--kind service`) uses the gateway headers: a
service sits behind a gateway. The wizard suggests the same and offers own
users only with a database.

## The model

**Identity.** `auth.Identity` (package `github.com/ifzenelse-team/gosei/auth`,
standard library only) is who sends a request: a stable `UserID` (a UUID
in applications built with gosei), `Roles` (plain strings, sorted), `Email`
and `Name` for display, and `Method`, the way of signing in that
established it (`session`, `gateway`). The server puts it into the context
of the request; code below the handler reads it from there:

```go
id, ok := auth.From(ctx)                 // ok is false for an anonymous caller
id, err := auth.Require(ctx)             // err is answered with 401
id, err := auth.RequireRole(ctx, "admin") // 401 without an identity, 403 without the role
```

`auth.With` sets the identity — the server does it for every request; it
also sets the user ID of the log records (`user_id`), so the logs and the
identity never disagree.

**Authenticators.** A way of signing in is a module implementing
`auth.Authenticator`:

```go
type Authenticator interface {
	Scheme() auth.Scheme                                          // name, cookie or header, for OpenAPI and CSRF
	Authenticate(ctx context.Context, r auth.Request) (*auth.Identity, error)
}
```

`auth.Request` is what it sees of a request — headers, cookies and the
address of the peer — independent of HTTP, so that another protocol (gRPC
and its metadata) adapts to it. `Authenticate` returns an identity when the
request carries a valid credential of its kind; `nil, nil` when it carries
none, or one that is merely stale (an expired session) — anonymous to this
authenticator; an error made by `auth.Refuse` when the credential must not
be ignored (malformed, from an untrusted source): the request is refused
with 401 whatever it asks for; any other error when it cannot decide (the
database is down): 500, never anonymous.

The server asks every authenticator of the application, in registration
order (`auth.Resolve`, which a server of another protocol calls alike). The
first identity wins; the same user recognised by two authenticators is
fine; **two different users in one request are refused**, never one of them
chosen.

**Access.** `web.Public()`, `web.SignedIn()` and `web.Role(roles...)` (any
of the roles) are passed where an operation is registered, like
`web.ErrorCodes`, and before the handlers of a plain route:

```go
r.Fiber().Get("/orders", web.SignedIn(), m.handler.Page)
admin := r.Fiber().Group("/admin", web.Role("admin")) // every route of the group
```

Access is checked before the handler and **before the input is validated**:
an anonymous caller learns nothing about the input of an operation it may
not call. A refusal is a problem: 401 `unauthenticated` without an identity
(or with a credential an authenticator refused), 403 `forbidden` without
the role. Both are in the OpenAPI document of every operation that can
answer them, with the operation's `security` — the schemes of the
authenticators, the roles as their scopes — so `/docs` and the generated
TypeScript types show them. `gosei routes` prints the access and the
rate limits of every operation, and of every plain route — a page, a
download —, with no operation (`-`) and `(route)` in the column of the
tags: those are not in the OpenAPI document.

**The secure default.** An operation or a plain route that declares
nothing **requires a signed-in user as soon as the application has an
authenticator**; in an application without one, nothing changes — it is
public. A forgotten declaration never exposes anything. Declare the access
anyway: the reader sees it where the operation is.

What is never checked, or always public:

| What | Access |
|------|--------|
| `/healthz`, `/readyz`, `/metrics` | never checked: answered before authentication runs |
| `/docs`, `/openapi.yaml`, `/openapi.json`, `/schemas` | public whenever they are served (`WEB__DOCS`); keep them off in production if the API is private |
| the files of a frontend (`web.WithFrontend`) | public: the application must load to show its sign-in form |
| `/static` of the view engine, the live reload | public: the sign-in page needs its styles |
| middleware (`WithMiddleware`, `Use`) | not a route, not checked; a middleware that answers a request itself looks at `auth.From` |

`web.Role` takes roles as plain strings the application defines — lower
case letters, digits, `_ . : -`. There is no hierarchy and no permission
system: `web.Role("admin")` lets in a user with the role `admin`, and
nobody else.

**The roles of an application are named in one place**,
`internal/access` — a package of constants that a generated project with
authentication has, and that modules import:

```go
// internal/access/access.go
package access

// Admin administers the application.
const Admin = "admin"
```

```go
huma.Delete(api, "/{id}", m.handler.Delete, func(op *huma.Operation) { … }, web.Role(access.Admin))
```

It is not a module (it has no `Name`, the architecture test does not
count it, any module may import it) and holds role names only — no
types, no functions, nothing of a module's: shared behaviour goes through
the contract of the module that owns it. The roles are the application's
own words; a gateway that names them otherwise is mapped to them
(`GATEWAY__ROLE_MAP`, below), and own users have them in the column
`roles`.

**Background work.** An event handler or a job runs as the system: its
context carries **no identity**, even when the event was published or the
job enqueued by a request of a signed-in user. The ID of that user still
travels for the logs and for attribution (`logger.UserID(ctx)`, the column
`user_id` of the outbox); a handler that must know who caused something
takes it from the event or the arguments of the job, never from
`auth.From`.

## Gateway headers

```go
app.Use(gateway.New(cfg.Gateway)) // main.go; Gateway gateway.Config in config.go
```

The identity comes from `X-User-ID` (a UUID, in any usual spelling,
normalised to lower case with dashes) and `X-User-Roles` (comma-separated);
`X-User-Email` and `X-User-Name` are read for display.

| Variable | Default | Meaning |
|----------|---------|---------|
| `GATEWAY__TRUSTED_NETWORKS` | — | networks the gateway connects from, comma-separated (`10.0.0.0/8,fd00::/8`) |
| `GATEWAY__SECRET` | — | a secret of at least 16 characters the gateway sends in `GATEWAY__SECRET_HEADER` |
| `GATEWAY__USER_HEADER` | `X-User-ID` | |
| `GATEWAY__ROLES_HEADER` | `X-User-Roles` | |
| `GATEWAY__EMAIL_HEADER`, `GATEWAY__NAME_HEADER` | `X-User-Email`, `X-User-Name` | |
| `GATEWAY__SECRET_HEADER` | `X-Gateway-Secret` | |
| `GATEWAY__ROLE_MAP` | — | the gateway's roles as the application's: comma-separated `gateway:application` pairs |

**The gateway's roles in the application's words.** A gateway names roles
in its own vocabulary — `system_user` for an administrator, a policy
`passport.admin` —, the modules in the application's (`access.Admin`).
The deployment maps one to the other:

```sh
GATEWAY__ROLE_MAP=system_user:admin,passport.admin:admin
```

A user the gateway sends with `system_user` or `passport.admin` then has
the role `admin`, and `web.Role(access.Admin)` lets them in. A gateway
role may map to several (`editor:editor,editor:reviewer`). With a map, a
user has only the roles it gives: a gateway role that is not in the map is
dropped, so that one which happens to share a name with a role of the
application grants nothing; list `x:x` to keep one as it is. Without a
map, the roles are the gateway's as sent. A pair that is not two roles
separated by one colon is refused when the configuration loads (a role
with a colon cannot be mapped).

**It cannot be turned on by accident.** It is a line in `main.go`, and the
application does not start unless at least one of
`GATEWAY__TRUSTED_NETWORKS` and `GATEWAY__SECRET` is set; with both, both
must pass. That is checked when the application starts (`error: start
auth-gateway: …`), so that `gosei routes`, `openapi` and `gen api` run in a
fresh checkout without it; a secret shorter than 16 characters, two headers
with one name or a malformed role map are refused when the configuration
loads. A request that carries identity headers from an address outside
the networks, or without the secret, is refused with 401 and logged
(`auth.gateway.untrusted`) — never treated as anonymous. The address is
that of the direct connection, never `X-Forwarded-For`. At startup the
application logs, at level WARN, `auth.gateway.trusted` with the headers
and the checks. A malformed user ID or role is a 401 too: the header is set
by the gateway, so a malformed one is a fault to see.

**What the gateway must do**: authenticate the user, **remove the identity
headers from every request of a client**, and set them itself. The checks
above stop a header forged by a client that reaches the service directly;
they cannot tell a header the gateway passes on from one it sets. Prefer the
secret where the network is shared (a cloud load balancer in a private
network forwards everybody's requests from private addresses).

Requests whose identity comes from headers are not subject to the
protection against cross-site requests (below): a browser never sends
those headers by itself.

## Own users

```go
db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
app.Use(db)
sessions := session.New(db, cfg.Session) // Session session.Config in config.go
app.Use(sessions, users.New(db, sessions))
```

Two parts share the work:

- **`auth/session`**, a Go module of its own, keeps people signed in: a
  cookie in the browser and a row in PostgreSQL. It is the authenticator.
  It does not know what a user is;
- **`internal/users`**, a module of the project, has the users: their
  table, their roles, and how they prove who they are. `gosei new --auth
  session` and `gosei add auth session` write it, and from then on it is
  the application's, like any other module.

The generated module has the table `users` (`id`, `name`, `roles`), `GET
/v1/auth/me` and `POST /v1/auth/sign-out`, and `Create`. **How people sign
in is not in it**: that is the first thing to write (below). Until then
nobody can.

| Variable | Default | Meaning |
|----------|---------|---------|
| `SESSION__IDLE_TIMEOUT` | `24h` | a session not used for this long ends |
| `SESSION__LIFETIME` | `336h` | a session ends this long after sign-in, however much it is used |
| `SESSION__RENEW_INTERVAL` | `5m` | the idle timeout of a session in use is renewed at most this often |
| `SESSION__LOCAL_HTTP` | `false` | development: the cookie without `Secure` on plain HTTP to localhost |

### Who the user of a session is

A session holds the ID of a user, a string. The sessions ask the
application who that is **at every request**, through the one module that
implements `session.Users`:

```go
// internal/users/module.go
func (m *Module) Identity(ctx context.Context, userID string) (*auth.Identity, error) {
	…
	return &auth.Identity{UserID: userID, Name: user.Name, Roles: user.Roles}, nil
}
```

`nil, nil` is nobody: return it for a user who is gone, or who may not sign
in any more. So a role taken away, a user blocked or deleted count from the
next request, whatever sessions they have. An error is a 500, never an
anonymous request. The sessions find the module among those of the
application when it starts; with none, or with two, it does not start.

### Signing people in

A way of signing in is an operation (or the handler of a page) that makes
sure who the person is and starts their session:

```go
// internal/users/handler.go — people sign in with a code sent to their address
func (h *handler) signIn(ctx context.Context, in *signInInput) (*struct{}, error) {
	user, err := h.service.redeem(ctx, in.Body.Email, in.Body.Code) // whose code this is
	if err != nil {
		return nil, err // web.Unauthorized("invalid_code", …), the same for any wrong one
	}
	return nil, h.sessions.Start(ctx, user.ID.String())
}
```

```go
// module.go, in Routes
huma.Post(api, "/sign-in", m.handler.signIn, func(op *huma.Operation) {
	op.OperationID, op.Summary = "auth-sign-in", "Sign in with the code sent to an address"
	op.DefaultStatus = http.StatusNoContent
}, web.Public(), web.RateLimit(20, time.Minute, web.ByIP()), web.ErrorCodes(http.StatusUnauthorized, "invalid_code"))
```

1. In a migration, give `users` what the way of signing in knows a person
   by, with a unique index: an address, the ID another service gives them.
2. Write the check, and `Create` the user where a person seen for the first
   time gets an account — or refuse them.
3. Call `sessions.Start(ctx, id)` with the context of the request. It works
   in an operation and in the handler of a page alike.
4. Put the form on the sign-in page: `SignInPage` of the frontend, or
   `templates/users/sign-in.html`.

What the check must have is its own, and gosei does not have it for you. For
any of them: `web.Public()` and a [rate limit](http.md#rate-limits), the
same answer for an unknown person and a wrong secret, and no secret in the
log. A **code or a link** is random, stored as its hash, short-lived and
used up once. A **password** is hashed with argon2id
(`golang.org/x/crypto/argon2`), with the failures counted per account in the
database. **Another service** (OAuth, OpenID Connect, a messenger) signs its
answer: verify the signature, the audience and the time of it, and bind it
to the browser that asked (`state`).

The role of the first administrator is given in the database:

```sql
UPDATE users SET roles = '{admin}' WHERE id = '…'; -- gosei db psql
```

### What the sessions offer

| Method of `*session.Module` | |
|---|---|
| `Start(ctx, userID)` | signs in: a new session and its cookie; ends the session the request carried |
| `End(ctx)` | signs out: ends the session of the request, removes the cookie |
| `EndAll(ctx, userID)` | ends every session of the user, when they are blocked or deleted |
| `EndOthers(ctx, userID)` | ends their sessions but this one, when they change what they sign in with |
| `List(ctx, userID)` | their live sessions, newest first, this one marked (`Current`) |
| `EndOne(ctx, userID, id)` | ends one of `List`, or `session.ErrSessionNotFound` (404 `session_not_found`) |

`Start` and `End` need the context of a request. All of them take part in
the transaction of the context (`db.Tx`): with a user created in it, the
session exists if and only if the user does. An answer with an error (4xx,
5xx) sets no cookie. The request that signs in stays anonymous to the end:
the session counts from the next one.

The cookie goes through `web.RequestOf(ctx)`, which gives any code below a
handler the request of its context — `Header`, `Cookie`, `RemoteAddr`,
`SetCookie` — until it is answered.

### The session

A session ID is 256 random bits; only its SHA-256 is stored, so a copy of
the table opens no session. It is sent in a cookie:

| Attribute | Value |
|-----------|-------|
| name | `__Host-gosei_session` — the browser accepts it only from this host, over HTTPS, for the whole site |
| `HttpOnly`, `SameSite=Lax`, `Path=/` | always |
| `Secure` | always, except with `SESSION__LOCAL_HTTP=true` **and** a plain-HTTP request to `localhost`/`127.0.0.1`/`::1`, where it is `gosei_session` without `Secure` |
| `Max-Age` | the lifetime |

The exception for development needs both the setting (the generated `.env`
has it) and a request to the loopback host; a production server reached by
its name always sets a secure cookie, even with the setting on, and logs a
warning (`session.local_http`) when it starts serving with it on. The cookie
without the prefix is read only under the same condition.

A session ends after `SESSION__IDLE_TIMEOUT` without use, and
`SESSION__LIFETIME` after sign-in in any case. Its idle timeout is renewed
as it is used, **at most once per `SESSION__RENEW_INTERVAL`** — one write,
not one per request; loading a session is one indexed query per request,
and one more for its user. Sessions are not cached: a session ended is gone
for the next request.

The session ID **changes at every sign-in** (the one the request carried is
ended: no fixation). The sessions are in the table `gosei_sessions`, which
the module creates and purges; it is the framework's and changes with its
version, so no query and no foreign key of the project names it.

### Cross-site requests (CSRF)

A browser sends cookies by itself, also with a request another site makes
it send. In an application with a cookie authenticator, every **unsafe
request** (not GET, HEAD, OPTIONS) is checked as Go's
`http.CrossOriginProtection` does: refused with 403 `cross_site_request`
when its `Sec-Fetch-Site` header says it comes from another site, or — from
a browser too old to send that header — when its `Origin` differs from its
`Host`. Requests with neither header (programs, curl) pass. Anonymous
requests are checked too (signing in from another site is forgery as well);
requests whose identity comes from a header are not.

No token is needed: the pages of the application, its frontend and its
forms pass by themselves, since all current browsers send `Sec-Fetch-Site`.
`SameSite=Lax` stays as a second line. Behind a proxy, keep the `Host`
header of the client (only browsers without `Sec-Fetch-Site` depend on it).
A frontend served from **another origin** than the API is refused, unless
`WEB__ALLOWED_ORIGINS` names it: exactly that origin then passes the check
and reads the answers. Every page of it can do what its user can, so list
only origins that are yours
([Frontend](frontend.md#on-a-host-of-its-own)).

### Pages

In a project with server-rendered pages, `internal/users/pages.go` serves
`GET /sign-in`, the template `users/sign-in` of the site with `.Next` — the
place of your form —, and `POST /sign-out`. `web.WithSignInPage("/sign-in")`
makes a browser that opens a page for signed-in users go there instead of
getting a 401 (`HX-Redirect` for htmx); a program gets the problem. The
handler of the form starts the session and redirects to `next`, only ever a
path of the site (`web.LocalPath`):

```go
if err := h.sessions.Start(c.Context(), user.ID.String()); err != nil {
	return err
}
return c.Redirect().Status(http.StatusSeeOther).To(web.LocalPath(c.FormValue("next")))
```

The layout shows who is signed in with the template function `user`, and
signs out with a form — a request that changes something is never a link;
`can` asks whether the route is there and open to this user
([Server-rendered pages](pages.md#the-layout-and-the-request)):

```html
{{with user}}Signed in as {{or .Name .UserID}}
{{if can "POST /sign-out"}}<form method="post" action="/sign-out"><button>Sign out</button></form>{{end}}
{{else}}{{if can "/sign-in"}}<a href="/sign-in">Sign in</a>{{end}}{{end}}
```

### Frontend

The typed client sends the cookie with every request, passes
the CSRF check by itself, and a 401 is an `ApiError` whose
`problem.errorCode` is `unauthenticated`. In development the dev server
proxies `/v1` to the backend without changing the `Host` header, so the
browser's requests are same-origin for the CSRF check and the cookie of
`SESSION__LOCAL_HTTP` is set for `localhost`.

A React, Vue or Svelte frontend created with own users has, besides
`src/api/session.ts` (`me`, `signOut`; `src/shared/api` in
Feature-Sliced Design), everything a page behind sign-in needs (see
[Frontend](frontend.md#signing-in)):

- `src/api/access.ts` — `meQuery`, who is signed in, a query shared by the
  whole application (`null` for nobody); `signOutMutation`; `redirectFor`,
  the rule of the guards; `safeNext`, which keeps `?next=` to a path of the
  application (`/orders?page=2` stays; `https://evil.example`,
  `//evil.example`, `/\evil.example` are `/`).
- the sign-in page, `/sign-in`, without a form: put yours there. Once
  `meQuery` has a user the page goes on to `next` by itself, so the form is
  a mutation that asks everything again:

  ```tsx
  // src/pages/SignInPage.tsx, with mutationOptions of src/api/query.ts
  const signIn = useMutation({
    ...mutationOptions('post', '/v1/auth/sign-in'),
    onSuccess: () => queryClient.resetQueries(), // everything so far was asked as nobody
  })
  const errors = formErrors(signIn.error, ['email', 'code'])
  ```

- `access` on a page in `routes.ts` — `{ signedIn: true }`, or
  `{ roles: ['admin'] }` (any of the roles). The router checks it before
  the page opens: a visitor goes to `/sign-in?next=<the page>`, a user
  without the role to the start page; the navigation leaves out what needs
  a role the user lacks. The page of a module generated with own users
  has `access: { signedIn: true }`, like its operations.
- the shell shows who is signed in and signs out;
- a call refused with 401 `unauthenticated` — the session expired, or was
  ended elsewhere — sets `meQuery` to nobody and sends the browser to the
  sign-in page, once, however many calls were refused, and back afterwards.
  Answer a failed sign-in with a code of its own (`invalid_code`): it is
  shown on the form, and ends nothing.

The guards in the browser are for the person using it; what protects the
data is the access each operation declares, checked by the backend.

`gosei add auth session` writes those files into a frontend with the
router, and rewrites the router, the shell and the query client while they
are what the generator wrote; `routes.ts`, which lists the pages of the
project, is changed by hand: give `Page` an `access?: Access` (from
`access.ts`) and the pages that need it their `access`.

An Astro site has an account block instead, `src/components/Account.astro`,
which shows who is signed in. `gosei add auth session` writes
it there but leaves the start page as it is: put `<Account />` on it. Into
a React, Vue or Svelte frontend without the query layer of gosei — one the
project wrote itself — the command writes nothing: call `/v1/auth` from it.

With **gateway headers** the frontend has no sign-in page: the gateway signs
users in before a request reaches the application, and the API has no
operation that says who the caller is — the shell shows nobody. An
operation of your own that answers `auth.From(ctx)` gives the frontend
that, through the query layer like any other.

### Referring to a user from a module

A module stores the ID of a user (`auth.Identity.UserID`) in a `uuid`
column. `UserID` is a string — the core module has no UUID type, and the
users of an application may have another kind of ID — but the gateway
refuses any other value of its header, and the generated `internal/users`
has UUID keys. So a module parses it once, where it enters the module, and
fails loudly if a test gave something else:

```go
import "github.com/google/uuid"

id, err := auth.Require(ctx)
if err != nil {
	return err
}
owner, err := uuid.Parse(id.UserID)
if err != nil {
	return fmt.Errorf("the user ID %q is not a UUID: %w", id.UserID, err)
}
```

In tests, give `webtest.As` a UUID (`uuid.NewString()`) where the
application parses the ID.

The users are a module like any other, and the rules between modules hold
for it ([Modules](modules.md)): a foreign key to `users (id)` needs the
dependency on `users` and never cascades, and what another module shows of a
user — the names of the authors of a page of issues — it asks through a
method of `internal/users/api.go`, never by joining the table.

### Why sessions and not JWT

In a modular monolith the database is at hand: a session costs one indexed
query, and ends the moment it is deleted — at sign-out, or when a user is
blocked. A JWT cannot be revoked before it expires without
a list of revoked tokens, which is a session table again.

## gRPC

The gRPC server of the `rpc` module establishes the identity of a call with
the same authenticators, from its metadata and its peer, and enforces the
access each method declares — `r.With(rpc.SignedIn(), rpc.Method("Get",
rpc.Public()))` where the service is registered — with the same secure
default; refusals are `UNAUTHENTICATED` and `PERMISSION_DENIED` with the
reasons `unauthenticated` and `forbidden`. The gateway headers work as
metadata; the session cookie does not apply. A call to another service
carries the identity of this service when it has a key (below). See
[gRPC](grpc.md#access).

## Calls between services

A service calls another as itself, with a **key**: the service called
lists the services that may call it, each with its own key, and gives the
caller the identity of that service. A method or an operation then
declares who may call it as for users — never `Public()` for want of an
identity.

```go
// billing: main.go and config.go
import "github.com/ifzenelse-team/gosei/auth/servicekey"

app.Use(servicekey.New(cfg.Services)) // Services servicekey.Config: SERVICES__KEYS
```

```go
// billing: the method only orders calls
billingv1.RegisterBillingServiceServer(r.With(rpc.Role("service:orders")), m.grpc)
```

```sh
# billing                                          # orders
SERVICES__KEYS=orders:<key>                        BILLING__KEY=<key>
```

The key of `rpc.ClientConfig` (`BILLING__KEY`) goes with every call as
the metadata `x-service-key`; the one of `httpclient.Config` as the header
`X-Service-Key`, to the base URL only — never to another host a request
names. The call has the identity

```go
auth.Identity{UserID: "service:orders", Roles: []string{"service", "service:orders"}, Name: "orders", Method: "service-key"}
```

so `rpc.Role(servicekey.Role)` (`"service"`) admits every service of the
system and `rpc.Role("service:orders")` one of them — `web.Role` alike.
The user ID is not a UUID: it never equals a user's.

- A key is at least 32 characters (`openssl rand -hex 32`); a malformed
  one fails the loading of the configuration, without being quoted.
- An unknown key is refused (401), never anonymous; keys are compared in
  constant time, all of them; no key is logged, in an error or in an
  answer.
- `servicekey` does not start without a key: an application that
  registers it expects callers.
- A name may have two keys while its key is replaced: give the new one to
  the server, then to the caller, then remove the old one.
- A key grants the identity of a service, never the one of a user. A
  service acting for a user names the user in its request
  (`customer_id`), which the service called trusts because it trusts the
  caller; the gateway's headers are not forwarded — they would need the
  gateway's secret in every service, which could then be anybody.

Keys in the environment are the smallest honest identity. Certificates
(mTLS) and tokens are the infrastructure's: they plug into the client as
options of grpc-go ([Options of grpc-go](grpc.md#options-of-grpc-go)) and
into the server as an interceptor or an `auth.Authenticator` of the
application's own.

## Testing

`webtest.Auth()` is an authenticator for tests: add it to the modules and
send requests as a user, with roles, without signing in. Like any
authenticator, it makes undeclared operations require a signed-in user, as
in the application.

```go
c := webtest.New(t, []gosei.Module{webtest.Auth(), db, orders.New(db)})
c.Get("/v1/orders").RequireUnauthenticated()                       // 401
c.As(userID).Delete("/v1/orders/" + id).RequireForbidden()          // 403
c.As(userID, "admin").Delete("/v1/orders/" + id).RequireStatus(204)
```

`As` returns a copy of the client; `Anonymous` drops the user. Over gRPC,
`rpctest.Auth()` is the same authenticator (package `authtest`), with
`c.ConnAs(userID, roles…)` and `c.As(ctx, userID, roles…)`. The key of
the authenticator is random per test, so it cannot sign anybody in where it
is registered by mistake. Tests of signing in itself do it for
real: the client keeps cookies like a browser (`NewBrowser` for another
one, `WithoutRedirects` to see a redirect), and `session.Config{LocalHTTP:
true}` lets it have the cookie over plain HTTP. The tests of the generated
`internal/users` start from there.

`As` takes any user ID: nothing checks that the user exists. Where a table
refers to the users, a made-up ID breaks the key and the request fails:
create a user in the test and act as them.

The generated modules of a project with authentication are tested as a
user with a fixed ID (`.As(testUser)`), with `TestSignedInOnly` for the
refusal.

## Not provided

A way of signing in (passwords, codes, OpenID Connect: the application
writes the one it needs, [above](#signing-people-in)), API keys, JWT,
permissions beyond roles, multi-tenancy, organisations and teams, a mailer,
and forwarding the identity of a caller to another service.
