package session_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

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

// buffer is a log read while the application writes it.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// people is the users of an application, which signs in whoever names
// themselves: what a module of a project does, without the proof.
type people struct {
	sessions *session.Module
	db       *data.DB

	mu    sync.Mutex
	users map[string]*auth.Identity
	err   error
}

func (p *people) Name() string { return "people" }

func (p *people) Identity(_ context.Context, userID string) (*auth.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.users[userID], p.err
}

func (p *people) set(userID string, id *auth.Identity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users[userID] = id
}

func (p *people) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

type signInInput struct {
	Body struct {
		User string `json:"user"`
		Fail bool   `json:"fail,omitempty"`
	}
}

func (p *people) Routes(r *web.Router) {
	// An operation, in a transaction that may fail after Start.
	huma.Post(r.API(), "/v1/sign-in", func(ctx context.Context, in *signInInput) (*struct{}, error) {
		return nil, p.db.Tx(ctx, func(ctx context.Context) error {
			if err := p.sessions.Start(ctx, in.Body.User); err != nil {
				return err
			}
			if in.Body.Fail {
				return web.Conflict("refused", "refused after the session started")
			}
			return nil
		})
	}, web.Public())
	huma.Post(r.API(), "/v1/sign-out", func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		return nil, p.sessions.End(ctx)
	}, web.Public())
	huma.Get(r.API(), "/v1/sessions", func(ctx context.Context, _ *struct{}) (*struct{ Body []session.Session }, error) {
		id, err := auth.Require(ctx)
		if err != nil {
			return nil, err
		}
		list, err := p.sessions.List(ctx, id.UserID)
		return &struct{ Body []session.Session }{list}, err
	}, web.SignedIn())
	huma.Delete(r.API(), "/v1/sessions/{id}", func(ctx context.Context, in *struct {
		ID string `path:"id"`
	}) (*struct{}, error) {
		id, err := auth.Require(ctx)
		if err != nil {
			return nil, err
		}
		return nil, p.sessions.EndOne(ctx, id.UserID, in.ID)
	}, web.SignedIn(), web.Errors(session.ErrSessionNotFound))
	huma.Post(r.API(), "/v1/end-others", func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		id, err := auth.Require(ctx)
		if err != nil {
			return nil, err
		}
		return nil, p.sessions.EndOthers(ctx, id.UserID)
	}, web.SignedIn())

	// Pages.
	f := r.Fiber()
	f.Post("/sign-in", web.Public(), func(c fiber.Ctx) error {
		if err := p.sessions.Start(c.Context(), c.FormValue("user")); err != nil {
			return err
		}
		return c.Redirect().Status(http.StatusSeeOther).To("/whoami")
	})
	f.Get("/whoami", web.SignedIn(), func(c fiber.Ctx) error {
		id, _ := auth.From(c.Context())
		return c.SendString(id.UserID + " " + id.Name + " " + strings.Join(id.Roles, ",") + " " + id.Method)
	})
	f.Get("/admin", web.Role("admin"), func(c fiber.Ctx) error { return c.SendStatus(http.StatusOK) })
}

type fixture struct {
	db       *data.DB
	sessions *session.Module
	people   *people
	c        *webtest.Client
	clock    *clock
	logs     *buffer
}

// setup runs an application with the users ann (admin) and 42 on a fresh
// database.
func setup(t *testing.T, cfg session.Config) *fixture {
	t.Helper()
	return setupOn(t, datatest.Config(t), cfg, &clock{t: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)})
}

func setupOn(t *testing.T, database data.Config, cfg session.Config, clk *clock) *fixture {
	t.Helper()
	f := &fixture{db: data.New(database), clock: clk, logs: &buffer{}}
	f.sessions = session.New(f.db, cfg, session.WithClock(clk.now))
	f.people = &people{sessions: f.sessions, db: f.db, users: map[string]*auth.Identity{
		"ann": {Name: "Ann", Roles: []string{"admin"}},
		"42":  {UserID: "42", Name: "Bob"},
	}}
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: f.logs, Level: slog.LevelDebug})))
	app.Use(f.db, f.sessions, f.people, server)
	f.c = webtest.Run(t, app, server)
	return f
}

