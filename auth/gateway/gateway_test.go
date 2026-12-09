package gateway_test

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/gateway"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

type request struct {
	headers map[string]string
	peer    string
}

func (r request) Header(name string) string { return r.headers[name] }
func (r request) Cookie(string) string      { return "" }
func (r request) RemoteAddr() string        { return r.peer }

const user = "0b0e5d2e-0000-4000-8000-000000000001"

func initialized(t *testing.T, cfg gateway.Config) *gateway.Gateway {
	t.Helper()
	g := gateway.New(cfg)
	app := goseitest.New()
	if err := g.Init(app); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestHeadersFromTrustedNetworks(t *testing.T) {
	g := initialized(t, gateway.Config{TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	ctx := context.Background()

	id, err := g.Authenticate(ctx, request{map[string]string{
		"X-User-ID": strings.ToUpper(user), "X-User-Roles": " admin, editor ,,", "X-User-Email": "a@example.com",
	}, "10.1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	if id.UserID != user || strings.Join(id.Roles, ",") != "admin,editor" || id.Email != "a@example.com" {
		t.Errorf("identity: %+v", id)
	}
	// IPv4 mapped into IPv6 is the same address.
	if _, err := g.Authenticate(ctx, request{map[string]string{"X-User-ID": user}, "::ffff:10.0.0.1"}); err != nil {
		t.Errorf("mapped address: %v", err)
	}
	// Without headers: anonymous, from anywhere.
	if id, err := g.Authenticate(ctx, request{map[string]string{}, "203.0.113.9"}); id != nil || err != nil {
		t.Errorf("no headers: %v %v", id, err)
	}
	// With headers from elsewhere: refused, not anonymous.
	for _, peer := range []string{"203.0.113.9", "127.0.0.1", "not an address", ""} {
		if _, err := g.Authenticate(ctx, request{map[string]string{"X-User-ID": user}, peer}); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Errorf("headers from %q: %v", peer, err)
		}
	}
	// Roles alone from elsewhere are refused too.
	if _, err := g.Authenticate(ctx, request{map[string]string{"X-User-Roles": "admin"}, "203.0.113.9"}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("roles from outside: %v", err)
	}
}

func TestMalformedHeadersAreRefused(t *testing.T) {
	g := initialized(t, gateway.Config{TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}})
	for name, h := range map[string]map[string]string{
		"not a uuid":      {"X-User-ID": "not-a-uuid"},
		"nil uuid":        {"X-User-ID": "00000000-0000-0000-0000-000000000000"},
		"roles, no user":  {"X-User-Roles": "admin"},
		"invalid role":    {"X-User-ID": user, "X-User-Roles": "Admin"},
		"role with space": {"X-User-ID": user, "X-User-Roles": "a b"},
	} {
		id, err := g.Authenticate(context.Background(), request{h, "10.0.0.1"})
		if id != nil || !errors.Is(err, auth.ErrUnauthenticated) {
			t.Errorf("%s: %v %v", name, id, err)
		}
	}
}

func TestSecret(t *testing.T) {
	secret := "a-long-shared-secret-of-the-gateway"
	g := initialized(t, gateway.Config{Secret: secret})
	ctx := context.Background()
	if _, err := g.Authenticate(ctx, request{map[string]string{"X-User-ID": user, "X-Gateway-Secret": secret}, "203.0.113.9"}); err != nil {
		t.Errorf("with the secret: %v", err)
	}
	for _, s := range []string{"", "wrong", secret + "x"} {
		if _, err := g.Authenticate(ctx, request{map[string]string{"X-User-ID": user, "X-Gateway-Secret": s}, "10.0.0.1"}); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Errorf("secret %q: %v", s, err)
		}
	}
	// Both checks: both must pass.
	both := initialized(t, gateway.Config{Secret: secret, TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	if _, err := both.Authenticate(ctx, request{map[string]string{"X-User-ID": user, "X-Gateway-Secret": secret}, "203.0.113.9"}); err == nil {
		t.Error("the secret from an untrusted network was accepted")
	}
}

func TestCustomHeaders(t *testing.T) {
	g := initialized(t, gateway.Config{Secret: "0123456789abcdef", UserHeader: "X-Auth-User", RolesHeader: "X-Auth-Groups", SecretHeader: "X-Edge"})
	id, err := g.Authenticate(context.Background(), request{map[string]string{"X-Auth-User": user, "X-Auth-Groups": "ops", "X-Edge": "0123456789abcdef"}, "10.0.0.1"})
	if err != nil || id.Roles[0] != "ops" {
		t.Fatalf("%v %v", id, err)
	}
	if g.Scheme().Param != "X-Auth-User" || g.Scheme().Name != gateway.SchemeName {
		t.Errorf("scheme: %+v", g.Scheme())
	}
}

func TestTrustMustBeConfigured(t *testing.T) {
	// Without trust, the application does not start — but its commands
	// (routes, openapi), which run Init and not Start, do.
	g := gateway.New(gateway.Config{})
	if err := g.Init(goseitest.New()); err != nil {
		t.Fatalf("Init without trust: %v", err)
	}
	err := g.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "GATEWAY__TRUSTED_NETWORKS") || !strings.Contains(err.Error(), "GATEWAY__SECRET") {
		t.Errorf("Start without trust: %v", err)
	}

	for name, cfg := range map[string]gateway.Config{
		"short secret": {Secret: "short"},
		"same headers": {Secret: "0123456789abcdef", UserHeader: "X-A", RolesHeader: "x-a"},
		"bad role map": {Secret: "0123456789abcdef", RoleMap: []string{"admin"}},
	} {
		err := gateway.New(cfg).Init(goseitest.New())
		if err == nil {
			t.Errorf("%s: initialized", name)
			continue
		}
		if strings.Contains(err.Error(), "0123456789abcdef") {
			t.Errorf("%s: the error leaks the secret: %v", name, err)
		}
	}
}

func TestTheShapeIsCheckedWhenTheConfigurationLoads(t *testing.T) {
	var cfg struct{ Gateway gateway.Config }
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(name string) (string, bool) {
		v, ok := map[string]string{
			"GATEWAY__SECRET":        "short-secret",
			"GATEWAY__ROLES_HEADER":  "X-User-ID",
			"GATEWAY__ROLE_MAP":      "system_user:admin,nonsense,a:b:c",
			"GATEWAY__EMAIL_HEADER":  "X-Mail",
			"GATEWAY__SECRET_HEADER": "X-Edge",
		}[name]
		return v, ok
	}))
	for _, want := range []string{
		"GATEWAY__SECRET is shorter than 16 characters",
		"GATEWAY__ROLES_HEADER (X-User-ID) is the header of UserHeader too",
		`GATEWAY__ROLE_MAP holds "nonsense"`,
		`GATEWAY__ROLE_MAP holds "a:b:c"`,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v does not say %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), "short-secret") {
		t.Errorf("the error leaks the secret: %v", err)
	}
	// Nothing at all is not a problem of the shape: commands run without it.
	var empty struct{ Gateway gateway.Config }
	if err := config.Load(&empty, config.WithFiles(), config.WithLookup(func(string) (string, bool) { return "", false })); err != nil {
		t.Errorf("an empty gateway section: %v", err)
	}
}

