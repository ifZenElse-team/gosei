package session_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/events/eventstest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

const baseURL = "https://app.example.com"

// outbox is a sender of links that keeps them: the application's mail.
type outbox struct {
	mu    sync.Mutex
	links []session.Link
}

func (o *outbox) send(_ context.Context, l session.Link) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.links = append(o.links, l)
	return nil
}

// all returns the links sent so far.
func (o *outbox) all() []session.Link {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]session.Link(nil), o.links...)
}

// last returns the last link sent to the address, failing without one.
func (o *outbox) last(t *testing.T, to string) session.Link {
	t.Helper()
	all := o.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].To == to {
			return all[i]
		}
	}
	t.Fatalf("no link was sent to %s: %+v", to, all)
	return session.Link{}
}

// token is the token of a link.
func token(t *testing.T, l session.Link) string {
	t.Helper()
	u, err := url.Parse(l.URL)
	if err != nil || u.Query().Get("token") == "" {
		t.Fatalf("a link without a token: %q", l.URL)
	}
	return u.Query().Get("token")
}

// flows runs the accounts with the flows of cfg on, a base URL and a
// sender that keeps the links.
func flows(t *testing.T, cfg session.Config) (*fixture, *outbox) {
	t.Helper()
	cfg.LocalHTTP, cfg.BaseURL = true, baseURL
	box := &outbox{}
	return setup(t, cfg, session.WithSender(box.send)), box
}

func TestTheFlowsAreOffByDefault(t *testing.T) {
	f := setup(t, dev())
	f.user("root@example.com", "admin")
	admin := f.c.NewBrowser()
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)
	for _, call := range []struct{ method, path string }{
		{"POST", "/v1/auth/sign-up"}, {"POST", "/v1/auth/verify"}, {"POST", "/v1/auth/invitations/accept"},
		{"POST", "/v1/auth/password-reset"}, {"POST", "/v1/auth/password-reset/confirm"},
		{"GET", "/v1/auth/invitations"}, {"POST", "/v1/auth/invitations"},
	} {
		admin.Do(call.method, call.path, map[string]any{"email": "x@example.com", "token": "x", "password": password}).RequireStatus(http.StatusNotFound)
	}
	ctx := context.Background()
	if err := f.m.SignUp(ctx, "x@example.com", password, ""); err == nil || !strings.Contains(err.Error(), "AUTH__SIGN_UP=open") {
		t.Errorf("SignUp while closed: %v", err)
	}
	if _, err := f.m.Invite(ctx, "x@example.com", "", nil); err == nil || !strings.Contains(err.Error(), "AUTH__SIGN_UP=invitation") {
		t.Errorf("Invite while closed: %v", err)
	}
	if err := f.m.RequestPasswordReset(ctx, "root@example.com"); err == nil || !strings.Contains(err.Error(), "AUTH__PASSWORD_RESET") {
		t.Errorf("RequestPasswordReset while off: %v", err)
	}

	// Nor are they in the routes or the OpenAPI document.
	for _, cfg := range []session.Config{dev(), {SignUp: session.SignUpOpen, PasswordReset: true, BaseURL: baseURL, LogLinks: true}} {
		var out bytes.Buffer
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
		db := data.New(datatest.Config(t))
		app.Use(db, session.New(db, cfg), web.New(web.Config{}))
		if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
			t.Fatal(err)
		}
		on := cfg.SignUp == session.SignUpOpen
		for _, id := range []string{"auth-sign-up", "auth-verify", "auth-invitations-accept", "auth-invitations-create", "auth-password-reset-request", "auth-password-reset"} {
			if strings.Contains(out.String(), id+" ") != on {
				t.Errorf("SignUp=%q: %s listed: %v\n%s", cfg.SignUp, id, !on, out.String())
			}
		}
	}
}

func TestAFlowThatSendsLinksNeedsAnAddressAndASender(t *testing.T) {
	db := data.New(datatest.Config(t))
	ctx := context.Background()
	for _, c := range []struct {
		cfg  session.Config
		opts []session.Option
		want string
	}{
		{session.Config{SignUp: session.SignUpInvitation}, nil, "set AUTH__BASE_URL"},
		{session.Config{PasswordReset: true, BaseURL: baseURL}, nil, "session.WithSender"},
		{session.Config{SignUp: session.SignUpOpen, BaseURL: baseURL, LogLinks: true}, nil, ""},
		{session.Config{SignUp: session.SignUpOpen, BaseURL: baseURL}, []session.Option{session.WithSender((&outbox{}).send)}, ""},
		{session.Config{}, nil, ""},
	} {
		err := session.New(db, c.cfg, c.opts...).Start(ctx)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v, want %q", c.cfg, err, c.want)
		}
	}
	for _, bad := range []session.Config{{SignUp: "anybody"}, {BaseURL: "app.example.com"}, {BaseURL: "https://app.example.com/?x=1"}} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v is valid", bad)
		}
	}
}

