package session

import (
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
)

// The paths of the sign-in and the sign-out, and the templates of the pages
// of WithPages: the templates of the site, in its directory auth/
// (templates/auth/sign-in.html is "auth/sign-in"), or at the top of the
// templates of a site generated before that layout
// (internal/site/templates/sign-in.html is "sign-in"). The paths of the
// pages of the flows are those of the links (SignUpPath, …).
const (
	SignInPath  = "/sign-in"
	SignOutPath = "/sign-out"

	SignInTemplate         = "sign-in"
	SignUpTemplate         = "sign-up"
	VerifyTemplate         = "verify"
	InvitationTemplate     = "invitation"
	ForgotPasswordTemplate = "forgot-password"
	ResetPasswordTemplate  = "reset-password"
	AccountTemplate        = "account"
)

// templateDir is the directory of the templates of the pages of WithPages
// among the templates of the site.
const templateDir = "auth/"

// template is the name the site gives the template of a page of WithPages:
// auth/<name>, or <name> in a site of the earlier layout, which has it at
// the top of its templates.
func (m *Module) template(name string) string {
	if m.views != nil && !m.views.Has(templateDir+name) && m.views.Has(name) {
		return name
	}
	return templateDir + name
}

// has reports whether the site has the template of a page, in either place.
func (m *Module) has(name string) bool {
	return m.views.Has(templateDir+name) || m.views.Has(name)
}

// pageRoutes registers the pages of WithPages: the sign-in and the
// sign-out, the account page when the site has its template, and the pages
// of the flows that are switched on.
func (m *Module) pageRoutes(f fiber.Router) {
	f.Get(SignInPath, web.Public(), m.signInPage)
	f.Post(SignInPath, web.Public(), signInLimit, web.OnRefusal(m.refusedSignIn), m.signInForm)
	f.Post(SignOutPath, web.Public(), m.signOutForm)
	// The account page of a site of v0.7.0, which has no template for it,
	// is not served, rather than failing.
	if m.views != nil && m.has(AccountTemplate) {
		f.Get(AccountPath, web.SignedIn(), m.accountPage)
		f.Post(AccountPath, web.SignedIn(), m.accountNameForm)
		f.Post(AccountPath+"/password", web.SignedIn(), m.accountPasswordForm)
	}
	if m.cfg.SignUp == SignUpOpen {
		f.Get(SignUpPath, web.Public(), m.signUpPage)
		f.Post(SignUpPath, web.Public(), mailLimit, m.signUpForm)
		f.Get(VerifyPath, web.Public(), m.verifyPage)
		f.Post(VerifyPath, web.Public(), linkLimit, m.verifyForm)
	}
	if m.invitations() {
		f.Get(InvitationPath, web.Public(), m.invitationPage)
		f.Post(InvitationPath, web.Public(), linkLimit, m.invitationForm)
	}
	if m.cfg.PasswordReset {
		f.Get(ForgotPasswordPath, web.Public(), m.forgotPasswordPage)
		f.Post(ForgotPasswordPath, web.Public(), mailLimit, m.forgotPasswordForm)
		f.Get(ResetPasswordPath, web.Public(), m.resetPasswordPage)
		f.Post(ResetPasswordPath, web.Public(), linkLimit, m.resetPasswordForm)
	}
}

// flowPage is a page of a flow and its template.
type flowPage struct{ path, template string }

// flowPages are the pages of the flows that are switched on.
func (m *Module) flowPages() []flowPage {
	var out []flowPage
	if m.cfg.SignUp == SignUpOpen {
		out = append(out, flowPage{SignUpPath, SignUpTemplate}, flowPage{VerifyPath, VerifyTemplate})
	}
	if m.invitations() {
		out = append(out, flowPage{InvitationPath, InvitationTemplate})
	}
	if m.cfg.PasswordReset {
		out = append(out, flowPage{ForgotPasswordPath, ForgotPasswordTemplate}, flowPage{ResetPasswordPath, ResetPasswordTemplate})
	}
	return out
}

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
	return c.Render(m.template(SignInTemplate), SignInPage{Next: next})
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
	return c.Status(p.Status).Render(m.template(SignInTemplate), SignInPage{Email: email, Error: p.Detail, Next: next})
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
	return c.Status(p.Status).Render(m.template(SignInTemplate), page)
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

