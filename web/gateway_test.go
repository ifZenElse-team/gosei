package web_test

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/gateway"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func TestGatewayThroughHTTP(t *testing.T) {
	loopback := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	c := webtest.New(t, []gosei.Module{gateway.New(gateway.Config{TrustedNetworks: loopback}), guarded{}})

	var got whoOutput
	c.With("X-User-ID", "{"+alice+"}").With("X-User-Roles", "admin").Get("/v1/guarded/admin").RequireStatus(http.StatusOK).JSON(&got.Body)
	if got.Body.UserID != alice || got.Body.Method != gateway.SchemeName {
		t.Errorf("identity: %+v", got.Body)
	}
	c.With("X-User-ID", alice).Get("/v1/guarded/admin").RequireForbidden()
	c.Get("/v1/guarded/undeclared").RequireUnauthenticated()
	c.Get("/v1/guarded/public").RequireStatus(http.StatusOK)
	// A malformed ID is refused even where anonymous callers are welcome.
	c.With("X-User-ID", "not-a-uuid").Get("/v1/guarded/public").RequireUnauthenticated()
	// Not subject to the protection against cross-site requests.
	c.With("X-User-ID", alice).With("Sec-Fetch-Site", "cross-site").Post("/v1/guarded/items", map[string]any{"name": "abc"}).RequireStatus(http.StatusOK)

	// From an address outside the trusted networks: refused.
	elsewhere := webtest.New(t, []gosei.Module{gateway.New(gateway.Config{TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}), guarded{}})
	elsewhere.With("X-User-ID", alice).Get("/v1/guarded/public").RequireUnauthenticated()
	elsewhere.Get("/v1/guarded/public").RequireStatus(http.StatusOK)
}