func TestInvitation(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpInvitation})
	f.user("root@example.com", "admin", "editor")
	admin := f.c.NewBrowser()
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)

	var inv session.Invitation
	admin.Post("/v1/auth/invitations", map[string]any{"email": "ann@example.com", "name": "Ann", "roles": []string{"editor"}}).
		RequireStatus(http.StatusCreated).JSON(&inv)
	first := box.last(t, "ann@example.com")
	if first.Kind != session.LinkInvitation || first.Name != "Ann" || !strings.HasPrefix(first.URL, baseURL+session.InvitationPath+"?token=") ||
		!first.ExpiresAt.Equal(f.clock.now().Add(session.InvitationLifetime)) {
		t.Errorf("the link: %+v", first)
	}
	var list []session.Invitation
	admin.Get("/v1/auth/invitations").RequireStatus(http.StatusOK).JSON(&list)
	if len(list) != 1 || list[0].ID != inv.ID || list[0].Roles[0] != "editor" || list[0].InvitedBy == "" {
		t.Errorf("pending: %+v", list)
	}

	// Inviting again replaces the invitation: the first link dies.
	admin.Post("/v1/auth/invitations", map[string]any{"email": "ANN@example.com", "name": "Ann", "roles": []string{"editor"}}).RequireStatus(http.StatusCreated)
	second := box.last(t, "ANN@example.com")
	ann := f.c.NewBrowser()
	ann.Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, first), "password": password}).RequireProblem(http.StatusBadRequest, "invalid_token")

	// A weak password is refused before the link is used up.
	ann.Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, second), "password": "short"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	var u session.User
	res := ann.Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, second), "password": password}).RequireStatus(http.StatusOK)
	res.JSON(&u)
	if u.Email != "ANN@example.com" || u.Name != "Ann" || strings.Join(u.Roles, ",") != "editor" || parseSetCookie(t, res).Value == "" {
		t.Errorf("accepted: %+v", u)
	}
	var me session.MeResponse
	ann.Get("/v1/auth/me").JSON(&me)
	if me.User == nil || me.User.ID != u.ID || me.User.Name != "Ann" {
		t.Errorf("signed in as %+v", me.User)
	}
	f.c.NewBrowser().Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, second), "password": password}).RequireProblem(http.StatusBadRequest, "invalid_token")
	if e := eventstest.Published[session.UserCreated](f.rec); len(e) != 2 || e[1].Source != session.SourceInvitation || e[1].Name != "Ann" {
		t.Errorf("UserCreated: %+v", e)
	}

	// An address with an account is not invited; a revoked or expired
	// invitation is dead.
	admin.Post("/v1/auth/invitations", map[string]any{"email": "ann@example.com"}).RequireProblem(http.StatusConflict, "email_taken")
	admin.Post("/v1/auth/invitations", map[string]any{"email": "bob@example.com"}).RequireStatus(http.StatusCreated).JSON(&inv)
	admin.Delete("/v1/auth/invitations/" + inv.ID).RequireStatus(http.StatusNoContent)
	admin.Delete("/v1/auth/invitations/"+inv.ID).RequireProblem(http.StatusNotFound, "invitation_not_found")
	f.c.NewBrowser().Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, box.last(t, "bob@example.com")), "password": password}).
		RequireProblem(http.StatusBadRequest, "invalid_token")
	admin.Post("/v1/auth/invitations", map[string]any{"email": "carol@example.com"}).RequireStatus(http.StatusCreated)
	f.clock.advance(session.InvitationLifetime)
	f.c.NewBrowser().Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, box.last(t, "carol@example.com")), "password": password}).
		RequireProblem(http.StatusBadRequest, "invalid_token")
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK) // a week later
	admin.Get("/v1/auth/invitations").JSON(&list)
	if len(list) != 0 {
		t.Errorf("expired invitations listed: %+v", list)
	}

	// Only administrators invite.
	signIn(ann, "ann@example.com", password).RequireStatus(http.StatusOK)
	ann.Post("/v1/auth/invitations", map[string]any{"email": "dan@example.com"}).RequireForbidden()
}

