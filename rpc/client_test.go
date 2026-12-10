package rpc_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/grpc/codes"
	testpb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/rpc"
	"github.com/ifzenelse-team/gosei/rpc/rpctest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

const unaryCall = "/grpc.testing.TestService/UnaryCall"

// relay is a module that calls the remote test service: from its HTTP
// route, from its own gRPC method and from a handler of an event.
type relay struct {
	testpb.UnimplementedTestServiceServer
	remote testpb.TestServiceClient
	done   chan error
}

func (*relay) Name() string { return "relay" }

type relayOutput struct {
	Body struct {
		Echo string `json:"echo"`
	}
}

func (r *relay) Routes(router *web.Router) {
	huma.Get(router.Group("/v1"), "/relay", func(ctx context.Context, _ *struct{}) (*relayOutput, error) {
		res, err := r.remote.UnaryCall(ctx, &testpb.SimpleRequest{Payload: &testpb.Payload{Body: []byte("from http")}})
		if err != nil {
			return nil, err
		}
		out := &relayOutput{}
		out.Body.Echo = string(res.GetPayload().GetBody())
		return out, nil
	})
}

func (r *relay) Services(reg *rpc.Registrar) { testpb.RegisterTestServiceServer(reg, r) }

func (r *relay) UnaryCall(ctx context.Context, req *testpb.SimpleRequest) (*testpb.SimpleResponse, error) {
	return r.remote.UnaryCall(ctx, req)
}

type orderCreated struct {
	ID int `json:"id"`
}

func (orderCreated) EventName() string { return "orders.created" }

func (r *relay) Subscribe(s *events.Subscriptions) {
	events.On(s, func(ctx context.Context, _ orderCreated) error {
		_, err := r.remote.UnaryCall(ctx, &testpb.SimpleRequest{})
		r.done <- err
		return err
	})
}

func checkForwarded(t *testing.T, call rpctest.Call, requestID string) {
	t.Helper()
	if got := call.Metadata.Get("x-request-id"); len(got) != 1 || got[0] != requestID {
		t.Errorf("x-request-id = %v, want %q", got, requestID)
	}
	tp := call.Metadata.Get("traceparent")
	if len(tp) != 1 {
		t.Fatalf("traceparent = %v", tp)
	}
	if got, _ := logger.TraceIDFromTraceparent(tp[0]); got != traceID {
		t.Errorf("traceparent = %q, want the trace %s", tp[0], traceID)
	}
}

func TestClientForwardsTheIDsFromAnHTTPHandler(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{Payload: &testpb.Payload{Body: []byte("pong")}}))
	client := rpc.NewClient("remote", remote.Config())
	c := webtest.New(t, []gosei.Module{client, &relay{remote: testpb.NewTestServiceClient(client)}})

	var out relayOutput
	c.With(web.HeaderRequestID, "incoming-http-1").
		With("traceparent", "00-"+traceID+"-00f067aa0ba902b7-01").
		Get("/v1/relay").RequireStatus(http.StatusOK).JSON(&out.Body)
	if out.Body.Echo != "pong" {
		t.Fatalf("answer: %+v", out.Body)
	}
	calls := remote.Calls()
	if len(calls) != 1 || calls[0].Method != unaryCall {
		t.Fatalf("calls: %+v", calls)
	}
	checkForwarded(t, calls[0], "incoming-http-1")
	var req testpb.SimpleRequest
	calls[0].Decode(t, &req)
	if string(req.GetPayload().GetBody()) != "from http" {
		t.Fatalf("request: %v", &req)
	}
}

func TestClientForwardsTheIDsFromAGRPCHandler(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{}))
	client := rpc.NewClient("remote", remote.Config())
	c := rpctest.New(t, []gosei.Module{client, &relay{remote: testpb.NewTestServiceClient(client)}})

	ctx := logger.WithTraceID(logger.WithRequestID(t.Context(), "incoming-grpc-1"), traceID)
	// The test talks to the server through a client of the package too: it
	// sends the IDs of its context.
	self := rpc.NewClient("self", rpc.ClientConfig{Target: c.Server.Addr(), Insecure: true})
	t.Cleanup(func() { _ = self.Close() })
	if _, err := testpb.NewTestServiceClient(self).UnaryCall(ctx, &testpb.SimpleRequest{}); err != nil {
		t.Fatal(err)
	}
	checkForwarded(t, remote.Wait(t, 1)[0], "incoming-grpc-1")
}

