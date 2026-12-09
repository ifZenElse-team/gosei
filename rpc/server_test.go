package rpc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	testpb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/rpc"
	"github.com/ifzenelse-team/gosei/rpc/rpctest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func TestServicesOfModulesAreServedAndListed(t *testing.T) {
	c := rpctest.New(t, []gosei.Module{&service{}})
	res, err := testpb.NewTestServiceClient(c.Conn).UnaryCall(t.Context(), &testpb.SimpleRequest{Payload: &testpb.Payload{Body: []byte("hi")}})
	if err != nil || string(res.GetPayload().GetBody()) != "hi" {
		t.Fatalf("%v %v", res, err)
	}

	var out bytes.Buffer
	for _, cmd := range c.Server.Commands() {
		if cmd.Name == "grpc-methods" {
			if err := cmd.Run(t.Context(), &out, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, want := range []string{
		"/grpc.testing.TestService/UnaryCall unary testing",
		"/grpc.testing.TestService/StreamingOutputCall server stream testing",
		"/grpc.testing.TestService/StreamingInputCall client stream testing",
		"/grpc.testing.TestService/FullDuplexCall bidi stream testing",
		"/grpc.health.v1.Health/Check unary grpc",
	} {
		if !strings.Contains(squeeze(out.String()), want) {
			t.Errorf("grpc-methods misses %q:\n%s", want, out.String())
		}
	}
}

// call runs one call of the kind with the outgoing metadata md and returns
// the header the server answered and the error the call ended with.
func call(t *testing.T, client testpb.TestServiceClient, kind string, md metadata.MD) (metadata.MD, error) {
	t.Helper()
	ctx := metadata.NewOutgoingContext(t.Context(), md)
	var header metadata.MD
	switch kind {
	case "unary":
		_, err := client.UnaryCall(ctx, &testpb.SimpleRequest{}, grpc.Header(&header))
		return header, err
	case "server_stream":
		s, err := client.StreamingOutputCall(ctx, &testpb.StreamingOutputCallRequest{})
		if err != nil {
			return nil, err
		}
		for err == nil {
			_, err = s.Recv()
		}
		header, _ = s.Header()
		if err == io.EOF {
			err = nil
		}
		return header, err
	case "client_stream":
		s, err := client.StreamingInputCall(ctx)
		if err != nil {
			return nil, err
		}
		_ = s.Send(&testpb.StreamingInputCallRequest{})
		_, err = s.CloseAndRecv()
		header, _ = s.Header()
		return header, err
	case "bidi_stream":
		s, err := client.FullDuplexCall(ctx)
		if err != nil {
			return nil, err
		}
		_ = s.Send(&testpb.StreamingOutputCallRequest{})
		_ = s.CloseSend()
		for err == nil {
			_, err = s.Recv()
		}
		header, _ = s.Header()
		if err == io.EOF {
			err = nil
		}
		return header, err
	}
	t.Fatalf("unknown kind %s", kind)
	return nil, nil
}

var kinds = []string{"unary", "server_stream", "client_stream", "bidi_stream"}

func TestIDsInAndOutAndTheAccessLog(t *testing.T) {
	svc := &service{}
	server, logs := app(t, rpc.Config{}, svc)
	client := testClient(t, server)

	for i, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			header, err := call(t, client, kind, metadata.Pairs(
				"x-request-id", "req-"+kind,
				"traceparent", "00-"+traceID+"-00f067aa0ba902b7-01",
			))
			if err != nil {
				t.Fatal(err)
			}
			if got := svc.last(); got.requestID != "req-"+kind || got.traceID != traceID {
				t.Fatalf("the handler saw %+v", got)
			}
			if got := header.Get("x-request-id"); len(got) != 1 || got[0] != "req-"+kind {
				t.Fatalf("x-request-id answered: %v", got)
			}

			rec := logs.waitRecords(t, "grpc.request.completed", 2*i+1)[2*i]
			method := map[string]string{"unary": "UnaryCall", "server_stream": "StreamingOutputCall", "client_stream": "StreamingInputCall", "bidi_stream": "FullDuplexCall"}[kind]
			for key, want := range map[string]string{
				"grpc_service": "grpc.testing.TestService", "grpc_method": method, "type": kind, "code": "OK",
				"request_id": "req-" + kind, "trace_id": traceID, "level": "INFO",
			} {
				if rec[key] != want {
					t.Errorf("%s = %v, want %q: %v", key, rec[key], want, rec)
				}
			}
			if _, ok := rec["latency_ms"]; !ok || rec["peer"] == nil || rec["error"] != nil {
				t.Errorf("record: %v", rec)
			}

			// Without IDs, or with one that is not sane, the server makes
			// up a request ID, answers it and has no trace ID.
			header, err = call(t, client, kind, metadata.Pairs("x-request-id", "bad id!", "traceparent", "garbage"))
			if err != nil {
				t.Fatal(err)
			}
			got := svc.last()
			if len(got.requestID) != 36 || got.traceID != "" || header.Get("x-request-id")[0] != got.requestID {
				t.Fatalf("seen %+v, answered %v", got, header.Get("x-request-id"))
			}
		})
	}
}

