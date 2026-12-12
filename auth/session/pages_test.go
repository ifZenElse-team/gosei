package session_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// orders has a page for signed-in users.
type orders struct{}

func (orders) Name() string { return "orders" }
func (orders) Routes(r *web.Router) {
	r.Fiber().Get("/orders", web.SignedIn(), func(c fiber.Ctx) error {
		id, _ := auth.From(c.Context())
		return c.SendString("orders of " + id.Email)
	})
}

func TestSignInPages(t *testing.T) {
	shell := fstest.MapFS{
		"templates/layout.html":  file(`{{block "content" .}}{{end}}`),
		"templates/error.html":   file(`{{define "content"}}error {{.Status}}{{end}}`),
		"templates/sign-in.html": file(`{{define "content"}}sign in|{{.Email}}|{{.Error}}|{{.Next}}{{end}}`),
	}
	engine := view.New(view.Config{}, shell)
	db := data.New(datatest.Config(t))
	accounts := session.New(db, dev(), session.WithPages())
	c := webtest.New(t, []gosei.Module{db, accounts, engine, orders{}},
		web.WithViews(engine), web.WithSignInPage(session.SignInPath))
	if _, err := accounts.CreateUser(context.Background(), "ann@example.com", password, nil); err != nil {
		t.Fatal(err)
	}
	browser := c.With("Accept", "text/html").WithoutRedirects()
	form := browser.With("Content-Type", "application/x-www-form-urlencoded")

	// A page for signed-in users sends the browser to sign in…
	res := browser.Get("/orders").RequireStatus(http.StatusSeeOther)
	if loc := res.Header.Get("Location"); loc != "/sign-in?next=%2Forders" {
		t.Fatalf("Location = %q", loc)
	}
	if body := string(browser.Get("/sign-in?next=%2Forders").RequireStatus(http.StatusOK).Body); body != "sign in|||/orders" {
		t.Errorf("sign-in page: %q", body)
	}
	// …which refuses a wrong password with the form again…
	body := url.Values{"email": {"ann@example.com"}, "password": {"wrong"}, "next": {"/orders"}}.Encode()
	res = form.Post("/sign-in", body).RequireStatus(http.StatusUnauthorized)
	if got := string(res.Body); !strings.HasPrefix(got, "sign in|ann@example.com|the e-mail address or the password is wrong|/orders") {
		t.Errorf("refused: %q", got)
	}
	// …and sends the browser back where it was going.
	body = url.Values{"email": {"ann@example.com"}, "password": {password}, "next": {"/orders"}}.Encode()
	res = form.Post("/sign-in", body).RequireStatus(http.StatusSeeOther)
	if loc := res.Header.Get("Location"); loc != "/orders" {
		t.Errorf("after sign-in: %q", loc)
	}
	if got := string(browser.Get("/orders").RequireStatus(http.StatusOK).Body); got != "orders of ann@example.com" {
		t.Errorf("orders: %q", got)
	}
	// Signed in, the sign-in page sends on.
	browser.Get("/sign-in").RequireStatus(http.StatusSeeOther)

	// Never to another site.
	other := c.NewBrowser().With("Accept", "text/html").WithoutRedirects().With("Content-Type", "application/x-www-form-urlencoded")
	body = url.Values{"email": {"ann@example.com"}, "password": {password}, "next": {"//evil.example/x"}}.Encode()
	if loc := other.Post("/sign-in", body).RequireStatus(http.StatusSeeOther).Header.Get("Location"); loc != "/" {
		t.Errorf("open redirect: %q", loc)
	}

	// Signing out, and a sign-out form from another site.
	form.With("Sec-Fetch-Site", "cross-site").Post("/sign-out", "").RequireStatus(http.StatusForbidden)
	form.Post("/sign-out", "").RequireStatus(http.StatusSeeOther)
	browser.Get("/orders").RequireStatus(http.StatusSeeOther)
}

