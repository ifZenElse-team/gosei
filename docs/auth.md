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
- **own accounts** (`auth/session`, a Go module of its own): users of the
  application sign in with an e-mail address and a password and get a
  server-side session in a cookie — for an application that is its own
  product.

```sh
gosei new shop --db pgx --auth session --frontend react
gosei new feedback --auth gateway
gosei add auth session        # in an existing project
```

Without `--auth` an application (`--kind app`, the default) signs nobody
in, and a microservice (`--kind service`) uses the gateway headers: a
service sits behind a gateway. The wizard suggests the same and offers own
accounts only with a database.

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

// Admin administers the application: its users, its settings.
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
(`GATEWAY__ROLE_MAP`, below), and the accounts of `auth/session` give
`AUTH__ADMIN_ROLE` (`admin`) its users administration.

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

## Own accounts

```go
db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
app.Use(db)
userAccounts := session.New(db, cfg.Auth) // Auth session.Config in config.go
app.Use(userAccounts)
```

Package `github.com/ifzenelse-team/gosei/auth/session`, a Go module of its
own: it needs PostgreSQL (`data`), the HTTP server (`web`) and argon2id
(`golang.org/x/crypto`; the standard library has no argon2). It uses the
pool of the data module with its own SQL, so it works the same in a pgx
and a GORM project.

The module is an authenticator, has the operations below, the `users`
command, the account flows (invitations, sign-up, password reset — each
switched on by a setting), and owns the tables `gosei_auth_users`,
`gosei_auth_sessions`, `gosei_auth_attempts`, `gosei_auth_tokens` and
`gosei_auth_invitations` (its migrations, recorded in
`gosei_migrations_auth`, run **before the project's** — `data.BaseMigrator`
— so that a table of the project may refer to a user).

