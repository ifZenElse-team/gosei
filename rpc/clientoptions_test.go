package rpc_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	testpb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/rpc"
	"github.com/ifzenelse-team/gosei/rpc/rpctest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

var unavailable = rpctest.Fail(status.Error(codes.Unavailable, "down"))

func TestClientRetriesOnlyTheMethodsDeclaredSafe(t *testing.T) {
	for name, tc := range map[string]struct {
		retry     bool
		attempts  int
		responses []rpctest.Response
		calls     int
		code      codes.Code
	}{
		"declared: UNAVAILABLE is tried again":      {true, 0, []rpctest.Response{unavailable, unavailable, rpctest.Reply(&testpb.SimpleResponse{})}, 3, codes.OK},
		"declared: up to MAX_ATTEMPTS":              {true, 2, []rpctest.Response{unavailable}, 2, codes.Unavailable},
		"declared: an answer is not tried again":    {true, 0, []rpctest.Response{rpctest.Fail(web.Conflict("declined", "no"))}, 1, codes.FailedPrecondition},
		"declared: an internal error is not":        {true, 0, []rpctest.Response{rpctest.Fail(errors.New("boom"))}, 1, codes.Internal},
		"not declared: never repeated":              {false, 0, []rpctest.Response{unavailable, rpctest.Reply(&testpb.SimpleResponse{})}, 1, codes.Unavailable},
		"declared, MAX_ATTEMPTS=1: retries are off": {true, 1, []rpctest.Response{unavailable, rpctest.Reply(&testpb.SimpleResponse{})}, 1, codes.Unavailable},
	} {
		t.Run(name, func(t *testing.T) {
			remote := rpctest.NewFake(t)
			remote.On(unaryCall, tc.responses...)
			cfg := remote.Config()
			cfg.MaxAttempts = tc.attempts
			var opts []rpc.ClientOption
			if tc.retry {
				opts = append(opts, rpc.Retry(unaryCall))
			}
			client := rpc.NewClient("remote", cfg, opts...)
			logs := runApp(t, client)

			_, err := testpb.NewTestServiceClient(client).UnaryCall(context.Background(), &testpb.SimpleRequest{})
			if status.Code(err) != tc.code {
				t.Fatalf("code %v (%v), want %v", status.Code(err), err, tc.code)
			}
			if n := len(remote.Calls()); n != tc.calls {
				t.Fatalf("%d calls, want %d", n, tc.calls)
			}
			recs := logs.waitRecords(t, "grpc.client.", tc.calls)
			for i, rec := range recs {
				if rec["attempt"] != float64(i+1) {
					t.Errorf("record %d: attempt %v", i, rec["attempt"])
				}
				_, retried := rec["retry_in_ms"]
				if retried != (i < len(recs)-1) || retried && rec["level"] != "WARN" {
					t.Errorf("record %d: %v", i, rec)
				}
			}
		})
	}
}

func TestRetryRefusesWhatIsNotAMethod(t *testing.T) {
	for _, name := range []string{"UnaryCall", "grpc.testing.TestService/UnaryCall", "/UnaryCall", ""} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), "FullMethodName") {
					t.Errorf("rpc.Retry(%q): %v", name, r)
				}
			}()
			rpc.Retry(name)
		}()
	}
}

func TestDialOptionsRunOncePerAttempt(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, unavailable, rpctest.Reply(&testpb.SimpleResponse{}))
	var seen atomic.Int32
	count := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		seen.Add(1)
		if _, ok := ctx.Deadline(); !ok {
			t.Error("an interceptor of the application runs inside the deadline of the client")
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
	client := rpc.NewClient("remote", remote.Config(), rpc.Retry(unaryCall),
		rpc.WithDialOptions(grpc.WithChainUnaryInterceptor(count)))
	t.Cleanup(func() { _ = client.Close() })
	if _, err := testpb.NewTestServiceClient(client).UnaryCall(context.Background(), &testpb.SimpleRequest{}); err != nil {
		t.Fatal(err)
	}
	if seen.Load() != 2 {
		t.Fatalf("the interceptor ran %d times, want 2", seen.Load())
	}
}