func TestErrorsAreAnsweredInTheErrorModel(t *testing.T) {
	svc := &service{}
	server, logs := app(t, rpc.Config{}, svc)
	client := testClient(t, server)

	for _, tc := range []struct {
		name    string
		err     error
		code    codes.Code
		reason  string
		message string
		fields  []string
	}{
		{"not found", web.NotFound("order_not_found", "no such order"), codes.NotFound, "order_not_found", "no such order", nil},
		{"conflict", web.Conflict("email_taken", "taken"), codes.FailedPrecondition, "email_taken", "taken", nil},
		{"invalid", web.Invalid(web.FieldError("name", "expected length >= 1", ""), web.FieldError("email", "not an email", "x")),
			codes.InvalidArgument, "invalid_argument", "validation failed", []string{"name: expected length >= 1", "email: not an email"}},
		{"bad request", web.BadRequest("bad_cursor", "the cursor is not one we gave"), codes.InvalidArgument, "bad_cursor", "the cursor is not one we gave", nil},
		{"unauthorized", web.Unauthorized("", "who are you"), codes.Unauthenticated, "unauthenticated", "who are you", nil},
		{"forbidden", web.Forbidden("not_yours", "no"), codes.PermissionDenied, "not_yours", "no", nil},
		{"too many", web.Error(http.StatusTooManyRequests, "", "slow down"), codes.ResourceExhausted, "too_many_requests", "slow down", nil},
		{"unavailable", web.Error(http.StatusServiceUnavailable, "", "maintenance"), codes.Unavailable, "unavailable", "maintenance", nil},
		{"gateway timeout", web.Error(http.StatusGatewayTimeout, "", "upstream slow"), codes.DeadlineExceeded, "internal_error", "upstream slow", nil},
		{"teapot", web.Error(http.StatusTeapot, "", "short and stout"), codes.Unknown, "http_418", "short and stout", nil},
		{"server error", web.Error(http.StatusInternalServerError, "db_down", "dial tcp 10.0.0.5: password=s3cret"), codes.Internal, "db_down", "internal error", nil},
		{"core problem", fmt.Errorf("get: %w", problem.NotFound("item_not_found", "no such item")), codes.NotFound, "item_not_found", "no such item", nil},
		{"core invalid", problem.Invalid(problem.FieldError("id", "must be positive", -1)), codes.InvalidArgument, "invalid_argument", "validation failed", []string{"id: must be positive"}},
		{"coded field", web.Invalid(web.FieldError("keys[2]", "is used twice", "a").WithCode("duplicate_key")),
			codes.InvalidArgument, "invalid_argument", "validation failed", []string{"keys[2]: is used twice [duplicate_key]"}},
		{"conflict about a member", web.Conflict("form_unknown", "a form is not live", web.FieldError("forms[1]", "not live", "f").WithCode("form_not_live")),
			codes.FailedPrecondition, "form_unknown", "a form is not live", []string{"forms[1]: not live [form_not_live]"}},
		{"core conflict about a member", problem.Conflict("form_unknown", "gone", problem.FieldError("forms[0]", "gone", "f")),
			codes.FailedPrecondition, "form_unknown", "gone", []string{"forms[0]: gone"}},
		{"unknown", errors.New("pq: password=s3cret is wrong"), codes.Internal, "internal_error", "internal error", nil},
		{"status", status.Error(codes.Aborted, "try again"), codes.Aborted, "", "try again", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc.handle = func(context.Context) error { return tc.err }
			for _, kind := range kinds {
				_, err := call(t, client, kind, metadata.Pairs("x-request-id", "req-errors"))
				st := status.Convert(err)
				if st.Code() != tc.code || st.Message() != tc.message {
					t.Fatalf("%s: %v %q, want %v %q", kind, st.Code(), st.Message(), tc.code, tc.message)
				}
				var reason, domain, requestID string
				var fields []string
				for _, d := range st.Details() {
					switch d := d.(type) {
					case *errdetails.ErrorInfo:
						reason, domain = d.GetReason(), d.GetDomain()
					case *errdetails.BadRequest:
						for _, v := range d.GetFieldViolations() {
							field := v.GetField() + ": " + v.GetDescription()
							if v.GetReason() != "" {
								field += " [" + v.GetReason() + "]"
							}
							fields = append(fields, field)
						}
					case *errdetails.RequestInfo:
						requestID = d.GetRequestId()
					}
				}
				if reason != tc.reason || fmt.Sprint(fields) != fmt.Sprint(tc.fields) {
					t.Fatalf("%s: reason %q fields %v, want %q %v", kind, reason, fields, tc.reason, tc.fields)
				}
				if tc.reason != "" && (domain != "shop" || requestID != "req-errors") {
					t.Fatalf("%s: domain %q request ID %q", kind, domain, requestID)
				}
				if strings.Contains(fmt.Sprint(st.Proto()), "s3cret") {
					t.Fatalf("%s: the status leaks the error: %v", kind, st.Proto())
				}
			}
		})
	}
	svc.handle = nil

	// The text of an unknown error stays in the log, at the level of a
	// failure of the server.
	found := false
	for _, rec := range logs.records(t, "grpc.request.completed") {
		if rec["error"] == "pq: password=s3cret is wrong" {
			found = true
			if rec["level"] != "ERROR" || rec["code"] != "Internal" {
				t.Errorf("record: %v", rec)
			}
		}
		if rec["code"] == "NotFound" && rec["level"] != "INFO" {
			t.Errorf("a refused request is not a failure: %v", rec)
		}
	}
	if !found {
		t.Fatal("the unknown error is not logged")
	}
}

