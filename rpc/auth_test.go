package rpc_test

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	testpb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/gateway"
	"github.com/ifzenelse-team/gosei/rpc"
	"github.com/ifzenelse-team/gosei/rpc/rpctest"
)

const alice = "0b0e5d2e-0000-4000-8000-000000000001"

// guarded is the test service with its access declared: signed in by
// default, UnaryCall public, StreamingOutputCall for admins.
type guarded struct {
	service
	mu   sync.Mutex
	last auth.Identity
}

func (g *guarded) Name() string { return "guarded" }

func (g *guarded) Services(r *rpc.Registrar) {
	testpb.RegisterTestServiceServer(r.With(rpc.SignedIn(),
		rpc.Method("UnaryCall", rpc.Public()),
		rpc.Method("StreamingOutputCall", rpc.Role("admin", "owner")),
	), g)
}

func (g *guarded) remember(ctx context.Context) error {
	id, _ := auth.From(ctx)
	g.mu.Lock()
	g.last = id
	g.mu.Unlock()
	return nil
}

func (g *guarded) identity() auth.Identity {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.last
}

func newGuarded() *guarded {
	g := &guarded{}
	g.handle = g.remember
	return g
}

// codeOf is the code of a call and the reason of its ErrorInfo.
func codeOf(err error) (codes.Code, string) {
	d, _ := rpc.Problem(err)
	return status.Code(err), d.Code
}

