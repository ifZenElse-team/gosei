package session_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/argon2"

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

const password = "correct horse battery staple"

type fiberCtx = fiber.Ctx

const logLevelDebug = slog.LevelDebug

// clock is a controllable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fixture struct {
	t     *testing.T
	db    *data.DB
	m     *session.Module
	c     *webtest.Client
	clock *clock
	logs  *syncBuffer
	rec   *eventstest.Recorder
}

// protected is a module with one operation for signed-in users and one
// for admins, to call with a session.
type protected struct{}

func (protected) Name() string { return "notes" }

func (protected) Routes(r *web.Router) {
	r.Fiber().Get("/v1/notes", web.SignedIn(), func(c fiberCtx) error {
		id, _ := auth.From(c.Context())
		return c.SendString(id.UserID)
	})
	r.Fiber().Post("/v1/notes", web.SignedIn(), func(c fiberCtx) error { return c.SendStatus(http.StatusCreated) })
	r.Fiber().Get("/v1/admin", web.Role("admin"), func(c fiberCtx) error { return c.SendString("admin") })
}

// setup runs an application with the accounts on a fresh database: in
// development mode (LocalHTTP), unless cfg says otherwise.
func setup(t *testing.T, cfg session.Config, opts ...session.Option) *fixture {
	t.Helper()
	return setupOn(t, data.New(datatest.Config(t)), newClock(), cfg, opts...)
}

func newClock() *clock { return &clock{t: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)} }

func setupOn(t *testing.T, db *data.DB, clk *clock, cfg session.Config, opts ...session.Option) *fixture {
	t.Helper()
	f := &fixture{t: t, db: db, clock: clk, logs: &syncBuffer{}, rec: &eventstest.Recorder{}}
	opts = append([]session.Option{session.WithClock(f.clock.now), session.WithPublisher(f.rec)}, opts...)
	f.m = session.New(db, cfg, opts...)
	server := web.New(web.Config{Host: "127.0.0.1"}, web.WithClock(f.clock.now))
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: f.logs, Level: logLevelDebug})))
	app.Use(db, f.m, protected{}, server)
	f.c = webtest.Run(t, app, server)
	return f
}

func (f *fixture) user(email string, roles ...string) session.User {
	f.t.Helper()
	u, err := f.m.CreateUser(context.Background(), email, password, roles)
	if err != nil {
		f.t.Fatal(err)
	}
	return u
}

func signIn(c *webtest.Client, email, pw string) *webtest.Response {
	return c.Post("/v1/auth/sign-in", map[string]any{"email": email, "password": pw})
}

func dev() session.Config { return session.Config{LocalHTTP: true} }

