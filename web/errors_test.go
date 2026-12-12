package web_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/problem"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// The errors of a service, each declared once.
var (
	errNotFound  = problem.NotFound("item_not_found", "no such item")
	errNoChanges = web.Conflict("no_changes", "the update changes nothing")
	errBlankName = problem.Invalid(problem.FieldError("body.name", "must not be blank", nil).WithCode("blank"))
	errTaken     = problem.Conflict("name_taken", "the name is taken",
		problem.FieldError("body.name", "is taken", nil).WithCode("duplicate_name"))
	errForbidden = problem.Forbidden("", "not yours")
)

type declaredInput struct {
	ID   string `path:"id"`
	Body struct {
		Name string `json:"name"`
	}
}

// declared registers the same operation twice: its errors declared by codes,
// and by the errors themselves.
type declared struct{}

func (declared) Name() string { return "declared" }

func (declared) Routes(r *web.Router) {
	api := r.Group("/v1")
	update := func(_ context.Context, in *declaredInput) (*struct{}, error) {
		switch in.Body.Name {
		case "":
			return nil, errBlankName
		case "taken":
			return nil, errTaken
		case "same":
			return nil, errNoChanges
		}
		return nil, errNotFound
	}
	huma.Patch(api, "/by-codes/{id}", update, func(op *huma.Operation) { op.OperationID = "by-codes" },
		web.ErrorCodes(http.StatusNotFound, "item_not_found"),
		web.ErrorCodes(http.StatusConflict, "no_changes", "name_taken"),
		web.FieldCodes(http.StatusConflict, "duplicate_name"),
		web.FieldCodes(http.StatusUnprocessableEntity, "blank"),
		web.ErrorCodes(http.StatusForbidden),
	)
	huma.Patch(api, "/by-errors/{id}", update, func(op *huma.Operation) { op.OperationID = "by-errors" },
		web.Errors(errNotFound, errNoChanges, errTaken, errBlankName, errForbidden))
}

func TestErrorsDeclareWhatTheirCodesDeclare(t *testing.T) {
	doc := document(t, declared{})
	paths := doc["paths"].(map[string]any)
	byCodes := paths["/v1/by-codes/{id}"].(map[string]any)["patch"].(map[string]any)["responses"]
	byErrors := paths["/v1/by-errors/{id}"].(map[string]any)["patch"].(map[string]any)["responses"]
	if !reflect.DeepEqual(byCodes, byErrors) {
		t.Fatalf("the responses declared by the errors differ from those declared by codes:\n%v\n%v", byErrors, byCodes)
	}
	if got := responses(t, doc, "/v1/by-errors/{id}", "patch"); !reflect.DeepEqual(got["409"], []string{"name_taken", "no_changes"}) ||
		!reflect.DeepEqual(got["403"], []string{"forbidden"}) {
		t.Fatalf("responses: %v", got)
	}
}

func TestADeclaredErrorIsAnsweredAsItIs(t *testing.T) {
	c := webtest.New(t, []gosei.Module{declared{}})
	c.Patch("/v1/by-errors/1", map[string]any{"name": "x"}).RequireProblem(http.StatusNotFound, "item_not_found")
	c.Patch("/v1/by-errors/1", map[string]any{"name": "same"}).RequireProblem(http.StatusConflict, "no_changes")
	p := c.Patch("/v1/by-errors/1", map[string]any{"name": ""}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Code != "blank" || p.Errors[0].Location != "body.name" {
		t.Fatalf("field errors: %+v", p.Errors)
	}
}

func TestErrorsRefuseAnErrorWithoutAProblem(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "carries no status and code") {
			t.Fatalf("panic %v", r)
		}
	}()
	web.Errors(errors.New("plain"))
}

// Rules about a member whose place is known only at run time, declared
// once — with problem and with web — and returned located with problem.At.
var (
	errDuplicateKey = problem.Invalid(problem.FieldError("body.fields[].key", "duplicate key", nil).WithCode("duplicate_key"))
	errBlankLabel   = web.Invalid(web.FieldError("body.fields[].label", "must not be blank", nil).WithCode("blank_label"))
)

type locatedInput struct {
	Rule string `path:"rule"`
}

type located struct{}

func (located) Name() string { return "located" }

func (located) Routes(r *web.Router) {
	rule := func(name string) error {
		if name == "label" {
			return problem.At(errBlankLabel, "body.fields[1].label", "")
		}
		return problem.At(errDuplicateKey, "body.fields[2].key", "email")
	}
	huma.Post(r.Group("/v1"), "/fields/{rule}", func(_ context.Context, in *locatedInput) (*struct{}, error) {
		return nil, rule(in.Rule)
	}, func(op *huma.Operation) { op.OperationID = "fields" }, web.Errors(errDuplicateKey, errBlankLabel))
	r.Fiber().Post("/plain/fields/:rule", func(c fiber.Ctx) error { return rule(c.Params("rule")) })
}

func TestARuleIsAnsweredAtThePlaceItWasReturnedAt(t *testing.T) {
	c := webtest.New(t, []gosei.Module{located{}})
	for _, path := range []string{"/v1/fields/", "/plain/fields/"} {
		for _, tc := range []struct{ rule, location, code string }{
			{"key", "body.fields[2].key", "duplicate_key"},
			{"label", "body.fields[1].label", "blank_label"},
		} {
			p := c.Post(path+tc.rule, nil).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
			if len(p.Errors) != 1 || p.Errors[0].Code != tc.code || p.Errors[0].Location != tc.location {
				t.Errorf("%s%s: field errors %+v", path, tc.rule, p.Errors)
			}
		}
	}
	if !errors.Is(problem.At(errBlankLabel, "body.fields[0].label", nil), errBlankLabel) {
		t.Error("errors.Is does not find the rule declared with web")
	}
}
