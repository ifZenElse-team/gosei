package web_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/web"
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

// The code derived from a status is the same in both tables: web's, which
// the HTTP server answers with, and the core's, which the gRPC server does.
func TestDerivedCodesAgreeWithTheCore(t *testing.T) {
	for status := 400; status < 600; status++ {
		if got, want := web.ErrorCode(web.Error(status, "", "x")), problem.CodeFor(status); got != want {
			t.Errorf("status %d: web derives %q, problem.CodeFor %q", status, got, want)
		}
	}
}