func TestSignInAndMe(t *testing.T) {
	f := setup(t, dev())
	u := f.user("Ann@Example.com", "admin")
	c := f.c

	// Nobody signed in: "me" says so, {} with 200 — it is public — and a
	// signed-in operation refuses.
	if body := strings.TrimSpace(string(c.Get("/v1/auth/me").RequireStatus(http.StatusOK).Body)); body != `{}` {
		t.Errorf("me of nobody: %s", body)
	}
	c.Get("/v1/notes").RequireUnauthenticated()

	var got session.User
	signIn(c, "ann@example.COM", password).RequireStatus(http.StatusOK).JSON(&got)
	if got.ID != u.ID || got.Email != "Ann@Example.com" || strings.Join(got.Roles, ",") != "admin" {
		t.Errorf("signed in as %+v", got)
	}
	var got2 session.MeResponse
	c.Get("/v1/auth/me").RequireStatus(http.StatusOK).JSON(&got2)
	if got2.User == nil {
		t.Fatal("me: nobody after signing in")
	}
	me := *got2.User
	if me.ID != u.ID || me.Method != session.SchemeName || me.Email != u.Email || me.Roles[0] != "admin" {
		t.Errorf("me: %+v", me)
	}
	if body := string(c.Get("/v1/notes").RequireStatus(http.StatusOK).Body); body != u.ID {
		t.Errorf("protected: %q", body)
	}
	c.Get("/v1/admin").RequireStatus(http.StatusOK)

	// Another browser is nobody.
	c.NewBrowser().Get("/v1/notes").RequireUnauthenticated()

	// A session ended on the server is nobody to "me", and a refusal to the
	// rest: a frontend learns the session ended from the 401 of an operation.
	if err := f.m.EndSessions(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	if body := strings.TrimSpace(string(c.Get("/v1/auth/me").RequireStatus(http.StatusOK).Body)); body != `{}` {
		t.Errorf("me after the session ended: %s", body)
	}
	c.Get("/v1/notes").RequireUnauthenticated()

	if e := eventstest.Published[session.SignedIn](f.rec); len(e) != 1 || e[0].UserID != u.ID {
		t.Errorf("SignedIn events: %+v", e)
	}
}

func TestSignInFailsAlikeForUnknownUserAndWrongPassword(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, MaxFailures: 100, MaxIPFailures: 100})
	f.user("ann@example.com")

	unknown := signIn(f.c, "nobody@example.com", password)
	wrong := signIn(f.c, "ann@example.com", password+"x")
	for _, res := range []*webtest.Response{unknown, wrong} {
		res.RequireProblem(http.StatusUnauthorized, "invalid_credentials")
		if res.Header.Get("Set-Cookie") != "" {
			t.Errorf("a failed sign-in set a cookie: %s", res.Header.Get("Set-Cookie"))
		}
	}
	pu, pw := unknown.Problem(), wrong.Problem()
	pu.RequestID, pw.RequestID = "", ""
	if fmt.Sprint(pu) != fmt.Sprint(pw) {
		t.Errorf("different answers:\n%+v\n%+v", pu, pw)
	}

	// Both do the work of a password check: an unknown user does not
	// answer an order of magnitude faster. Medians of a few, compared
	// loosely, so that a busy machine does not fail it.
	median := func(email string) time.Duration {
		var ds []time.Duration
		for range 5 {
			start := time.Now()
			signIn(f.c, email, password+"x")
			ds = append(ds, time.Since(start))
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		return ds[2]
	}
	du, dw := median("nobody@example.com"), median("ann@example.com")
	if du*4 < dw {
		t.Errorf("an unknown user is answered much faster (%s) than a wrong password (%s)", du, dw)
	}
	// A disabled user with the right password: the same answer.
	u, _ := f.m.UserByEmail(context.Background(), "ann@example.com")
	if _, err := f.m.SetDisabled(context.Background(), u.ID, true); err != nil {
		t.Fatal(err)
	}
	signIn(f.c, "ann@example.com", password).RequireProblem(http.StatusUnauthorized, "invalid_credentials")
}

func parseSetCookie(t *testing.T, res *webtest.Response) *http.Cookie {
	t.Helper()
	cookies := (&http.Response{Header: res.Header}).Cookies()
	if len(cookies) != 1 {
		t.Fatalf("Set-Cookie: %q", res.Header.Values("Set-Cookie"))
	}
	return cookies[0]
}

func TestCookieAttributes(t *testing.T) {
	// Production: Secure, with the __Host- prefix, even on plain HTTP to
	// localhost.
	f := setup(t, session.Config{})
	f.user("ann@example.com")
	res := signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)
	c := parseSetCookie(t, res)
	raw := res.Header.Get("Set-Cookie")
	if c.Name != session.CookieName || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("secure cookie: %s", raw)
	}
	if c.MaxAge != int((14 * 24 * time.Hour).Seconds()) {
		t.Errorf("Max-Age = %d, want the lifetime", c.MaxAge)
	}
	if len(c.Value) != 43 {
		t.Errorf("session ID of %d characters", len(c.Value))
	}
	// The secure cookie authenticates when sent back.
	f.c.NewBrowser().With("Cookie", session.CookieName+"="+c.Value).Get("/v1/notes").RequireStatus(http.StatusOK)
	// The cookie without the prefix is not read in production: another
	// host of the domain could set it.
	f.c.NewBrowser().With("Cookie", session.LocalCookieName+"="+c.Value).Get("/v1/notes").RequireUnauthenticated()

	// Development: plain HTTP to localhost gets a cookie without Secure.
	d := setup(t, dev())
	d.user("ann@example.com")
	c = parseSetCookie(t, signIn(d.c, "ann@example.com", password).RequireStatus(http.StatusOK))
	if c.Name != session.LocalCookieName || c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("development cookie: %+v", c)
	}
	// …but not a request for another host, even in development.
	c = parseSetCookie(t, signIn(d.c.NewBrowser().With("Host", "app.example.com"), "ann@example.com", password).RequireStatus(http.StatusOK))
	if c.Name != session.CookieName || !c.Secure {
		t.Errorf("development, another host: %+v", c)
	}
}

