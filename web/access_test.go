package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/view"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// guarded has an operation and a plain route for every declaration, and
// one of each that declares nothing.
type guarded struct{}

func (guarded) Name() string { return "guarded" }

type whoOutput struct {
	Body struct {
		UserID string   `json:"userId"`
		Roles  []string `json:"roles"`
		Method string   `json:"method"`
	}
}

type itemInput struct {
	Body struct {
		Name string `json:"name" minLength:"3"`
	}
}

func who(ctx context.Context, _ *struct{}) (*whoOutput, error) {
	out := &whoOutput{}
	if id, ok := auth.From(ctx); ok {
		out.Body.UserID, out.Body.Roles, out.Body.Method = id.UserID, id.Roles, id.Method
	}
	return out, nil
}

func plainWho(c fiber.Ctx) error {
	id, _ := auth.From(c.Context())
	return c.SendString("page of " + id.UserID)
}

func (guarded) Routes(r *web.Router) {
	api := r.Group("/v1/guarded")
	huma.Get(api, "/public", who, func(op *huma.Operation) { op.OperationID = "guarded-public" }, web.Public())
	huma.Get(api, "/signed-in", who, func(op *huma.Operation) { op.OperationID = "guarded-signed-in" }, web.SignedIn())
	huma.Get(api, "/admin", who, func(op *huma.Operation) { op.OperationID = "guarded-admin" }, web.Role("admin", "owner"))
	huma.Get(api, "/undeclared", who, func(op *huma.Operation) { op.OperationID = "guarded-undeclared" })
	huma.Post(api, "/items", func(context.Context, *itemInput) (*whoOutput, error) { return &whoOutput{}, nil },
		func(op *huma.Operation) { op.OperationID = "guarded-create" }, web.SignedIn())
	huma.Post(api, "/public-items", func(context.Context, *itemInput) (*whoOutput, error) { return &whoOutput{}, nil },
		func(op *huma.Operation) { op.OperationID = "guarded-public-create" }, web.Public())
	huma.Get(api, "/require", func(ctx context.Context, _ *struct{}) (*whoOutput, error) {
		if _, err := auth.RequireRole(ctx, "auditor"); err != nil {
			return nil, err
		}
		return &whoOutput{}, nil
	}, func(op *huma.Operation) { op.OperationID = "guarded-require" }, web.Public())

	f := r.Fiber()
	f.Get("/pages/public", web.Public(), plainWho)
	f.Get("/pages/signed-in", web.SignedIn(), plainWho)
	f.Get("/pages/admin", web.Role("admin"), plainWho)
	f.Get("/pages/undeclared", plainWho)
	f.Post("/pages/form", web.SignedIn(), plainWho)
	admin := f.Group("/pages/back-office", web.Role("admin"))
	admin.Get("/stats", plainWho)
	admin.Get("/open", web.Public(), plainWho)

	// A chain keeps the checks after a route of it is named.
	f.RouteChain("/pages/chain").
		Get(web.Public(), plainWho).Name("chain-get").
		Post(web.Role("admin"), plainWho).Name("chain-post").
		Put(plainWho).
		RouteChain("/nested").Name("chain-nested").Get(plainWho)
}

const alice = "0b0e5d2e-0000-4000-8000-000000000001"

