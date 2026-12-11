package session

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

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
		web.ErrorCodes(http.StatusUnauthorized, "invalid_credentials"), web.ErrorCodes(http.StatusTooManyRequests, "too_many_attempts"),
		web.ErrorCodes(http.StatusForbidden, "email_not_verified"))
	huma.Post(api, "/sign-out", m.signOutOp, tags("auth-sign-out", "Sign out: end the session of this browser"), web.Public(),
		func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent })
	// Public: asking who is signed in is how a page learns that nobody is,
	// which is an answer, not a refusal.
	huma.Get(api, "/me", m.meOp, tags("auth-me", "Who is signed in, if anybody"), web.Public())
	huma.Patch(api, "/me", m.updateMeOp, tags("auth-me-update", "Change one's display name"), web.SignedIn(),
		web.ErrorCodes(http.StatusForbidden, "no_account"))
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
		web.ErrorCodes(http.StatusNotFound, "user_not_found"), web.ErrorCodes(http.StatusConflict, "last_admin"))
	huma.Put(api, "/users/{id}/password", m.setPasswordOp, tags("auth-users-set-password", "Set the password of a user; ends their sessions"), admin,
		func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent }, web.ErrorCodes(http.StatusNotFound, "user_not_found"))

	// The flows, each registered only while it is switched on: a flow that
	// is off is not in the routes, the OpenAPI document or the frontend's
	// types, and its paths answer 404.
	if m.cfg.SignUp == SignUpOpen {
		huma.Post(api, "/sign-up", m.signUpOp, tags("auth-sign-up", "Sign up; the address is verified by a link sent to it"), web.Public(), mailLimit, status(http.StatusAccepted))
		huma.Post(api, "/verify", m.verifyOp, tags("auth-verify", "Verify the address of a sign-up with the token of its link"), web.Public(), linkLimit,
			status(http.StatusNoContent), web.ErrorCodes(http.StatusBadRequest, "invalid_token"))
	}
	if m.invitations() {
		huma.Post(api, "/invitations/accept", m.acceptInvitationOp, tags("auth-invitations-accept", "Accept an invitation with the token of its link: set a password and sign in"), web.Public(), linkLimit,
			web.ErrorCodes(http.StatusBadRequest, "invalid_token"), web.ErrorCodes(http.StatusConflict, "email_taken"))
		huma.Get(api, "/invitations", m.invitationsOp, tags("auth-invitations-list", "List the invitations whose links still work"), admin)
		huma.Post(api, "/invitations", m.inviteOp, tags("auth-invitations-create", "Invite an address with roles; inviting it again replaces the invitation"), admin,
			status(http.StatusCreated), web.ErrorCodes(http.StatusConflict, "email_taken"))
		huma.Delete(api, "/invitations/{id}", m.revokeInvitationOp, tags("auth-invitations-revoke", "Revoke an invitation: its link dies"), admin,
			status(http.StatusNoContent), web.ErrorCodes(http.StatusNotFound, "invitation_not_found"))
	}
	if m.cfg.PasswordReset {
		huma.Post(api, "/password-reset", m.requestResetOp, tags("auth-password-reset-request", "Ask for a link that sets a new password, sent to the address"), web.Public(), mailLimit,
			status(http.StatusAccepted))
		huma.Post(api, "/password-reset/confirm", m.resetOp, tags("auth-password-reset", "Set a new password with the token of a reset link, and sign in; ends every other session"), web.Public(), linkLimit,
			web.ErrorCodes(http.StatusBadRequest, "invalid_token"))
	}

	if m.pages {
		m.pageRoutes(r.Fiber())
	}
}

// status sets the status of an operation's success.
func status(code int) func(*huma.Operation) {
	return func(op *huma.Operation) { op.DefaultStatus = code }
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

// mailLimit is the rate limit of what sends a mail to an address anybody
// types — a sign-up, a request for a password reset: requests of one client
// address per hour. Each address gets one link a minute at most besides.
// linkLimit is the one of what takes the token of a link and sets a
// password: like the sign-in, it hashes one.
var (
	mailLimit = web.RateLimit(10, time.Hour, web.ByIP())
	linkLimit = web.RateLimit(20, time.Minute, web.ByIP())
)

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
	return nil, m.changePassword(ctx, in.Body.CurrentPassword, in.Body.NewPassword, m.validID(in.f))
}