// TestTheAdministratorInvitesWithAnyRole: inviting follows the rule of
// creating a user — the holder of AUTH__ADMIN_ROLE grants any role, also
// one they do not have —, and application code inviting on behalf of
// another user grants only the roles that user has.
func TestTheAdministratorInvitesWithAnyRole(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpInvitation})
	f.user("root@example.com", "admin")
	admin := f.c.NewBrowser()
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)
	var inv session.Invitation
	admin.Post("/v1/auth/invitations", map[string]any{"email": "ann@example.com", "roles": []string{"operator"}}).
		RequireStatus(http.StatusCreated).JSON(&inv)
	if len(inv.Roles) != 1 || inv.Roles[0] != "operator" || len(box.all()) != 1 {
		t.Errorf("an invitation with a role the administrator lacks: %+v, links %+v", inv, box.all())
	}
	admin.Post("/v1/auth/users", map[string]any{"email": "bob@example.com", "password": password, "roles": []string{"operator"}}).
		RequireStatus(http.StatusCreated)

	editor := auth.With(context.Background(), auth.Identity{UserID: "6f1f8a52-3c5e-4a8f-9d43-2b7e0c1d9a10", Roles: []string{"editor"}})
	_, err := f.m.Invite(editor, "dan@example.com", "", []string{"owner"})
	var ie *session.InputError
	if !errors.As(err, &ie) || ie.Field != "roles" || len(box.all()) != 1 {
		t.Errorf("another user granting a role they lack: %v, links %+v", err, box.all())
	}
	if inv, err := f.m.Invite(editor, "dan@example.com", "", []string{"editor"}); err != nil || inv.Roles[0] != "editor" {
		t.Errorf("another user granting their own role: %+v %v", inv, err)
	}
}

// TestAnInvitationFromCodeGrantsAnyRole: with nobody signed in — the
// command, a job — nothing caps the roles.
func TestAnInvitationFromCodeGrantsAnyRole(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpInvitation})
	inv, err := f.m.Invite(context.Background(), "ann@example.com", "", []string{"owner"})
	if err != nil || inv.Roles[0] != "owner" || inv.InvitedBy != "" || len(box.all()) != 1 {
		t.Errorf("%+v %v", inv, err)
	}
}

