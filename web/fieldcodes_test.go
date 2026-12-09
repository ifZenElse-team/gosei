package web_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

type subscribeInput struct {
	Body struct {
		Keys  []string `json:"keys"`
		Forms []string `json:"forms"`
	}
}

// subscriptions answers with field errors that carry the codes of their
// rules: of invalid input, and of a refusal about one member of a list.
type subscriptions struct{}

func (subscriptions) Name() string { return "subscriptions" }

func (subscriptions) Routes(r *web.Router) {
	api := r.Group("/v1/subscriptions")
	huma.Post(api, "", func(_ context.Context, in *subscribeInput) (*struct{}, error) {
		seen := map[string]bool{}
		for i, k := range in.Body.Keys {
			if seen[k] {
				return nil, web.Invalid(web.FieldError("body.keys["+itoa(i)+"]", "is used twice", k).WithCode("duplicate_key"))
			}
			seen[k] = true
		}
		for i, f := range in.Body.Forms {
			if f == "closed" {
				return nil, web.Conflict("form_unknown", "a form is not live",
					web.FieldError("body.forms["+itoa(i)+"]", "the form is not live", f).WithCode("form_not_live"))
			}
			if f == "gone" {
				// The same through package problem, which the gRPC server
				// answers too.
				return nil, problem.Conflict("form_unknown", "a form is gone",
					problem.FieldError("body.forms["+itoa(i)+"]", "the form is gone", f).WithCode("form_gone"))
			}
		}
		return nil, nil
	}, func(op *huma.Operation) { op.OperationID = "subscriptions-create" },
		web.FieldCodes(http.StatusUnprocessableEntity, "duplicate_key"),
		web.ErrorCodes(http.StatusConflict, "form_unknown"),
		web.FieldCodes(http.StatusConflict, "form_not_live", "form_gone"),
		web.FieldCodes(http.StatusConflict, "form_not_live"), // twice is once
	)
}

func itoa(i int) string { return string(rune('0' + i)) }

func TestFieldErrorsCarryTheCodeOfTheirRule(t *testing.T) {
	c := webtest.New(t, []gosei.Module{subscriptions{}})

	p := c.Post("/v1/subscriptions", map[string]any{"keys": []string{"a", "b", "a"}, "forms": []string{}}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.keys[2]" || p.Errors[0].Code != "duplicate_key" {
		t.Fatalf("errors: %+v", p.Errors[0])
	}

	for form, code := range map[string]string{"closed": "form_not_live", "gone": "form_gone"} {
		p = c.Post("/v1/subscriptions", map[string]any{"keys": []string{}, "forms": []string{"open", form}}).
			RequireProblem(http.StatusConflict, "form_unknown")
		if len(p.Errors) != 1 || p.Errors[0].Location != "body.forms[1]" || p.Errors[0].Code != code || p.Errors[0].Value != form {
			t.Fatalf("%s: errors: %+v", form, p.Errors)
		}
	}

	// A failed tag has no code.
	p = c.Post("/v1/subscriptions", map[string]any{"keys": "x", "forms": []string{}}).
		RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) == 0 || p.Errors[0].Code != "" {
		t.Fatalf("errors: %+v", p.Errors)
	}
}

// fieldCodes returns the enum of errors[].code of the response of an
// operation at a status, nil when it has none.
func fieldCodes(t *testing.T, doc map[string]any, path, method, status string) []any {
	t.Helper()
	op := doc["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any)
	r := op["responses"].(map[string]any)[status].(map[string]any)
	schema := r["content"].(map[string]any)[web.ProblemContentType].(map[string]any)["schema"].(map[string]any)
	allOf, _ := schema["allOf"].([]any)
	if len(allOf) != 2 {
		return nil
	}
	errs, _ := allOf[1].(map[string]any)["properties"].(map[string]any)["errors"].(map[string]any)
	if errs == nil {
		return nil
	}
	code := errs["items"].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)
	return code["enum"].([]any)
}

func TestFieldCodesAreInTheDocument(t *testing.T) {
	doc := document(t, subscriptions{})
	if got := fieldCodes(t, doc, "/v1/subscriptions", "post", "422"); !reflect.DeepEqual(got, []any{"duplicate_key"}) {
		t.Errorf("422: %v", got)
	}
	if got := fieldCodes(t, doc, "/v1/subscriptions", "post", "409"); !reflect.DeepEqual(got, []any{"form_gone", "form_not_live"}) {
		t.Errorf("409: %v", got)
	}
	if got := fieldCodes(t, doc, "/v1/subscriptions", "post", "500"); got != nil {
		t.Errorf("500: %v", got)
	}
	// The members of errors[] are in the schema of every error.
	detail := doc["components"].(map[string]any)["schemas"].(map[string]any)["ErrorDetail"].(map[string]any)
	if _, ok := detail["properties"].(map[string]any)["code"]; !ok {
		t.Errorf("ErrorDetail has no code: %v", detail)
	}
}

func TestFieldCodesPanicsOnWhatCannotBeDeclared(t *testing.T) {
	for name, fn := range map[string]func(){
		"no error status": func() { web.FieldCodes(http.StatusOK, "x") },
		"no codes":        func() { web.FieldCodes(http.StatusConflict) },
		"not snake_case":  func() { web.FieldCodes(http.StatusConflict, "Duplicate-Key") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}