// UpdateMeRequest is the body of the change of one's display name.
type UpdateMeRequest struct {
	Name string `json:"name" maxLength:"100" doc:"The display name; empty for none, when one's e-mail address is shown"`
}

type updateMeInput struct {
	Body UpdateMeRequest
}

func (m *Module) updateMeOp(ctx context.Context, in *updateMeInput) (*createdOutput, error) {
	u, err := m.updateMe(ctx, in.Body.Name)
	if err != nil {
		return nil, err
	}
	return &createdOutput{Body: u}, nil
}

// updateMe sets the display name of the user signed in in ctx.
func (m *Module) updateMe(ctx context.Context, name string) (User, error) {
	id, err := auth.Require(ctx)
	if err != nil {
		return User{}, err
	}
	u, err := m.SetName(ctx, id.UserID, name)
	if errors.Is(err, ErrUserNotFound) {
		return User{}, ErrNoAccount
	}
	return u, fieldErrors(err, map[string]string{"name": "body.name"})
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
	Name     string   `json:"name,omitempty" maxLength:"100" doc:"The display name; none by default"`
	Roles    []string `json:"roles,omitempty" doc:"The roles of the user; none by default"`
}

type createUserInput struct {
	Body CreateUserRequest
}

type createdOutput struct{ Body User }

func (m *Module) createUserOp(ctx context.Context, in *createUserInput) (*createdOutput, error) {
	u, err := m.createUser(ctx, in.Body.Email, in.Body.Name, in.Body.Password, in.Body.Roles)
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"email": "body.email", "name": "body.name", "roles": "body.roles", "password": "body.password"})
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
	Name     *string  `json:"name,omitempty" maxLength:"100" doc:"The new display name, empty for none; absent: unchanged"`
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
		// The roles and the state first: they lock the rows of the
		// administrators, in one order, before the row of the user.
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
		if in.Body.Name != nil {
			if u, err = m.SetName(ctx, in.ID, *in.Body.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"roles": "body.roles", "name": "body.name"})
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

// --- the flows ----------------------------------------------------------------

// SignUpRequest is the body of a sign-up.
type SignUpRequest struct {
	Email    string `json:"email" minLength:"1" maxLength:"254" doc:"The e-mail address; the link that verifies it is sent there"`
	Password string `json:"password" minLength:"1" maxLength:"256"`
	Name     string `json:"name,omitempty" maxLength:"100" doc:"The display name; none by default"`
}

type signUpInput struct {
	Body SignUpRequest
}

// signUpOp answers 202 alike for every address: whether it is new or has
// an account is told to the owner of the address, by the link sent there.
func (m *Module) signUpOp(ctx context.Context, in *signUpInput) (*struct{}, error) {
	err := m.SignUp(ctx, in.Body.Email, in.Body.Password, in.Body.Name)
	return nil, fieldErrors(err, map[string]string{"email": "body.email", "name": "body.name", "password": "body.password"})
}

// TokenRequest is the body of what takes the token of a link alone.
type TokenRequest struct {
	Token string `json:"token" minLength:"1" maxLength:"128" doc:"The token of the link: its parameter token"`
}

type tokenInput struct {
	Body TokenRequest
}

func (m *Module) verifyOp(ctx context.Context, in *tokenInput) (*struct{}, error) {
	_, err := m.Verify(ctx, in.Body.Token)
	return nil, err
}

// AcceptInvitationRequest is the body of the acceptance of an invitation.
type AcceptInvitationRequest struct {
	Token    string `json:"token" minLength:"1" maxLength:"128" doc:"The token of the link of the invitation"`
	Password string `json:"password" minLength:"1" maxLength:"256" doc:"The password the person chooses"`
	Name     string `json:"name,omitempty" maxLength:"100" doc:"The display name; absent or empty: the one of the invitation"`
}