// A browser over the limit of sign-ins of its address gets the sign-in
// page again, with the e-mail it typed and how long to wait in words, not
// a problem.
func TestARateLimitedSignInFormIsTheSignInPage(t *testing.T) {
	shell := fstest.MapFS{
		"templates/layout.html":  file(`{{block "content" .}}{{end}}`),
		"templates/error.html":   file(`{{define "content"}}error {{.Status}}{{end}}`),
		"templates/sign-in.html": file(`{{define "content"}}sign in|{{.Email}}|{{.Error}}|{{.Next}}|{{.RetryAfter}}{{end}}`),
	}
	engine := view.New(view.Config{}, shell)
	db := data.New(datatest.Config(t))
	accounts := session.New(db, session.Config{LocalHTTP: true, MaxFailures: 1000, MaxIPFailures: 1000}, session.WithPages())
	// 15 seconds into a minute, for the whole test.
	now := time.Date(2026, 12, 10, 12, 0, 15, 0, time.UTC)
	c := webtest.New(t, []gosei.Module{db, accounts, engine, orders{}},
		web.WithViews(engine), web.WithSignInPage(session.SignInPath), web.WithClock(func() time.Time { return now }))
	form := c.With("Accept", "text/html").WithoutRedirects().With("Content-Type", "application/x-www-form-urlencoded")
	body := url.Values{"email": {"ann@example.com"}, "password": {"wrong"}, "next": {"/orders"}}.Encode()
	for range 20 {
		form.Post("/sign-in", body).RequireStatus(http.StatusUnauthorized)
	}
	res := form.Post("/sign-in", body).RequireStatus(http.StatusTooManyRequests)
	if got, want := string(res.Body), "sign in|ann@example.com|Too many sign-ins from this address. Try again in 45 seconds.|/orders|45"; got != want {
		t.Errorf("the page:\n%q\nwant\n%q", got, want)
	}
	if res.Header.Get("Retry-After") != "45" || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", res.Header)
	}
	c.WithoutRedirects().With("Content-Type", "application/x-www-form-urlencoded").Post("/sign-in", body).
		RequireStatus(http.StatusTooManyRequests)
}

// site is a shell with every template of the pages of the accounts, each
// showing what it is given.
func site(without ...string) fstest.MapFS {
	shell := fstest.MapFS{
		"templates/layout.html":          file(`{{with user}}[{{.Name}}]{{end}}{{block "content" .}}{{end}}`),
		"templates/error.html":           file(`{{define "content"}}error {{.Status}}{{end}}`),
		"templates/sign-in.html":         file(`{{define "content"}}sign in|{{.Email}}|{{.Error}}{{end}}`),
		"templates/sign-up.html":         file(`{{define "content"}}sign up|{{.Sent}}|{{.Form.Value "email"}}|{{.Form.Error "password"}}|{{.MinPasswordLength}}{{end}}`),
		"templates/verify.html":          file(`{{define "content"}}verify|{{.Form.Value "token"}}|{{.Form.Error "token"}}|{{.Done}}{{end}}`),
		"templates/invitation.html":      file(`{{define "content"}}invitation|{{.Email}}|{{.Form.Value "name"}}|{{.Form.Error "token"}}|{{.Form.Error "password"}}{{end}}`),
		"templates/forgot-password.html": file(`{{define "content"}}forgot|{{.Sent}}|{{.Form.Error "email"}}{{end}}`),
		"templates/reset-password.html":  file(`{{define "content"}}reset|{{.Form.Value "token"}}|{{.Form.Error "token"}}|{{.Form.Error "password"}}{{end}}`),
		"templates/account.html":         file(`{{define "content"}}account|{{.User.Email}}|{{.Name.Value "name"}}|{{.Name.Error "name"}}|{{.Password.Error "currentPassword"}}|{{.Password.Error "newPassword"}}|{{.Saved}}{{end}}`),
	}
	for _, name := range without {
		delete(shell, "templates/"+name+".html")
	}
	return shell
}

// pagesOf runs the accounts with their pages on a site, the flows of cfg
// on, and a sender that keeps the links.
func pagesOf(t *testing.T, cfg session.Config, shell fstest.MapFS) (*webtest.Client, *session.Module, *outbox) {
	t.Helper()
	cfg.LocalHTTP, cfg.BaseURL = true, baseURL
	box := &outbox{}
	engine := view.New(view.Config{}, shell)
	db := data.New(datatest.Config(t))
	accounts := session.New(db, cfg, session.WithPages(), session.WithSender(box.send))
	c := webtest.New(t, []gosei.Module{db, accounts, engine, orders{}}, web.WithViews(engine), web.WithSignInPage(session.SignInPath))
	return c.With("Accept", "text/html").WithoutRedirects(), accounts, box
}

func body(res *webtest.Response) string { return string(res.Body) }

func location(t *testing.T, res *webtest.Response, want string) {
	t.Helper()
	res.RequireStatus(http.StatusSeeOther)
	if got := res.Header.Get("Location"); got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
}