func TestAccessOfMethods(t *testing.T) {
	g := newGuarded()
	c := rpctest.New(t, []gosei.Module{rpctest.Auth(), g})
	client := testpb.NewTestServiceClient(c.Conn)
	anonymous := t.Context()

	type want struct {
		code   codes.Code
		reason string
	}
	ok, unauthenticated, forbidden := want{codes.OK, ""}, want{codes.Unauthenticated, "unauthenticated"}, want{codes.PermissionDenied, "forbidden"}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		kind string
		want want
	}{
		{"public, anonymous", anonymous, "unary", ok},
		{"public, user", c.As(t.Context(), alice), "unary", ok},
		{"signed in, anonymous", anonymous, "client_stream", unauthenticated},
		{"signed in, user", c.As(t.Context(), alice), "client_stream", ok},
		{"signed in, bidi, anonymous", anonymous, "bidi_stream", unauthenticated},
		{"role, anonymous", anonymous, "server_stream", unauthenticated},
		{"role, user", c.As(t.Context(), alice), "server_stream", forbidden},
		{"role, admin", c.As(t.Context(), alice, "admin"), "server_stream", ok},
		{"role, owner", c.As(t.Context(), alice, "owner"), "server_stream", ok},
	} {
		md, _ := metadata.FromOutgoingContext(tc.ctx)
		_, err := call(t, client, tc.kind, md)
		if code, reason := codeOf(err); code != tc.want.code || reason != tc.want.reason {
			t.Errorf("%s: %s %q, want %s %q (%v)", tc.name, code, reason, tc.want.code, tc.want.reason, err)
		}
	}

	// The handler sees the identity, with its method; a public method sees
	// it too.
	if _, err := client.UnaryCall(c.As(t.Context(), alice, "admin"), &testpb.SimpleRequest{}); err != nil {
		t.Fatal(err)
	}
	if id := g.identity(); id.UserID != alice || id.Method != "test" || len(id.Roles) != 1 || id.Roles[0] != "admin" {
		t.Errorf("identity in the handler: %+v", id)
	}
	// A connection as a user: every call carries the user.
	if _, err := call(t, testpb.NewTestServiceClient(c.ConnAs(alice, "admin")), "server_stream", nil); err != nil {
		t.Errorf("ConnAs: %v", err)
	}
	if _, err := testpb.NewTestServiceClient(c.ConnAs(alice)).UnaryCall(t.Context(), &testpb.SimpleRequest{}); err != nil || g.identity().UserID != alice {
		t.Errorf("ConnAs, unary: %v %+v", err, g.identity())
	}

	// A credential that does not come from this test is refused, even for
	// a public method.
	forged := metadata.AppendToOutgoingContext(t.Context(), "x-gosei-test-user", "guess;"+alice+";admin")
	if code, _ := codeOf(must(client.UnaryCall(forged, &testpb.SimpleRequest{}))); code != codes.Unauthenticated {
		t.Errorf("forged test user: %s", code)
	}

	// grpc-methods shows the access of every method.
	var out bytes.Buffer
	for _, cmd := range c.Server.Commands() {
		if cmd.Name == "grpc-methods" {
			if err := cmd.Run(t.Context(), &out, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, want := range []string{
		"/grpc.testing.TestService/UnaryCall unary guarded public",
		"/grpc.testing.TestService/StreamingOutputCall server stream guarded role:admin|owner",
		"/grpc.testing.TestService/StreamingInputCall client stream guarded signed-in",
		"/grpc.health.v1.Health/Check unary grpc public",
		"METHOD TYPE MODULE ACCESS",
	} {
		if !strings.Contains(squeeze(out.String()), want) {
			t.Errorf("grpc-methods misses %q:\n%s", want, out.String())
		}
	}
}

func must[T any](_ T, err error) error { return err }

func TestTheSecureDefaultOfMethods(t *testing.T) {
	// With an authenticator, a service that declares nothing is for
	// signed-in callers.
	c := rpctest.New(t, []gosei.Module{rpctest.Auth(), &service{}})
	client := testpb.NewTestServiceClient(c.Conn)
	for _, kind := range kinds {
		if _, err := call(t, client, kind, nil); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s, anonymous: %v", kind, err)
		}
		md, _ := metadata.FromOutgoingContext(c.As(t.Context(), alice))
		if _, err := call(t, client, kind, md); err != nil {
			t.Errorf("%s, user: %v", kind, err)
		}
	}

	// Without one, nothing changes.
	plain := rpctest.New(t, []gosei.Module{&service{}})
	for _, kind := range kinds {
		if _, err := call(t, testpb.NewTestServiceClient(plain.Conn), kind, nil); err != nil {
			t.Errorf("%s without authenticators: %v", kind, err)
		}
	}
	// What is declared for users stays for users: nobody can sign in.
	g := rpctest.New(t, []gosei.Module{newGuarded()})
	if _, err := call(t, testpb.NewTestServiceClient(g.Conn), "client_stream", nil); status.Code(err) != codes.Unauthenticated {
		t.Errorf("declared signed in, no authenticators: %v", err)
	}
}

func TestHealthAndReflectionAreNeverChecked(t *testing.T) {
	loopback := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	server, _ := app(t, rpc.Config{Reflection: true}, gateway.New(gateway.Config{TrustedNetworks: loopback}), newGuarded())
	conn := rpctest.Dial(t, server.Addr())
	// Even with a malformed identity, which any other method refuses.
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-user-id", "not-a-uuid")
	res, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil || res.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Errorf("health: %v %v", res, err)
	}
	if _, err := testpb.NewTestServiceClient(conn).UnaryCall(ctx, &testpb.SimpleRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("a malformed identity on a public method: %v", err)
	}
}