func TestSessionIsRotatedAtSignIn(t *testing.T) {
	f := setup(t, dev())
	f.user("ann@example.com")
	first := parseSetCookie(t, signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK))
	second := parseSetCookie(t, signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK))
	if first.Value == second.Value {
		t.Fatal("the session ID did not change")
	}
	// The session the request carried has ended.
	f.c.NewBrowser().With("Cookie", session.LocalCookieName+"="+first.Value).Get("/v1/notes").RequireUnauthenticated()
	f.c.Get("/v1/notes").RequireStatus(http.StatusOK)
}

func TestIdleAndAbsoluteExpiry(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, IdleTimeout: time.Hour, Lifetime: 3 * time.Hour, RenewInterval: 10 * time.Minute})
	f.user("ann@example.com")
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)

	// Used every 50 minutes, the session lives on past the idle timeout…
	for range 3 {
		f.clock.advance(50 * time.Minute)
		f.c.Get("/v1/notes").RequireStatus(http.StatusOK)
	}
	// …until its lifetime ends, however much it is used.
	f.clock.advance(40 * time.Minute) // 3h10m after sign-in
	f.c.Get("/v1/notes").RequireUnauthenticated()

	// Idle for longer than the idle timeout: ended.
	other := f.c.NewBrowser()
	signIn(other, "ann@example.com", password).RequireStatus(http.StatusOK)
	f.clock.advance(61 * time.Minute)
	other.Get("/v1/notes").RequireUnauthenticated()
}

func TestRenewalDoesNotWriteOnEveryRequest(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, IdleTimeout: time.Hour, RenewInterval: 10 * time.Minute})
	f.user("ann@example.com")
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)
	ctx := context.Background()
	lastSeen := func() time.Time {
		var t0 time.Time
		if err := f.db.Conn(ctx).QueryRow(ctx, `SELECT last_seen_at FROM gosei_auth_sessions`).Scan(&t0); err != nil {
			t.Fatal(err)
		}
		return t0.UTC()
	}
	start := lastSeen()
	for range 5 {
		f.clock.advance(time.Minute)
		f.c.Get("/v1/notes").RequireStatus(http.StatusOK)
	}
	if got := lastSeen(); !got.Equal(start) {
		t.Errorf("written within the renewal interval: %s → %s", start, got)
	}
	f.clock.advance(6 * time.Minute) // 11 minutes since the last write
	f.c.Get("/v1/notes").RequireStatus(http.StatusOK)
	if got := lastSeen(); !got.Equal(f.clock.now()) {
		t.Errorf("not renewed after the interval: %s, now %s", got, f.clock.now())
	}
}

func TestSignOut(t *testing.T) {
	f := setup(t, dev())
	f.user("ann@example.com")
	id := parseSetCookie(t, signIn(f.c, "ann@example.com", password)).Value
	res := f.c.Post("/v1/auth/sign-out", nil).RequireStatus(http.StatusNoContent)
	if c := parseSetCookie(t, res); c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("the cookie is not removed: %s", res.Header.Get("Set-Cookie"))
	}
	f.c.Get("/v1/notes").RequireUnauthenticated()
	// The session has ended on the server: the old cookie opens nothing.
	f.c.NewBrowser().With("Cookie", session.LocalCookieName+"="+id).Get("/v1/notes").RequireUnauthenticated()
	// Signing out without a session is no error.
	f.c.NewBrowser().Post("/v1/auth/sign-out", nil).RequireStatus(http.StatusNoContent)
}

