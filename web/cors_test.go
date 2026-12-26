package web_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

const appOrigin = "https://app.example.com"

// originClient serves the module of request_test.go where a cookie signs
// in, to the pages of the origins.
func originClient(t *testing.T, origins ...string) *webtest.Client {
	t.Helper()
	server := web.New(web.Config{Host: "127.0.0.1", AllowedOrigins: origins})
	app := goseitest.New()
	app.Use(cookieAuth{}, cookies{kept: make(chan *web.Request, 100)}, server)
	return webtest.Run(t, app, server)
}

func from(c *webtest.Client, origin, site string) *webtest.Client {
	return c.With("Origin", origin).With("Sec-Fetch-Site", site).With("Cookie", "sid="+alice)
}

func TestAPageOfAnAllowedOrigin(t *testing.T) {
	c := originClient(t, appOrigin, "http://localhost:5173")

	for _, origin := range []string{appOrigin, "http://localhost:5173"} {
		res := from(c, origin, "same-site").Post("/v1/set", nil).RequireStatus(http.StatusNoContent)
		for header, want := range map[string]string{
			"Access-Control-Allow-Origin":      origin,
			"Access-Control-Allow-Credentials": "true",
			"Vary":                             "Origin",
		} {
			if got := res.Header.Get(header); got != want {
				t.Errorf("%s: %s is %q, want %q", origin, header, got, want)
			}
		}
		if !strings.Contains(res.Header.Get("Access-Control-Expose-Headers"), "Retry-After") {
			t.Error("Retry-After is not exposed")
		}
	}

	// The page reads refusals and the probe as well.
	for path, status := range map[string]int{"/v1/refuse": http.StatusConflict, "/v1/nothing": http.StatusNotFound} {
		if res := from(c, appOrigin, "same-site").Post(path, nil).RequireStatus(status); res.Header.Get("Access-Control-Allow-Origin") != appOrigin {
			t.Errorf("%s: the page cannot read the refusal: %v", path, res.Header)
		}
	}
	res := c.With("Origin", appOrigin).Post("/v1/set", nil)
	res.RequireUnauthenticated()
	if res.Header.Get("Access-Control-Allow-Origin") != appOrigin {
		t.Error("the page cannot read a 401")
	}
	if res := from(c, appOrigin, "same-site").Get("/readyz"); res.Header.Get("Access-Control-Allow-Origin") != appOrigin {
		t.Error("the page cannot read /readyz")
	}
}

// The browser asks without the cookie: the question is answered before the
// access of the operation.
func TestThePreflight(t *testing.T) {
	c := originClient(t, appOrigin)
	ask := func(origin string) *webtest.Response {
		return c.With("Origin", origin).With("Access-Control-Request-Method", "DELETE").
			With("Access-Control-Request-Headers", "content-type,idempotency-key").Do(http.MethodOptions, "/v1/set", nil)
	}
	res := ask(appOrigin).RequireStatus(http.StatusNoContent)
	if res.Header.Get("Access-Control-Allow-Origin") != appOrigin || res.Header.Get("Access-Control-Allow-Credentials") != "true" ||
		!strings.Contains(res.Header.Get("Access-Control-Allow-Methods"), "DELETE") ||
		res.Header.Get("Access-Control-Allow-Headers") != "content-type,idempotency-key" {
		t.Errorf("the preflight: %v", res.Header)
	}
	res = ask("https://evil.example")
	for header := range res.Header {
		if strings.HasPrefix(header, "Access-Control-") {
			t.Errorf("another origin gets %s", header)
		}
	}
}

// What is not exactly an allowed origin gets nothing: its request is
// refused where it could change something, and its page reads no answer.
func TestAPageOfAnotherOrigin(t *testing.T) {
	c := originClient(t, appOrigin)
	for _, origin := range []string{
		"https://evil.example", "http://app.example.com", "https://app.example.com:8443", "https://x.app.example.com",
		"https://app.example.com.evil.example", "https://evil.example/https://app.example.com", "HTTPS://APP.EXAMPLE.COM", "null",
	} {
		for _, site := range []string{"same-site", "cross-site"} {
			res := from(c, origin, site).Post("/v1/set", nil)
			res.RequireProblem(http.StatusForbidden, "cross_site_request")
			if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("%s is allowed: %q", origin, got)
			}
		}
		if got := from(c, origin, "cross-site").Get("/readyz").Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%s may read: %q", origin, got)
		}
	}

	// Without the setting there is no trace of it.
	res := from(originClient(t), appOrigin, "same-site").Post("/v1/set", nil)
	res.RequireProblem(http.StatusForbidden, "cross_site_request")
	if res.Header.Get("Vary") != "" || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("without allowed origins: %v", res.Header)
	}
}

func TestAllowedOriginsAreOrigins(t *testing.T) {
	load := func(value string) (web.Config, error) {
		var cfg struct{ Web web.Config }
		err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(name string) (string, bool) {
			return value, name == "WEB__ALLOWED_ORIGINS"
		}))
		return cfg.Web, err
	}
	cfg, err := load("https://app.example.com, http://localhost:5173")
	if err != nil || len(cfg.AllowedOrigins) != 2 || cfg.AllowedOrigins[1] != "http://localhost:5173" {
		t.Fatalf("%q, %v", cfg.AllowedOrigins, err)
	}
	for _, bad := range []string{
		"*", "null", "app.example.com", "https://*.example.com", "https://app.example.com/", "https://app.example.com/x",
		"https://ann@app.example.com", "ftp://app.example.com", "https://App.example.com", "https://app.example.com:443", "http://app.example.com:80", "https://app.example.com:",
	} {
		if _, err := load(bad); err == nil || !strings.Contains(err.Error(), "WEB__ALLOWED_ORIGINS") {
			t.Errorf("%q: %v", bad, err)
		}
		// Also where the configuration is written in Go.
		app := goseitest.New()
		app.Use(web.New(web.Config{AllowedOrigins: []string{bad}}))
		if err := app.Execute(t.Context(), []string{"routes"}); err == nil || !strings.Contains(err.Error(), "AllowedOrigins") {
			t.Errorf("%q in Go: %v", bad, err)
		}
	}
}