// TestAHandlerReturnsTheErrorOfACall: the error of a call, returned as it
// is by an HTTP handler, is answered with the problem of CallProblem —
// never with what the other service says of its internals.
func TestAHandlerReturnsTheErrorOfACall(t *testing.T) {
	for name, tc := range map[string]struct {
		remote error
		status int
		code   string
		detail string
		fields int
	}{
		"a refusal of the other service": {web.NotFound("order_not_found", "no such order"), 404, "order_not_found", "no such order", 0},
		"invalid input":                  {web.Invalid(web.FieldError("lines[0].sku", "unknown", "boat").WithCode("unknown_sku")), 422, "invalid_argument", "validation failed", 1},
		"a conflict":                     {web.Conflict("payment_declined", "declined"), 409, "payment_declined", "declined", 0},
		"a bad request about a member":   {web.BadRequest("unknown_sku", "no such product", web.FieldError("lines[0].sku", "unknown", "boat")), 400, "unknown_sku", "no such product", 1},
		"a status gRPC has no code for":  {web.Error(http.StatusPaymentRequired, "payment_declined", "declined"), 402, "payment_declined", "declined", 0},
		"gone":                           {web.Error(http.StatusGone, "order_gone", "gone"), 410, "order_gone", "gone", 0},
		"unavailable, said by grpc-go":   {status.Error(codes.Unavailable, "dial tcp 10.0.0.7:9090: connection refused"), 503, "unavailable", "a service this request needs is unavailable; try again", 0},
		"unavailable, said by gosei":     {web.Error(http.StatusServiceUnavailable, "maintenance", "back at noon"), 503, "maintenance", "back at noon", 0},
		"an internal error":              {status.Error(codes.Internal, "pq: relation billing_secret_table does not exist"), 502, "internal_error", "a service this request needs failed", 0},
		"this service refused":           {auth.Deny("this needs the role service"), 502, "internal_error", "a service this request needs failed", 0},
	} {
		t.Run(name, func(t *testing.T) {
			remote := rpctest.NewFake(t)
			remote.On(unaryCall, rpctest.Fail(tc.remote))
			client := rpc.NewClient("remote", remote.Config())
			c := webtest.New(t, []gosei.Module{client, &relay{remote: testpb.NewTestServiceClient(client)}})

			res := c.Get("/v1/relay")
			p := res.RequireProblem(tc.status, tc.code)
			if p.Detail != tc.detail || len(p.Errors) != tc.fields {
				t.Fatalf("detail %q, %d errors: %s", p.Detail, len(p.Errors), res.Body)
			}
			for _, secret := range []string{"10.0.0.7", "billing_secret_table", "role service"} {
				if strings.Contains(string(res.Body), secret) {
					t.Fatalf("the answer tells %q: %s", secret, res.Body)
				}
			}
		})
	}
}