// --- the pages of the flows ----------------------------------------------------
//
// Each form is the body of the operation of the API that does the same,
// bound and checked by view.Submit: the refusals are the API's, at the
// fields of the form. The texts are the site's templates', which the
// application translates like the rest of its pages.

// SignUpPage is what the template SignUpTemplate is rendered with.
type SignUpPage struct {
	Form view.Form // email, password, name: SignUpRequest
	// Sent: the sign-up is made — say that a link was sent to the address,
	// and that the account signs in once it is followed. Nothing tells
	// whether the address was new.
	Sent              bool
	MinPasswordLength int
}

// VerifyPage is what the template VerifyTemplate is rendered with: a form
// with the token of the link (hidden) and a button that verifies — never
// the opening of the link itself, which a mail scanner may do.
type VerifyPage struct {
	Form view.Form // token: TokenRequest; .Form.Error "token" when the link is invalid
	Done bool      // the address is verified: the account signs in now
}

// InvitationPage is what the template InvitationTemplate is rendered with.
type InvitationPage struct {
	Form              view.Form // token (hidden), name, password: AcceptInvitationRequest
	Email             string    // the address invited; "" when the link is invalid, used or expired
	MinPasswordLength int
}

// ForgotPasswordPage is what the template ForgotPasswordTemplate is
// rendered with.
type ForgotPasswordPage struct {
	Form view.Form // email: PasswordResetRequest
	// Sent: the request is made — say that a link was sent if the address
	// has an account. Nothing tells whether it has one.
	Sent bool
}

// ResetPasswordPage is what the template ResetPasswordTemplate is rendered
// with.
type ResetPasswordPage struct {
	Form              view.Form // token (hidden), password: ResetPasswordRequest
	MinPasswordLength int
}

// AccountPage is what the template AccountTemplate is rendered with: the
// signed-in user's own account, with two forms.
type AccountPage struct {
	User              User
	Name              view.Form // name: UpdateMeRequest, posted to AccountPath
	Password          view.Form // currentPassword, newPassword: ChangePasswordRequest, posted to AccountPath + "/password"
	Saved             string    // "name" or "password" after a change was saved, or ""
	MinPasswordLength int
}

// linkPage sets the headers of a page opened by a link with a token: the
// token stays out of the caches and of the Referer of what the page loads.
func linkPage(c fiber.Ctx) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderReferrerPolicy, "no-referrer")
}

// tokenField turns an invalid token into a refusal of the field token of
// the form, which the page shows.
func tokenField(err error) error {
	if errors.Is(err, ErrInvalidToken) {
		var p *web.Problem
		errors.As(err, &p)
		return web.Invalid(web.FieldError("body.token", p.Detail, nil))
	}
	return err
}

func (m *Module) signUpPage(c fiber.Ctx) error {
	if _, ok := auth.From(c.Context()); ok {
		return c.Redirect().Status(fiber.StatusSeeOther).To("/")
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Render(m.template(SignUpTemplate), SignUpPage{Sent: c.Query("sent") != "", MinPasswordLength: m.cfg.MinPasswordLength})
}

func (m *Module) signUpForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *signUpInput) (string, error) {
		err := m.SignUp(c.Context(), in.Body.Email, in.Body.Password, in.Body.Name)
		return SignUpPath + "?sent=1", fieldErrors(err, map[string]string{"email": "body.email", "name": "body.name", "password": "body.password"})
	}, func(form view.Form) error {
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.Render(m.template(SignUpTemplate), SignUpPage{Form: form, MinPasswordLength: m.cfg.MinPasswordLength})
	})
}

func (m *Module) verifyPage(c fiber.Ctx) error {
	linkPage(c)
	return c.Render(m.template(VerifyTemplate), VerifyPage{Form: view.FormOf(TokenRequest{Token: c.Query("token")}), Done: c.Query("done") != ""})
}

func (m *Module) verifyForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *tokenInput) (string, error) {
		_, err := m.Verify(c.Context(), in.Body.Token)
		return VerifyPath + "?done=1", tokenField(err)
	}, func(form view.Form) error {
		linkPage(c)
		return c.Render(m.template(VerifyTemplate), VerifyPage{Form: form})
	})
}

