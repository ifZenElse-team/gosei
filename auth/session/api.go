package session

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
)

// Prefix is the path of the operations of the accounts.
const Prefix = "/v1/auth"

// Routes implements web.RouteProvider: the operations of the accounts.
func (m *Module) Routes(r *web.Router) {
	api := r.Group(Prefix)
	tags := func(id, summary string) func(*huma.Operation) {
		return func(op *huma.Operation) {
			op.OperationID, op.Summary, op.Tags = id, summary, []string{"auth"}
		}
	}

	huma.Post(api, "/sign-in", m.signInOp, tags("auth-sign-in", "Sign in with an e-mail address and a password"), web.Public(), signInLimit,
		web.ErrorCodes(http.StatusUnauthorized, "invalid_credentials"), web.ErrorCodes(http.StatusTooManyRequests, "too_many_attempts"))
	huma.Post(api, "/sign-out", m.signOutOp, tags("auth-sign-out", "Sign out: end the session of this browser"), web.Public(),
		func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent })
	// Public: asking who is signed in is how a page learns that nobody is,
	// which is an answer, not a refusal.
	huma.Get(api, "/me", m.meOp, tags("auth-me", "Who is signed in, if anybody"), web.Public())
	huma.Put(api, "/me/password", m.changePasswordOp, tags("auth-change-password", "Change one's password; ends one's other sessions"), web.SignedIn(),
		func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent }, web.ErrorCodes(http.StatusForbidden, "no_account"))
	huma.Get(api, "/me/sessions", m.sessionsOp, tags("auth-sessions-list", "List one's sessions"), web.SignedIn())
	huma.Delete(api, "/me/sessions/{id}", m.revokeOp, tags("auth-sessions-revoke", "End one of one's sessions"), web.SignedIn(),
		func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent }, web.ErrorCodes(http.StatusNotFound, "session_not_found"))

	admin := web.Role(m.cfg.AdminRole)
	huma.Get(api, "/users", m.usersOp, tags("auth-users-list", "List the users"), admin)
	huma.Post(api, "/users", m.createUserOp, tags("auth-users-create", "Create a user"), admin,
		func(op *huma.Operation) { op.DefaultStatus = http.StatusCreated }, web.ErrorCodes(http.StatusConflict, "email_taken"))
	huma.Get(api, "/users/{id}", m.userOp, tags("auth-users-get", "Get a user"), admin,
		web.ErrorCodes(http.StatusNotFound, "user_not_found"))
	huma.Patch(api, "/users/{id}", m.updateUserOp, tags("auth-users-update", "Change the roles of a user, disable or enable them"), admin,
		web.ErrorCodes(http.StatusNotFound, "user_not_found"))
	huma.Put(api, "/users/{id}/password", m.setPasswordOp, tags("auth-users-set-password", "Set the password of a user; ends their sessions"), admin,
		func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent }, web.ErrorCodes(http.StatusNotFound, "user_not_found"))

	if m.pages {
		f := r.Fiber()
		f.Get(SignInPath, web.Public(), m.signInPage)
		f.Post(SignInPath, web.Public(), signInLimit, web.OnRefusal(m.refusedSignIn), m.signInForm)
		f.Post(SignOutPath, web.Public(), m.signOutForm)
	}
}

// signInLimit is the rate limit of a sign-in, by the API and by the page:
// requests of one client address per minute, failed or not. The failures
// (AUTH__MAX_FAILURES, AUTH__MAX_IP_FAILURES) are counted apart, in
// PostgreSQL; this limit comes before them and before the password check,
// so that one address cannot keep the hashing of passwords busy — with
// sign-ins that succeed, or many at once before a failure is counted — and
// costs no database query once it is over. It is generous for the people behind
// one address and is in the routes command and the OpenAPI document.
var signInLimit = web.RateLimit(20, time.Minute, web.ByIP())