func TestPanicsAreRecoveredLoggedAndCounted(t *testing.T) {
	svc := &service{handle: func(context.Context) error { panic("boom") }}
	server := rpc.New(rpc.Config{Host: "127.0.0.1"})
	c := webtest.New(t, []gosei.Module{svc, server})
	client := testClient(t, server)

	for _, kind := range kinds {
		_, err := call(t, client, kind, nil)
		if st := status.Convert(err); st.Code() != codes.Internal || st.Message() != "internal error" {
			t.Fatalf("%s: %v", kind, st)
		}
	}
	// The server keeps serving.
	svc.handle = nil
	if _, err := call(t, client, "unary", nil); err != nil {
		t.Fatal(err)
	}

	metrics := string(c.Get("/metrics").RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`grpc_panics_recovered_total{service="test"} 4`,
		`grpc_requests_total{code="Internal",grpc_method="UnaryCall",grpc_service="grpc.testing.TestService",service="test"} 1`,
		`grpc_requests_total{code="OK",grpc_method="UnaryCall",grpc_service="grpc.testing.TestService",service="test"} 1`,
		`grpc_requests_total{code="Internal",grpc_method="FullDuplexCall",grpc_service="grpc.testing.TestService",service="test"} 1`,
		`grpc_request_duration_seconds_count{grpc_method="StreamingInputCall",grpc_service="grpc.testing.TestService",service="test"} 1`,
		`grpc_requests_in_flight{service="test"} 0`,
		`http_requests_in_flight`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics misses %s:\n%s", want, grep(metrics, "grpc_"))
		}
	}
}