func TestSignUpAndVerification(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpOpen})
	c := f.c.NewBrowser()

	c.Post("/v1/auth/sign-up", map[string]any{"email": "ann@example.com", "password": "short"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	c.Post("/v1/auth/sign-up", map[string]any{"email": "ann@example.com", "password": password, "name": "Ann"}).RequireStatus(http.StatusAccepted)
	link := box.last(t, "ann@example.com")
	if link.Kind != session.LinkVerification || !strings.HasPrefix(link.URL, baseURL+session.VerifyPath+"?token=") || link.Name != "Ann" {
		t.Errorf("the link: %+v", link)
	}
	// Not before the address is verified — which only the password tells.
	signIn(c, "ann@example.com", password).RequireProblem(http.StatusForbidden, "email_not_verified")
	signIn(c, "ann@example.com", password+"x").RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	if e := eventstest.Published[session.UserCreated](f.rec); len(e) != 0 {
		t.Errorf("a user before the verification: %+v", e)
	}
	// Signing up again within a minute sends nothing; later, the link again,
	// and the password of the first sign-up stays.
	c.Post("/v1/auth/sign-up", map[string]any{"email": "ann@example.com", "password": "somebody else's password"}).RequireStatus(http.StatusAccepted)
	if len(box.all()) != 1 {
		t.Errorf("sent again within a minute: %+v", box.all())
	}
	f.clock.advance(time.Minute + time.Second)
	c.Post("/v1/auth/sign-up", map[string]any{"email": "ann@example.com", "password": "somebody else's password"}).RequireStatus(http.StatusAccepted)
	again := box.last(t, "ann@example.com")
	if again.Kind != session.LinkVerification || again.URL == link.URL {
		t.Errorf("sent again: %+v", again)
	}
	// The newest link is the one that works.
	c.Post("/v1/auth/verify", map[string]any{"token": token(t, link)}).RequireProblem(http.StatusBadRequest, "invalid_token")
	c.Post("/v1/auth/verify", map[string]any{"token": token(t, again)}).RequireStatus(http.StatusNoContent)
	c.Post("/v1/auth/verify", map[string]any{"token": token(t, again)}).RequireProblem(http.StatusBadRequest, "invalid_token")
	signIn(c, "ann@example.com", "somebody else's password").RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	var u session.User
	signIn(c, "ann@example.com", password).RequireStatus(http.StatusOK).JSON(&u)
	if u.Pending || u.Name != "Ann" {
		t.Errorf("signed in as %+v", u)
	}
	if e := eventstest.Published[session.UserCreated](f.rec); len(e) != 1 || e[0].Source != session.SourceSignUp || e[0].UserID != u.ID {
		t.Errorf("UserCreated: %+v", e)
	}

	// Signing up with the address of an account tells its owner, and
	// changes nothing.
	f.clock.advance(time.Minute + time.Second)
	f.c.NewBrowser().Post("/v1/auth/sign-up", map[string]any{"email": "ann@example.com", "password": "an attacker's password"}).RequireStatus(http.StatusAccepted)
	if l := box.last(t, "ann@example.com"); l.Kind != session.LinkAccountExists || l.URL != baseURL+session.SignInPath {
		t.Errorf("an existing account: %+v", l)
	}
	signIn(f.c.NewBrowser(), "ann@example.com", password).RequireStatus(http.StatusOK)
}

// TestAnUnverifiedSignUpFreesItsAddress: when its link expires unused, the
// account of a sign-up goes, and the address can sign up again.
func TestAnUnverifiedSignUpFreesItsAddress(t *testing.T) {
	dbCfg := datatest.Config(t)
	clk := newClock()
	cfg := session.Config{LocalHTTP: true, BaseURL: baseURL, SignUp: session.SignUpOpen}
	box := &outbox{}
	f := setupOn(t, data.New(dbCfg), clk, cfg, session.WithSender(box.send))
	if err := f.m.SignUp(context.Background(), "ann@example.com", password, ""); err != nil {
		t.Fatal(err)
	}
	clk.advance(session.VerificationLifetime + time.Hour)
	// Another instance starts: it removes what expired.
	other := setupOn(t, data.New(dbCfg), clk, cfg, session.WithSender(box.send))
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := other.m.UserByEmail(context.Background(), "ann@example.com"); errors.Is(err, session.ErrUserNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the unverified account is still there")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := f.m.SignUp(context.Background(), "ann@example.com", password, ""); err != nil {
		t.Fatal(err)
	}
	if l := box.all(); len(l) != 2 || l[1].Kind != session.LinkVerification {
		t.Errorf("links: %+v", l)
	}
}

func TestPasswordReset(t *testing.T) {
	f, box := flows(t, session.Config{PasswordReset: true})
	u := f.user("ann@example.com")
	phone, laptop := f.c.NewBrowser(), f.c.NewBrowser()
	signIn(phone, "ann@example.com", password).RequireStatus(http.StatusOK)
	signIn(laptop, "ann@example.com", password).RequireStatus(http.StatusOK)

	anon := f.c.NewBrowser()
	known := anon.Post("/v1/auth/password-reset", map[string]any{"email": "Ann@example.com"}).RequireStatus(http.StatusAccepted)
	unknown := anon.Post("/v1/auth/password-reset", map[string]any{"email": "nobody@example.com"}).RequireStatus(http.StatusAccepted)
	if !bytes.Equal(known.Body, unknown.Body) || len(box.all()) != 1 {
		t.Errorf("answers %q %q, links %+v", known.Body, unknown.Body, box.all())
	}
	first := box.last(t, "ann@example.com")
	if first.Kind != session.LinkReset || !strings.HasPrefix(first.URL, baseURL+session.ResetPasswordPath+"?token=") ||
		!first.ExpiresAt.Equal(f.clock.now().Add(session.ResetLifetime)) {
		t.Errorf("the link: %+v", first)
	}
	// Within a minute nothing more is sent; then a new link, and the first
	// one dies.
	anon.Post("/v1/auth/password-reset", map[string]any{"email": "ann@example.com"}).RequireStatus(http.StatusAccepted)
	if len(box.all()) != 1 {
		t.Errorf("sent again within a minute")
	}
	f.clock.advance(time.Minute + time.Second)
	anon.Post("/v1/auth/password-reset", map[string]any{"email": "ann@example.com"}).RequireStatus(http.StatusAccepted)
	second := box.last(t, "ann@example.com")
	anon.Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, first), "password": "a brand new passphrase"}).RequireProblem(http.StatusBadRequest, "invalid_token")

	// A weak password does not use the link up.
	p := anon.Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, second), "password": "short"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if p.Errors[0].Location != "body.password" {
		t.Errorf("weak: %+v", p.Errors)
	}
	res := anon.Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, second), "password": "a brand new passphrase"}).RequireStatus(http.StatusOK)
	if parseSetCookie(t, res).Value == "" {
		t.Error("not signed in after the reset")
	}
	anon.Get("/v1/notes").RequireStatus(http.StatusOK)
	phone.Get("/v1/notes").RequireUnauthenticated()
	laptop.Get("/v1/notes").RequireUnauthenticated()
	signIn(f.c.NewBrowser(), "ann@example.com", password).RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	signIn(f.c.NewBrowser(), "ann@example.com", "a brand new passphrase").RequireStatus(http.StatusOK)
	f.c.NewBrowser().Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, second), "password": "yet another passphrase"}).
		RequireProblem(http.StatusBadRequest, "invalid_token")

	// A link dies when the password changes otherwise, when the user is
	// disabled, and after its lifetime; a disabled user gets none.
	ctx := context.Background()
	dies := map[string]func(){
		"password changed": func() {
			if err := f.m.SetPassword(ctx, u.ID, "set by the administrator"); err != nil {
				t.Fatal(err)
			}
		},
		"user disabled": func() {
			if _, err := f.m.SetDisabled(ctx, u.ID, true); err != nil {
				t.Fatal(err)
			}
			if _, err := f.m.SetDisabled(ctx, u.ID, false); err != nil {
				t.Fatal(err)
			}
		},
		"expired": func() { f.clock.advance(session.ResetLifetime) },
	}
	for what, kill := range dies {
		f.clock.advance(time.Minute + time.Second)
		if err := f.m.RequestPasswordReset(ctx, "ann@example.com"); err != nil {
			t.Fatal(err)
		}
		l := box.last(t, "ann@example.com")
		kill()
		f.c.NewBrowser().Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, l), "password": "after " + what + ", too late"}).
			RequireProblem(http.StatusBadRequest, "invalid_token")
	}
	if _, err := f.m.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	n := len(box.all())
	f.clock.advance(time.Minute + time.Second)
	anon.Post("/v1/auth/password-reset", map[string]any{"email": "ann@example.com"}).RequireStatus(http.StatusAccepted)
	if len(box.all()) != n {
		t.Error("a link was sent to a disabled user")
	}
	if e := eventstest.Published[session.PasswordChanged](f.rec); len(e) != 2 || e[0].ByAdmin || !e[1].ByAdmin {
		t.Errorf("PasswordChanged: %+v", e)
	}
}

