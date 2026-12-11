package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/cache"
	"github.com/ifzenelse-team/gosei/cache/cachetest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// limited has operations and plain routes with rate limits of 2 a minute.
type throttled struct{}

func (throttled) Name() string { return "limited" }

type throttledSubscribe struct {
	Body struct {
		Email string `json:"email" format:"email"`
	}
}

type okOutput struct {
	Body struct {
		OK bool `json:"ok"`
	}
}

func ok(context.Context, *struct{}) (*okOutput, error) {
	out := &okOutput{}
	out.Body.OK = true
	return out, nil
}

func (throttled) Routes(r *web.Router) {
	api := r.Group("/v1/limited")
	huma.Get(api, "/ip", ok, func(op *huma.Operation) { op.OperationID = "limited-ip" },
		web.Public(), web.RateLimit(2, time.Minute, web.ByIP()))
	huma.Get(api, "/user", ok, func(op *huma.Operation) { op.OperationID = "limited-user" },
		web.Public(), web.RateLimit(2, time.Minute, web.ByUser()))
	huma.Get(api, "/key", ok, func(op *huma.Operation) { op.OperationID = "limited-key" },
		web.Public(), web.RateLimit(2, time.Minute, web.ByHeader("X-Client-Id")))
	huma.Get(api, "/two", ok, func(op *huma.Operation) { op.OperationID = "limited-two" },
		web.Public(), web.RateLimit(3, time.Minute, web.ByIP()), web.RateLimit(5, time.Hour, web.ByIP()))
	huma.Post(api, "/subscribe", func(ctx context.Context, _ *throttledSubscribe) (*okOutput, error) { return ok(ctx, nil) },
		func(op *huma.Operation) { op.OperationID = "limited-subscribe" },
		web.Public(), web.RateLimit(2, time.Minute, web.ByIP()))
	huma.Get(api, "/signed-in", ok, func(op *huma.Operation) { op.OperationID = "limited-signed-in" },
		web.SignedIn(), web.RateLimit(2, time.Minute, web.ByIP()))

	f := r.Fiber()
	f.Get("/limited/page", web.Public(), web.RateLimit(2, time.Minute, web.ByIP()), func(c fiber.Ctx) error { return c.SendString("page") })
	g := f.Group("/limited/group", web.Public(), web.RateLimit(2, time.Minute, web.ByIP()))
	g.Get("/a", func(c fiber.Ctx) error { return c.SendString("a") })
	g.Get("/b", func(c fiber.Ctx) error { return c.SendString("b") })
}

// limitedApp runs limited with its clock 10 seconds into a minute, and the
// modules given (a store, an authenticator).
func limitedApp(t *testing.T, cfg web.Config, modules ...gosei.Module) (*webtest.Client, *cachetest.Clock) {
	t.Helper()
	clock := cachetest.NewClock()
	clock.Advance(10 * time.Second)
	cfg.Host = "127.0.0.1"
	server := web.New(cfg, web.WithClock(clock.Now))
	app := goseitest.New()
	app.Use(modules...).Use(throttled{}, server)
	return webtest.Run(t, app, server), clock
}

func requireLimited(t *testing.T, res *webtest.Response, retryAfter string) {
	t.Helper()
	res.RequireProblem(http.StatusTooManyRequests, web.CodeRateLimited)
	if got := res.Header.Get("Retry-After"); got != retryAfter {
		t.Errorf("Retry-After = %q; want %q", got, retryAfter)
	}
}

func TestARateLimitRefusesUntilTheWindowEnds(t *testing.T) {
	store, _ := cachetest.New()
	c, clock := limitedApp(t, web.Config{}, store)
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	clock.Advance(20 * time.Second)
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	requireLimited(t, c.Get("/v1/limited/ip"), "30") // the window of the minute ends at :60
	clock.Advance(29 * time.Second)
	requireLimited(t, c.Get("/v1/limited/ip"), "1")
	clock.Advance(time.Second)
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK) // a new window
	// Another operation of the same limit counts apart.
	c.Get("/v1/limited/two").RequireStatus(http.StatusOK)
}

func TestARateLimitIsCountedInTheCacheStore(t *testing.T) {
	store, _ := cachetest.New()
	c, _ := limitedApp(t, web.Config{}, store)
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	var counted bool
	for _, st := range store.Monitor().Stats() {
		counted = counted || st.Namespace == "ratelimit"
	}
	if !counted || store.Len() != 1 {
		t.Errorf("the count is not in the store: %d entries, %+v", store.Len(), store.Monitor().Stats())
	}
}

// TestTwoInstancesShareTheirCount: two applications on one store, as two
// instances on one Redis server.
func TestTwoInstancesShareTheirCount(t *testing.T) {
	store, _ := cachetest.New()
	a, _ := limitedApp(t, web.Config{}, store)
	b, _ := limitedApp(t, web.Config{}, store)
	a.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	b.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	requireLimited(t, a.Get("/v1/limited/ip"), "50")
	requireLimited(t, b.Get("/v1/limited/ip"), "50")
}