func TestPanicRecordCarriesTheStack(t *testing.T) {
	svc := &service{handle: func(context.Context) error { panic("boom") }}
	server, logs := app(t, rpc.Config{}, svc)
	if _, err := call(t, testClient(t, server), "unary", metadata.Pairs("x-request-id", "req-panic1")); status.Code(err) != codes.Internal {
		t.Fatal(err)
	}
	rec := logs.waitRecords(t, "grpc.panic.recovered", 1)[0]
	if rec["panic"] != "boom" || rec["request_id"] != "req-panic1" || rec["level"] != "ERROR" ||
		!strings.Contains(fmt.Sprint(rec["stack"]), "rpc_test.(*service).run") {
		t.Fatalf("record: %v", rec)
	}
	access := logs.waitRecords(t, "grpc.request.completed", 1)[0]
	if access["code"] != "Internal" || access["error"] != "panic: boom" {
		t.Fatalf("access record: %v", access)
	}
}

// squeeze turns the runs of spaces of a table into one.
func squeeze(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	return strings.Join(lines, "\n")
}

func grep(s, prefix string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// probe is a module whose health check fails while down is set.
type probe struct {
	name string
	down bool
}

func (p *probe) Name() string { return p.name }

func (p *probe) CheckHealth(context.Context) error {
	if p.down {
		return errors.New("unreachable")
	}
	return nil
}

func TestHealthServiceFollowsTheHealthCheckers(t *testing.T) {
	db := &probe{name: "db", down: true}
	server, _ := app(t, rpc.Config{}, db, &probe{name: "cache"}, &service{})
	health := healthpb.NewHealthClient(rpctest.Dial(t, server.Addr()))

	check := func(service string) (healthpb.HealthCheckResponse_ServingStatus, codes.Code) {
		res, err := health.Check(t.Context(), &healthpb.HealthCheckRequest{Service: service})
		return res.GetStatus(), status.Code(err)
	}
	for service, want := range map[string]healthpb.HealthCheckResponse_ServingStatus{
		"":                         healthpb.HealthCheckResponse_NOT_SERVING,
		"db":                       healthpb.HealthCheckResponse_NOT_SERVING,
		"cache":                    healthpb.HealthCheckResponse_SERVING,
		"testing":                  healthpb.HealthCheckResponse_SERVING,
		"grpc.testing.TestService": healthpb.HealthCheckResponse_NOT_SERVING,
	} {
		if got, code := check(service); got != want || code != codes.OK {
			t.Errorf("Check(%q) = %v %v, want %v", service, got, code, want)
		}
	}
	if _, code := check("nope"); code != codes.NotFound {
		t.Errorf("an unknown service: %v", code)
	}

	list, err := health.List(t.Context(), &healthpb.HealthListRequest{})
	if err != nil || list.GetStatuses()[""].GetStatus() != healthpb.HealthCheckResponse_NOT_SERVING ||
		list.GetStatuses()["cache"].GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("List: %v %v", list, err)
	}

	db.down = false
	if got, _ := check(""); got != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("after recovery: %v", got)
	}
	watch, err := health.Watch(t.Context(), &healthpb.HealthCheckRequest{Service: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := watch.Recv(); err != nil || res.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("Watch: %v %v", res, err)
	}
}