func TestGatewayHeadersAsMetadata(t *testing.T) {
	loopback := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	g := newGuarded()
	server, _ := app(t, rpc.Config{}, gateway.New(gateway.Config{TrustedNetworks: loopback}), g)
	client := testClient(t, server)

	as := func(roles string) metadata.MD {
		return metadata.Pairs("x-user-id", "{"+strings.ToUpper(alice)+"}", "x-user-roles", roles)
	}
	if _, err := call(t, client, "client_stream", nil); status.Code(err) != codes.Unauthenticated {
		t.Errorf("anonymous: %v", err)
	}
	if _, err := call(t, client, "client_stream", as("")); err != nil {
		t.Errorf("user: %v", err)
	}
	if id := g.identity(); id.UserID != alice || id.Method != gateway.SchemeName {
		t.Errorf("identity: %+v", id)
	}
	if code, reason := codeOf(must(call(t, client, "server_stream", as("editor")))); code != codes.PermissionDenied || reason != "forbidden" {
		t.Errorf("wrong role: %s %s", code, reason)
	}
	if _, err := call(t, client, "server_stream", as("admin")); err != nil {
		t.Errorf("admin: %v", err)
	}

	// Identity metadata from an untrusted address is refused.
	elsewhere, _ := app(t, rpc.Config{}, gateway.New(gateway.Config{TrustedNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}), newGuarded())
	if _, err := call(t, testClient(t, elsewhere), "unary", as("admin")); status.Code(err) != codes.Unauthenticated {
		t.Errorf("untrusted address: %v", err)
	}
}

// failing is an authenticator that cannot decide.
type failing struct{}

func (failing) Name() string { return "failing" }
func (failing) Scheme() auth.Scheme {
	return auth.Scheme{Name: "failing", In: auth.InHeader, Param: "X-Fail"}
}

func (failing) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	if r.Header("X-Fail") != "" {
		return nil, errors.New("the store of identities is down")
	}
	return nil, nil
}

func TestAFailingAuthenticatorIsNotAnonymity(t *testing.T) {
	server, _ := app(t, rpc.Config{}, failing{}, newGuarded())
	_, err := call(t, testClient(t, server), "unary", metadata.Pairs("x-fail", "1"))
	if status.Code(err) != codes.Internal {
		t.Errorf("got %v", err)
	}
}

func TestDeclarationsAreCheckedAtRegistration(t *testing.T) {
	for name, tc := range map[string]struct {
		fn   func(r *rpc.Registrar)
		want string
	}{
		"no role":      {func(*rpc.Registrar) { rpc.Role() }, "name at least one role"},
		"invalid role": {func(*rpc.Registrar) { rpc.Role("Has Space") }, "is not valid"},
		"misspelt method": {func(r *rpc.Registrar) {
			testpb.RegisterTestServiceServer(r.With(rpc.SignedIn(), rpc.Method("UnaryCal", rpc.Public())), &service{})
		}, `has no method "UnaryCal"`},
		"twice": {func(r *rpc.Registrar) {
			r.With(rpc.SignedIn(), rpc.Method("UnaryCall", rpc.Public()), rpc.Method("UnaryCall", rpc.SignedIn()))
		}, "declared twice"},
		"no access": {func(r *rpc.Registrar) { r.With(rpc.Access{}) }, "declare the access of the service"},
	} {
		// A panic in Init fails the start of the application, naming it.
		server := rpc.New(rpc.Config{})
		a := gosei.New(gosei.Config{Name: "shop"})
		a.Use(registering(tc.fn), server)
		if err := a.Execute(t.Context(), []string{"grpc-methods"}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// registering is a module whose Services runs fn.
type registering func(r *rpc.Registrar)

func (registering) Name() string                { return "registering" }
func (f registering) Services(r *rpc.Registrar) { f(r) }

func TestRpctestAsNeedsTheAuthenticator(t *testing.T) {
	ft := &fatalT{TB: t}
	c := rpctest.New(ft, []gosei.Module{&service{}})
	func() {
		defer func() { _ = recover() }()
		c.As(t.Context(), alice)
	}()
	if !strings.Contains(ft.msg, "rpctest.Auth()") {
		t.Errorf("As without Auth: %q", ft.msg)
	}
}

var _ grpc.ServiceRegistrar = (*rpc.Registrar)(nil)

// fatalT records the message of Fatalf and stops the goroutine, as testing
// does, by panicking.
type fatalT struct {
	testing.TB
	msg string
}

func (f *fatalT) Fatalf(format string, _ ...any) {
	f.msg = format
	panic("fatal")
}

func (f *fatalT) Helper() {}
