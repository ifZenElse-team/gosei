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
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	testpb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"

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
		"a list of addresses":  {rpc.ClientConfig{Target: "ipv4:127.0.0.1:9090,127.0.0.1:9091", Insecure: true}, "a list of addresses is not one"},
		"not an address":       {rpc.ClientConfig{Target: "orders:9090:1", Insecure: true}, "neither host:port nor"},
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

// TestAProblemSurvivesTheRoundTrip: every row of the table of CodeFor, from
// a problem of a gosei server to the gRPC code and back, keeps its status
// and its errorCode — 400 with field errors stays 400, 410 stays 410.
func TestAProblemSurvivesTheRoundTrip(t *testing.T) {
	remote := rpctest.NewFake(t)
	client := rpc.NewClient("remote", remote.Config())
	t.Cleanup(func() { _ = client.Close() })
	stub := testpb.NewTestServiceClient(client)
	field := web.FieldError("lines[0].sku", "no such product", "boat").WithCode("unknown_sku")

	for _, tc := range []struct {
		err    error
		grpc   codes.Code
		status int
		code   string
	}{
		{web.BadRequest("bad_cursor", "not ours"), codes.InvalidArgument, 400, "bad_cursor"},
		{web.BadRequest("unknown_sku", "no such product", field), codes.InvalidArgument, 400, "unknown_sku"},
		{web.Unauthorized("", "who are you"), codes.Unauthenticated, 401, "unauthenticated"},
		{web.Error(http.StatusPaymentRequired, "payment_declined", "declined"), codes.Unknown, 402, "payment_declined"},
		{web.Forbidden("not_yours", "no"), codes.PermissionDenied, 403, "not_yours"},
		{web.NotFound("order_not_found", "no"), codes.NotFound, 404, "order_not_found"},
		{web.Error(http.StatusMethodNotAllowed, "", "no"), codes.Unimplemented, 405, "method_not_allowed"},
		{web.Conflict("email_taken", "taken", field), codes.FailedPrecondition, 409, "email_taken"},
		{web.Error(http.StatusGone, "order_gone", "gone"), codes.NotFound, 410, "order_gone"},
		{web.Error(http.StatusPreconditionFailed, "stale", "stale"), codes.FailedPrecondition, 412, "stale"},
		{web.Error(http.StatusRequestEntityTooLarge, "", "too big"), codes.ResourceExhausted, 413, "payload_too_large"},
		{web.Error(http.StatusUnsupportedMediaType, "", "no"), codes.InvalidArgument, 415, "unsupported_media_type"},
		{web.Error(http.StatusTeapot, "", "short"), codes.Unknown, 418, "http_418"},
		{web.Invalid(field), codes.InvalidArgument, 422, "invalid_argument"},
		{web.Error(http.StatusTooManyRequests, "", "slow"), codes.ResourceExhausted, 429, "too_many_requests"},
		{web.Error(problem.StatusClientClosedRequest, "", "gone"), codes.Canceled, 499, "client_closed_request"},
		{web.Error(http.StatusInternalServerError, "db_down", "x"), codes.Internal, 500, "db_down"},
		{web.Error(http.StatusNotImplemented, "", "x"), codes.Unimplemented, 501, "internal_error"},
		{web.Error(http.StatusBadGateway, "", "x"), codes.Internal, 502, "internal_error"},
		{web.Error(http.StatusServiceUnavailable, "maintenance", "later"), codes.Unavailable, 503, "maintenance"},
		{web.Error(http.StatusGatewayTimeout, "", "slow"), codes.DeadlineExceeded, 504, "internal_error"},
	} {
		remote.On(unaryCall, rpctest.Fail(tc.err))
		_, err := stub.UnaryCall(context.Background(), &testpb.SimpleRequest{})
		got, _ := rpc.Problem(err)
		if status.Code(err) != tc.grpc || got.Status != tc.status || got.Code != tc.code {
			t.Errorf("%d %s: %v %d %s, want %v %d %s", tc.status, tc.code, status.Code(err), got.Status, got.Code, tc.grpc, tc.status, tc.code)
		}
		if want, _ := problem.From(tc.err); len(got.Fields) != len(want.Fields) {
			t.Errorf("%d %s: %d field errors, want %d", tc.status, tc.code, len(got.Fields), len(want.Fields))
		}
	}
}