func TestAccessOfOperations(t *testing.T) {
	c := webtest.New(t, []gosei.Module{webtest.Auth(), guarded{}})
	user, admin, owner := c.As(alice), c.As(alice, "admin"), c.As(alice, "owner")

	type want struct{ anonymous, user, admin, owner int }
	for path, w := range map[string]want{
		"/v1/guarded/public":       {200, 200, 200, 200},
		"/v1/guarded/signed-in":    {401, 200, 200, 200},
		"/v1/guarded/admin":        {401, 403, 200, 200},
		"/v1/guarded/undeclared":   {401, 200, 200, 200},
		"/pages/public":            {200, 200, 200, 200},
		"/pages/signed-in":         {401, 200, 200, 200},
		"/pages/admin":             {401, 403, 200, 403},
		"/pages/undeclared":        {401, 200, 200, 200},
		"/pages/back-office/stats": {401, 403, 200, 403},
		"/pages/back-office/open":  {200, 200, 200, 200},
	} {
		for _, k := range []struct {
			name   string
			client *webtest.Client
			status int
		}{{"anonymous", c, w.anonymous}, {"user", user, w.user}, {"admin", admin, w.admin}, {"owner", owner, w.owner}} {
			res := k.client.Get(path)
			switch k.status {
			case 401:
				res.RequireUnauthenticated()
			case 403:
				res.RequireForbidden()
			default:
				res.RequireStatus(k.status)
			}
		}
	}

	// The handler sees the identity, with its method; a public operation
	// sees it too.
	var got whoOutput
	admin.Get("/v1/guarded/public").JSON(&got.Body)
	if got.Body.UserID != alice || got.Body.Method != webtest.TestScheme || len(got.Body.Roles) != 1 || got.Body.Roles[0] != "admin" {
		t.Errorf("identity in the handler: %+v", got.Body)
	}
	if body := string(user.Get("/pages/signed-in").Body); body != "page of "+alice {
		t.Errorf("plain route: %q", body)
	}

	// auth.RequireRole in a handler is answered like a declaration.
	user.Get("/v1/guarded/require").RequireForbidden()
	c.Get("/v1/guarded/require").RequireUnauthenticated()
	c.As(alice, "auditor").Get("/v1/guarded/require").RequireStatus(http.StatusOK)

	// The refusal is a problem with the content type of every problem.
	res := c.Get("/v1/guarded/signed-in")
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, web.ProblemContentType) {
		t.Errorf("401 Content-Type = %q", ct)
	}
	if p := res.Problem(); p.RequestID == "" || p.Detail == "" {
		t.Errorf("401 problem: %+v", p)
	}
	if ct := c.Get("/pages/signed-in").Header.Get("Content-Type"); !strings.HasPrefix(ct, web.ProblemContentType) {
		t.Errorf("401 of a plain route: Content-Type = %q", ct)
	}
}

func TestAccessOfANamedRouteChain(t *testing.T) {
	c := webtest.New(t, []gosei.Module{webtest.Auth(), guarded{}})
	user, admin := c.As(alice), c.As(alice, "admin")

	c.Get("/pages/chain").RequireStatus(http.StatusOK)
	c.Post("/pages/chain", nil).RequireUnauthenticated()
	user.Post("/pages/chain", nil).RequireForbidden()
	admin.Post("/pages/chain", nil).RequireStatus(http.StatusOK)
	c.Put("/pages/chain", nil).RequireUnauthenticated()
	user.Put("/pages/chain", nil).RequireStatus(http.StatusOK)
	c.Get("/pages/chain/nested").RequireUnauthenticated()
	user.Get("/pages/chain/nested").RequireStatus(http.StatusOK)
}