func TestSeveralLimitsAllHold(t *testing.T) {
	c, clock := limitedApp(t, web.Config{})
	for range 3 {
		c.Get("/v1/limited/two").RequireStatus(http.StatusOK)
	}
	requireLimited(t, c.Get("/v1/limited/two"), "50") // 3 a minute
	clock.Advance(time.Minute)
	c.Get("/v1/limited/two").RequireStatus(http.StatusOK) // 5 an hour: the 4th and 5th counted
	requireLimited(t, c.Get("/v1/limited/two"), "3530")   // 3 a minute and 5 an hour: the hour ends later
}

// TestTheLimitIsCheckedBeforeTheInputAndTheAccess: a request over the
// limit is refused before its body is decoded and validated and before
// its access is checked.
func TestTheLimitIsCheckedBeforeTheInputAndTheAccess(t *testing.T) {
	c, _ := limitedApp(t, web.Config{}, webtest.Auth())
	for range 2 {
		c.Post("/v1/limited/subscribe", map[string]any{"email": "not an address"}).RequireStatus(http.StatusUnprocessableEntity)
	}
	requireLimited(t, c.Post("/v1/limited/subscribe", map[string]any{"email": "not an address"}), "50")
	requireLimited(t, c.Do(http.MethodPost, "/v1/limited/subscribe", "{not json"), "50")

	for range 2 {
		c.Get("/v1/limited/signed-in").RequireUnauthenticated()
	}
	requireLimited(t, c.Get("/v1/limited/signed-in"), "50")
}

func TestARateLimitByIPCannotBeEscapedWithForwardingHeaders(t *testing.T) {
	for name, cfg := range map[string]web.Config{
		"without a proxy":                     {},
		"from a peer that is not the proxy":   {TrustProxy: true, TrustedProxies: prefixes(t, "10.0.0.0/8")},
		"behind a proxy that appends its hop": {TrustProxy: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := limitedApp(t, cfg)
			for i, forged := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3"} {
				// With a trusted proxy, the proxy would append 127.0.0.1;
				// the client's own entries are on the left.
				header := forged
				if cfg.TrustProxy && len(cfg.TrustedProxies) == 0 {
					header = forged + ", 198.51.100.7"
				}
				res := c.With("X-Forwarded-For", header).With("X-Real-Ip", forged).Get("/v1/limited/ip")
				if i < 2 {
					res.RequireStatus(http.StatusOK)
				} else {
					requireLimited(t, res, "50")
				}
			}
		})
	}
}

func TestARateLimitByUserCountsEachUser(t *testing.T) {
	c, _ := limitedApp(t, web.Config{}, webtest.Auth())
	alice, bob := c.As("11111111-1111-1111-1111-111111111111"), c.As("22222222-2222-2222-2222-222222222222")
	alice.Get("/v1/limited/user").RequireStatus(http.StatusOK)
	alice.Get("/v1/limited/user").RequireStatus(http.StatusOK)
	requireLimited(t, alice.Get("/v1/limited/user"), "50")
	bob.Get("/v1/limited/user").RequireStatus(http.StatusOK)
	// Without an identity, by the client address.
	c.Get("/v1/limited/user").RequireStatus(http.StatusOK)
	c.Get("/v1/limited/user").RequireStatus(http.StatusOK)
	requireLimited(t, c.Get("/v1/limited/user"), "50")
	bob.Get("/v1/limited/user").RequireStatus(http.StatusOK)
}

func TestARateLimitByHeaderCountsEachValue(t *testing.T) {
	c, _ := limitedApp(t, web.Config{})
	one, two := c.With("X-Client-Id", "one"), c.With("X-Client-Id", "two")
	one.Get("/v1/limited/key").RequireStatus(http.StatusOK)
	one.Get("/v1/limited/key").RequireStatus(http.StatusOK)
	requireLimited(t, one.Get("/v1/limited/key"), "50")
	two.Get("/v1/limited/key").RequireStatus(http.StatusOK)
	c.Get("/v1/limited/key").RequireStatus(http.StatusOK) // without it, by address
}

func TestARateLimitOfPlainRoutesAndGroups(t *testing.T) {
	c, _ := limitedApp(t, web.Config{})
	c.Get("/limited/page").RequireStatus(http.StatusOK)
	c.Get("/limited/page").RequireStatus(http.StatusOK)
	requireLimited(t, c.Get("/limited/page"), "50")
	// The limit of a group, counted per route.
	for _, path := range []string{"/limited/group/a", "/limited/group/b"} {
		c.Get(path).RequireStatus(http.StatusOK)
		c.Get(path).RequireStatus(http.StatusOK)
		requireLimited(t, c.Get(path), "50")
	}
}