func TestChangingThePasswordEndsTheOtherSessions(t *testing.T) {
	f := setup(t, dev())
	f.user("ann@example.com")
	phone, laptop := f.c.NewBrowser(), f.c.NewBrowser()
	signIn(phone, "ann@example.com", password).RequireStatus(http.StatusOK)
	signIn(laptop, "ann@example.com", password).RequireStatus(http.StatusOK)

	var list []session.Session
	laptop.Get("/v1/auth/me/sessions").RequireStatus(http.StatusOK).JSON(&list)
	if len(list) != 2 || list[0].Current == list[1].Current {
		t.Fatalf("sessions: %+v", list)
	}

	newPassword := "a new and longer passphrase"
	laptop.Put("/v1/auth/me/password", map[string]any{"currentPassword": "wrong one", "newPassword": newPassword}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	p := laptop.Put("/v1/auth/me/password", map[string]any{"currentPassword": password, "newPassword": "short"}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.newPassword" {
		t.Errorf("weak password: %+v", p.Errors)
	}
	laptop.Put("/v1/auth/me/password", map[string]any{"currentPassword": password, "newPassword": newPassword}).RequireStatus(http.StatusNoContent)

	laptop.Get("/v1/notes").RequireStatus(http.StatusOK) // this session stays
	phone.Get("/v1/notes").RequireUnauthenticated()      // the other one ended
	signIn(f.c.NewBrowser(), "ann@example.com", password).RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	signIn(f.c.NewBrowser(), "ann@example.com", newPassword).RequireStatus(http.StatusOK)
	if e := eventstest.Published[session.PasswordChanged](f.rec); len(e) != 1 || e[0].ByAdmin {
		t.Errorf("PasswordChanged: %+v", e)
	}
}

func TestRevokingOneSession(t *testing.T) {
	f := setup(t, dev())
	f.user("ann@example.com")
	phone, laptop := f.c.NewBrowser(), f.c.NewBrowser()
	signIn(phone, "ann@example.com", password).RequireStatus(http.StatusOK)
	signIn(laptop, "ann@example.com", password).RequireStatus(http.StatusOK)
	var list []session.Session
	laptop.Get("/v1/auth/me/sessions").JSON(&list)
	var other string
	for _, s := range list {
		if !s.Current {
			other = s.ID
		}
	}
	laptop.Delete("/v1/auth/me/sessions/" + other).RequireStatus(http.StatusNoContent)
	phone.Get("/v1/notes").RequireUnauthenticated()
	laptop.Delete("/v1/auth/me/sessions/"+other).RequireProblem(http.StatusNotFound, "session_not_found")

	// Somebody else's session cannot be revoked.
	f.user("bob@example.com")
	bob := f.c.NewBrowser()
	signIn(bob, "bob@example.com", password)
	laptop.Get("/v1/auth/me/sessions").JSON(&list)
	bob.Delete("/v1/auth/me/sessions/"+list[0].ID).RequireProblem(http.StatusNotFound, "session_not_found")
	laptop.Get("/v1/notes").RequireStatus(http.StatusOK)
}

func TestDisablingAUserEndsTheirSessions(t *testing.T) {
	f := setup(t, dev())
	admin := f.c.NewBrowser()
	f.user("root@example.com", "admin")
	u := f.user("ann@example.com")
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)
	ann := f.c.NewBrowser()
	signIn(ann, "ann@example.com", password).RequireStatus(http.StatusOK)

	ann.Get("/v1/auth/users").RequireForbidden() // not an admin
	admin.Patch("/v1/auth/users/"+u.ID, map[string]any{"disabled": true}).RequireStatus(http.StatusOK)
	ann.Get("/v1/notes").RequireUnauthenticated()
	signIn(ann, "ann@example.com", password).RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	admin.Patch("/v1/auth/users/"+u.ID, map[string]any{"disabled": false}).RequireStatus(http.StatusOK)
	signIn(ann, "ann@example.com", password).RequireStatus(http.StatusOK)

	// Roles apply to the next request of a live session.
	ann.Get("/v1/admin").RequireForbidden()
	admin.Patch("/v1/auth/users/"+u.ID, map[string]any{"roles": []string{"admin"}}).RequireStatus(http.StatusOK)
	ann.Get("/v1/admin").RequireStatus(http.StatusOK)

	// An administrator cannot lock themselves out.
	root, _ := f.m.UserByEmail(context.Background(), "root@example.com")
	admin.Patch("/v1/auth/users/"+root.ID, map[string]any{"disabled": true}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)

	if len(eventstest.Published[session.UserDisabled](f.rec)) != 1 || len(eventstest.Published[session.UserEnabled](f.rec)) != 1 ||
		len(eventstest.Published[session.RolesChanged](f.rec)) != 1 {
		t.Errorf("events: %+v", f.rec.Events())
	}
}