type acceptInvitationInput struct {
	Body AcceptInvitationRequest
	f    facts
}

// Resolve implements huma.Resolver.
func (in *acceptInvitationInput) Resolve(ctx huma.Context) []error {
	in.f = resolveFacts(ctx)
	return nil
}

func (m *Module) acceptInvitationOp(ctx context.Context, in *acceptInvitationInput) (*userOutput, error) {
	u, id, expires, err := m.acceptInvitation(ctx, in.Body.Token, in.Body.Name, in.Body.Password, client{ip: in.f.ip, userAgent: in.f.userAgent, previous: m.validID(in.f)})
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"name": "body.name", "password": "body.password"})
	}
	return &userOutput{SetCookie: m.cookieFor(id, m.insecureOK(in.f.tls, in.f.host), expires), Body: u}, nil
}

type invitationsOutput struct{ Body []Invitation }

func (m *Module) invitationsOp(ctx context.Context, _ *struct{}) (*invitationsOutput, error) {
	list, err := m.Invitations(ctx)
	if err != nil {
		return nil, err
	}
	return &invitationsOutput{Body: list}, nil
}

// InviteRequest is the body of an invitation.
type InviteRequest struct {
	Email string   `json:"email" minLength:"3" maxLength:"254" doc:"The address to invite; the link is sent there"`
	Name  string   `json:"name,omitempty" maxLength:"100" doc:"The display name to offer; the person may change it"`
	Roles []string `json:"roles,omitempty" doc:"The roles the person gets — only roles the inviter has; none by default"`
}

type inviteInput struct {
	Body InviteRequest
}

type invitationOutput struct{ Body Invitation }

func (m *Module) inviteOp(ctx context.Context, in *inviteInput) (*invitationOutput, error) {
	inv, err := m.Invite(ctx, in.Body.Email, in.Body.Name, in.Body.Roles)
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"email": "body.email", "name": "body.name", "roles": "body.roles"})
	}
	return &invitationOutput{Body: inv}, nil
}

func (m *Module) revokeInvitationOp(ctx context.Context, in *idInput) (*struct{}, error) {
	return nil, m.RevokeInvitation(ctx, in.ID)
}

// PasswordResetRequest is the body of the request for a reset link.
type PasswordResetRequest struct {
	Email string `json:"email" minLength:"1" maxLength:"254" doc:"The address of the account; the link is sent there when it has one"`
}

type passwordResetRequestInput struct {
	Body PasswordResetRequest
}

// requestResetOp answers 202 alike for every address.
func (m *Module) requestResetOp(ctx context.Context, in *passwordResetRequestInput) (*struct{}, error) {
	return nil, m.RequestPasswordReset(ctx, in.Body.Email)
}

// ResetPasswordRequest is the body of the setting of a new password with a
// reset link.
type ResetPasswordRequest struct {
	Token    string `json:"token" minLength:"1" maxLength:"128" doc:"The token of the reset link"`
	Password string `json:"password" minLength:"1" maxLength:"256" doc:"The new password"`
}

type resetPasswordInput struct {
	Body ResetPasswordRequest
	f    facts
}

// Resolve implements huma.Resolver.
func (in *resetPasswordInput) Resolve(ctx huma.Context) []error {
	in.f = resolveFacts(ctx)
	return nil
}

func (m *Module) resetOp(ctx context.Context, in *resetPasswordInput) (*userOutput, error) {
	u, id, expires, err := m.resetPassword(ctx, in.Body.Token, in.Body.Password, client{ip: in.f.ip, userAgent: in.f.userAgent, previous: m.validID(in.f)})
	if err != nil {
		return nil, fieldErrors(err, map[string]string{"password": "body.password"})
	}
	return &userOutput{SetCookie: m.cookieFor(id, m.insecureOK(in.f.tls, in.f.host), expires), Body: u}, nil
}
