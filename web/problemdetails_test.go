package web_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func TestProblemsCarryTheirDetails(t *testing.T) {
	d, ok := problem.From(fmt.Errorf("get: %w", web.NotFound("order_not_found", "no such order")))
	if !ok || d.Status != http.StatusNotFound || d.Code != "order_not_found" || d.Detail != "no such order" || d.Fields != nil {
		t.Fatalf("%+v %v", d, ok)
	}

	d, _ = problem.From(web.Invalid(web.FieldError("body.slug", "bad slug", "A B"), web.FieldError("body.name", "required", nil)))
	if d.Status != http.StatusUnprocessableEntity || d.Code != problem.CodeInvalidArgument || len(d.Fields) != 2 ||
		d.Fields[0] != (problem.Field{Location: "body.slug", Message: "bad slug", Value: "A B"}) || d.Fields[1].Location != "body.name" {
		t.Fatalf("%+v", d)
	}
}

func TestErrorCodeOfCoreProblems(t *testing.T) {
	for err, want := range map[error]string{
		problem.NotFound("item_not_found", "x"):                    "item_not_found",
		fmt.Errorf("w: %w", problem.New(http.StatusGone, "", "x")): "gone",
		problem.Invalid(problem.FieldError("a", "b", nil)):         "invalid_argument",
		web.Conflict("", "x"):                                      "conflict",
	} {
		if got := web.ErrorCode(err); got != want {
			t.Errorf("ErrorCode(%v) = %q, want %q", err, got, want)
		}
	}
}

// coreErrors is a module whose operations return the errors of package
// problem: they are answered like the errors of web, not as a 500.
type coreErrors struct{}

func (coreErrors) Name() string { return "items" }

func (coreErrors) Routes(r *web.Router) {
	api := r.Group("/v1/items")
	huma.Get(api, "/missing", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, fmt.Errorf("load: %w", problem.NotFound("item_not_found", "no such item"))
	})
	huma.Get(api, "/invalid", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, problem.Invalid(problem.FieldError("query.size", "too big", 9))
	})
	huma.Get(api, "/broken", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, fmt.Errorf("pq: password=s3cret refused")
	})
}

func TestOperationsAnswerCoreProblemsWithTheirStatus(t *testing.T) {
	c := webtest.New(t, []gosei.Module{coreErrors{}})

	res := c.With(web.HeaderRequestID, "core-problem-1").Get("/v1/items/missing").RequireStatus(http.StatusNotFound)
	p := res.Problem()
	if p.Code != "item_not_found" || p.Detail != "no such item" || p.RequestID != "core-problem-1" || p.Title != "Not Found" ||
		res.Header.Get("Content-Type") != web.ProblemContentType {
		t.Fatalf("%+v %s", p, res.Header.Get("Content-Type"))
	}

	p = c.Get("/v1/items/invalid").RequireStatus(http.StatusUnprocessableEntity).Problem()
	if p.Code != web.CodeInvalidArgument || len(p.Errors) != 1 || p.Errors[0].Location != "query.size" || p.Errors[0].Message != "too big" {
		t.Fatalf("%+v", p)
	}

	// Any other error stays an internal one, its text in the log.
	res = c.Get("/v1/items/broken").RequireStatus(http.StatusInternalServerError)
	if p := res.Problem(); p.Code != "internal_error" || strings.Contains(string(res.Body), "s3cret") {
		t.Fatalf("%s", res.Body)
	}

	// The metrics record what the client got.
	metrics := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`http_requests_total{method="GET",path="/v1/items/missing",service="test",status="404"} 1`,
		`http_requests_total{method="GET",path="/v1/items/invalid",service="test",status="422"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}
