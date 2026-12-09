package web_test

import (
	"io"
	"net/http"
	"net/netip"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// whoAmI answers the client address of the request.
type whoAmI struct{}

func (whoAmI) Name() string { return "whoami" }

func (whoAmI) Routes(r *web.Router) {
	r.Fiber().Get("/ip", web.Public(), func(c fiber.Ctx) error { return c.SendString(web.ClientIP(c.Context())) })
}

func clientFor(t *testing.T, cfg web.Config) *webtest.Client {
	t.Helper()
	cfg.Host = "127.0.0.1"
	server := web.New(cfg)
	app := goseitest.New()
	app.Use(whoAmI{}, server)
	return webtest.Run(t, app, server)
}

func prefixes(t *testing.T, ps ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, len(ps))
	for i, p := range ps {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// TestTheClientAddressCannotBeSpoofed: the test client connects from
// 127.0.0.1; every header below is what a client can send.
func TestTheClientAddressCannotBeSpoofed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     web.Config
		headers map[string]string
		want    string
	}{
		{"no proxy: the headers are ignored", web.Config{},
			map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Real-Ip": "203.0.113.9"}, "127.0.0.1"},
		{"behind a proxy: the entry it appended, not what the client sent", web.Config{TrustProxy: true},
			map[string]string{"X-Forwarded-For": "6.6.6.6, 198.51.100.7"}, "198.51.100.7"},
		{"behind a proxy: X-Real-Ip does not override X-Forwarded-For", web.Config{TrustProxy: true},
			map[string]string{"X-Forwarded-For": "198.51.100.7", "X-Real-Ip": "6.6.6.6"}, "198.51.100.7"},
		{"behind a proxy: X-Real-Ip without X-Forwarded-For", web.Config{TrustProxy: true},
			map[string]string{"X-Real-Ip": "198.51.100.7"}, "198.51.100.7"},
		{"behind a proxy: a hop with a port", web.Config{TrustProxy: true},
			map[string]string{"X-Forwarded-For": "198.51.100.7:4711"}, "198.51.100.7"},
		{"behind a proxy: IPv6", web.Config{TrustProxy: true},
			map[string]string{"X-Forwarded-For": "[2001:db8::1]:443"}, "2001:db8::1"},
		{"behind a proxy: garbage is never an address", web.Config{TrustProxy: true},
			map[string]string{"X-Forwarded-For": "1.2.3.4, <script>"}, "127.0.0.1"},
		{"behind a proxy: garbage in X-Real-Ip", web.Config{TrustProxy: true},
			map[string]string{"X-Real-Ip": "anything"}, "127.0.0.1"},
		{"from a peer that is not a trusted proxy: the headers are ignored",
			web.Config{TrustProxy: true, TrustedProxies: prefixes(t, "10.0.0.0/8")},
			map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Real-Ip": "203.0.113.9"}, "127.0.0.1"},
		{"through trusted proxies: the rightmost address outside them",
			web.Config{TrustProxy: true, TrustedProxies: prefixes(t, "127.0.0.0/8", "10.0.0.0/8")},
			map[string]string{"X-Forwarded-For": "6.6.6.6, 198.51.100.7, 10.1.2.3, 10.4.5.6"}, "198.51.100.7"},
		{"through trusted proxies only: the first of them",
			web.Config{TrustProxy: true, TrustedProxies: prefixes(t, "127.0.0.0/8", "10.0.0.0/8")},
			map[string]string{"X-Forwarded-For": "10.1.2.3, 10.4.5.6"}, "10.1.2.3"},
		{"through trusted proxies: garbage stops the walk",
			web.Config{TrustProxy: true, TrustedProxies: prefixes(t, "127.0.0.0/8", "10.0.0.0/8")},
			map[string]string{"X-Forwarded-For": "6.6.6.6, nonsense, 10.4.5.6"}, "10.4.5.6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := clientFor(t, tc.cfg)
			for k, v := range tc.headers {
				c = c.With(k, v)
			}
			if got := string(c.Get("/ip").RequireStatus(200).Body); got != tc.want {
				t.Errorf("client address = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestSeveralForwardedForHeadersAreOneList(t *testing.T) {
	c := clientFor(t, web.Config{TrustProxy: true})
	// net/http sends two header lines.
	res := getWith(t, c.URL("/ip"), map[string][]string{"X-Forwarded-For": {"6.6.6.6", "198.51.100.7"}})
	if res != "198.51.100.7" {
		t.Errorf("client address = %q; want the last entry of the last header", res)
	}
}

func getWith(t *testing.T, url string, header map[string][]string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return string(body)
}