// TestAResetVerifiesASignUp: the link went to the address, which proves it.
func TestAResetVerifiesASignUp(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpOpen, PasswordReset: true})
	ctx := context.Background()
	if err := f.m.SignUp(ctx, "ann@example.com", password, ""); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(time.Minute + time.Second)
	if err := f.m.RequestPasswordReset(ctx, "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	f.c.Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, box.last(t, "ann@example.com")), "password": "the password I chose later"}).RequireStatus(http.StatusOK)
	signIn(f.c.NewBrowser(), "ann@example.com", "the password I chose later").RequireStatus(http.StatusOK)
	if e := eventstest.Published[session.UserCreated](f.rec); len(e) != 1 || e[0].Source != session.SourceSignUp {
		t.Errorf("UserCreated: %+v", e)
	}
	// With the address taken, a sign-up now offers its owner a reset.
	f.clock.advance(time.Minute + time.Second)
	if err := f.m.SignUp(ctx, "ann@example.com", "an attacker's password", ""); err != nil {
		t.Fatal(err)
	}
	if l := box.last(t, "ann@example.com"); l.Kind != session.LinkAccountExists || !strings.HasPrefix(l.URL, baseURL+session.ResetPasswordPath+"?token=") {
		t.Errorf("account exists: %+v", l)
	}
}

