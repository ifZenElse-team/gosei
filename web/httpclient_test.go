package web_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/httpclient/httpclienttest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// relay answers GET /v1/relay by calling the remote service.
type relay struct {
	remote  *httpclient.Client
	traceID string
}

func (*relay) Name() string { return "relay" }

type relayOutput struct {
	Body struct {
		Status int `json:"status"`
	}
}

func (r *relay) Routes(router *web.Router) {
	huma.Get(router.Group("/v1"), "/relay", func(ctx context.Context, _ *struct{}) (*relayOutput, error) {
		r.traceID = logger.TraceID(ctx)
		req, err := httpclient.NewJSONRequest(ctx, http.MethodGet, "/status", nil)
		if err != nil {
			return nil, err
		}
		var out relayOutput
		if err := r.remote.DoJSON(req, &out.Body); err != nil {
			return nil, err
		}
		return &out, nil
	})
}

func TestOutboundCallsCarryTheIDsOfTheIncomingRequest(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /status", httpclienttest.JSON(http.StatusOK, map[string]int{"status": 1}))
	client := httpclient.New("remote", remote.Config())
	r := &relay{remote: client}
	c := webtest.New(t, []gosei.Module{client, r})

	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	c.With(web.HeaderRequestID, "incoming-request-1").
		With("traceparent", "00-"+trace+"-00f067aa0ba902b7-01").
		Get("/v1/relay").RequireStatus(http.StatusOK)

	sent := remote.Requests()
	if len(sent) != 1 {
		t.Fatalf("%d outbound requests, want 1", len(sent))
	}
	if got := sent[0].Header.Get(web.HeaderRequestID); got != "incoming-request-1" {
		t.Errorf("the outbound call carried X-Request-Id %q, want the one of the incoming request", got)
	}
	if r.traceID != trace {
		t.Errorf("the handler has trace ID %q, want the one of the traceparent", r.traceID)
	}
	tp := sent[0].Header.Get("traceparent")
	if got, ok := logger.TraceIDFromTraceparent(tp); !ok || got != trace || tp == "00-"+trace+"-00f067aa0ba902b7-01" {
		t.Errorf("the outbound call carried traceparent %q, want the trace ID with a parent of its own", tp)
	}

	// Without a traceparent the request has no trace ID, and the call
	// sends none; the generated request ID goes along.
	res := c.Get("/v1/relay").RequireStatus(http.StatusOK)
	sent = remote.Requests()
	if r.traceID != "" || sent[1].Header.Get("traceparent") != "" {
		t.Errorf("trace ID %q, traceparent %q; want none", r.traceID, sent[1].Header.Get("traceparent"))
	}
	if id := res.Header.Get(web.HeaderRequestID); id == "" || sent[1].Header.Get(web.HeaderRequestID) != id {
		t.Errorf("the generated request ID %q was not forwarded: %q", id, sent[1].Header.Get(web.HeaderRequestID))
	}

	// An invalid traceparent is ignored.
	c.With("traceparent", "garbage").Get("/v1/relay").RequireStatus(http.StatusOK)
	if r.traceID != "" {
		t.Errorf("an invalid traceparent gave the trace ID %q", r.traceID)
	}
}