func TestUserAdministration(t *testing.T) {
	f := setup(t, dev())
	f.user("root@example.com", "admin")
	admin := f.c
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)

	var created session.User
	admin.Post("/v1/auth/users", map[string]any{"email": "ann@example.com", "password": password, "roles": []string{"editor"}}).
		RequireStatus(http.StatusCreated).JSON(&created)
	admin.Post("/v1/auth/users", map[string]any{"email": "ANN@example.com", "password": password}).RequireProblem(http.StatusConflict, "email_taken")
	p := admin.Post("/v1/auth/users", map[string]any{"email": "not an address", "password": password}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if p.Errors[0].Location != "body.email" {
		t.Errorf("invalid e-mail: %+v", p.Errors)
	}
	p = admin.Post("/v1/auth/users", map[string]any{"email": "bob@example.com", "password": "short"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if p.Errors[0].Location != "body.password" {
		t.Errorf("weak password: %+v", p.Errors)
	}
	admin.Post("/v1/auth/users", map[string]any{"email": "bob@example.com", "password": password, "roles": []string{"Bad Role"}}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)

	var page web.Page[session.User]
	admin.Get("/v1/auth/users").RequireStatus(http.StatusOK).JSON(&page)
	if page.Total != 2 || page.Items[0].Email != "ann@example.com" {
		t.Errorf("users: %+v", page)
	}
	admin.Get("/v1/auth/users/" + created.ID).RequireStatus(http.StatusOK)
	admin.Get("/v1/auth/users/6ba7b810-9dad-11d1-80b4-00c04fd430c8").RequireProblem(http.StatusNotFound, "user_not_found")

	ann := f.c.NewBrowser()
	signIn(ann, "ann@example.com", password).RequireStatus(http.StatusOK)
	admin.Put("/v1/auth/users/"+created.ID+"/password", map[string]any{"password": "reset by the administrator"}).RequireStatus(http.StatusNoContent)
	ann.Get("/v1/notes").RequireUnauthenticated()
	signIn(ann, "ann@example.com", "reset by the administrator").RequireStatus(http.StatusOK)
	if e := eventstest.Published[session.UserCreated](f.rec); len(e) != 2 || e[1].Email != "ann@example.com" {
		t.Errorf("UserCreated: %+v", e)
	}
}

func TestFailedSignInsAreLimitedAcrossInstances(t *testing.T) {
	dbCfg := datatest.Config(t)
	cfgAuth := session.Config{LocalHTTP: true, MaxFailures: 3, MaxIPFailures: 1000}
	clk := newClock() // one time for both instances
	a := setupOn(t, data.New(dbCfg), clk, cfgAuth)
	b := setupOn(t, data.New(dbCfg), clk, cfgAuth)
	a.user("ann@example.com")

	signIn(a.c, "ann@example.com", "wrong 1").RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	signIn(b.c, "ann@example.com", "wrong 2").RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	signIn(a.c, "ann@example.com", "wrong 3").RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	// The account waits, on both instances, even with the right password.
	signIn(b.c, "ann@example.com", password).RequireProblem(http.StatusTooManyRequests, "too_many_attempts")
	signIn(a.c, "ANN@example.com", password).RequireProblem(http.StatusTooManyRequests, "too_many_attempts")
	// An unknown account waits the same way: the limit says nothing of
	// whether the account exists.
	for range 3 {
		signIn(a.c, "nobody@example.com", "x")
	}
	signIn(a.c, "nobody@example.com", "x").RequireProblem(http.StatusTooManyRequests, "too_many_attempts")
	// Never for long: after the wait, the right password works.
	a.clock.advance(31 * time.Second)
	signIn(b.c, "ann@example.com", password).RequireStatus(http.StatusOK)
}

// TestTheWaitGrowsAndEnds is the backoff: doubled from 30 seconds, never
// longer than MaxLockout.
func TestTheWaitGrowsAndEnds(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, MaxFailures: 2, MaxIPFailures: 1000, MaxLockout: 2 * time.Minute, FailureWindow: time.Hour})
	f.user("ann@example.com")
	fail := func() { signIn(f.c, "ann@example.com", "wrong") }
	fail()
	fail() // the second failure: 30s
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusTooManyRequests)
	f.clock.advance(31 * time.Second)
	fail() // 1m
	f.clock.advance(31 * time.Second)
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusTooManyRequests)
	f.clock.advance(30 * time.Second)
	fail() // 2m: the longest
	f.clock.advance(2*time.Minute + time.Second)
	fail() // still 2m, not 4m
	f.clock.advance(2*time.Minute + time.Second)
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)
	// A success clears the count of the account.
	fail()
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)
}

func TestFailedSignInsPerAddress(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, MaxFailures: 1000, MaxIPFailures: 3})
	f.user("ann@example.com")
	for i := range 3 {
		signIn(f.c, fmt.Sprintf("guess%d@example.com", i), "x")
	}
	signIn(f.c, "ann@example.com", password).RequireProblem(http.StatusTooManyRequests, "too_many_attempts")
}