func (m *Module) invitationPage(c fiber.Ctx) error {
	linkPage(c)
	token := c.Query("token")
	page := InvitationPage{MinPasswordLength: m.cfg.MinPasswordLength}
	in, err := m.invitationByToken(c.Context(), token)
	switch {
	case err == nil:
		page.Email = in.Email
	case !errors.Is(err, ErrInvalidToken):
		return err
	}
	page.Form = view.FormOf(AcceptInvitationRequest{Token: token, Name: in.Name})
	return c.Render(m.template(InvitationTemplate), page)
}

func (m *Module) invitationForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *acceptInvitationInput) (string, error) {
		_, err := m.AcceptInvitation(c, in.Body.Token, in.Body.Name, in.Body.Password)
		return "/", tokenField(fieldErrors(err, map[string]string{"name": "body.name", "password": "body.password"}))
	}, func(form view.Form) error {
		linkPage(c)
		page := InvitationPage{Form: form, MinPasswordLength: m.cfg.MinPasswordLength}
		if in, err := m.invitationByToken(c.Context(), form.Value("token")); err == nil {
			page.Email = in.Email
		}
		return c.Render(m.template(InvitationTemplate), page)
	})
}

func (m *Module) forgotPasswordPage(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Render(m.template(ForgotPasswordTemplate), ForgotPasswordPage{Sent: c.Query("sent") != ""})
}

func (m *Module) forgotPasswordForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *passwordResetRequestInput) (string, error) {
		return ForgotPasswordPath + "?sent=1", m.RequestPasswordReset(c.Context(), in.Body.Email)
	}, func(form view.Form) error {
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.Render(m.template(ForgotPasswordTemplate), ForgotPasswordPage{Form: form})
	})
}

func (m *Module) resetPasswordPage(c fiber.Ctx) error {
	linkPage(c)
	return c.Render(m.template(ResetPasswordTemplate), ResetPasswordPage{Form: view.FormOf(ResetPasswordRequest{Token: c.Query("token")}), MinPasswordLength: m.cfg.MinPasswordLength})
}

func (m *Module) resetPasswordForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *resetPasswordInput) (string, error) {
		_, err := m.ResetPassword(c, in.Body.Token, in.Body.Password)
		return "/", tokenField(fieldErrors(err, map[string]string{"password": "body.password"}))
	}, func(form view.Form) error {
		linkPage(c)
		return c.Render(m.template(ResetPasswordTemplate), ResetPasswordPage{Form: form, MinPasswordLength: m.cfg.MinPasswordLength})
	})
}

// account renders the account page of the signed-in user with the forms.
func (m *Module) account(c fiber.Ctx, name, password view.Form) error {
	id, err := auth.Require(c.Context())
	if err != nil {
		return err
	}
	u, err := m.User(c.Context(), id.UserID)
	if errors.Is(err, ErrUserNotFound) {
		return ErrNoAccount
	}
	if err != nil {
		return err
	}
	if !name.Refused() {
		name = view.FormOf(UpdateMeRequest{Name: u.Name})
	}
	page := AccountPage{User: u, Name: name, Password: password, MinPasswordLength: m.cfg.MinPasswordLength}
	if !name.Refused() && !password.Refused() {
		switch s := c.Query("saved"); s {
		case "name", "password":
			page.Saved = s
		}
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Render(m.template(AccountTemplate), page)
}

func (m *Module) accountPage(c fiber.Ctx) error { return m.account(c, view.Form{}, view.Form{}) }

func (m *Module) accountNameForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *updateMeInput) (string, error) {
		_, err := m.updateMe(c.Context(), in.Body.Name)
		return AccountPath + "?saved=name", err
	}, func(form view.Form) error { return m.account(c, form, view.Form{}) })
}

func (m *Module) accountPasswordForm(c fiber.Ctx) error {
	return view.Submit(c, func(in *changePasswordInput) (string, error) {
		return AccountPath + "?saved=password", m.ChangePassword(c, in.Body.CurrentPassword, in.Body.NewPassword)
	}, func(form view.Form) error { return m.account(c, view.Form{}, form) })
}