// facts is what an operation needs to know of its request beyond its
// input: the transport, the client, the session cookie. It is resolved
// from the request and is not part of the OpenAPI document.
type facts struct {
	tls       bool
	host      string
	userAgent string
	ip        string
	cookie    string // the value of CookieName
	local     string // the value of LocalCookieName
}

// humaRequest is a request of an operation as an authenticator sees it.
type humaRequest struct{ ctx huma.Context }

func (r humaRequest) Header(name string) string { return r.ctx.Header(name) }
func (r humaRequest) RemoteAddr() string        { return "" }
func (r humaRequest) Cookie(name string) string {
	cookies, err := http.ParseCookie(r.ctx.Header("Cookie"))
	if err != nil {
		return ""
	}
	for _, c := range cookies {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// SignInRequest is the body of the sign-in.
type SignInRequest struct {
	Email    string `json:"email" minLength:"1" maxLength:"254" doc:"The e-mail address of the account"`
	Password string `json:"password" minLength:"1" maxLength:"256" doc:"The password"`
}

type signInInput struct {
	Body SignInRequest
	f    facts
}

type userOutput struct {
	SetCookie string `header:"Set-Cookie" doc:"The session cookie"`
	Body      User
}

type noContentOutput struct {
	SetCookie string `header:"Set-Cookie" doc:"The removal of the session cookie"`
}

// Resolve implements huma.Resolver.
func (in *signInInput) Resolve(ctx huma.Context) []error {
	in.f = resolveFacts(ctx)
	return nil
}

// resolveFacts reads the facts of the request of an operation.
func resolveFacts(ctx huma.Context) facts {
	f := facts{
		tls:       ctx.TLS() != nil,
		host:      ctx.Host(),
		userAgent: ctx.Header("User-Agent"),
		ip:        web.ClientIP(ctx.Context()),
	}
	f.cookie = humaRequest{ctx}.Cookie(CookieName)
	f.local = humaRequest{ctx}.Cookie(LocalCookieName)
	return f
}

func (m *Module) signInOp(ctx context.Context, in *signInInput) (*userOutput, error) {
	previous := m.validID(in.f)
	u, id, expires, err := m.signIn(ctx, in.Body.Email, in.Body.Password, client{ip: in.f.ip, userAgent: in.f.userAgent, previous: previous})
	if err != nil {
		return nil, err
	}
	return &userOutput{SetCookie: m.cookieFor(id, m.insecureOK(in.f.tls, in.f.host), expires), Body: u}, nil
}

// validID is the session ID of the request when the module would read it.
func (m *Module) validID(f facts) string {
	return m.cookie(factsRequest(f))
}

// factsRequest is the request the facts were read from.
type factsRequest facts

func (r factsRequest) Header(name string) string {
	if name == "Host" {
		return r.host
	}
	return ""
}

func (r factsRequest) Cookie(name string) string {
	switch name {
	case CookieName:
		return r.cookie
	case LocalCookieName:
		return r.local
	}
	return ""
}

func (r factsRequest) RemoteAddr() string { return "" }

type factsInput struct{ f facts }

// Resolve implements huma.Resolver.
func (in *factsInput) Resolve(ctx huma.Context) []error {
	in.f = resolveFacts(ctx)
	return nil
}

func (m *Module) signOutOp(ctx context.Context, in *factsInput) (*noContentOutput, error) {
	if err := m.endSession(ctx, m.validID(in.f)); err != nil {
		return nil, err
	}
	if id, ok := auth.From(ctx); ok {
		m.log.InfoContext(ctx, "auth.signed_out", "target_user", id.UserID)
	}
	return &noContentOutput{SetCookie: m.cookieFor("", m.insecureOK(in.f.tls, in.f.host), time.Time{})}, nil
}

// Me is who is signed in.
type Me struct {
	ID     string   `json:"id" doc:"The ID of the user"`
	Email  string   `json:"email,omitempty" doc:"The e-mail address, when known"`
	Name   string   `json:"name,omitempty" doc:"The name, when known"`
	Roles  []string `json:"roles" doc:"The roles of the user, sorted"`
	Method string   `json:"method" doc:"How the user signed in: session, gateway, …"`
}

// MeResponse is the answer of GET /v1/auth/me: who is signed in, or no
// user at all — {} — when nobody is: an anonymous visitor, or a session
// that ended. It is never a 401: the operation is public.
type MeResponse struct {
	User *Me `json:"user,omitempty" doc:"Who is signed in; absent when nobody is"`
}

type meOutput struct{ Body MeResponse }

func (m *Module) meOp(ctx context.Context, _ *struct{}) (*meOutput, error) {
	id, ok := auth.From(ctx)
	if !ok {
		return &meOutput{}, nil
	}
	roles := id.Roles
	if roles == nil {
		roles = []string{}
	}
	return &meOutput{Body: MeResponse{User: &Me{ID: id.UserID, Email: id.Email, Name: id.Name, Roles: roles, Method: id.Method}}}, nil
}

// ChangePasswordRequest is the body of the change of one's password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"currentPassword" minLength:"1" maxLength:"256"`
	NewPassword     string `json:"newPassword" minLength:"1" maxLength:"256"`
}

type changePasswordInput struct {
	Body ChangePasswordRequest
	f    facts
}

// Resolve implements huma.Resolver.
func (in *changePasswordInput) Resolve(ctx huma.Context) []error {
	in.f = resolveFacts(ctx)
	return nil
}

func (m *Module) changePasswordOp(ctx context.Context, in *changePasswordInput) (*struct{}, error) {
	id, err := auth.Require(ctx)
	if err != nil {
		return nil, err
	}
	var hash string
	err = m.db.Conn(ctx).QueryRow(ctx, `SELECT password_hash FROM gosei_auth_users WHERE id = $1 AND deleted_at IS NULL`, id.UserID).Scan(&hash)
	if err != nil {
		if invalidUUID(err) || errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNoAccount
		}
		return nil, err
	}
	key := "account:" + id.UserID
	if err := m.checkAttempts(ctx, []string{key}); err != nil {
		return nil, err
	}
	ok, _, err := m.hasher.verify(ctx, in.Body.CurrentPassword, hash)
	if err != nil {
		return nil, err
	}
	if !ok {
		if err := m.fail(ctx, key, m.cfg.MaxFailures); err != nil {
			return nil, err
		}
		return nil, web.Invalid(web.FieldError("body.currentPassword", "is not your current password", nil))
	}
	var keep []byte
	if current := m.validID(in.f); current != "" {
		keep = hashID(current)
	}
	err = m.setPassword(ctx, id.UserID, in.Body.NewPassword, keep, false)
	return nil, fieldErrors(err, map[string]string{"password": "body.newPassword"})
}