// storeModule makes a module of a store.
type storeModule struct{ cache.Store }

func (storeModule) Name() string { return "cache" }

// TestAFailingStoreDoesNotTakeTheAPIDown: the limit fails open to the
// memory of the instance — still a limit, per instance.
func TestAFailingStoreDoesNotTakeTheAPIDown(t *testing.T) {
	c, _ := limitedApp(t, web.Config{}, storeModule{cachetest.Failing(nil)})
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	requireLimited(t, c.Get("/v1/limited/ip"), "50")
}

func TestWithoutAStoreTheLimitIsPerInstanceAndSaysSo(t *testing.T) {
	c, _ := limitedApp(t, web.Config{})
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	c.Get("/v1/limited/ip").RequireStatus(http.StatusOK)
	requireLimited(t, c.Get("/v1/limited/ip"), "50")
	if n := strings.Count(strings.Join(goseitest.Logs(c.App, ""), "\n"), "web.ratelimit.local"); n != 1 {
		t.Errorf("web.ratelimit.local logged %d times; want once", n)
	}

	store, _ := cachetest.New()
	withStore, _ := limitedApp(t, web.Config{}, store)
	if logs := strings.Join(goseitest.Logs(withStore.App, ""), "\n"); strings.Contains(logs, "web.ratelimit.local") {
		t.Errorf("web.ratelimit.local with a store:\n%s", logs)
	}
}

func TestRateLimitsAreDocumentedAndListed(t *testing.T) {
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(throttled{}, web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"openapi", "-json"}); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Limits    []map[string]any `json:"x-gosei-rate-limits"`
			Responses map[string]struct {
				Headers map[string]any `json:"headers"`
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
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/v1/limited/two"]["get"]
	if len(op.Limits) != 2 || op.Limits[0]["limit"] != float64(3) || op.Limits[0]["perSeconds"] != float64(60) || op.Limits[0]["by"] != "ip" {
		t.Errorf("x-gosei-rate-limits = %v", op.Limits)
	}
	tooMany, ok := op.Responses["429"]
	if !ok || tooMany.Headers["Retry-After"] == nil {
		t.Fatalf("the 429 response with Retry-After is not documented: %+v", op.Responses)
	}
	schema := tooMany.Content[web.ProblemContentType].Schema
	if len(schema.AllOf) != 2 || len(schema.AllOf[1].Properties["errorCode"].Enum) != 1 || schema.AllOf[1].Properties["errorCode"].Enum[0] != web.CodeRateLimited {
		t.Errorf("the errorCode of 429 is not rate_limited: %+v", schema)
	}

	out.Reset()
	app = gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(throttled{}, web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LIMIT", "2/1m(ip)", "3/1m(ip),5/1h(ip)", "2/1m(user)", "2/1m(header:X-Client-Id)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("routes lack %q:\n%s", want, out.String())
		}
	}
	// The plain routes too, with their access and limits, as routes.
	for _, want := range [][]string{{"GET", "/limited/page", "-", "-", "public", "2/1m(ip)", "route"}, {"GET", "/limited/group/b", "-", "-", "public", "2/1m(ip)", "route"}} {
		found := false
		for _, line := range strings.Split(out.String(), "\n") {
			found = found || slices.Equal(strings.Fields(line), want)
		}
		if !found {
			t.Errorf("routes lack %q:\n%s", want, out.String())
		}
	}
}

func TestRateLimitRefusesMistakes(t *testing.T) {
	for name, fn := range map[string]func(){
		"no request":      func() { web.RateLimit(0, time.Minute, web.ByIP()) },
		"under a second":  func() { web.RateLimit(1, time.Millisecond*500, web.ByIP()) },
		"no key":          func() { web.RateLimit(1, time.Minute, web.LimitKey{}) },
		"no header":       func() { web.ByHeader("") },
		"declared twice":  func() { l := web.RateLimit(1, time.Minute, web.ByIP()); op := &huma.Operation{}; l(op); l(op) },
		"on a middleware": func() { limitedRouter(t).Use(web.RateLimit(1, time.Minute, web.ByIP())) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			fn()
		})
	}
}

// limitedRouter is the guarded router of a fresh server.
func limitedRouter(t *testing.T) fiber.Router {
	t.Helper()
	var router fiber.Router
	app := goseitest.New()
	app.Use(routesOf(func(r *web.Router) { router = r.Fiber() }), web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"routes"}); err != nil {
		t.Fatal(err)
	}
	return router
}

// routesOf is a module whose routes are fn.
type routesOf func(r *web.Router)

func (routesOf) Name() string           { return "routes" }
func (f routesOf) Routes(r *web.Router) { f(r) }