| Variable | Default | Meaning |
|----------|---------|---------|
| `AUTH__IDLE_TIMEOUT` | `24h` | a session not used for this long ends |
| `AUTH__LIFETIME` | `336h` | a session ends this long after sign-in, however much it is used |
| `AUTH__RENEW_INTERVAL` | `5m` | the idle timeout of a session in use is renewed at most this often |
| `AUTH__MIN_PASSWORD_LENGTH` | `15` | the shortest password; can be raised, never lowered |
| `AUTH__ADMIN_ROLE` | `admin` | the role that administers users through the API |
| `AUTH__MAX_FAILURES` | `5` | failed sign-ins of one account in the window before it waits |
| `AUTH__MAX_IP_FAILURES` | `50` | failed sign-ins from one address in the window before it waits |
| `AUTH__FAILURE_WINDOW` | `15m` | the window failed sign-ins are counted in |
| `AUTH__MAX_LOCKOUT` | `15m` | the longest wait; nothing is locked for longer |
| `AUTH__LOCAL_HTTP` | `false` | development: the cookie without `Secure` on plain HTTP to localhost |
| `AUTH__SIGN_UP` | `closed` | how people get an account: `closed`, `invitation`, `open` ([below](#how-people-get-an-account)) |
| `AUTH__PASSWORD_RESET` | `false` | people who forgot their password set a new one through a link |
| `AUTH__BASE_URL` | — | the address of the site, which the links start with; needed when a flow above is on |
| `AUTH__LOG_LINKS` | `false` | development: the links are written to the log |

### The operations

| Operation | Access | |
|-----------|--------|---|
| `POST /v1/auth/sign-in` | public | `{email, password}` → the user, and the session cookie |
| `POST /v1/auth/sign-out` | public | ends the session of this browser, removes the cookie |
| `GET /v1/auth/me` | public | who is signed in, whichever way: `{"user": {id, email, name, roles, method}}`, or `{}` when nobody is — an answer, not a 401, so that a page asking it for a visitor logs no error |
| `PATCH /v1/auth/me` | signed in | `{name}`: one's display name |
| `PUT /v1/auth/me/password` | signed in | `{currentPassword, newPassword}`; ends one's other sessions |
| `GET /v1/auth/me/sessions` | signed in | one's sessions, the current one marked |
| `DELETE /v1/auth/me/sessions/{id}` | signed in | ends one of them |
| `GET`, `POST /v1/auth/users`; `GET`, `PATCH /v1/auth/users/{id}`; `PUT /v1/auth/users/{id}/password` | `AUTH__ADMIN_ROLE` | list, create, change the name or the roles, disable or enable, set the password |
| `POST /v1/auth/sign-up`, `POST /v1/auth/verify` | public, with `AUTH__SIGN_UP=open` | [sign up](#sign-up), verify the address |
| `POST /v1/auth/invitations/accept` | public, with `invitation` or `open` | [accept an invitation](#invitations) and sign in |
| `GET`, `POST /v1/auth/invitations`; `DELETE /v1/auth/invitations/{id}` | `AUTH__ADMIN_ROLE`, with `invitation` or `open` | list the pending invitations, invite, revoke |
| `POST /v1/auth/password-reset`, `POST /v1/auth/password-reset/confirm` | public, with `AUTH__PASSWORD_RESET` | ask for a [reset link](#password-reset), set a new password with it and sign in |

No operation ever returns a password, its hash or the token of a link. An
operation of a flow that is off is not registered: it answers 404 and is
in neither `gosei routes` nor the OpenAPI document (nor, then, the types of
a frontend).

### Users and the first administrator

```sh
gosei users create you@example.com --role admin   # the first administrator
gosei users list
gosei users disable ann@example.com               # her sessions end at once
gosei users enable ann@example.com
gosei users set-password ann@example.com          # her sessions end
gosei users set-roles ann@example.com editor viewer
gosei users set-name ann@example.com Ann Lee      # the display name
gosei users invite bob@example.com --role editor  # prints the link of the invitation
gosei users invitations                           # the pending ones
gosei users uninvite bob@example.com              # its link dies
gosei users reset-link ann@example.com            # prints a link that sets a new password
```

`gosei users` is `go run . users` in the project: a command of the
application binary, run without starting it (the database must answer; the
tables must exist — start the application once, or `gosei migrate up`).
**A password is never an argument**, since the arguments of a process are
visible to every user of the machine: it is generated (24 characters) and
printed once, or read from the standard input with `--password-stdin`.

**The last administrator stays.** The role of `AUTH__ADMIN_ROLE` — the
one the operations of `/v1/auth/users` require — is never taken from the
last enabled user who has it, nor is that user disabled: 409 `last_admin`
from the API, an error from `gosei users`, `session.ErrLastAdmin` from
`SetRoles` and `SetDisabled`, which the pages of an application call. Give
the role to another user first. Other roles of the application are its
own: the module does not know which of them matter.

The links the command prints are not mailed: the operator hands them over
(they need `AUTH__BASE_URL`, and the flow switched on, since the page of
the link must be served).

From Go, the module offers the same: `CreateUser`, `User`, `UserByEmail`,
`Users`, `UsersByID`, `FindUsers`, `SetName`, `SetRoles`, `SetDisabled`,
`SetPassword`, `Sessions`, `RevokeSession`, `EndSessions`, and the flows
below (`Invite`, `Invitations`, `RevokeInvitation`, `AcceptInvitation`,
`SignUp`, `Verify`, `RequestPasswordReset`, `ResetPassword`,
`ChangePassword`). Pass the module to the modules that need it, through an
interface of their own.

### How people get an account

`AUTH__SIGN_UP` says it, for the whole application; each value allows what
the one before it does:

| `AUTH__SIGN_UP` | Who creates an account |
|---|---|
| `closed` (default) | administrators: `gosei users create`, `POST /v1/auth/users`, `CreateUser` |
| `invitation` | administrators also invite an address with roles; the person who follows the link sets a password and is signed in |
| `open` | anybody also signs up with an address and a password; the account signs in once the address is verified by a link |

`AUTH__PASSWORD_RESET=true` adds the password reset: a person who forgot
their password asks for a link that sets a new one. Changing one's own
password with the current one, and one's display name, need no switch.

A flow that is off is not there: its operations and pages are not
registered, so they answer 404 and are in neither `gosei routes` nor the
OpenAPI document. Turn one on in the configuration of the deployment:

```sh
AUTH__SIGN_UP=invitation
AUTH__PASSWORD_RESET=true
AUTH__BASE_URL=https://tracker.example.com
```

The flows send links, which start with `AUTH__BASE_URL` — never with the
`Host` of a request, which a client chooses. The application does not
start with a flow on and without it, or without a way to deliver the
links (below).

### Delivering the links

Mail is the application's. Where a flow has a link to deliver — an
invitation, the verification of an address, a password reset — the module
hands it to one function the application gives, `session.WithSender`, with
a `session.Link`:

| Field | |
|---|---|
| `Kind` | `session.LinkInvitation`, `LinkVerification`, `LinkReset`, `LinkAccountExists` (somebody signed up with the address of an account: tell its owner; the link is a reset link when the reset is on, the sign-in page otherwise) |
| `To` | the e-mail address |
| `Name` | the display name of the person, when known |
| `URL` | `AUTH__BASE_URL` + the path of the page + `?token=…` |
| `ExpiresAt` | when the link stops working (zero for a link without a token) |

The function is called **in the transaction that issues the link**: enqueue
a job of the application's queue there, and the mail goes out if and only
if the link exists; an error rolls the flow back. With an application that
has a module `mail` whose `Mailer` enqueues a job sending one e-mail
([Jobs](jobs.md)), the sender is ten lines of `main.go`:

```go
// main.go — the queue is created before the accounts, and registered after the modules
queue := jobqueue.New(db, cfg.Jobs)
mailer := mail.NewMailer(queue)

subjects := map[string]string{
	session.LinkInvitation:    "You are invited",
	session.LinkVerification:  "Verify your address",
	session.LinkReset:         "Set a new password",
	session.LinkAccountExists: "You already have an account",
}
userAccounts := session.New(db, cfg.Auth, session.WithPages(), session.WithSender(
	func(ctx context.Context, l session.Link) error {
		return mailer.Mail(ctx, l.To, subjects[l.Kind], "Follow this link: "+l.URL)
	}))
```

When an administrator invites, their identity is in `ctx` (`auth.From`),
for a mail that says who invited. The text, its language and its look are
the application's.

The link carries a single-use token: it is the one secret the module ever
hands out, and it goes to that function and nowhere else — never to a
response, an event, an error or the log. The job holds it until the mail is
sent, in the application's queue.

**In development** there is no mail: `AUTH__LOG_LINKS=true` — in the `.env`
of a generated project, like `AUTH__LOCAL_HTTP` — writes every link to the
log (`auth.link`, with its `url`), and the flows start without a sender, so
that they can be tried at once. Off by default; with it on, the server
warns when it starts (`auth.session.log_links`). Never set it in production:
a link in the log opens the account to whoever reads the log.

### Invitations

With `AUTH__SIGN_UP=invitation` (or `open`), an administrator invites an
address with roles — `POST /v1/auth/invitations` `{email, name, roles}`,
`gosei users invite`, or `Invite` from Go:

```go
inv, err := userAccounts.Invite(ctx, "ann@example.com", "Ann", []string{access.Editor})
```

- The link works once, for seven days (`session.InvitationLifetime`).
- Inviting the address again replaces the invitation — its roles, its name
  and its link: the old link dies. That is how an invitation is sent again.
- The administrator (`AUTH__ADMIN_ROLE`) grants any role, by invitation
  as by creating the user, also a role they do not hold. `Invite` called
  by the application's code with another user signed in in `ctx` grants
  only the roles that user has (422 at `body.roles` otherwise); with
  nobody signed in — the command, a job — any.
- An address that has an account is refused (409 `email_taken`).
- `GET /v1/auth/invitations` (`Invitations`) lists the invitations whose
  links still work; `DELETE /v1/auth/invitations/{id}` (`RevokeInvitation`,
  `gosei users uninvite`) revokes one.

The link opens `/invitation?token=…`; the person chooses a password and,
if they like, another name, and is signed in — `POST
/v1/auth/invitations/accept` `{token, password, name}` answers the user and
the session cookie, like the sign-in. The user has the address and the
roles of the invitation; `UserCreated` is published with `source:
"invitation"`.

### Sign-up

With `AUTH__SIGN_UP=open`, anybody signs up — `POST /v1/auth/sign-up`
`{email, password, name}`, or `SignUp` from Go — and the address is
verified by a link before the account signs in:

1. The sign-up answers `202` and nothing else, **the same for every
   address**: a new one gets a `LinkVerification`; one that waits for its
   verification gets it again; one that has an account changes nothing,
   and its owner gets a `LinkAccountExists` instead; a disabled user gets
   nothing. A password is hashed every time, so the work is the same too.
   Only what is wrong with the input is refused (422): a malformed address,
   a short password.
2. The account exists but **cannot sign in**: the sign-in answers 403
   `email_not_verified` to whoever gives its right password, and 401
   `invalid_credentials` to anybody else. It has no session, is not found
   by `FindUsers`, and `UserCreated` is not published.
3. The link opens `/verify?token=…`, a page with a button: it verifies
   with `POST /v1/auth/verify` `{token}` (`Verify`). A link only opened —
   mail scanners open links — verifies nothing. The account signs in from
   then on, and `UserCreated` is published with `source: "sign_up"`.
4. A link unused for a day (`session.VerificationLifetime`) dies, and the
   account with it: its address is free again.

The password chosen at the first sign-up stays: signing up again with the
address of an account waiting for its verification sends the link again,
and never changes the password — whoever follows the link signs in with
the password the owner of the address chose, not with somebody else's. A
reset link verifies an address too: it was sent there.

### Password reset

With `AUTH__PASSWORD_RESET=true`, `POST /v1/auth/password-reset` `{email}`
(`RequestPasswordReset`) answers `202` for every address and sends a
`LinkReset` to a live, enabled account — in one statement, the same for an
address with an account and without one. The link opens
`/reset-password?token=…`; `POST /v1/auth/password-reset/confirm` `{token,
password}` (`ResetPassword` from a page) sets the new password, **ends every
other session of the user**, and signs the person in.

A reset link works once, for an hour (`session.ResetLifetime`), and dies
when the password changes in any other way, when the user is disabled, and
when another link is sent — the newest is the only one that works. A
second request within a minute sends nothing (and answers alike).

### One's own password and name

`PUT /v1/auth/me/password` `{currentPassword, newPassword}` and, from the
handler of a page, `ChangePassword(c, current, newPassword)` change the
password of the signed-in user after checking the current one: their
other sessions end, this one stays. A wrong current password is 422 at
`body.currentPassword` and counts as a failed sign-in of the account.

The **display name** is `User.Name` — empty until the person chooses one;
`User.DisplayName()` is the name, or the address without one. A person sets
it at sign-up, when accepting an invitation, and with `PATCH /v1/auth/me`
`{name}`; an administrator with `PATCH /v1/auth/users/{id}`, `gosei users
set-name` or `SetName`. It is at most 100 characters, without control
characters. It is the `Name` of the identity (`auth.From(ctx).Name`), so
`GET /v1/auth/me` and the layout's `user` show it.

**The rules of a password are in one place**, the module: at least 15
characters (`AUTH__MIN_PASSWORD_LENGTH` raises it), at most 256, valid
UTF-8; every flow that sets one refuses with the same message at the field
of its form, before a link is used up.

### Passwords

argon2id with the parameters OWASP recommends (19 MiB, two passes, one
lane), stored with every hash: when the framework raises them, a password
is rehashed at its next sign-in. A password has at least 15 characters (NIST
SP 800-63B for a password that alone signs in) and at most 256; there are no
composition rules. The comparison is constant-time, and a burst of sign-ins
hashes a bounded number at a time.

Sign-in answers **identically** — 401 `invalid_credentials`, same detail —
for an unknown address, a wrong password and a disabled user, and does the
same work for each: an unknown address is verified against a dummy hash.

### Sessions

A session ID is 256 random bits; only its SHA-256 is stored, so a copy of
the table opens no session. It is sent in a cookie:

| Attribute | Value |
|-----------|-------|
| name | `__Host-gosei_session` — the browser accepts it only from this host, over HTTPS, for the whole site |
| `HttpOnly`, `SameSite=Lax`, `Path=/` | always |
| `Secure` | always, except with `AUTH__LOCAL_HTTP=true` **and** a plain-HTTP request to `localhost`/`127.0.0.1`/`::1`, where it is `gosei_session` without `Secure` |
| `Max-Age` | the lifetime |

The exception for development needs both the setting (the generated `.env`
has it) and a request to the loopback host; a production server reached by
its name always sets a secure cookie, even with the setting on, and logs a
warning (`auth.session.local_http`) when it starts serving with it on — the
commands of the binary (`gosei routes`, `users`, …) do not. The cookie without the prefix is read
only under the same condition.

A session ends after `AUTH__IDLE_TIMEOUT` without use, and
`AUTH__LIFETIME` after sign-in in any case. Its idle timeout is renewed as
it is used, **at most once per `AUTH__RENEW_INTERVAL`** — one write, not
one per request; loading a session is one indexed query per request.
Sessions are not cached: a revocation takes effect on the next request.

The session ID **changes at every sign-in** (the one the request carried is
ended: no fixation). Signing out deletes the session on the server.
Changing one's password ends one's other sessions; an administrator setting
a password, and disabling a user, end all of that user's sessions at once.
Roles changed by an administrator apply to the next request.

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
A frontend served from **another origin** than the API is refused — serve
it from the application (`web.WithFrontend`), or through the dev server's
proxy in development, as the generated projects do.

### Failed sign-ins

Failures are counted per account (the e-mail address, existing or not) and
per client address (`web.ClientIP`), in PostgreSQL, so every instance sees
them. From `AUTH__MAX_FAILURES` failures within the window (or
`AUTH__MAX_IP_FAILURES` from one address), the next sign-in waits: 30
seconds, doubled with every further failure, **never longer than
`AUTH__MAX_LOCKOUT`** — an account is never locked for good, which would let
anybody lock anybody out. A waiting sign-in is 429 `too_many_attempts`,
whatever the password. A success clears the count of the account. Every
attempt is logged (`auth.sign_in.failed`, `auth.sign_in.succeeded`,
`auth.sign_in.limited`) without the password.

Before both, the sign-in — the operation and the form of the pages — has a
rate limit of **20 requests a minute per client address**, failed or not
(`web.RateLimit`, see [Rate limits](http.md#rate-limits)): a request over
it is 429 `rate_limited` with `Retry-After`, refused before the password is
checked and without a query, so that one address cannot keep the hashing
of passwords busy — with sign-ins that succeed, which no failure counts, or
with many at once before the first failure is counted. It is the `LIMIT` of
`auth-sign-in` in `gosei routes` and in the OpenAPI document; like every
rate limit it is per instance without the Redis store, while the failures
are counted in PostgreSQL for all of them.

The public operations and pages of the flows have theirs, by client
address, before any work: what mails an address anybody types — the
sign-up, the request for a reset — **10 an hour**, and each address gets
one link a minute at most besides; what takes the token of a link and sets
a password — verifying, accepting an invitation, resetting — **20 a
minute**, like the sign-in.

### Pages

In a project with server-rendered pages, `session.WithPages()` serves the
sign-in page: `GET /sign-in` renders the template `auth/sign-in` of the site with
`.Email`, `.Error` and `.Next`, `POST /sign-in` signs in and redirects to
`next` — only to a path of the site (`web.LocalPath`), never elsewhere —
and `POST /sign-out` signs out. A refused sign-in is the page again with
`.Error` for a person: a wrong password (401), the wait after failures
(429 `too_many_attempts`), and over the rate limit of the address (429
`rate_limited`), "Too many sign-ins from this address. Try again in 45
seconds.", with the seconds in `.RetryAfter` too. `web.WithSignInPage(session.SignInPath)`
makes a browser that opens a page for signed-in users go there instead of
getting a 401 (`HX-Redirect` for htmx); a program gets the problem.

```go
userAccounts := session.New(db, cfg.Auth, session.WithPages())
…
app.Use(web.New(cfg.Web, web.WithViews(pages), web.WithSignInPage(session.SignInPath)))
```

`WithPages` also serves the account page and the pages of the flows that
are on, each a template of the site in `templates/auth/` (`templates/auth/sign-up.html`
is `auth/sign-up`), which a generated project has — in a site generated by
v0.8.0 or before, `internal/site/templates/<name>.html`, which is found too:

| Path | Template, rendered with | When |
|---|---|---|
| `/account` | `auth/account`, `session.AccountPage`: `.User`, the forms `.Name` and `.Password`, `.Saved` | signed in; served when the site has the template |
| `/sign-up` | `auth/sign-up`, `SignUpPage`: `.Form`, `.Sent` | `AUTH__SIGN_UP=open` |
| `/verify?token=` | `auth/verify`, `VerifyPage`: `.Form` (the token), `.Done` | `open` |
| `/invitation?token=` | `auth/invitation`, `InvitationPage`: `.Form`, `.Email` (empty for a dead link) | `invitation`, `open` |
| `/forgot-password` | `auth/forgot-password`, `ForgotPasswordPage`: `.Form`, `.Sent` | `AUTH__PASSWORD_RESET` |
| `/reset-password?token=` | `auth/reset-password`, `ResetPasswordPage`: `.Form` | `AUTH__PASSWORD_RESET` |

Each form is the body of the operation that does the same, bound and
checked by `view.Submit` ([A form](pages.md#a-form)): the refusals are the
API's, at the fields (`.Form.Error "password"`), and a dead link is the
error of the field `token`. Every page also has `.MinPasswordLength` where
a password is chosen. The texts are in the templates, which the
application translates like its other pages. A page opened by a link is
sent with `Referrer-Policy: no-referrer` and `Cache-Control: no-store`, so
that its token stays out of what it loads and of the caches; after a form,
the browser goes to a fixed path of the site (`/`, or the page again with
`?sent=1`), never to one a request names. The sign-in page links to
`/sign-up` and `/forgot-password` with `can`, so the links show only while
the flows are on.

The application does not start when a flow is on and its templates are
missing (`error: start auth: session: … add templates/auth/sign-up.html …`); the
account page of a site generated before it is simply not served.

The layout shows who is signed in with the template function `user`, and
signs out with a form — a request that changes something is never a link;
`can` asks whether the route is there and open to this user
([Server-rendered pages](pages.md#the-layout-and-the-request)):

```html
{{with user}}Signed in as <a href="/account">{{or .Name .Email}}</a>
{{if can "POST /sign-out"}}<form method="post" action="/sign-out"><button>Sign out</button></form>{{end}}
{{else}}{{if can "/sign-in"}}<a href="/sign-in">Sign in</a>{{end}}{{end}}
```

### Frontend

The typed client sends the cookie with every request (same origin), passes
the CSRF check by itself, and a 401 is an `ApiError` whose
`problem.errorCode` is `unauthenticated`. In development the dev server
proxies `/v1` to the backend without changing the `Host` header, so the
browser's requests are same-origin for the CSRF check and the cookie of
`AUTH__LOCAL_HTTP` is set for `localhost`.

A React, Vue or Svelte frontend created with own accounts has, besides
`src/api/session.ts` (`me`, `signIn`, `signOut`; `src/shared/api` in
Feature-Sliced Design), everything a page behind sign-in needs (see
[Frontend](frontend.md#signing-in)):

- `src/api/access.ts` — `meQuery`, who is signed in, a query shared by the
  whole application (`null` for nobody); `signInMutation` and
  `signOutMutation`; `redirectFor`, the rule of the guards; `safeNext`,
  which keeps `?next=` to a path of the application (`/orders?page=2`
  stays; `https://evil.example`, `//evil.example`, `/\evil.example` are
  `/`).
- the sign-in page, `/sign-in`, which goes back to `next` afterwards;
- `access` on a page in `routes.ts` — `{ signedIn: true }`, or
  `{ roles: ['admin'] }` (any of the roles). The router checks it before
  the page opens: a visitor goes to `/sign-in?next=<the page>`, a user
  without the role to the start page; the navigation leaves out what needs
  a role the user lacks. The page of a module generated with own accounts
  has `access: { signedIn: true }`, like its operations.
- the shell shows who is signed in and signs out;
- a call refused with 401 `unauthenticated` — the session expired, or was
  ended elsewhere (`gosei users disable`, a password set) — sets `meQuery`
  to nobody and sends the browser to the sign-in page, once, however many
  calls were refused, and back afterwards. A failed sign-in is 401 too,
  with the code `invalid_credentials`: it is shown on the form, it ends
  nothing.

The guards in the browser are for the person using it; what protects the
data is the access each operation declares, checked by the backend.

**The flows in a single-page frontend.** The skeleton has no pages for the
flows: they are off by default, and a page for a flow that is off would be
dead code in every project. The operations are in the generated types as
soon as the flow is on (`gosei gen api` after setting it in `.env`), and a
page of a flow is a form and one call. Put each at the path of its link —
`/invitation`, `/verify`, `/reset-password` — with `shell: false` in
`routes.ts`, and `/sign-up`, `/forgot-password` likewise. The page of an
invitation, in React:

```tsx
// src/pages/InvitationPage.tsx — { path: '/invitation', shell: false, load: … } in routes.ts
const acceptMutation = mutationOptions('post', '/v1/auth/invitations/accept')

export function InvitationPage() {
  const [params] = useSearchParams()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const accept = useMutation({
    ...acceptMutation,
    onSuccess: async () => {
      await queryClient.resetQueries() // signed in now
      void navigate('/', { replace: true })
    },
  })
  const errors = formErrors(accept.error, ['name', 'password'])
  function submit(event: FormEvent) {
    event.preventDefault()
    accept.mutate({ body: { token: params.get('token') ?? '', name, password } })
  }
  return (
    <form className="stack" onSubmit={submit}>
      <input value={name} onChange={(e) => setName(e.target.value)} placeholder="Your name" />
      <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" />
      {errors.fields.password && <small className="field-error">{errors.fields.password}</small>}
      {errors.message && <p className="error" role="alert">{errors.message}</p>}
      <button type="submit">Join</button>
    </form>
  )
}
```

`mutationOptions` is the query layer's (`src/api/query.ts`), `formErrors`
of `errors.ts`; a dead link is 400 `invalid_token`, whose detail is
`errors.message`. The others are the same
shape: `POST /v1/auth/verify` `{token}` (behind a button: a link only
opened verifies nothing), `/v1/auth/sign-up`, `/v1/auth/password-reset`,
`/v1/auth/password-reset/confirm`, `PATCH /v1/auth/me`, `PUT
/v1/auth/me/password`.

`gosei add auth session` writes those files into a frontend with the
router, and rewrites the router, the shell and the query client while they
are what the generator wrote; `routes.ts`, which lists the pages of the
project, is changed by hand: give `Page` an `access?: Access` (from
`access.ts`) and the pages that need it their `access`.

An Astro site, and a frontend generated before the router and the query
layer, have an account block instead — `src/Account.*`, or the slice
`features/sign-in` — which shows the sign-in form or who is signed in.
`gosei add auth session` writes it there but leaves the start page as it
is: put `<Account />` on it.

With **gateway headers** the frontend has no sign-in page: the gateway signs
users in before a request reaches the application, and the API has no
operation that says who the caller is — the shell shows nobody. An
operation of your own that answers `auth.From(ctx)` gives the frontend
that, through the query layer like any other.

### Referring to a user from a module

A module stores the ID of a user (`auth.Identity.UserID`) in a `uuid`
column. `UserID` is a string — the core module has no UUID type, and an
authenticator of the application's own may know users by another kind of
ID — but both ways of signing in of gosei give a UUID in its canonical
form, lower case with dashes: the gateway refuses any other value of its
header and spells it so, own accounts have UUID keys. So a module parses it
once, where it enters the module, and fails loudly if a test gave
something else:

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

A foreign key to the users of the accounts is allowed:

```sql
CREATE TABLE campaigns (
    id       uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id uuid NOT NULL REFERENCES gosei_auth_users (id)
);
```

with ON DELETE / ON UPDATE RESTRICT or NO ACTION only (users are disabled,
not deleted). The tests of such a module then need the accounts among their
modules and a real user — `sessiontest.User`, see [Testing](#testing). The architecture check (`archtest`) accepts exactly that, and
reports any other reference to a `gosei_*` table and any query that names
one: those tables are the framework's and change with its version.

**Read users through the module**, never by joining its table. A module
declares what it needs of the accounts as an interface of its own, which
`*session.Module` satisfies:

```go
// internal/issues/service.go
type People interface {
	UsersByID(ctx context.Context, ids []string) (map[string]session.User, error)
	FindUsers(ctx context.Context, text string, limit int) ([]session.User, error)
}
```

- `UsersByID` — the users of the IDs a module stores, in one query: the
  authors of a page of issues, by ID. An ID of nobody is not in the map;
  disabled users are (an author stays an author).
  ```go
  authors, err := s.people.UsersByID(ctx, authorIDs) // the IDs of this page
  name := authors[issue.AuthorID.String()].DisplayName()
  ```
- `FindUsers` — the choices of a picker (an assignee): at most `limit`
  users who can sign in, whose name or address contains the text, by name
  (`FindUsers(ctx, "ann", 20)`). It never loads everybody. An operation of
  the module serves it to its frontend, with the access the module decides
  — the accounts publish no list of their users to every signed-in user.
- `User`, `UserByEmail` — one.

What a page shows of a user — the name, the address — is the module's
choice: `session.User` has both, and `DisplayName()`.

### Tokens and events for flows of your own

The flows above are the module's. For one of the application's own — a
link that confirms a change of address, an e-mail to approve something —
the module gives what they are built of:

- **single-use tokens**: `IssueToken(ctx, userID, purpose, ttl)` returns a
  random token (only its SHA-256 is stored), `RedeemToken(ctx, purpose,
  token)` uses it up once and returns the user — `ErrInvalidToken` when it
  is unknown, expired, used, of another purpose, or its user is gone. The
  purposes starting with `auth.` are the module's own and refused;
- **events**, with `session.WithPublisher(publisher)` — the outbox or the
  bus, in the transaction of the change with the outbox:
  `auth.user_created` (with `source`: `admin`, `invitation` or `sign_up`,
  when the user can sign in), `auth.signed_in`, `auth.password_changed`,
  `auth.roles_changed`, `auth.user_disabled`, `auth.user_enabled`. None
  carries a secret.

### Why sessions and not JWT

In a modular monolith the database is at hand: a session costs one indexed
query, and ends the moment it is deleted — at sign-out, a password change,
when a user is disabled. A JWT cannot be revoked before it expires without
a list of revoked tokens, which is a session table again.

## OpenID Connect

Not provided yet. It will be another way of signing in that ends in the
same session: the application redirects to the provider, the callback
verifies the answer, finds or creates the user of the accounts by the
provider's subject, and starts a session exactly as the sign-in does. The
frame — identity, access, the cookie, CSRF — does not change.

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
is registered by mistake. Tests of the accounts themselves sign in for
real: the client keeps cookies like a browser (`NewBrowser` for another
one, `WithoutRedirects` to see a redirect).

`As` takes any user ID: nothing checks that the user exists. Where a table
refers to the users of the accounts (`REFERENCES gosei_auth_users (id)`,
above), a made-up ID breaks the key and the request fails. Act as a real
user instead: `sessiontest.User(t, c.App, roles…)` creates one in the
accounts of the application under test — the accounts module must be among
its modules — and returns it.

```go
import "github.com/ifzenelse-team/gosei/auth/session/sessiontest"

db := datatest.DB(t, migrations.Files())
c := webtest.New(t, []gosei.Module{webtest.Auth(), db, session.New(db, session.Config{}), campaigns.New(db)})
owner := sessiontest.User(t, c.App, "editor")
c.As(owner.ID, owner.Roles...).Post("/v1/campaigns", body).RequireStatus(http.StatusCreated)
```

Every call is another user. It works with `rpctest` alike
(`c.ConnAs(sessiontest.User(t, c.App).ID)`).

The generated modules of a project with authentication are tested as a
user, with `TestSignedInOnly` for the refusal: with own accounts the
accounts are among the modules of `client(t)` and the user is a real one
(`sessiontest.User`), so a table of the module may refer to the users
from the start; behind a gateway, which keeps no users, it is a fixed ID
(`.As(testUser)`).

## Not provided

OpenID Connect (above), API keys, JWT, permissions beyond roles,
multi-tenancy, organisations and teams, two-factor authentication, profile
fields beyond a display name, avatars, a mailer (mail is the
application's: [Delivering the links](#delivering-the-links)), and
forwarding the identity of a caller to another service.