// TestSignInIsRateLimited: a sign-in is limited by its client address
// before the password is checked and before a failure is counted, and the
// limit is listed by the routes command.
func TestSignInIsRateLimited(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, MaxFailures: 1000, MaxIPFailures: 1000})
	f.user("ann@example.com")
	for i := range 20 {
		signIn(f.c, fmt.Sprintf("guess%d@example.com", i), "x").RequireProblem(http.StatusUnauthorized, "invalid_credentials")
	}
	res := signIn(f.c, "ann@example.com", password)
	res.RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
	if res.Header.Get("Retry-After") == "" || res.Header.Get("Set-Cookie") != "" {
		t.Errorf("a limited sign-in: Retry-After %q, Set-Cookie %q", res.Header.Get("Retry-After"), res.Header.Get("Set-Cookie"))
	}
	if n := strings.Count(f.logs.String(), "auth.sign_in.failed"); n != 20 || strings.Contains(f.logs.String(), "auth.sign_in.succeeded") {
		t.Errorf("the limited sign-in reached the password check: %d failures logged", n)
	}
	f.clock.advance(time.Minute)
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)

	var out bytes.Buffer
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	db := data.New(datatest.Config(t))
	app.Use(db, session.New(db, dev()), web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "auth-sign-in") {
			listed = strings.HasSuffix(strings.TrimSpace(line), "20/1m(ip)")
		}
	}
	if !listed {
		t.Errorf("routes list the sign-in without its limit:\n%s", out.String())
	}
}

func TestCrossSiteRequestsWithASession(t *testing.T) {
	f := setup(t, dev())
	f.user("ann@example.com")
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)

	f.c.With("Sec-Fetch-Site", "cross-site").Post("/v1/notes", nil).RequireProblem(http.StatusForbidden, "cross_site_request")
	f.c.With("Sec-Fetch-Site", "same-site").Post("/v1/notes", nil).RequireProblem(http.StatusForbidden, "cross_site_request")
	f.c.With("Origin", "http://evil.example").Post("/v1/notes", nil).RequireProblem(http.StatusForbidden, "cross_site_request")
	f.c.With("Sec-Fetch-Site", "same-origin").Post("/v1/notes", nil).RequireStatus(http.StatusCreated)
	f.c.Post("/v1/notes", nil).RequireStatus(http.StatusCreated)
	f.c.With("Sec-Fetch-Site", "cross-site").Get("/v1/notes").RequireStatus(http.StatusOK)
	// Signing in from another site is refused as well.
	signIn(f.c.NewBrowser().With("Sec-Fetch-Site", "cross-site"), "ann@example.com", password).RequireProblem(http.StatusForbidden, "cross_site_request")
}

func TestNoSecretLeaves(t *testing.T) {
	f := setup(t, dev())
	f.user("root@example.com", "admin")
	var bodies bytes.Buffer
	keep := func(res *webtest.Response) *webtest.Response {
		bodies.Write(res.Body)
		for _, v := range res.Header.Values("Set-Cookie") {
			_ = v // the cookie is where the session ID belongs
		}
		return res
	}
	c := f.c
	sid := parseSetCookie(t, keep(signIn(c, "root@example.com", password))).Value
	keep(signIn(c.NewBrowser(), "root@example.com", "a wrong password, logged nowhere"))
	keep(c.Get("/v1/auth/me"))
	var created session.User
	keep(c.Post("/v1/auth/users", map[string]any{"email": "ann@example.com", "password": "the password of ann, secret"})).JSON(&created)
	keep(c.Get("/v1/auth/users"))
	keep(c.Get("/v1/auth/users/" + created.ID))
	keep(c.Patch("/v1/auth/users/"+created.ID, map[string]any{"roles": []string{"editor"}}))
	keep(c.Get("/v1/auth/me/sessions"))
	keep(c.Put("/v1/auth/me/password", map[string]any{"currentPassword": password, "newPassword": "the new password, secret too"}))

	if strings.Contains(bodies.String(), "argon2") || strings.Contains(bodies.String(), "password_hash") || strings.Contains(bodies.String(), "passwordHash") {
		t.Errorf("a response carries a password hash: %s", bodies.String())
	}
	logs := f.logs.String()
	for _, secret := range []string{password, "a wrong password", "the password of ann", "the new password", sid, "argon2"} {
		if strings.Contains(logs, secret) || strings.Contains(bodies.String(), secret) && secret != sid {
			t.Errorf("%q leaked into the logs or a body", secret)
		}
	}
	if !strings.Contains(logs, "auth.sign_in.failed") || !strings.Contains(logs, "auth.sign_in.succeeded") {
		t.Errorf("sign-ins are not logged: %s", logs)
	}
	// Events carry no secrets either.
	for _, e := range f.rec.Events() {
		msg, _ := events.NewMessage(e)
		if bytes.Contains(msg.Payload, []byte("secret")) || bytes.Contains(msg.Payload, []byte(sid)) {
			t.Errorf("event %s: %s", e.EventName(), msg.Payload)
		}
	}
}

