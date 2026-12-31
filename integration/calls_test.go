package integration_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/httpclient/httpclienttest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// checkout calls billing from an operation, a plain route and a job, and
// returns the errors of the calls as they are.
type checkout struct {
	billing *httpclient.Client
	queue   jobs.Enqueuer
}

type capture struct{ Order int }

func (capture) JobName() string { return "checkout.capture" }

type quoted struct {
	Total int64 `json:"total"`
}

func (*checkout) Name() string { return "checkout" }

func (m *checkout) quote(ctx context.Context) (q quoted, err error) {
	req, err := httpclient.NewJSONRequest(ctx, http.MethodPost, "/v1/quotes", nil)
	if err != nil {
		return q, err
	}
	req.Header.Set(httpclient.HeaderIdempotencyKey, events.NewID())
	return q, m.billing.DoJSON(req, &q)
}

func (m *checkout) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/orders", func(ctx context.Context, _ *struct{}) (*struct{ Body quoted }, error) {
		q, err := m.quote(ctx)
		if err != nil {
			return nil, err
		}
		return &struct{ Body quoted }{q}, nil
	}, func(op *huma.Operation) { op.OperationID = "place" })
}

func (m *checkout) Jobs(r *jobs.Registry) {
	jobs.On(r, func(ctx context.Context, _ capture) error { _, err := m.quote(ctx); return err }, jobs.MaxAttempts(3))
}

func problemAnswer(status int, code string) httpclienttest.Response {
	res := httpclienttest.JSON(status, map[string]any{"status": status, "errorCode": code, "detail": "of billing"})
	res.Header.Set("Content-Type", web.ProblemContentType)
	return res
}

// TestAHandlerReturnsTheErrorOfACall: no line of code between the answer of
// the other service and a sensible problem for the client of this one, and
// the calls are in the metrics.
func TestAHandlerReturnsTheErrorOfACall(t *testing.T) {
	billing := httpclienttest.New(t)
	cfg := billing.Config()
	cfg.MaxAttempts = 1
	client := httpclient.New("billing", cfg)
	c := webtest.New(t, []gosei.Module{client, &checkout{billing: client}})
	place := func() *webtest.Response { return c.Post("/v1/orders", nil) }

	billing.On("POST /v1/quotes", problemAnswer(http.StatusConflict, "sku_unknown"))
	if p := place().RequireProblem(http.StatusConflict, "sku_unknown"); p.Detail != "of billing" {
		t.Errorf("the refusal passed on: %+v", p)
	}
	billing.On("POST /v1/quotes", problemAnswer(http.StatusInternalServerError, "ledger_corrupt"))
	if p := place().RequireProblem(http.StatusBadGateway, "internal_error"); strings.Contains(p.Detail, "billing") {
		t.Errorf("an internal of billing: %+v", p)
	}
	billing.On("POST /v1/quotes", httpclienttest.Status(http.StatusServiceUnavailable))
	place().RequireProblem(http.StatusServiceUnavailable, "unavailable")
	billing.On("POST /v1/quotes", httpclienttest.JSON(http.StatusCreated, map[string]any{"totalAmount": 2500}))
	place().RequireProblem(http.StatusBadGateway, "internal_error")

	body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`http_client_requests_total{client="billing",outcome="2xx",service="test"} 1`,
		`http_client_requests_total{client="billing",outcome="4xx",service="test"} 1`,
		`http_client_requests_total{client="billing",outcome="5xx",service="test"} 2`,
		`http_client_retries_total{client="billing",service="test"} 0`,
		`http_client_request_duration_seconds_count{client="billing",service="test"} 4`,
		`http_client_request_duration_seconds_bucket{client="billing",service="test",le="+Inf"} 4`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
}

// TestAJobParksWhatTheOtherServiceRefuses: the refusal of the other service
// parks the job at its first attempt; its unavailability is tried again.
func TestAJobParksWhatTheOtherServiceRefuses(t *testing.T) {
	billing := httpclienttest.New(t)
	cfg := billing.Config()
	cfg.MaxAttempts = 1
	client := httpclient.New("billing", cfg)
	db := data.New(datatest.Config(t))
	queue := jobqueue.New(db, jobqueue.Config{MinBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond})
	webtest.New(t, []gosei.Module{db, client, &checkout{billing: client, queue: queue}, queue})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func(answer httpclienttest.Response) (attempts int, lastError string) {
		t.Helper()
		billing.On("POST /v1/quotes", answer)
		if err := queue.Enqueue(ctx, capture{Order: 1}); err != nil {
			t.Fatal(err)
		}
		if err := queue.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool().QueryRow(ctx, "SELECT attempts, last_error FROM gosei_jobs WHERE state = 'failed' ORDER BY id DESC LIMIT 1").Scan(&attempts, &lastError); err != nil {
			t.Fatal(err)
		}
		return attempts, lastError
	}
	if n, msg := run(problemAnswer(http.StatusConflict, "quote_expired")); n != 1 || !strings.HasPrefix(msg, "permanent: httpclient: POST ") || !strings.Contains(msg, "quote_expired") {
		t.Errorf("a refusal: parked after %d attempts: %s", n, msg)
	}
	if n, msg := run(httpclienttest.Status(http.StatusServiceUnavailable)); n != 3 || strings.HasPrefix(msg, "permanent") {
		t.Errorf("unavailable: parked after %d attempts: %s", n, msg)
	}
}