// TestAStatusWithoutAProblemIsReadByItsClass: from a server that is not
// gosei's, the status is the class of the gRPC code, and 422 is invalid
// input only — one code, invalid_argument.
func TestAStatusWithoutAProblemIsReadByItsClass(t *testing.T) {
	violation := &errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: "name", Description: "too short"}}}
	withDetails := func(c codes.Code, details ...protoadapt.MessageV1) error {
		s, err := status.New(c, "refused").WithDetails(details...)
		if err != nil {
			t.Fatal(err)
		}
		return s.Err()
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid argument", status.Error(codes.InvalidArgument, "no"), 400, "bad_request"},
		{"invalid argument with fields", withDetails(codes.InvalidArgument, violation), 422, "invalid_argument"},
		{"invalid argument with fields and a reason of its own", withDetails(codes.InvalidArgument, &errdetails.ErrorInfo{Reason: "unknown_sku"}, violation), 400, "unknown_sku"},
		{"invalid argument with fields and invalid_argument", withDetails(codes.InvalidArgument, &errdetails.ErrorInfo{Reason: "invalid_argument"}, violation), 422, "invalid_argument"},
		{"out of range", status.Error(codes.OutOfRange, "no"), 400, "bad_request"},
		{"unauthenticated", status.Error(codes.Unauthenticated, "no"), 401, "unauthenticated"},
		{"permission denied", status.Error(codes.PermissionDenied, "no"), 403, "forbidden"},
		{"not found", status.Error(codes.NotFound, "no"), 404, "not_found"},
		{"already exists", status.Error(codes.AlreadyExists, "no"), 409, "conflict"},
		{"failed precondition", status.Error(codes.FailedPrecondition, "no"), 409, "conflict"},
		{"aborted", status.Error(codes.Aborted, "no"), 409, "conflict"},
		{"resource exhausted", status.Error(codes.ResourceExhausted, "no"), 429, "too_many_requests"},
		{"cancelled", status.Error(codes.Canceled, "no"), 499, "client_closed_request"},
		{"unimplemented", status.Error(codes.Unimplemented, "no"), 501, "internal_error"},
		{"unavailable", status.Error(codes.Unavailable, "no"), 503, "unavailable"},
		{"deadline exceeded", status.Error(codes.DeadlineExceeded, "no"), 504, "internal_error"},
		{"internal", status.Error(codes.Internal, "no"), 500, "internal_error"},
		{"unknown", status.Error(codes.Unknown, "no"), 500, "internal_error"},
		{"data loss", status.Error(codes.DataLoss, "no"), 500, "internal_error"},
		{"a status that disagrees with its code", withDetails(codes.NotFound, &errdetails.ErrorInfo{Reason: "x", Metadata: map[string]string{"httpStatus": "400"}}), 404, "x"},
	} {
		got, _ := rpc.Problem(tc.err)
		if got.Status != tc.status || got.Code != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, got.Status, got.Code, tc.status, tc.code)
		}
	}
}

// TestOneApplicationOverBothTransports: rpctest.New runs it, webtest.Connect
// reaches its HTTP server.
func TestOneApplicationOverBothTransports(t *testing.T) {
	server := web.New(web.Config{Host: "127.0.0.1"})
	svc := &service{}
	g := rpctest.New(t, []gosei.Module{svc, server})
	h := webtest.Connect(t, g.App, server)

	if _, err := testpb.NewTestServiceClient(g.Conn).UnaryCall(t.Context(), &testpb.SimpleRequest{}); err != nil {
		t.Fatal(err)
	}
	h.Get("/healthz").RequireStatus(http.StatusOK)
}