func TestThePagesOfTheFlows(t *testing.T) {
	c, accounts, box := pagesOf(t, session.Config{SignUp: session.SignUpOpen, PasswordReset: true}, site())

	// Sign-up: refused with the form again, then the page that says a link
	// was sent.
	if got := body(c.PostForm("/sign-up", url.Values{"email": {"ann@example.com"}, "password": {"short"}}).RequireStatus(http.StatusUnprocessableEntity)); got != "sign up|false|ann@example.com|must be at least 15 characters long|15" {
		t.Errorf("refused: %q", got)
	}
	location(t, c.PostForm("/sign-up", url.Values{"email": {"ann@example.com"}, "password": {password}, "name": {"Ann"}}), "/sign-up?sent=1")
	if got := body(c.Get("/sign-up?sent=1").RequireStatus(http.StatusOK)); !strings.HasPrefix(got, "sign up|true|") {
		t.Errorf("sent: %q", got)
	}

	// Verification: the link opens a form, which verifies.
	link := box.last(t, "ann@example.com")
	res := c.Get(strings.TrimPrefix(link.URL, baseURL)).RequireStatus(http.StatusOK)
	if got := body(res); got != "verify|"+token(t, link)+"||false" || res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("the page of the link: %q %v", got, res.Header)
	}
	if got := body(c.PostForm("/verify", url.Values{"token": {"made up"}}).RequireStatus(http.StatusUnprocessableEntity)); got != "verify|made up|the link is invalid or has expired|false" {
		t.Errorf("an invalid link: %q", got)
	}
	location(t, c.PostForm("/verify", url.Values{"token": {token(t, link)}}), "/verify?done=1")
	location(t, c.PostForm("/sign-in", url.Values{"email": {"ann@example.com"}, "password": {password}}), "/")

	// The account page: the name and the password, each its own form.
	if got := body(c.Get("/account").RequireStatus(http.StatusOK)); got != "[Ann]account|ann@example.com|Ann||||" {
		t.Errorf("account: %q", got)
	}
	location(t, c.PostForm("/account", url.Values{"name": {"Ann Lee"}}), "/account?saved=name")
	if got := body(c.Get("/account?saved=name")); got != "[Ann Lee]account|ann@example.com|Ann Lee||||name" {
		t.Errorf("saved: %q", got)
	}
	other := c.NewBrowser()
	location(t, other.PostForm("/sign-in", url.Values{"email": {"ann@example.com"}, "password": {password}}), "/")
	if got := body(c.PostForm("/account/password", url.Values{"currentPassword": {"wrong"}, "newPassword": {"a new and longer passphrase"}}).RequireStatus(http.StatusUnprocessableEntity)); got != "[Ann Lee]account|ann@example.com|Ann Lee||is not your current password||" {
		t.Errorf("a wrong current password: %q", got)
	}
	location(t, c.PostForm("/account/password", url.Values{"currentPassword": {password}, "newPassword": {"a new and longer passphrase"}}), "/account?saved=password")
	c.Get("/orders").RequireStatus(http.StatusOK)           // this session stays
	other.Get("/orders").RequireStatus(http.StatusSeeOther) // the other one ended

	// Forgot password: the same page for any address; the link sets a new
	// password and signs in.
	anon := c.NewBrowser()
	location(t, anon.PostForm("/forgot-password", url.Values{"email": {"nobody@example.com"}}), "/forgot-password?sent=1")
	location(t, anon.PostForm("/forgot-password", url.Values{"email": {"ann@example.com"}}), "/forgot-password?sent=1")
	reset := box.last(t, "ann@example.com")
	if reset.Kind != session.LinkReset {
		t.Fatalf("link: %+v", reset)
	}
	if got := body(anon.Get(strings.TrimPrefix(reset.URL, baseURL)).RequireStatus(http.StatusOK)); got != "reset|"+token(t, reset)+"||" {
		t.Errorf("reset page: %q", got)
	}
	if got := body(anon.PostForm("/reset-password", url.Values{"token": {token(t, reset)}, "password": {"short"}}).RequireStatus(http.StatusUnprocessableEntity)); !strings.HasSuffix(got, "|must be at least 15 characters long") {
		t.Errorf("weak: %q", got)
	}
	location(t, anon.PostForm("/reset-password", url.Values{"token": {token(t, reset)}, "password": {"reset through the page"}}), "/")
	anon.Get("/orders").RequireStatus(http.StatusOK)
	c.Get("/orders").RequireStatus(http.StatusSeeOther) // every other session ended
	if got := body(anon.PostForm("/reset-password", url.Values{"token": {token(t, reset)}, "password": {"reset through the page"}}).RequireStatus(http.StatusUnprocessableEntity)); got != "[Ann Lee]reset|"+token(t, reset)+"|the link is invalid or has expired|" {
		t.Errorf("used: %q", got)
	}
	if _, err := accounts.UserByEmail(context.Background(), "ann@example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestTheInvitationPage(t *testing.T) {
	c, accounts, box := pagesOf(t, session.Config{SignUp: session.SignUpInvitation}, site())
	if _, err := accounts.Invite(context.Background(), "ann@example.com", "Ann", []string{"editor"}); err != nil {
		t.Fatal(err)
	}
	link := box.last(t, "ann@example.com")
	path := strings.TrimPrefix(link.URL, baseURL)
	if got := body(c.Get(path).RequireStatus(http.StatusOK)); got != "invitation|ann@example.com|Ann||" {
		t.Errorf("the page: %q", got)
	}
	if got := body(c.Get(session.InvitationPath + "?token=made-up").RequireStatus(http.StatusOK)); got != "invitation|||"+"|" {
		t.Errorf("an invalid link: %q", got)
	}
	if got := body(c.PostForm("/invitation", url.Values{"token": {token(t, link)}, "name": {"Ann"}, "password": {"short"}}).RequireStatus(http.StatusUnprocessableEntity)); got != "invitation|ann@example.com|Ann||must be at least 15 characters long" {
		t.Errorf("weak: %q", got)
	}
	location(t, c.PostForm("/invitation", url.Values{"token": {token(t, link)}, "name": {"Ann Lee"}, "password": {password}}), "/")
	if got := body(c.Get("/orders").RequireStatus(http.StatusOK)); got != "orders of ann@example.com" {
		t.Errorf("signed in: %q", got)
	}
	if got := body(c.NewBrowser().PostForm("/invitation", url.Values{"token": {token(t, link)}, "password": {password}}).RequireStatus(http.StatusUnprocessableEntity)); got != "invitation|||the link is invalid or has expired|" {
		t.Errorf("used: %q", got)
	}
	// Signing up is not open here.
	c.NewBrowser().Get("/sign-up").RequireStatus(http.StatusNotFound)
}