func TestOutdatedHashesAreUpgradedAtSignIn(t *testing.T) {
	f := setup(t, dev())
	u := f.user("ann@example.com")
	ctx := context.Background()

	// A hash made with weaker parameters, as an older version stored it.
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key := argon2.IDKey([]byte(password), salt, 1, 1024, 1, 32)
	b64 := base64.RawStdEncoding
	weak := fmt.Sprintf("$argon2id$v=19$m=1024,t=1,p=1$%s$%s", b64.EncodeToString(salt), b64.EncodeToString(key))
	if _, err := f.db.Conn(ctx).Exec(ctx, `UPDATE gosei_auth_users SET password_hash = $2 WHERE id = $1`, u.ID, weak); err != nil {
		t.Fatal(err)
	}
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)
	var stored string
	_ = f.db.Conn(ctx).QueryRow(ctx, `SELECT password_hash FROM gosei_auth_users WHERE id = $1`, u.ID).Scan(&stored)
	if !strings.HasPrefix(stored, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("not rehashed: %s", stored)
	}
	signIn(f.c.NewBrowser(), "ann@example.com", password).RequireStatus(http.StatusOK)
}

func TestTokens(t *testing.T) {
	f := setup(t, dev())
	u := f.user("ann@example.com")
	ctx := context.Background()

	token, err := f.m.IssueToken(ctx, u.ID, "password_reset", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.RedeemToken(ctx, "verify_email", token); !errors.Is(err, session.ErrInvalidToken) {
		t.Errorf("another purpose: %v", err)
	}
	id, err := f.m.RedeemToken(ctx, "password_reset", token)
	if err != nil || id != u.ID {
		t.Fatalf("redeem: %q %v", id, err)
	}
	if _, err := f.m.RedeemToken(ctx, "password_reset", token); !errors.Is(err, session.ErrInvalidToken) {
		t.Errorf("redeemed twice: %v", err)
	}
	expiring, _ := f.m.IssueToken(ctx, u.ID, "password_reset", time.Hour)
	f.clock.advance(time.Hour)
	if _, err := f.m.RedeemToken(ctx, "password_reset", expiring); !errors.Is(err, session.ErrInvalidToken) {
		t.Errorf("expired: %v", err)
	}
	if _, err := f.m.RedeemToken(ctx, "password_reset", "made up"); !errors.Is(err, session.ErrInvalidToken) {
		t.Errorf("unknown: %v", err)
	}
	for _, bad := range []struct {
		purpose string
		ttl     time.Duration
	}{{"Bad Purpose", time.Hour}, {"ok", 0}, {"ok", session.MaxTokenLifetime + time.Second}} {
		if _, err := f.m.IssueToken(ctx, u.ID, bad.purpose, bad.ttl); err == nil {
			t.Errorf("IssueToken(%q, %s) accepted", bad.purpose, bad.ttl)
		}
	}
	if _, err := f.m.IssueToken(ctx, "6ba7b810-9dad-11d1-80b4-00c04fd430c8", "ok", time.Hour); !errors.Is(err, session.ErrUserNotFound) {
		t.Errorf("unknown user: %v", err)
	}
	// Only the hash is stored.
	var n int
	_ = f.db.Conn(ctx).QueryRow(ctx, `SELECT count(*) FROM gosei_auth_tokens WHERE encode(hash, 'escape') LIKE '%' || $1 || '%'`, token[:10]).Scan(&n)
	if n != 0 {
		t.Error("the token is stored as it is")
	}
}

// TestATokenIsRedeemedOnce races requests for one token: exactly one
// wins. Run with -race -count=20.
func TestATokenIsRedeemedOnce(t *testing.T) {
	f := setup(t, dev())
	u := f.user("ann@example.com")
	ctx := context.Background()
	token, err := f.m.IssueToken(ctx, u.ID, "invite", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for range 8 {
		wg.Go(func() {
			if _, err := f.m.RedeemToken(ctx, "invite", token); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(err, session.ErrInvalidToken) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d redemptions of one token", wins)
	}
}

// TestConcurrentRequestsOfOneSession: many requests of one session at
// once, across the renewal. Run with -race -count=20.
func TestConcurrentRequestsOfOneSession(t *testing.T) {
	f := setup(t, session.Config{LocalHTTP: true, RenewInterval: time.Minute, IdleTimeout: time.Hour})
	f.user("ann@example.com")
	signIn(f.c, "ann@example.com", password).RequireStatus(http.StatusOK)
	f.clock.advance(2 * time.Minute)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { f.c.Get("/v1/notes").RequireStatus(http.StatusOK) })
	}
	wg.Wait()
}

func TestAnOperationOfAnotherWayOfSigningIn(t *testing.T) {
	// "me" answers whoever is signed in, whichever way; changing a
	// password needs an account.
	db := data.New(datatest.Config(t))
	m := session.New(db, dev())
	c := webtest.New(t, []gosei.Module{db, m, webtest.Auth()})
	var got session.MeResponse
	c.As("6ba7b810-9dad-11d1-80b4-00c04fd430c8", "ops").Get("/v1/auth/me").RequireStatus(http.StatusOK).JSON(&got)
	if got.User == nil {
		t.Fatal("me: nobody")
	}
	me := *got.User
	if me.Method != webtest.TestScheme || me.Roles[0] != "ops" {
		t.Errorf("me: %+v", me)
	}
	c.As("6ba7b810-9dad-11d1-80b4-00c04fd430c8").Put("/v1/auth/me/password", map[string]any{"currentPassword": "x", "newPassword": password}).
		RequireProblem(http.StatusForbidden, "no_account")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestTheLastAdministratorStays: the role that administers users is never
// taken from its last holder, nor is that user disabled — through the API,
// the command or the methods an application's pages call —, so that an
// application always keeps someone who can administer it.
func TestTheLastAdministratorStays(t *testing.T) {
	cfg := datatest.Config(t)
	f := setupOn(t, data.New(cfg), newClock(), dev())
	ctx := context.Background()
	root := f.user("root@example.com", "admin", "ops")
	admin := f.c
	signIn(admin, "root@example.com", password).RequireStatus(http.StatusOK)

	// Their own role, through the API.
	admin.Patch("/v1/auth/users/"+root.ID, map[string]any{"roles": []string{"ops"}}).RequireProblem(http.StatusConflict, "last_admin")
	// Through the methods, and by disabling them.
	if _, err := f.m.SetRoles(ctx, root.ID, nil); !errors.Is(err, session.ErrLastAdmin) {
		t.Fatalf("SetRoles: %v", err)
	}
	if _, err := f.m.SetDisabled(ctx, root.ID, true); !errors.Is(err, session.ErrLastAdmin) {
		t.Fatalf("SetDisabled: %v", err)
	}
	// Through the command.
	if _, err := users(t, cfg, "", "set-roles", "root@example.com", "--role", "ops"); err == nil || !strings.Contains(err.Error(), "last") {
		t.Fatalf("users set-roles: %v", err)
	}
	if _, err := users(t, cfg, "", "disable", "root@example.com"); err == nil || !strings.Contains(err.Error(), "last") {
		t.Fatalf("users disable: %v", err)
	}
	if u, _ := f.m.User(ctx, root.ID); len(u.Roles) != 2 || u.Disabled {
		t.Fatalf("a refusal changed the user: %+v", u)
	}

	// Other roles of the last administrator change.
	if _, err := f.m.SetRoles(ctx, root.ID, []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	// With another administrator — enabled, signed up —, one may go.
	ann := f.user("ann@example.com", "admin")
	if _, err := f.m.SetDisabled(ctx, ann.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.SetRoles(ctx, root.ID, nil); !errors.Is(err, session.ErrLastAdmin) {
		t.Fatalf("a disabled administrator is none: %v", err)
	}
	if _, err := f.m.SetDisabled(ctx, ann.ID, false); err != nil {
		t.Fatal(err)
	}
	admin.Patch("/v1/auth/users/"+root.ID, map[string]any{"roles": []string{}}).RequireStatus(http.StatusOK)
	if _, err := f.m.SetRoles(ctx, ann.ID, nil); !errors.Is(err, session.ErrLastAdmin) {
		t.Fatalf("now ann is the last: %v", err)
	}
}

// TestTwoAdministratorsCannotDemoteEachOtherAtOnce: the check and the change
// are one, so two concurrent changes cannot leave nobody.
func TestTwoAdministratorsCannotDemoteEachOtherAtOnce(t *testing.T) {
	f := setup(t, dev())
	ctx := context.Background()
	a, b := f.user("a@example.com", "admin"), f.user("b@example.com", "admin")
	errs := make(chan error, 2)
	for _, id := range []string{a.ID, b.ID} {
		go func() {
			_, err := f.m.SetRoles(ctx, id, nil)
			errs <- err
		}()
	}
	refused := 0
	for range 2 {
		if err := <-errs; errors.Is(err, session.ErrLastAdmin) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("%d refused, want 1", refused)
	}
}