// TestThePublicFlowsAnswerAlikeWithTheSameWork: a sign-up and a request
// for a reset answer the same for a new, a pending, an existing and a
// disabled address, and an unknown address is not answered much faster.
func TestThePublicFlowsAnswerAlikeWithTheSameWork(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpOpen, PasswordReset: true})
	f.user("ann@example.com")
	disabled := f.user("dan@example.com")
	if _, err := f.m.SetDisabled(context.Background(), disabled.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := f.m.SignUp(context.Background(), "pat@example.com", password, ""); err != nil {
		t.Fatal(err)
	}
	answer := func(res *webtest.Response) string {
		return fmt.Sprintf("%d %s %s", res.Status, res.Header.Get("Content-Type"), res.Body)
	}
	c := f.c.NewBrowser()
	var answers []string
	for _, email := range []string{"new@example.com", "pat@example.com", "ann@example.com", "dan@example.com"} {
		answers = append(answers, answer(c.Post("/v1/auth/sign-up", map[string]any{"email": email, "password": password})))
		answers = append(answers, answer(c.Post("/v1/auth/password-reset", map[string]any{"email": email})))
	}
	for _, a := range answers[2:] {
		if a != answers[0] && a != answers[1] {
			t.Errorf("different answers: %q", answers)
		}
	}
	if answers[0] != answers[1] {
		t.Errorf("a sign-up and a reset answer differently: %q", answers[:2])
	}

	// The same work: medians of a few, compared loosely, so that a busy
	// machine does not fail it. Each request moves the clock past the
	// interval between links, so that every known address gets one, and
	// past the window of the rate limit.
	median := func(path, email string) time.Duration {
		var ds []time.Duration
		for range 5 {
			f.clock.advance(time.Hour)
			body := map[string]any{"email": email}
			if path == "/v1/auth/sign-up" {
				body["password"] = password
			}
			start := time.Now()
			c.Post(path, body).RequireStatus(http.StatusAccepted)
			ds = append(ds, time.Since(start))
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		return ds[2]
	}
	for _, path := range []string{"/v1/auth/sign-up", "/v1/auth/password-reset"} {
		du, dk := median(path, "nobody@example.com"), median(path, "ann@example.com")
		if du*4 < dk {
			t.Errorf("%s: an unknown address is answered much faster (%s) than a known one (%s)", path, du, dk)
		}
	}
	if len(box.all()) == 0 {
		t.Error("no link was sent")
	}
}

// TestTheNewPublicEndpointsAreRateLimited: by the client address, before
// the work, and listed by the routes command.
func TestTheNewPublicEndpointsAreRateLimited(t *testing.T) {
	f, _ := flows(t, session.Config{SignUp: session.SignUpOpen, PasswordReset: true})
	for i := range 10 {
		f.c.Post("/v1/auth/sign-up", map[string]any{"email": fmt.Sprintf("guess%d@example.com", i), "password": password}).RequireStatus(http.StatusAccepted)
		f.c.Post("/v1/auth/password-reset", map[string]any{"email": fmt.Sprintf("guess%d@example.com", i)}).RequireStatus(http.StatusAccepted)
	}
	f.c.Post("/v1/auth/sign-up", map[string]any{"email": "one@example.com", "password": password}).RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
	f.c.Post("/v1/auth/password-reset", map[string]any{"email": "one@example.com"}).RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
	if n := strings.Count(f.logs.String(), "auth.sign_up"); n != 10 {
		t.Errorf("%d sign-ups reached the work", n)
	}
	for range 20 {
		f.c.Post("/v1/auth/verify", map[string]any{"token": "made up"}).RequireProblem(http.StatusBadRequest, "invalid_token")
	}
	f.c.Post("/v1/auth/verify", map[string]any{"token": "made up"}).RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)

	var out bytes.Buffer
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	db := data.New(datatest.Config(t))
	app.Use(db, session.New(db, session.Config{SignUp: session.SignUpOpen, PasswordReset: true}), web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
		t.Fatal(err)
	}
	limits := map[string]string{
		"auth-sign-up": "10/1h(ip)", "auth-password-reset-request": "10/1h(ip)", "auth-verify": "20/1m(ip)",
		"auth-invitations-accept": "20/1m(ip)", "auth-password-reset": "20/1m(ip)",
	}
	for _, line := range strings.Split(out.String(), "\n") {
		for id, limit := range limits {
			if strings.Contains(line, id+" ") && strings.HasSuffix(strings.TrimSpace(line), limit) {
				delete(limits, id)
			}
		}
	}
	if len(limits) > 0 {
		t.Errorf("listed without their limits: %v\n%s", limits, out.String())
	}
}