// TestPagesOfASiteWithoutTheirTemplates: a flow switched on refuses to
// start without the templates of its pages; the account page of a site of
// an earlier version, which has no template for it, is not served.
func TestPagesOfASiteWithoutTheirTemplates(t *testing.T) {
	engine := view.New(view.Config{}, site("invitation"))
	db := data.New(datatest.Config(t))
	accounts := session.New(db, session.Config{SignUp: session.SignUpInvitation, BaseURL: baseURL, LogLinks: true}, session.WithPages())
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()))
	app.Use(db, accounts, engine, web.New(web.Config{}, web.WithViews(engine)))
	err := app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "templates/invitation.html") {
		t.Errorf("err = %v", err)
	}

	c, _, _ := pagesOf(t, session.Config{}, site("account"))
	c.Get("/sign-in").RequireStatus(http.StatusOK)
	c.Get("/account").RequireStatus(http.StatusNotFound)
}

// rootSite is site in the layout of one directory of templates: the
// shell at its top, the pages of the accounts in auth/.
func rootSite(without ...string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, f := range site(without...) {
		name = strings.TrimPrefix(name, "templates/")
		if name != "layout.html" && name != "error.html" {
			name = "auth/" + name
		}
		out[name] = f
	}
	return out
}

// The pages of a site whose templates are one directory are its auth/
// templates; a missing one is named there.
func TestThePagesInTheDirectoryAuth(t *testing.T) {
	c, _, _ := pagesOf(t, session.Config{PasswordReset: true}, rootSite())
	if got := body(c.Get("/sign-in").RequireStatus(http.StatusOK)); got != "sign in||" {
		t.Errorf("sign-in: %q", got)
	}
	if got := body(c.Get("/forgot-password").RequireStatus(http.StatusOK)); got != "forgot|false|" {
		t.Errorf("forgot-password: %q", got)
	}

	engine := view.New(view.Config{}, rootSite("invitation"))
	db := data.New(datatest.Config(t))
	accounts := session.New(db, session.Config{SignUp: session.SignUpInvitation, BaseURL: baseURL, LogLinks: true}, session.WithPages())
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()))
	app.Use(db, accounts, engine, web.New(web.Config{}, web.WithViews(engine)))
	if err := app.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "add templates/auth/invitation.html") {
		t.Errorf("err = %v", err)
	}
}