func TestClientForwardsTheIDsFromAnEventHandler(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{}))
	client := rpc.NewClient("remote", remote.Config())
	bus := events.NewBus(events.BusConfig{})
	r := &relay{remote: testpb.NewTestServiceClient(client), done: make(chan error, 1)}
	logs := runApp(t, client, r, bus)

	ctx := logger.WithTraceID(logger.WithRequestID(context.Background(), "req-of-the-publisher"), traceID)
	if err := bus.Publish(ctx, orderCreated{ID: 7}); err != nil {
		t.Fatal(err)
	}
	if err := <-r.done; err != nil {
		t.Fatalf("the handler failed: %v", err)
	}
	checkForwarded(t, remote.Wait(t, 1)[0], "req-of-the-publisher")

	rec := logs.waitRecords(t, "grpc.client.", 1)[0]
	for key, want := range map[string]string{
		"msg": "grpc.client.completed", "client": "remote", "grpc_service": "grpc.testing.TestService", "grpc_method": "UnaryCall",
		"code": "OK", "request_id": "req-of-the-publisher", "trace_id": traceID, "level": "INFO",
	} {
		if rec[key] != want {
			t.Errorf("%s = %v, want %q: %v", key, rec[key], want, rec)
		}
	}
}

// runApp runs an application named "shop" made of the modules, logging into
// the returned buffer.
func runApp(t *testing.T, modules ...gosei.Module) *logBuffer {
	t.Helper()
	logs := &logBuffer{}
	a := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Service: "shop", Level: slog.LevelDebug, Output: logs})))
	a.Use(modules...)
	goseitest.Run(t, a)
	return logs
}

func TestClientGivesACallOneDeadline(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Response{Delay: 5 * time.Second})
	client := rpc.NewClient("remote", rpc.ClientConfig{Target: remote.Addr, Insecure: true, Timeout: 100 * time.Millisecond})
	logs := runApp(t, client)

	started := time.Now()
	_, err := testpb.NewTestServiceClient(client).UnaryCall(context.Background(), &testpb.SimpleRequest{})
	if status.Code(err) != codes.DeadlineExceeded || time.Since(started) > 3*time.Second {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
	rec := logs.waitRecords(t, "grpc.client.", 1)[0]
	if rec["msg"] != "grpc.client.failed" || rec["code"] != "DeadlineExceeded" || rec["level"] != "ERROR" {
		t.Fatalf("record: %v", rec)
	}

	// One deadline: the timeout of the client cuts a caller's longer one…
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	started = time.Now()
	_, err = testpb.NewTestServiceClient(client).UnaryCall(ctx, &testpb.SimpleRequest{})
	if status.Code(err) != codes.DeadlineExceeded || time.Since(started) > 3*time.Second {
		t.Fatalf("%v after %s", err, time.Since(started))
	}

	// …and a caller's shorter one is kept.
	patient := rpc.NewClient("remote", rpc.ClientConfig{Target: remote.Addr, Insecure: true, Timeout: time.Minute})
	t.Cleanup(func() { _ = patient.Close() })
	short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelShort()
	started = time.Now()
	_, err = testpb.NewTestServiceClient(patient).UnaryCall(short, &testpb.SimpleRequest{})
	if status.Code(err) != codes.DeadlineExceeded || time.Since(started) > 3*time.Second {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
}

func TestProblemTurnsAStatusBackIntoTheErrorModel(t *testing.T) {
	remote := rpctest.NewFake(t)
	client := rpc.NewClient("remote", remote.Config())
	t.Cleanup(func() { _ = client.Close() })
	stub := testpb.NewTestServiceClient(client)

	for _, tc := range []struct {
		err  error
		want problem.Details
	}{
		{web.NotFound("order_not_found", "no such order"), problem.Details{Status: 404, Code: "order_not_found", Detail: "no such order"}},
		{web.Conflict("email_taken", "taken"), problem.Details{Status: 409, Code: "email_taken", Detail: "taken"}},
		{web.Invalid(web.FieldError("name", "too short", "")), problem.Details{Status: 422, Code: "invalid_argument", Detail: "validation failed",
			Fields: []problem.Field{{Location: "name", Message: "too short"}}}},
		{web.Conflict("form_unknown", "not live", web.FieldError("forms[1]", "not live", "f").WithCode("form_not_live")),
			problem.Details{Status: 409, Code: "form_unknown", Detail: "not live", Fields: []problem.Field{{Location: "forms[1]", Message: "not live", Code: "form_not_live"}}}},
		{errors.New("secret"), problem.Details{Status: 500, Code: "internal_error", Detail: "internal error"}},
		{status.Error(codes.Unavailable, "down"), problem.Details{Status: 503, Code: "unavailable", Detail: "down"}},
	} {
		remote.On(unaryCall, rpctest.Fail(tc.err))
		_, err := stub.UnaryCall(context.Background(), &testpb.SimpleRequest{})
		got, ok := rpc.Problem(err)
		if !ok || got.Status != tc.want.Status || got.Code != tc.want.Code || got.Detail != tc.want.Detail || len(got.Fields) != len(tc.want.Fields) {
			t.Errorf("%v: %+v, want %+v", tc.err, got, tc.want)
			continue
		}
		for i := range got.Fields {
			if got.Fields[i] != tc.want.Fields[i] {
				t.Errorf("%v: field %+v, want %+v", tc.err, got.Fields[i], tc.want.Fields[i])
			}
		}
	}
	if _, ok := rpc.Problem(errors.New("not a status")); ok {
		t.Error("a plain error has no problem")
	}
	if _, ok := rpc.Problem(nil); ok {
		t.Error("nil has no problem")
	}
}

func TestClientRefusesWhatItMust(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without a target, the client is not configured: the application
	// starts, every call fails and says what to set.
	unset := rpc.NewClient("orders", rpc.ClientConfig{Insecure: true})
	runApp(t, unset)
	if _, err := testpb.NewTestServiceClient(unset).UnaryCall(context.Background(), &testpb.SimpleRequest{}); err == nil || !strings.Contains(err.Error(), "has no target") {
		t.Fatalf("a call without a target: %v", err)
	}

	for name, tc := range map[string]struct {
		cfg  rpc.ClientConfig
		want string
	}{
		"plaintext and TLS":    {rpc.ClientConfig{Target: "orders:9090", Insecure: true, CAFile: ca}, "both for plaintext"},
		"CA file without PEMs": {rpc.ClientConfig{Target: "orders:9090", CAFile: ca}, "holds no PEM"},
		"missing CA file":      {rpc.ClientConfig{Target: "orders:9090", CAFile: ca + ".missing"}, "cannot read its CA_FILE"},
	} {
		t.Run(name, func(t *testing.T) {
			client := rpc.NewClient("orders", tc.cfg)
			a := goseitest.New()
			a.Use(client)
			err := a.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), `"orders"`) {
				t.Fatalf("Run: %v, want %q", err, tc.want)
			}
			if _, err := testpb.NewTestServiceClient(client).UnaryCall(context.Background(), &testpb.SimpleRequest{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("a call: %v", err)
			}
		})
	}

	// TLS is the default: a server that speaks plaintext is not talked to
	// in plaintext behind the back of the configuration.
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{}))
	client := rpc.NewClient("remote", rpc.ClientConfig{Target: remote.Addr, Timeout: time.Second})
	t.Cleanup(func() { _ = client.Close() })
	if _, err := testpb.NewTestServiceClient(client).UnaryCall(context.Background(), &testpb.SimpleRequest{}); status.Code(err) != codes.Unavailable {
		t.Fatalf("a TLS client of a plaintext server: %v", err)
	}
	if n := len(remote.Calls()); n != 0 {
		t.Fatalf("the server got %d calls", n)
	}
}