// TestNoSecretOfTheFlowsLeaves: the tokens of the links go to the sender
// and nowhere else — not to a response, the log or an event — and the
// passwords nowhere at all.
func TestNoSecretOfTheFlowsLeaves(t *testing.T) {
	f, box := flows(t, session.Config{SignUp: session.SignUpOpen, PasswordReset: true})
	f.user("root@example.com", "admin")
	var bodies bytes.Buffer
	keep := func(res *webtest.Response) *webtest.Response { bodies.Write(res.Body); return res }
	admin := f.c.NewBrowser()
	keep(signIn(admin, "root@example.com", password))
	anon := f.c.NewBrowser()

	keep(anon.Post("/v1/auth/sign-up", map[string]any{"email": "ann@example.com", "password": "the password of ann, secret"}))
	keep(anon.Post("/v1/auth/verify", map[string]any{"token": token(t, box.last(t, "ann@example.com"))}))
	keep(admin.Post("/v1/auth/invitations", map[string]any{"email": "bob@example.com", "name": "Bob"}))
	keep(admin.Get("/v1/auth/invitations"))
	keep(f.c.NewBrowser().Post("/v1/auth/invitations/accept", map[string]any{"token": token(t, box.last(t, "bob@example.com")), "password": "the password of bob, secret"}))
	keep(anon.Post("/v1/auth/password-reset", map[string]any{"email": "ann@example.com"}))
	keep(anon.Post("/v1/auth/password-reset/confirm", map[string]any{"token": token(t, box.last(t, "ann@example.com")), "password": "the new password of ann, secret"}))
	keep(anon.Patch("/v1/auth/me", map[string]any{"name": "Ann"}))

	secrets := []string{"secret", "argon2"}
	for _, l := range box.all() {
		secrets = append(secrets, token(t, l))
	}
	if len(secrets) != 5 {
		t.Fatalf("links: %+v", box.all())
	}
	logs := f.logs.String()
	for _, s := range secrets {
		if strings.Contains(logs, s) || strings.Contains(bodies.String(), s) {
			t.Errorf("%q leaked into the logs or a body", s)
		}
	}
	for _, e := range f.rec.Events() {
		msg, _ := events.NewMessage(e)
		for _, s := range secrets {
			if bytes.Contains(msg.Payload, []byte(s)) {
				t.Errorf("event %s: %s", e.EventName(), msg.Payload)
			}
		}
	}
	var stored int
	ctx := context.Background()
	for _, s := range secrets[2:] {
		var n int
		_ = f.db.Conn(ctx).QueryRow(ctx, `SELECT (SELECT count(*) FROM gosei_auth_tokens WHERE encode(hash, 'escape') LIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM gosei_auth_invitations WHERE encode(token_hash, 'escape') LIKE '%' || $1 || '%')`, s[:10]).Scan(&n)
		stored += n
	}
	if stored != 0 {
		t.Error("a token is stored as it is")
	}
}

