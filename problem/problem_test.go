package problem_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/ifzenelse-team/gosei/problem"
)

func TestConstructorsCarryTheirDetails(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{problem.BadRequest("bad", "d"), http.StatusBadRequest},
		{problem.Unauthorized("who", "d"), http.StatusUnauthorized},
		{problem.Forbidden("no", "d"), http.StatusForbidden},
		{problem.NotFound("order_not_found", "d"), http.StatusNotFound},
		{problem.Conflict("email_taken", "d"), http.StatusConflict},
		{problem.New(http.StatusServiceUnavailable, "down", "d"), http.StatusServiceUnavailable},
	} {
		d, ok := problem.From(fmt.Errorf("wrapped: %w", tc.err))
		if !ok || d.Status != tc.status || d.Code == "" || d.Detail != "d" {
			t.Errorf("%v: %+v %v", tc.err, d, ok)
		}
	}
}

func TestInvalidHasItsFieldsInOrder(t *testing.T) {
	err := problem.Invalid(problem.FieldError("name", "too short", ""), problem.FieldError("email", "not an email", "x"))
	d, ok := problem.From(err)
	if !ok || d.Status != http.StatusUnprocessableEntity || d.Code != problem.CodeInvalidArgument || len(d.Fields) != 2 ||
		d.Fields[0].Location != "name" || d.Fields[1].Value != "x" {
		t.Fatalf("%+v", d)
	}
	d.Fields[0].Location = "changed"
	if again, _ := problem.From(err); again.Fields[0].Location != "name" {
		t.Fatal("the details handed out must not change the error")
	}
}

func TestInvalidAllTakesASlice(t *testing.T) {
	fields := []problem.Field{problem.FieldError("name", "too short", ""), problem.FieldError("email", "not an email", "x")}
	err := problem.InvalidAll(fields)
	fields[0].Location = "changed"
	d, ok := problem.From(err)
	if !ok || d.Status != http.StatusUnprocessableEntity || d.Code != problem.CodeInvalidArgument || len(d.Fields) != 2 ||
		d.Fields[0].Location != "name" || d.Fields[1].Location != "email" {
		t.Fatalf("%+v", d)
	}
	if err := problem.InvalidAll(nil); err != nil {
		t.Fatalf("InvalidAll of no fields = %v; want nil", err)
	}
	if err := problem.InvalidAll([]problem.Field{}); err != nil {
		t.Fatalf("InvalidAll of an empty slice = %v; want nil", err)
	}
}

func TestFromAnErrorWithoutDetails(t *testing.T) {
	if _, ok := problem.From(errors.New("boom")); ok {
		t.Fatal("a plain error carries no details")
	}
	if _, ok := problem.From(nil); ok {
		t.Fatal("nil carries no details")
	}
}

func TestTheCodesOfTheStatusesAreNamed(t *testing.T) {
	for status, want := range map[int]string{
		400: problem.CodeBadRequest, 401: problem.CodeUnauthenticated, 403: problem.CodeForbidden,
		404: problem.CodeNotFound, 405: problem.CodeMethodNotAllowed, 409: problem.CodeConflict, 410: problem.CodeGone,
		413: problem.CodePayloadTooLarge, 415: problem.CodeUnsupportedMediaType, 422: problem.CodeInvalidArgument,
		429: problem.CodeTooManyRequests, 499: problem.CodeClientClosedRequest, 500: problem.CodeInternalError,
		503: problem.CodeUnavailable,
	} {
		if got := problem.CodeFor(status); got != want {
			t.Errorf("CodeFor(%d) = %q, the constant is %q", status, got, want)
		}
	}
	if problem.CodeUnauthenticated != "unauthenticated" || problem.CodeForbidden != "forbidden" {
		t.Error("a code of a status changed: clients compare with them")
	}
}

func TestCodeFor(t *testing.T) {
	for status, want := range map[int]string{
		404: "not_found", 409: "conflict", 422: "invalid_argument", 418: "http_418", 500: "internal_error", 502: "internal_error",
		503: "unavailable", 499: "client_closed_request",
	} {
		if got := problem.CodeFor(status); got != want {
			t.Errorf("CodeFor(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestARefusalNamesTheMembersItIsAbout(t *testing.T) {
	err := problem.Conflict("form_unknown", "a form is not live",
		problem.FieldError("body.forms[2]", "the form is not live", "f-1").WithCode("form_not_live"))
	d, ok := problem.From(err)
	if !ok || d.Status != 409 || d.Code != "form_unknown" || len(d.Fields) != 1 {
		t.Fatalf("%+v", d)
	}
	if f := d.Fields[0]; f.Location != "body.forms[2]" || f.Code != "form_not_live" || f.Value != "f-1" {
		t.Fatalf("field: %+v", f)
	}
	if d, _ := problem.From(problem.NotFound("x", "y")); d.Fields != nil {
		t.Fatalf("no fields given: %+v", d.Fields)
	}
}
