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