// TestLinksAreLoggedOnlyWithLogLinks: the development switch writes the
// links to the log; without it, which is the default, they never are.
func TestLinksAreLoggedOnlyWithLogLinks(t *testing.T) {
	for _, logLinks := range []bool{false, true} {
		box := &outbox{}
		f := setup(t, session.Config{LocalHTTP: true, BaseURL: baseURL, SignUp: session.SignUpInvitation, PasswordReset: true, LogLinks: logLinks},
			session.WithSender(box.send))
		f.user("bob@example.com")
		if _, err := f.m.Invite(context.Background(), "ann@example.com", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := f.m.RequestPasswordReset(context.Background(), "bob@example.com"); err != nil {
			t.Fatal(err)
		}
		for _, l := range box.all() {
			if strings.Contains(f.logs.String(), token(t, l)) != logLinks {
				t.Errorf("LogLinks %v: the log: %s", logLinks, f.logs.String())
			}
		}
		if strings.Contains(f.logs.String(), "auth.session.log_links") != logLinks {
			t.Errorf("LogLinks %v: the warning of the server", logLinks)
		}
	}
}

func TestDisplayName(t *testing.T) {
	f := setup(t, dev())
	u := f.user("ann@example.com")
	ann := f.c.NewBrowser()
	signIn(ann, "ann@example.com", password).RequireStatus(http.StatusOK)

	var got session.User
	ann.Patch("/v1/auth/me", map[string]any{"name": "  Ann Lee  "}).RequireStatus(http.StatusOK).JSON(&got)
	if got.Name != "Ann Lee" || got.DisplayName() != "Ann Lee" {
		t.Errorf("name: %+v", got)
	}
	var me session.MeResponse
	ann.Get("/v1/auth/me").JSON(&me)
	if me.User.Name != "Ann Lee" {
		t.Errorf("me: %+v", me.User)
	}
	p := ann.Patch("/v1/auth/me", map[string]any{"name": "Ann\x00"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if p.Errors[0].Location != "body.name" {
		t.Errorf("a control character: %+v", p.Errors)
	}
	ann.Patch("/v1/auth/me", map[string]any{"name": strings.Repeat("x", 101)}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if got, _ := f.m.SetName(context.Background(), u.ID, ""); got.Name != "" || got.DisplayName() != "ann@example.com" {
		t.Errorf("no name: %+v", got)
	}
	f.c.NewBrowser().Patch("/v1/auth/me", map[string]any{"name": "x"}).RequireUnauthenticated()

	// An administrator sets it too.
	f.user("root@example.com", "admin")
	admin := f.c.NewBrowser()
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)
	admin.Patch("/v1/auth/users/"+u.ID, map[string]any{"name": "Ann L."}).RequireStatus(http.StatusOK).JSON(&got)
	admin.Post("/v1/auth/users", map[string]any{"email": "bob@example.com", "password": password, "name": "Bob"}).RequireStatus(http.StatusCreated).JSON(&got)
	if got.Name != "Bob" {
		t.Errorf("created: %+v", got)
	}

	// Signed in another way, there is no account to name.
	db := data.New(datatest.Config(t))
	c := webtest.New(t, []gosei.Module{db, session.New(db, dev()), webtest.Auth()})
	c.As("6ba7b810-9dad-11d1-80b4-00c04fd430c8").Patch("/v1/auth/me", map[string]any{"name": "x"}).RequireProblem(http.StatusForbidden, "no_account")
}

func TestLookupOfUsers(t *testing.T) {
	f := setup(t, dev())
	ctx := context.Background()
	ann := f.user("ann@example.com")
	bob := f.user("bob@example.com")
	carol := f.user("carol@example.com")
	if _, err := f.m.SetName(ctx, ann.ID, "Ann Lee"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.SetName(ctx, bob.ID, "Bob 100%_done"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.SetDisabled(ctx, carol.ID, true); err != nil {
		t.Fatal(err)
	}

	got, err := f.m.UsersByID(ctx, []string{ann.ID, carol.ID, "6ba7b810-9dad-11d1-80b4-00c04fd430c8", "not a uuid", ann.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[ann.ID].Name != "Ann Lee" || !got[carol.ID].Disabled {
		t.Errorf("by ID: %+v", got)
	}
	if got, err := f.m.UsersByID(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("none: %+v %v", got, err)
	}

	names := func(text string, limit int) string {
		list, err := f.m.FindUsers(ctx, text, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, u := range list {
			out = append(out, u.DisplayName())
		}
		return strings.Join(out, ",")
	}
	for text, want := range map[string]string{
		"":            "Ann Lee,Bob 100%_done", // the disabled one is not a choice
		"LEE":         "Ann Lee",
		"bob@":        "Bob 100%_done",
		"%":           "Bob 100%_done", // a wildcard is a character
		"_":           "Bob 100%_done",
		"example.com": "Ann Lee,Bob 100%_done",
		"nobody":      "",
	} {
		if got := names(text, 0); got != want {
			t.Errorf("FindUsers(%q) = %q, want %q", text, got, want)
		}
	}
	if got := names("", 1); got != "Ann Lee" {
		t.Errorf("limited: %q", got)
	}
}

func TestTheFlowsOwnTheirTokenPurposes(t *testing.T) {
	f := setup(t, dev())
	u := f.user("ann@example.com")
	ctx := context.Background()
	if _, err := f.m.IssueToken(ctx, u.ID, "auth.reset", time.Hour); err == nil {
		t.Error("a token of the module's own purpose was issued")
	}
	if _, err := f.m.RedeemToken(ctx, "auth.reset", "x"); !errors.Is(err, session.ErrInvalidToken) {
		t.Errorf("redeem: %v", err)
	}
}

// TestAUserOfThePreviousVersionSignsIn: an instance of the previous
// version, still running while this one rolls out, inserts users without
// the columns of the flows; they are users with no name, not pending.
func TestAUserOfThePreviousVersionSignsIn(t *testing.T) {
	f := setup(t, dev())
	u := f.user("ann@example.com")
	ctx := context.Background()
	var hash string
	if err := f.db.Conn(ctx).QueryRow(ctx, `SELECT password_hash FROM gosei_auth_users WHERE id = $1`, u.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Conn(ctx).Exec(ctx, `INSERT INTO gosei_auth_users (email, password_hash, roles, created_at, updated_at)
		VALUES ('bob@example.com', $1, '{}', now(), now())`, hash); err != nil {
		t.Fatal(err)
	}
	var got session.User
	signIn(f.c, "bob@example.com", password).RequireStatus(http.StatusOK).JSON(&got)
	if got.Name != "" || got.Pending || got.DisplayName() != "bob@example.com" {
		t.Errorf("%+v", got)
	}
}