func TestClientMetricsAreServed(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, unavailable, rpctest.Reply(&testpb.SimpleResponse{}))
	client := rpc.NewClient("remote", remote.Config(), rpc.Retry(unaryCall))
	c := webtest.New(t, []gosei.Module{client, &relay{remote: testpb.NewTestServiceClient(client)}})
	c.Get("/v1/relay").RequireStatus(http.StatusOK)

	metrics := string(c.Get("/metrics").RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`grpc_client_requests_total{client="remote",code="OK",grpc_method="UnaryCall",grpc_service="grpc.testing.TestService"} 1`,
		`grpc_client_request_duration_seconds_count{client="remote",grpc_method="UnaryCall",grpc_service="grpc.testing.TestService"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics has no %s", want)
		}
	}
}

// caller is a gRPC service whose method only the service orders may call,
// and which records who called.
type caller struct {
	testpb.UnimplementedTestServiceServer
	who chan auth.Identity
}

func (*caller) Name() string { return "caller" }

func (c *caller) Services(r *rpc.Registrar) {
	testpb.RegisterTestServiceServer(r.With(rpc.Role("service:orders")), c)
}

func (c *caller) UnaryCall(ctx context.Context, _ *testpb.SimpleRequest) (*testpb.SimpleResponse, error) {
	id, _ := auth.From(ctx)
	c.who <- id
	return &testpb.SimpleResponse{}, nil
}

const (
	ordersKey   = "orders-0123456789abcdef0123456789abcdef"
	shippingKey = "shipping-0123456789abcdef0123456789abcdef"
)

// TestAServiceCallsWithItsKey: the key of the client is the identity of
// the service at the server, which decides by it as by any identity, and
// it is in no log record and no answer.
func TestAServiceCallsWithItsKey(t *testing.T) {
	who := &caller{who: make(chan auth.Identity, 1)}
	server, serverLogs := app(t, rpc.Config{},
		servicekey.New(servicekey.Config{Keys: []string{"orders:" + ordersKey, "shipping:" + shippingKey}}), who)

	call := func(key string) (*logBuffer, error) {
		client := rpc.NewClient("billing", rpc.ClientConfig{Target: server.Addr(), Insecure: true, Key: key})
		logs := runApp(t, client)
		_, err := testpb.NewTestServiceClient(client).UnaryCall(context.Background(), &testpb.SimpleRequest{})
		return logs, err
	}

	clientLogs, err := call(ordersKey)
	if err != nil {
		t.Fatal(err)
	}
	if id := <-who.who; id.UserID != "service:orders" || id.Name != "orders" || !id.HasRole(servicekey.Role) || id.Method != servicekey.SchemeName {
		t.Fatalf("identity %+v", id)
	}

	for key, want := range map[string]codes.Code{
		shippingKey: codes.PermissionDenied, // another service of the system
		"":          codes.Unauthenticated,  // no key
		strings.Replace(ordersKey, "orders", "ORDERS", 1): codes.Unauthenticated, // a key nobody has
	} {
		if _, err := call(key); status.Code(err) != want {
			t.Errorf("with the key of %.8q…: %v, want %v", key, err, want)
		}
	}

	for _, logs := range []*logBuffer{serverLogs, clientLogs} {
		for _, key := range []string{ordersKey, shippingKey, "0123456789abcdef"} {
			if strings.Contains(logs.String(), key) {
				t.Fatalf("a log record holds a key: %s", logs.String())
			}
		}
	}
}

func TestAClientRefusesAMalformedKey(t *testing.T) {
	client := rpc.NewClient("billing", rpc.ClientConfig{Target: "billing:9090", Insecure: true, Key: "short-secret"})
	a := gosei.New(gosei.Config{Name: "shop"})
	a.Use(client)
	err := a.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "KEY") || strings.Contains(err.Error(), "short-secret") {
		t.Fatalf("Run: %v", err)
	}
}

// TestAClientReconnectsWhenTheServiceReturns: a call that finds the
// connection failed starts a new one at once, whatever backoff grpc-go has
// reached — here an hour, as after a long outage —, so that the calls
// after the service returns reach it.
func TestAClientReconnectsWhenTheServiceReturns(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{}))
	client := rpc.NewClient("remote", remote.Config(), rpc.WithDialOptions(grpc.WithConnectParams(grpc.ConnectParams{
		Backoff: backoff.Config{BaseDelay: time.Hour, Multiplier: 1, MaxDelay: time.Hour},
	})))
	runApp(t, client)
	call := func() error {
		_, err := testpb.NewTestServiceClient(client).UnaryCall(t.Context(), &testpb.SimpleRequest{})
		return err
	}
	if err := call(); err != nil {
		t.Fatal(err)
	}

	if err := remote.SetDown(true); err != nil {
		t.Fatal(err)
	}
	// Calls while it is down: the first may meet the connection closing,
	// the next ones a connection refused, and the backoff.
	for client.Conn().GetState() != connectivity.TransientFailure {
		if err := call(); status.Code(err) != codes.Unavailable {
			t.Fatalf("a call while the service is down: %v", err)
		}
	}
	if err := remote.SetDown(false); err != nil {
		t.Fatal(err)
	}

	// The calls that find the connection failed have it made again — not
	// in an hour. The bound is for a failure of the test only.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for err := call(); err != nil; err = call() {
		select {
		case <-ctx.Done():
			t.Fatalf("the client did not connect again: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestSeveralAddressesThroughAResolverOfTheirOwn: the way of docs/grpc.md
// to call several instances without DNS — a resolver of grpc-go's
// resolver/manual given with WithDialOptions — starts and spreads the calls.
func TestSeveralAddressesThroughAResolverOfTheirOwn(t *testing.T) {
	one, two := rpctest.NewFake(t), rpctest.NewFake(t)
	for _, f := range []*rpctest.Fake{one, two} {
		f.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{}))
	}
	r := manual.NewBuilderWithScheme("billing")
	r.InitialState(resolver.State{Addresses: []resolver.Address{{Addr: one.Addr}, {Addr: two.Addr}}})
	client := rpc.NewClient("billing", rpc.ClientConfig{Target: "billing:///", Insecure: true}, rpc.WithDialOptions(
		grpc.WithResolvers(r),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
	))
	runApp(t, client)
	// Until both instances are connected, the calls go to the one that is.
	// The bound is for a failure of the test only.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for len(one.Calls()) == 0 || len(two.Calls()) == 0 {
		if _, err := testpb.NewTestServiceClient(client).UnaryCall(ctx, &testpb.SimpleRequest{}, grpc.WaitForReady(true)); err != nil {
			t.Fatalf("calls: %d and %d: %v", len(one.Calls()), len(two.Calls()), err)
		}
	}
}