type sessionsOutput struct{ Body []Session }

func (m *Module) sessionsOp(ctx context.Context, in *factsInput) (*sessionsOutput, error) {
	id, err := auth.Require(ctx)
	if err != nil {
		return nil, err
	}
	list, err := m.Sessions(ctx, id.UserID, m.validID(in.f))
	if err != nil {
		return nil, err
	}
	return &sessionsOutput{Body: list}, nil
}

type idInput struct {
	ID string `path:"id" format:"uuid"`
}

func (m *Module) revokeOp(ctx context.Context, in *idInput) (*struct{}, error) {
	id, err := auth.Require(ctx)
	if err != nil {
		return nil, err
	}
	return nil, m.RevokeSession(ctx, id.UserID, in.ID)
}

type usersInput struct {
	web.PageQuery
}

type usersOutput struct{ Body web.Page[User] }

func (m *Module) usersOp(ctx context.Context, in *usersInput) (*usersOutput, error) {
	page, err := m.Users(ctx, in.PageQuery)
	if err != nil {
		return nil, err
	}
	return &usersOutput{Body: page}, nil
}

// CreateUserRequest is the body of the creation of a user.
type CreateUserRequest struct {
	Email    string   `json:"email" minLength:"3" maxLength:"254"`
	Password string   `json:"password" minLength:"1" maxLength:"256"`
	Roles    []string `json:"roles,omitempty" doc:"The roles of the user; none by default"`
}