func local() session.Config { return session.Config{LocalHTTP: true} }

func signIn(c *webtest.Client, user string) *webtest.Response {
	return c.Post("/v1/sign-in", map[string]any{"user": user})
}

func (f *fixture) count(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.Conn(t.Context()).QueryRow(t.Context(), `SELECT count(*) FROM gosei_sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSigningInAndOut(t *testing.T) {
	f := setup(t, local())
	f.c.Get("/whoami").RequireUnauthenticated()

	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	if got := string(f.c.Get("/whoami").RequireStatus(http.StatusOK).Body); got != "ann Ann admin session" {
		t.Errorf("signed in as %q", got)
	}
	f.c.Get("/admin").RequireStatus(http.StatusOK)

	res := f.c.Post("/v1/sign-out", nil).RequireStatus(http.StatusNoContent)
	if cookie := res.Header.Get("Set-Cookie"); !strings.Contains(cookie, "Max-Age=0") {
		t.Errorf("the cookie is not removed: %q", cookie)
	}
	f.c.Get("/whoami").RequireUnauthenticated()
	if n := f.count(t); n != 0 {
		t.Errorf("%d sessions after signing out", n)
	}
	// Without a session, signing out is fine.
	f.c.Post("/v1/sign-out", nil).RequireStatus(http.StatusNoContent)
}

func TestSigningInFromAPage(t *testing.T) {
	f := setup(t, local())
	res := f.c.PostForm("/sign-in", map[string][]string{"user": {"42"}}).RequireStatus(http.StatusOK)
	if got := string(res.Body); got != "42 Bob  session" {
		t.Errorf("after the redirect: %q", got)
	}
}

// The users are the application's: what it says of one now counts from the
// next request.
func TestTheUserIsAskedAtEveryRequest(t *testing.T) {
	f := setup(t, local())
	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	f.c.Get("/admin").RequireStatus(http.StatusOK)

	f.people.set("ann", &auth.Identity{Name: "Ann"})
	f.c.Get("/admin").RequireForbidden()

	f.people.set("ann", nil) // blocked, or deleted
	f.c.Get("/whoami").RequireUnauthenticated()
	f.people.set("ann", &auth.Identity{Name: "Ann"})
	f.c.Get("/whoami").RequireStatus(http.StatusOK)

	// Users that cannot be asked are not nobody.
	f.people.fail(errors.New("the database is down"))
	if res := f.c.Get("/whoami"); res.Status != http.StatusInternalServerError {
		t.Errorf("status %d", res.Status)
	}
	f.people.fail(nil)

	f.people.set("ann", &auth.Identity{UserID: "42"})
	if res := f.c.Get("/whoami"); res.Status != http.StatusInternalServerError {
		t.Errorf("the identity of another user: status %d", res.Status)
	}
}

func TestAFailedSignInLeavesNothing(t *testing.T) {
	f := setup(t, local())
	res := f.c.Post("/v1/sign-in", map[string]any{"user": "ann", "fail": true})
	res.RequireProblem(http.StatusConflict, "refused")
	if cookie := res.Header.Get("Set-Cookie"); cookie != "" {
		t.Errorf("a cookie with a refusal: %q", cookie)
	}
	if n := f.count(t); n != 0 {
		t.Errorf("%d sessions", n)
	}
	if res := signIn(f.c, ""); res.Status != http.StatusInternalServerError {
		t.Errorf("a session of nobody: status %d", res.Status)
	}
}

// No fixation: the ID changes, and the one the request carried is dead.
func TestTheIDChangesAtEverySignIn(t *testing.T) {
	f := setup(t, local())
	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	first := f.c.Cookies("/")[0].Value
	signIn(f.c, "42").RequireStatus(http.StatusNoContent)
	if second := f.c.Cookies("/")[0].Value; second == first {
		t.Fatal("the same ID")
	}
	f.c.NewBrowser().With("Cookie", session.LocalCookieName+"="+first).Get("/whoami").RequireUnauthenticated()
	if n := f.count(t); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

func TestSessionsExpire(t *testing.T) {
	cfg := local()
	cfg.IdleTimeout, cfg.Lifetime, cfg.RenewInterval = time.Hour, 3*time.Hour, 10*time.Minute
	f := setup(t, cfg)

	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	f.clock.advance(time.Hour)
	f.c.Get("/whoami").RequireUnauthenticated()

	// Used, it lives on, but not beyond its lifetime.
	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	for range 5 {
		f.clock.advance(35 * time.Minute)
		f.c.Get("/whoami").RequireStatus(http.StatusOK)
	}
	f.clock.advance(5 * time.Minute)
	f.c.Get("/whoami").RequireUnauthenticated()
}

func TestAUsedSessionIsRenewedOncePerInterval(t *testing.T) {
	cfg := local()
	cfg.RenewInterval = 10 * time.Minute
	f := setup(t, cfg)
	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	seen := func() time.Time {
		var at time.Time
		if err := f.db.Conn(t.Context()).QueryRow(t.Context(), `SELECT last_seen_at FROM gosei_sessions`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	start := seen()
	f.clock.advance(9 * time.Minute)
	f.c.Get("/whoami").RequireStatus(http.StatusOK)
	if !seen().Equal(start) {
		t.Error("renewed within the interval")
	}
	f.clock.advance(time.Minute)
	f.c.Get("/whoami").RequireStatus(http.StatusOK)
	if !seen().Equal(start.Add(10 * time.Minute)) {
		t.Errorf("last seen %v", seen())
	}
}

func TestListingAndEndingSessions(t *testing.T) {
	f := setup(t, local())
	phone, other := f.c.NewBrowser().With("User-Agent", "Phone\xff"), f.c.NewBrowser()
	signIn(f.c, "ann").RequireStatus(http.StatusNoContent)
	f.clock.advance(time.Minute)
	signIn(phone, "ann").RequireStatus(http.StatusNoContent)
	signIn(other, "42").RequireStatus(http.StatusNoContent)

	var list []session.Session
	f.c.Get("/v1/sessions").RequireStatus(http.StatusOK).JSON(&list)
	if len(list) != 2 || list[0].Current || !list[1].Current || list[0].UserAgent != "Phone" || list[0].IP != "127.0.0.1" {
		t.Fatalf("the sessions: %+v", list)
	}

	// Another user's session, an unknown and a malformed ID are not found.
	other.Delete("/v1/sessions/"+list[0].ID).RequireProblem(http.StatusNotFound, "session_not_found")
	f.c.Delete("/v1/sessions/nonsense").RequireProblem(http.StatusNotFound, "session_not_found")
	f.c.Delete("/v1/sessions/" + list[0].ID).RequireStatus(http.StatusNoContent)
	phone.Get("/whoami").RequireUnauthenticated()
	f.c.Get("/whoami").RequireStatus(http.StatusOK)

	signIn(phone, "ann").RequireStatus(http.StatusNoContent)
	f.c.Post("/v1/end-others", nil).RequireStatus(http.StatusNoContent)
	phone.Get("/whoami").RequireUnauthenticated()
	f.c.Get("/whoami").RequireStatus(http.StatusOK)

	// EndAll works outside a request.
	if err := f.sessions.EndAll(t.Context(), "ann"); err != nil {
		t.Fatal(err)
	}
	f.c.Get("/whoami").RequireUnauthenticated()
	other.Get("/whoami").RequireStatus(http.StatusOK)
	if list, err := f.sessions.List(t.Context(), "ann"); err != nil || list == nil || len(list) != 0 {
		t.Errorf("the sessions of ann: %v, %v", list, err)
	}
}

func TestTheCookie(t *testing.T) {
	// Without LocalHTTP the cookie is secure also on plain HTTP, and the
	// one without the prefix is not read.
	f := setup(t, session.Config{})
	cookie := signIn(f.c, "ann").RequireStatus(http.StatusNoContent).Header.Get("Set-Cookie")
	for _, want := range []string{session.CookieName + "=", "Path=/", "Max-Age=1209600", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("the cookie lacks %s: %s", want, cookie)
		}
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(cookie, session.CookieName+"="), ";")
	f.c.NewBrowser().With("Cookie", session.CookieName+"="+id).Get("/whoami").RequireStatus(http.StatusOK)
	f.c.NewBrowser().With("Cookie", session.LocalCookieName+"="+id).Get("/whoami").RequireUnauthenticated()
	for _, bad := range []string{"x", strings.Repeat("!", 43), strings.Repeat("A", 43)} {
		f.c.NewBrowser().With("Cookie", session.CookieName+"="+bad).Get("/whoami").RequireUnauthenticated()
	}

	// Only the hash is stored, and nothing is logged.
	var n int
	if err := f.db.Conn(t.Context()).QueryRow(t.Context(), `SELECT count(*) FROM gosei_sessions s WHERE s::text LIKE '%' || $1 || '%'`, id).Scan(&n); err != nil || n != 0 {
		t.Errorf("the ID is stored: %d, %v", n, err)
	}
	if strings.Contains(f.logs.String(), id) {
		t.Error("the ID is in the log")
	}

	// With it, a request to localhost gets one without Secure, one to
	// another host does not.
	f = setup(t, local())
	if cookie := signIn(f.c, "ann").Header.Get("Set-Cookie"); !strings.HasPrefix(cookie, session.LocalCookieName+"=") || strings.Contains(cookie, "Secure") {
		t.Errorf("on localhost: %s", cookie)
	}
	if cookie := signIn(f.c.NewBrowser().With("Host", "shop.example.com"), "ann").Header.Get("Set-Cookie"); !strings.HasPrefix(cookie, session.CookieName+"=") {
		t.Errorf("on another host: %s", cookie)
	}
	if !strings.Contains(f.logs.String(), "session.local_http") {
		t.Error("the server does not warn about LOCAL_HTTP")
	}
}

func TestRequestsOfOtherSitesAreRefused(t *testing.T) {
	f := setup(t, local())
	signIn(f.c.With("Sec-Fetch-Site", "cross-site"), "ann").RequireProblem(http.StatusForbidden, "cross_site_request")
	signIn(f.c.With("Sec-Fetch-Site", "same-origin"), "ann").RequireStatus(http.StatusNoContent)
}

// Sessions are in the database: they outlive the process, and those that
// ended are deleted.
func TestSessionsOutliveTheProcess(t *testing.T) {
	database, clk := datatest.Config(t), &clock{t: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	first := setupOn(t, database, local(), clk)
	signIn(first.c, "ann").RequireStatus(http.StatusNoContent)
	cookie := first.c.Cookies("/")[0].Value

	second := setupOn(t, database, local(), clk)
	second.c.With("Cookie", session.LocalCookieName+"="+cookie).Get("/whoami").RequireStatus(http.StatusOK)

	clk.advance(48 * time.Hour)
	third := setupOn(t, database, local(), clk)
	for deadline := time.Now().Add(10 * time.Second); third.count(t) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the expired session is not deleted")
		}
	}
}

func TestOneModuleKnowsTheUsers(t *testing.T) {
	db := data.New(data.Config{})
	for _, c := range []struct {
		modules []gosei.Module
		want    string
	}{
		{nil, "no module of the application knows its users"},
		{[]gosei.Module{&people{}, named{&people{}}}, "2 modules"},
	} {
		app := goseitest.New()
		app.Use(slices.Concat([]gosei.Module{session.New(db, session.Config{})}, c.modules)...)
		if err := app.Execute(t.Context(), []string{"none"}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("got %v, want %q", err, c.want)
		}
	}
}

type named struct{ *people }

func (named) Name() string { return "others" }

func TestStartNeedsARequest(t *testing.T) {
	m := session.New(data.New(data.Config{}), session.Config{})
	if err := m.Start(t.Context(), "ann"); err == nil || !strings.Contains(err.Error(), "no HTTP request") {
		t.Errorf("Start: %v", err)
	}
	if err := m.End(t.Context()); err == nil {
		t.Error("End outside a request succeeded")
	}
}