func TestClientConfigNamesItsVariable(t *testing.T) {
	var cfg struct{ Orders rpc.ClientConfig }
	env := map[string]string{"ORDERS__INSECURE": "true", "ORDERS__CA_FILE": "ca.pem"}
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }))
	if err == nil || !strings.HasPrefix(err.Error(), "ORDERS__CA_FILE is TLS, and INSECURE of the section is plaintext") {
		t.Errorf("got %v", err)
	}
	// Nothing is not a problem of the shape: commands run without it.
	var empty struct{ Orders rpc.ClientConfig }
	if err := config.Load(&empty, config.WithFiles(), config.WithLookup(func(string) (string, bool) { return "", false })); err != nil {
		t.Errorf("an empty section: %v", err)
	}
}

func TestClientIsClosedWhenTheApplicationStops(t *testing.T) {
	remote := rpctest.NewFake(t)
	remote.On(unaryCall, rpctest.Reply(&testpb.SimpleResponse{}))
	client := rpc.NewClient("remote", remote.Config())
	stub := testpb.NewTestServiceClient(client)
	t.Run("running", func(t *testing.T) {
		runApp(t, client)
		if _, err := stub.UnaryCall(context.Background(), &testpb.SimpleRequest{}); err != nil {
			t.Fatal(err)
		}
	})
	_, err := stub.UnaryCall(context.Background(), &testpb.SimpleRequest{})
	if status.Code(err) != codes.Canceled || !strings.Contains(err.Error(), "closing") {
		t.Fatalf("a call after the stop: %v", err)
	}
	if client.Name() != "grpcclient.remote" {
		t.Fatalf("name %q", client.Name())
	}
}

// TestChainOfTwoApplications follows one request: an HTTP request with an
// X-Request-Id to the first application, whose handler calls the second
// application over gRPC, whose log carries the same ID.
func TestChainOfTwoApplications(t *testing.T) {
	second := &service{}
	server, logs := app(t, rpc.Config{}, second)

	client := rpc.NewClient("second", rpc.ClientConfig{Target: server.Addr(), Insecure: true})
	first := webtest.New(t, []gosei.Module{client, &relay{remote: testpb.NewTestServiceClient(client)}})
	first.With(web.HeaderRequestID, "chain-request-1").
		With("traceparent", "00-"+traceID+"-00f067aa0ba902b7-01").
		Get("/v1/relay").RequireStatus(http.StatusOK)

	if got := second.last(); got.requestID != "chain-request-1" || got.traceID != traceID {
		t.Fatalf("the second application saw %+v", got)
	}
	rec := logs.waitRecords(t, "grpc.request.completed", 1)[0]
	if rec["request_id"] != "chain-request-1" || rec["trace_id"] != traceID || rec["service"] != "shop" {
		t.Fatalf("the record of the second application: %v", rec)
	}
}