type createUserInput struct {
	Body CreateUserRequest
}

type createdOutput struct{ Body User }

func (m *Module) createUserOp(ctx context.Context, in *createUserInput) (*createdOutput, error) {
	u, err := m.CreateUser(ctx, in.Body.Email, in.Body.Password, in.Body.Roles)
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"email": "body.email", "roles": "body.roles", "password": "body.password"})
	}
	return &createdOutput{Body: u}, nil
}

func (m *Module) userOp(ctx context.Context, in *idInput) (*createdOutput, error) {
	u, err := m.User(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	return &createdOutput{Body: u}, nil
}

// UpdateUserRequest is the body of the change of a user.
type UpdateUserRequest struct {
	Roles    []string `json:"roles,omitempty" doc:"The new roles; absent: unchanged"`
	Disabled *bool    `json:"disabled,omitempty" doc:"Disable (ends their sessions) or enable the user; absent: unchanged"`
}

type updateUserInput struct {
	ID   string `path:"id" format:"uuid"`
	Body UpdateUserRequest
}

func (m *Module) updateUserOp(ctx context.Context, in *updateUserInput) (*createdOutput, error) {
	if id, ok := auth.From(ctx); ok && id.UserID == in.ID && in.Body.Disabled != nil && *in.Body.Disabled {
		return nil, web.Invalid(web.FieldError("body.disabled", "you cannot disable yourself", true))
	}
	var (
		u   User
		err error
	)
	err = m.db.Tx(ctx, func(ctx context.Context) error {
		if u, err = m.User(ctx, in.ID); err != nil {
			return err
		}
		if in.Body.Roles != nil {
			if u, err = m.SetRoles(ctx, in.ID, in.Body.Roles); err != nil {
				return err
			}
		}
		if in.Body.Disabled != nil {
			if u, err = m.SetDisabled(ctx, in.ID, *in.Body.Disabled); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"roles": "body.roles"})
	}
	return &createdOutput{Body: u}, nil
}

// SetPasswordRequest is the body of the setting of a user's password by
// an administrator.
type SetPasswordRequest struct {
	Password string `json:"password" minLength:"1" maxLength:"256"`
}

type setPasswordInput struct {
	ID   string `path:"id" format:"uuid"`
	Body SetPasswordRequest
}

func (m *Module) setPasswordOp(ctx context.Context, in *setPasswordInput) (*struct{}, error) {
	return nil, fieldErrors(m.SetPassword(ctx, in.ID, in.Body.Password), map[string]string{"password": "body.password"})
}

// fieldErrors turns the refusals of input into invalid input at the
// locations of the operation.
func fieldErrors(err error, at map[string]string) error {
	var pe *PasswordError
	if errors.As(err, &pe) {
		return web.Invalid(web.FieldError(at["password"], pe.Reason, nil))
	}
	var ie *InputError
	if errors.As(err, &ie) {
		return web.Invalid(web.FieldError(at[ie.Field], ie.Reason, nil))
	}
	return err
}

// --- pages ------------------------------------------------------------------

// The paths and the template of the pages of WithPages.
const (
	SignInPath     = "/sign-in"
	SignOutPath    = "/sign-out"
	SignInTemplate = "sign-in"
)

// SignInPage is what the template SignInTemplate is rendered with.
type SignInPage struct {
	Email string // what was typed, to show again
	Error string // why the sign-in failed, for a person, or ""
	Next  string // where to go after signing in: a path of the site
	// RetryAfter is the seconds to wait before signing in again, when the
	// sign-ins of the address are over their limit (429 rate_limited); 0
	// otherwise. Error says it already, in words.
	RetryAfter int
}

func (m *Module) signInPage(c fiber.Ctx) error {
	next := web.LocalPath(c.Query("next"))
	if _, ok := auth.From(c.Context()); ok {
		return c.Redirect().Status(fiber.StatusSeeOther).To(next)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Render(SignInTemplate, SignInPage{Next: next})
}

func (m *Module) signInForm(c fiber.Ctx) error {
	next := web.LocalPath(c.FormValue("next"))
	email := c.FormValue("email")
	_, err := m.SignIn(c, email, c.FormValue("password"))
	if err == nil {
		return c.Redirect().Status(fiber.StatusSeeOther).To(next)
	}
	var p *web.Problem
	if !errors.As(err, &p) {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(p.Status).Render(SignInTemplate, SignInPage{Email: email, Error: p.Detail, Next: next})
}

// refusedSignIn is the sign-in page again for a sign-in refused before the
// password is checked: over the rate limit of the sign-ins of an address,
// with how long to wait, in words a person reads.
func (m *Module) refusedSignIn(c fiber.Ctx, p *web.Problem) error {
	page := SignInPage{Email: c.FormValue("email"), Error: p.Detail, Next: web.LocalPath(c.FormValue("next"))}
	if p.Code == web.CodeRateLimited {
		page.RetryAfter, _ = strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
		page.Error = "Too many sign-ins from this address. Try again in " + waitWords(page.RetryAfter) + "."
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(p.Status).Render(SignInTemplate, page)
}

// waitWords says a wait of seconds as a person reads it: "1 second", "45
// seconds", "2 minutes" (rounded up from a minute on), "a moment" when it
// is not known.
func waitWords(seconds int) string {
	switch {
	case seconds <= 0:
		return "a moment"
	case seconds == 1:
		return "1 second"
	case seconds < 60:
		return strconv.Itoa(seconds) + " seconds"
	case seconds == 60:
		return "1 minute"
	}
	return strconv.Itoa((seconds+59)/60) + " minutes"
}

func (m *Module) signOutForm(c fiber.Ctx) error {
	if err := m.SignOut(c); err != nil {
		return err
	}
	return c.Redirect().Status(fiber.StatusSeeOther).To("/")
}

// SignIn signs a person in from a page of the application — the handler of
// a sign-in form — and sets the session cookie on the response. It returns
// the user, or ErrInvalidCredentials or ErrTooManyAttempts to show on the
// form.
//
//	func (h *Handler) SignIn(c fiber.Ctx) error {
//		if _, err := h.accounts.SignIn(c, c.FormValue("email"), c.FormValue("password")); err != nil {
//			return h.form(c, err) // the page again, with the message
//		}
//		return c.Redirect().Status(fiber.StatusSeeOther).To(web.LocalPath(c.Query("next")))
//	}
func (m *Module) SignIn(c fiber.Ctx, email, password string) (User, error) {
	ctx := c.Context()
	f := m.fiberFacts(c)
	u, id, expires, err := m.signIn(ctx, email, password, client{ip: f.ip, userAgent: f.userAgent, previous: m.validID(f)})
	if err != nil {
		return User{}, err
	}
	c.Response().Header.Add("Set-Cookie", m.cookieFor(id, m.insecureOK(f.tls, f.host), expires))
	return u, nil
}

// SignOut ends the session of the request, if any, and removes the cookie
// — the handler of a sign-out form.
func (m *Module) SignOut(c fiber.Ctx) error {
	f := m.fiberFacts(c)
	if err := m.endSession(c.Context(), m.validID(f)); err != nil {
		return err
	}
	c.Response().Header.Add("Set-Cookie", m.cookieFor("", m.insecureOK(f.tls, f.host), time.Time{}))
	return nil
}

func (m *Module) fiberFacts(c fiber.Ctx) facts {
	f := facts{
		tls:       c.RequestCtx().IsTLS(),
		host:      string(c.Request().Host()),
		userAgent: c.Get(fiber.HeaderUserAgent),
		ip:        web.ClientIP(c.Context()),
		cookie:    c.Cookies(CookieName),
		local:     c.Cookies(LocalCookieName),
	}
	return f
}