func TestRoleMap(t *testing.T) {
	g := initialized(t, gateway.Config{
		TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		RoleMap:         []string{"system_user:admin", " passport.admin : admin", "editor:editor", "editor:reviewer"},
	})
	ctx := context.Background()
	for roles, want := range map[string]string{
		"system_user":                "admin",
		"passport.admin,system_user": "admin",
		"editor":                     "editor,reviewer",
		// A role of the gateway the map does not name grants nothing, even
		// when it shares its name with one of the application.
		"admin,guest": "",
		"":            "",
	} {
		id, err := g.Authenticate(ctx, request{map[string]string{"X-User-ID": user, "X-User-Roles": roles}, "10.0.0.1"})
		if err != nil {
			t.Fatalf("%q: %v", roles, err)
		}
		if got := strings.Join(id.Roles, ","); got != want {
			t.Errorf("roles %q became %q, want %q", roles, got, want)
		}
	}
	// A malformed role is refused before it is mapped.
	if _, err := g.Authenticate(ctx, request{map[string]string{"X-User-ID": user, "X-User-Roles": "System_User"}, "10.0.0.1"}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("a malformed role: %v", err)
	}
}

func TestStartupWarning(t *testing.T) {
	var buf syncBuffer
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: &buf})))
	secret := "the-secret-must-never-be-logged"
	app.Use(gateway.New(gateway.Config{Secret: secret, TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}))
	goseitest.Run(t, app)
	out := buf.String()
	if !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, "auth.gateway.trusted") || !strings.Contains(out, "10.0.0.0/8") || !strings.Contains(out, "must remove") {
		t.Errorf("no loud line at startup: %s", out)
	}
	if strings.Contains(out, secret) {
		t.Errorf("the secret is in the log: %s", out)
	}
}

func TestParseUUID(t *testing.T) {
	canonical := "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
	for _, in := range []string{canonical, strings.ToUpper(canonical), "{" + canonical + "}", "urn:uuid:" + canonical, strings.ReplaceAll(canonical, "-", "")} {
		if got, ok := gateway.ParseUUID(in); !ok || got != canonical {
			t.Errorf("ParseUUID(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "x", canonical + "0", "6ba7b810-9dad-11d1-80b4_00c04fd430c8", "6ba7b810-9dad-11d1-80b4-00c04fd430cg", "{" + canonical} {
		if _, ok := gateway.ParseUUID(in); ok {
			t.Errorf("ParseUUID(%q) accepted", in)
		}
	}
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