func TestReflectionListsTheServices(t *testing.T) {
	list := func(cfg rpc.Config) ([]string, error) {
		server, _ := app(t, cfg, &service{})
		stream, err := reflectionpb.NewServerReflectionClient(rpctest.Dial(t, server.Addr())).ServerReflectionInfo(t.Context())
		if err != nil {
			return nil, err
		}
		if err := stream.Send(&reflectionpb.ServerReflectionRequest{MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{}}); err != nil {
			return nil, err
		}
		res, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		var names []string
		for _, s := range res.GetListServicesResponse().GetService() {
			names = append(names, s.GetName())
		}
		return names, nil
	}

	names, err := list(rpc.Config{Reflection: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"grpc.testing.TestService", "grpc.health.v1.Health"} {
		if !strings.Contains(fmt.Sprint(names), want) {
			t.Errorf("reflection lists %v, not %s", names, want)
		}
	}

	if _, err := list(rpc.Config{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("reflection is off by default: %v", err)
	}
}

func TestGracefulStopFinishesInFlightCallsAndRefusesNewOnes(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	svc := &service{handle: func(ctx context.Context) error {
		select {
		case entered <- struct{}{}:
			<-release
		default:
		}
		return nil
	}}
	server := rpc.New(rpc.Config{Host: "127.0.0.1"})
	a := goseitest.New()
	a.Use(svc, server)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	started := make(chan struct{})
	a.OnStart("started", func(context.Context) error { close(started); return nil })
	go func() { stopped <- a.Run(ctx) }()
	<-started
	client := testClient(t, server)

	inFlight := make(chan error, 1)
	go func() {
		_, err := client.UnaryCall(context.Background(), &testpb.SimpleRequest{})
		inFlight <- err
	}()
	<-entered
	cancel()
	// The server stops accepting before the call in flight ends.
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := (&net.Dialer{Timeout: 100 * time.Millisecond}).DialContext(context.Background(), "tcp", server.Addr())
		if err != nil {
			break
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatal("the server still accepts connections while stopping")
		}
		time.Sleep(10 * time.Millisecond)
	}
	fresh := testpb.NewTestServiceClient(rpctest.Dial(t, server.Addr()))
	if _, err := fresh.UnaryCall(context.Background(), &testpb.SimpleRequest{}); status.Code(err) != codes.Unavailable {
		t.Fatalf("a new call while stopping: %v", err)
	}
	close(release)
	if err := <-inFlight; err != nil {
		t.Fatalf("the call in flight did not finish: %v", err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestMessageSizeLimit(t *testing.T) {
	server, _ := app(t, rpc.Config{MaxRecvMsgSize: 1024}, &service{})
	client := testClient(t, server)
	if _, err := client.UnaryCall(t.Context(), &testpb.SimpleRequest{Payload: &testpb.Payload{Body: make([]byte, 512)}}); err != nil {
		t.Fatal(err)
	}
	_, err := client.UnaryCall(t.Context(), &testpb.SimpleRequest{Payload: &testpb.Payload{Body: make([]byte, 2048)}})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("an oversized message: %v", err)
	}
}

func TestDeadlinesAndCancellationsAreNotFailuresOfTheServer(t *testing.T) {
	svc := &service{handle: func(ctx context.Context) error {
		<-ctx.Done()
		return fmt.Errorf("query: %w", ctx.Err())
	}}
	server, logs := app(t, rpc.Config{}, svc)
	client := testClient(t, server)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.UnaryCall(ctx, &testpb.SimpleRequest{}); status.Code(err) != codes.DeadlineExceeded {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := client.UnaryCall(ctx, &testpb.SimpleRequest{}); status.Code(err) != codes.Canceled {
		t.Fatal(err)
	}

	recs := logs.waitRecords(t, "grpc.request.completed", 2)
	levels := map[string]string{}
	for _, rec := range recs {
		levels[rec["code"].(string)] = rec["level"].(string)
	}
	if levels["DeadlineExceeded"] != "WARN" || levels["Canceled"] != "INFO" {
		t.Fatalf("levels by code: %v\n%s", levels, logs.String())
	}
}