func TestAccessIsCheckedBeforeTheInput(t *testing.T) {
	c := webtest.New(t, []gosei.Module{webtest.Auth(), guarded{}})

	// Invalid input to an operation the caller may not call: the refusal,
	// not the details of the validation.
	p := c.Post("/v1/guarded/items", map[string]any{"name": "x", "unknown": 1}).RequireUnauthenticated()
	if len(p.Errors) != 0 {
		t.Errorf("an anonymous caller learnt about the input: %+v", p.Errors)
	}
	c.Post("/v1/guarded/items?bogus=1", "not json").RequireUnauthenticated()
	// Signed in, the input is validated as usual.
	c.As(alice).Post("/v1/guarded/items", map[string]any{"name": "x"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	c.Post("/v1/guarded/public-items", map[string]any{"name": "x"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
}

func TestWithoutAuthenticatorsNothingChanges(t *testing.T) {
	c := webtest.New(t, []gosei.Module{guarded{}})

	c.Get("/v1/guarded/undeclared").RequireStatus(http.StatusOK)
	c.Get("/pages/undeclared").RequireStatus(http.StatusOK)
	c.Get("/v1/guarded/public").RequireStatus(http.StatusOK)
	// What is declared for users stays for users: nobody can sign in.
	c.Get("/v1/guarded/signed-in").RequireUnauthenticated()
	c.Get("/pages/admin").RequireUnauthenticated()

	// No security in the document.
	doc := openapi(t, c)
	if strings.Contains(doc, `"security"`) || strings.Contains(doc, "securitySchemes") {
		t.Errorf("security in the document of an application without authenticators")
	}
}

func TestProbesDocsAndFrontendArePublic(t *testing.T) {
	front := fstest.MapFS{"index.html": file("<!doctype html><title>app</title>"), "assets/app.js": file("x")}
	c := webtest.New(t, []gosei.Module{refusing{}, guarded{}}, web.WithFrontend(front))

	// refusing refuses every request that carries its header, and is
	// never asked for the probes.
	r := c.With("X-Refuse", "1")
	for _, path := range []string{web.PathLive, web.PathReady, web.PathMetrics} {
		r.Get(path).RequireStatus(http.StatusOK)
	}
	r.Get("/v1/guarded/public").RequireUnauthenticated()

	browser := c.With("Accept", "text/html")
	browser.Get("/").RequireStatus(http.StatusOK)
	browser.Get("/orders/7").RequireStatus(http.StatusOK) // a route of the application in the browser
	c.Get("/assets/app.js").RequireStatus(http.StatusOK)
	c.Get("/v1/guarded/undeclared").RequireUnauthenticated()
}

func TestDocsArePublicWhenServed(t *testing.T) {
	server := web.New(web.Config{Host: "127.0.0.1", Docs: true})
	app := goseitest.New()
	app.Use(webtest.Auth(), guarded{}, server)
	goseitest.Run(t, app)
	for _, path := range []string{"/docs", "/openapi.json", "/openapi.yaml"} {
		res, err := http.Get("http://" + server.Addr() + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", path, res.StatusCode)
		}
	}
}

// refusing is an authenticator that refuses requests with X-Refuse and
// fails those with X-Fail.
type refusing struct{}

func (refusing) Name() string { return "refusing" }
func (refusing) Scheme() auth.Scheme {
	return auth.Scheme{Name: "refusing", In: auth.InHeader, Param: "X-Refuse"}
}

func (refusing) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	switch {
	case r.Header("X-Refuse") != "":
		return nil, auth.Refuse("refused by the test")
	case r.Header("X-Fail") != "":
		return nil, errors.New("the store of identities is down")
	}
	return nil, nil
}

// headerAuth recognises the user in a header of its own.
type headerAuth struct{ name, header string }

func (h headerAuth) Name() string { return "auth-" + h.name + "-" + strings.ToLower(h.header) }
func (h headerAuth) Scheme() auth.Scheme {
	return auth.Scheme{Name: h.name, In: auth.InHeader, Param: h.header}
}

func (h headerAuth) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	v := r.Header(h.header)
	if v == "" {
		return nil, nil
	}
	return &auth.Identity{UserID: v, Roles: []string{h.name}}, nil
}

func TestAuthenticatorsInOrder(t *testing.T) {
	first, second := headerAuth{"first", "X-First"}, headerAuth{"second", "X-Second"}
	c := webtest.New(t, []gosei.Module{first, second, refusing{}, guarded{}})

	identity := func(client *webtest.Client) whoOutput {
		var out whoOutput
		client.Get("/v1/guarded/signed-in").RequireStatus(http.StatusOK).JSON(&out.Body)
		return out
	}
	if got := identity(c.With("X-Second", "u2")); got.Body.UserID != "u2" || got.Body.Method != "second" {
		t.Errorf("second alone: %+v", got.Body)
	}
	// The same user from both: the first in registration order wins.
	if got := identity(c.With("X-First", "u1").With("X-Second", "u1")); got.Body.Method != "first" || got.Body.Roles[0] != "first" {
		t.Errorf("both, same user: %+v", got.Body)
	}
	// Two users: refused, whatever the operation asks for.
	p := c.With("X-First", "u1").With("X-Second", "u2").Get("/v1/guarded/public").RequireUnauthenticated()
	if !strings.Contains(p.Detail, "two different users") {
		t.Errorf("conflict detail: %q", p.Detail)
	}
	// A refusal wins over an identity; a failure is a 500, never anonymous.
	c.With("X-First", "u1").With("X-Refuse", "1").Get("/v1/guarded/public").RequireUnauthenticated()
	c.With("X-Fail", "1").Get("/v1/guarded/public").RequireProblem(http.StatusInternalServerError, "internal_error")
	c.With("X-Fail", "1").Get("/pages/public").RequireProblem(http.StatusInternalServerError, "internal_error")
}

func TestTwoAuthenticatorsWithOneSchemeAreRefused(t *testing.T) {
	app := goseitest.New()
	app.Use(headerAuth{"same", "X-A"}, headerAuth{"same", "X-B"}, web.New(web.Config{}))
	err := app.Execute(context.Background(), []string{"routes"})
	if err == nil || !strings.Contains(err.Error(), `scheme "same"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestPagesSendABrowserToSignIn(t *testing.T) {
	engine := view.New(view.Config{}, fstest.MapFS{
		"layout.html": file(`{{block "content" .}}{{end}}`),
		"error.html":  file(`{{define "content"}}error {{.Status}} {{.Code}}{{end}}`),
	}, view.WithStatic(fstest.MapFS{"app.css": file("body{}")}))
	c := webtest.New(t, []gosei.Module{webtest.Auth(), engine, guarded{}}, web.WithViews(engine), web.WithSignInPage("/sign-in"))
	browser := c.WithoutRedirects().With("Accept", "text/html")

	res := browser.Get("/pages/signed-in?tab=2").RequireStatus(http.StatusSeeOther)
	if got := res.Header.Get("Location"); got != "/sign-in?next=%2Fpages%2Fsigned-in%3Ftab%3D2" {
		t.Errorf("Location = %q", got)
	}
	browser.Post("/pages/form", "a=1").RequireStatus(http.StatusSeeOther)
	// htmx gets the address in a header it follows.
	res = browser.With("HX-Request", "true").Get("/pages/signed-in").RequireStatus(http.StatusUnauthorized)
	if got := res.Header.Get("HX-Redirect"); !strings.HasPrefix(got, "/sign-in?next=") {
		t.Errorf("HX-Redirect = %q", got)
	}
	// Signed in without the role: the error page, no redirect.
	res = browser.As(alice).Get("/pages/admin").RequireStatus(http.StatusForbidden)
	if string(res.Body) != "error 403 forbidden" {
		t.Errorf("403 page: %q", res.Body)
	}
	// A program gets the problem.
	c.WithoutRedirects().Get("/pages/signed-in").RequireUnauthenticated()
	// An operation is never redirected.
	browser.Get("/v1/guarded/signed-in").RequireStatus(http.StatusUnauthorized)
	// The static files of the views are public.
	c.Get("/static/app.css").RequireStatus(http.StatusOK)
}

func TestSignInPageMustBeLocal(t *testing.T) {
	app := goseitest.New()
	app.Use(web.New(web.Config{}, web.WithSignInPage("https://evil.example/sign-in")))
	if err := app.Execute(context.Background(), []string{"routes"}); err == nil || !strings.Contains(err.Error(), "path of this site") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]string{
		"/orders?x=1":          "/orders?x=1",
		"/":                    "/",
		"":                     "/",
		"orders":               "/",
		"//evil.example/x":     "/",
		"/\\evil.example":      "/",
		"https://evil.example": "/",
		"/a\r\nLocation: x":    "/",
		"javascript:alert(1)":  "/",
	} {
		if got := web.LocalPath(in); got != want {
			t.Errorf("LocalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAccessInTheOpenAPIDocument(t *testing.T) {
	c := webtest.New(t, []gosei.Module{headerAuth{"gateway", "X-User-ID"}, cookieAuth{}, guarded{}})
	var doc struct {
		Components struct {
			SecuritySchemes map[string]map[string]string `json:"securitySchemes"`
		} `json:"components"`
		Paths map[string]map[string]struct {
			Security  []map[string][]string `json:"security"`
			Responses map[string]struct {
				Content map[string]struct {
					Schema struct {
						AllOf []struct {
							Properties map[string]struct {
								Enum []string `json:"enum"`
							} `json:"properties"`
						} `json:"allOf"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(openapi(t, c)), &doc); err != nil {
		t.Fatal(err)
	}
	if s := doc.Components.SecuritySchemes["gateway"]; s["type"] != "apiKey" || s["in"] != "header" || s["name"] != "X-User-ID" {
		t.Errorf("gateway scheme: %v", s)
	}
	if s := doc.Components.SecuritySchemes["cookie"]; s["in"] != "cookie" || s["name"] != "sid" {
		t.Errorf("cookie scheme: %v", s)
	}
	codes := func(path, method, status string) []string {
		r, ok := doc.Paths[path][method].Responses[status]
		if !ok {
			return nil
		}
		return r.Content[web.ProblemContentType].Schema.AllOf[1].Properties["errorCode"].Enum
	}
	sec := func(path, method string) string {
		b, _ := json.Marshal(doc.Paths[path][method].Security)
		return string(b)
	}
	for _, tc := range []struct{ path, method, security, s401, s403 string }{
		{"/v1/guarded/public", "get", `[{},{"gateway":[]},{"cookie":[]}]`, "unauthenticated", ""},
		{"/v1/guarded/signed-in", "get", `[{"gateway":[]},{"cookie":[]}]`, "unauthenticated", ""},
		{"/v1/guarded/undeclared", "get", `[{"gateway":[]},{"cookie":[]}]`, "unauthenticated", ""},
		{"/v1/guarded/admin", "get", `[{"gateway":["admin","owner"]},{"cookie":["admin","owner"]}]`, "unauthenticated", "forbidden"},
		{"/v1/guarded/items", "post", `[{"gateway":[]},{"cookie":[]}]`, "unauthenticated", "cross_site_request"},
	} {
		if got := sec(tc.path, tc.method); got != tc.security {
			t.Errorf("%s %s security = %s, want %s", tc.method, tc.path, got, tc.security)
		}
		if got := strings.Join(codes(tc.path, tc.method, "401"), ","); got != tc.s401 {
			t.Errorf("%s %s 401 = %q, want %q", tc.method, tc.path, got, tc.s401)
		}
		if got := strings.Join(codes(tc.path, tc.method, "403"), ","); got != tc.s403 {
			t.Errorf("%s %s 403 = %q, want %q", tc.method, tc.path, got, tc.s403)
		}
	}
}

// cookieAuth recognises the user in the cookie "sid".
type cookieAuth struct{}

func (cookieAuth) Name() string { return "auth-cookie" }
func (cookieAuth) Scheme() auth.Scheme {
	return auth.Scheme{Name: "cookie", In: auth.InCookie, Param: "sid"}
}

func (cookieAuth) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	if v := r.Cookie("sid"); v != "" {
		return &auth.Identity{UserID: v}, nil
	}
	return nil, nil
}

func TestCrossSiteRequestsAreRefusedWhereCookiesAuthenticate(t *testing.T) {
	c := webtest.New(t, []gosei.Module{cookieAuth{}, headerAuth{"gateway", "X-User-ID"}, guarded{}})
	signed := c.With("Cookie", "sid="+alice)

	crossSite := signed.With("Sec-Fetch-Site", "cross-site")
	crossSite.Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireProblem(http.StatusForbidden, "cross_site_request")
	crossSite.Post("/pages/form", "a=1").RequireProblem(http.StatusForbidden, "cross_site_request")
	// Anonymous too: signing in from another site is forgery as well.
	c.With("Sec-Fetch-Site", "cross-site").Post("/v1/guarded/public-items", map[string]any{"name": "abc"}).RequireProblem(http.StatusForbidden, "cross_site_request")
	// A browser too old for Sec-Fetch-Site, sending another Origin.
	signed.With("Origin", "https://evil.example").Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireProblem(http.StatusForbidden, "cross_site_request")

	// Same origin, and programs that send neither header, pass.
	signed.With("Sec-Fetch-Site", "same-origin").Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireStatus(http.StatusOK)
	signed.With("Origin", strings.TrimSuffix(c.URL(""), "/")).Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireStatus(http.StatusOK)
	signed.Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireStatus(http.StatusOK)
	// Safe methods are not checked.
	crossSite.Get("/v1/guarded/signed-in").RequireStatus(http.StatusOK)
	// An identity from a header is not forged by a browser.
	c.With("X-User-ID", alice).With("Sec-Fetch-Site", "cross-site").Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireStatus(http.StatusOK)
}

func TestNoCrossSiteCheckWithoutCookies(t *testing.T) {
	c := webtest.New(t, []gosei.Module{headerAuth{"gateway", "X-User-ID"}, guarded{}})
	c.With("Sec-Fetch-Site", "cross-site").Post("/v1/guarded/public-items", map[string]any{"name": "abc"}).RequireStatus(http.StatusOK)
}

func TestIdentityIsInTheLogs(t *testing.T) {
	var buf syncBuffer
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: &buf})))
	app.Use(headerAuth{"gateway", "X-User-ID"}, guarded{}, server)
	goseitest.Run(t, app)

	req, _ := http.NewRequest(http.MethodGet, "http://"+server.Addr()+"/v1/guarded/signed-in", nil)
	req.Header.Set("X-User-ID", alice)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	found := false
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, "http.request.completed") {
			found = true
			if !strings.Contains(line, `"user_id":"`+alice+`"`) {
				t.Errorf("access log without the user: %s", line)
			}
		}
	}
	if !found {
		t.Fatalf("no access log record in %s", buf.String())
	}
}

func TestIdentityHelpers(t *testing.T) {
	ctx := context.Background()
	if _, ok := auth.From(ctx); ok {
		t.Error("identity in an empty context")
	}
	if _, err := auth.Require(ctx); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("Require: %v", err)
	}
	ctx = auth.With(ctx, auth.Identity{UserID: alice, Roles: []string{"b", "a", "b"}})
	id, _ := auth.From(ctx)
	if strings.Join(id.Roles, ",") != "a,b" || logger.UserID(ctx) != alice {
		t.Errorf("identity %+v, log user %q", id, logger.UserID(ctx))
	}
	if _, err := auth.RequireRole(ctx, "c"); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("RequireRole: %v", err)
	}
	if !errors.Is(auth.Refuse("x"), auth.ErrUnauthenticated) || errors.Is(auth.Deny("x"), auth.ErrUnauthenticated) {
		t.Error("Refuse/Deny do not match their sentinels")
	}
}

func TestDeclarationsAreCheckedAtRegistration(t *testing.T) {
	for name, fn := range map[string]func(){
		"no role":      func() { web.Role() },
		"invalid role": func() { web.Role("Has Space") },
		"twice": func() {
			op := &huma.Operation{}
			web.Public()(op)
			web.SignedIn()(op)
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}

func TestWebtestAsNeedsTheAuthenticator(t *testing.T) {
	ft := &fatalRecorder{TB: t}
	func() {
		defer func() { _ = recover() }()
		webtest.New(ft, []gosei.Module{guarded{}}).As(alice)
	}()
	if !strings.Contains(ft.msg, "webtest.Auth()") {
		t.Errorf("As without Auth: %q", ft.msg)
	}
	// A header of the test user that does not come from this test is
	// refused, not trusted.
	other := webtest.New(t, []gosei.Module{webtest.Auth(), guarded{}})
	other.With("X-Gosei-Test-User", "guess;"+alice+";admin").Get("/v1/guarded/public").RequireUnauthenticated()
}

// fatalRecorder records the message of Fatalf and stops the goroutine
// like testing does, by panicking.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.msg = strings.TrimSpace(format)
	if len(args) > 0 {
		f.msg = format
	}
	panic("fatal")
}

func (f *fatalRecorder) Helper() {}

func openapi(t *testing.T, c *webtest.Client) string {
	t.Helper()
	data, err := c.Server.API().OpenAPI().MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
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

// TestSignInComesBackToAPageThatExists: what a browser and htmx send when
// the session is over, and where the person comes back to.
func TestSignInComesBackToAPageThatExists(t *testing.T) {
	c := webtest.New(t, []gosei.Module{webtest.Auth(), guarded{}}, web.WithSignInPage("/sign-in")).WithoutRedirects()
	site := c.URL("")
	for name, tc := range map[string]struct {
		method, path string
		header       map[string]string
		next         string
	}{
		"a form, from the page that holds it":     {"POST", "/pages/form", map[string]string{"Accept": "text/html", "Referer": site + "/pages/signed-in?tab=2"}, "/pages/signed-in?tab=2"},
		"a form, without a Referer":               {"POST", "/pages/form", map[string]string{"Accept": "text/html"}, "/"},
		"a form, from a path only a POST answers": {"POST", "/pages/form", map[string]string{"Accept": "text/html", "Referer": site + "/pages/form"}, "/"},
		"a form, from another site":               {"POST", "/pages/form", map[string]string{"Accept": "text/html", "Referer": "https://evil.example/pages/signed-in"}, "/"},
		"a form, from the other host in the path": {"POST", "/pages/form", map[string]string{"Accept": "text/html", "Referer": site + "//evil.example/pages"}, "/"},
		"a form, from the sign-in page":           {"POST", "/pages/form", map[string]string{"Accept": "text/html", "Referer": site + "/sign-in?next=%2Fpages"}, "/"},
		"htmx, a fragment polled":                 {"GET", "/pages/signed-in", map[string]string{"Accept": "*/*", "HX-Request": "true", "HX-Current-URL": site + "/pages/public?q=a"}, "/pages/public?q=a"},
		"htmx, a form":                            {"POST", "/pages/form", map[string]string{"Accept": "*/*", "HX-Request": "true", "HX-Current-URL": site + "/pages/public"}, "/pages/public"},
		"htmx, a page of another site":            {"GET", "/pages/signed-in", map[string]string{"Accept": "*/*", "HX-Request": "true", "HX-Current-URL": "https://evil.example/pages/public"}, "/"},
		"htmx, an address not a URL":              {"GET", "/pages/signed-in", map[string]string{"Accept": "*/*", "HX-Request": "true", "HX-Current-URL": "://"}, "/"},
	} {
		client := c
		for k, v := range tc.header {
			client = client.With(k, v)
		}
		res := client.Do(tc.method, tc.path, nil)
		got, status := res.Header.Get("Location"), http.StatusSeeOther
		if tc.header["HX-Request"] != "" {
			got, status = res.Header.Get("HX-Redirect"), http.StatusUnauthorized
		}
		if want := "/sign-in?next=" + url.QueryEscape(tc.next); res.Status != status || got != want {
			t.Errorf("%s: %d to %q, want %d to %q", name, res.Status, got, status, want)
		}
	}
	// A user without the role is not sent to sign in, with htmx either.
	if res := c.As(alice).With("HX-Request", "true").Get("/pages/admin").RequireStatus(http.StatusForbidden); res.Header.Get("HX-Redirect") != "" {
		t.Error("a 403 is sent to the sign-in page")
	}
}
