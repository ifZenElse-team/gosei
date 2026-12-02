package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
)

// orders declares the codes its operations answer with.
type orders struct{}

func (orders) Name() string { return "orders" }

type orderInput struct {
	ID int `path:"id"`
}

func (orders) Routes(r *web.Router) {
	api := r.Group("/v1/orders")
	huma.Get(api, "/{id}", func(context.Context, *orderInput) (*struct{}, error) {
		return nil, nil
	}, func(op *huma.Operation) {
		op.OperationID = "orders-get"
	}, web.ErrorCodes(http.StatusNotFound, "order_not_found"))

	huma.Post(api, "/{id}/pay", func(context.Context, *orderInput) (*struct{}, error) {
		return nil, nil
	}, func(op *huma.Operation) {
		op.OperationID = "orders-pay"
	},
		web.ErrorCodes(http.StatusConflict, "order_already_paid", "order_cancelled"),
		web.ErrorCodes(http.StatusNotFound, "order_not_found"),
		web.ErrorCodes(http.StatusConflict, "order_already_paid"), // twice is once
		web.ErrorCodes(http.StatusForbidden),
	)

	// No input, nothing declared: only what the framework answers.
	huma.Get(api, "", func(context.Context, *struct{}) (*struct{}, error) {
		return nil, nil
	}, func(op *huma.Operation) { op.OperationID = "orders-list" })
}

// document is the OpenAPI document of an application, as JSON.
func document(t *testing.T, modules ...gosei.Module) map[string]any {
	t.Helper()
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(modules...)
	app.Use(web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"openapi", "-json"}); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// responses maps each status of an operation to the errorCodes its body
// allows: nil for a Problem with any code.
func responses(t *testing.T, doc map[string]any, path, method string) map[string][]string {
	t.Helper()
	op, _ := doc["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any)
	if op == nil {
		t.Fatalf("no %s %s in the document", method, path)
	}
	got := map[string][]string{}
	for status, r := range op["responses"].(map[string]any) {
		content, _ := r.(map[string]any)["content"].(map[string]any)
		media, _ := content[web.ProblemContentType].(map[string]any)
		if media == nil {
			got[status] = []string{"(not a problem)"}
			continue
		}
		schema := media["schema"].(map[string]any)
		if schema["$ref"] == "#/components/schemas/Problem" {
			got[status] = nil
			continue
		}
		all := schema["allOf"].([]any)
		if all[0].(map[string]any)["$ref"] != "#/components/schemas/Problem" {
			t.Errorf("%s %s %s: %v", method, path, status, schema)
		}
		restriction := all[1].(map[string]any)
		if !reflect.DeepEqual(restriction["required"], []any{"errorCode"}) {
			t.Errorf("%s %s %s: errorCode must be required: %v", method, path, status, restriction)
		}
		for _, c := range restriction["properties"].(map[string]any)["errorCode"].(map[string]any)["enum"].([]any) {
			got[status] = append(got[status], c.(string))
		}
	}
	return got
}

func TestErrorCodesAreInTheDocument(t *testing.T) {
	doc := document(t, orders{})

	for _, tc := range []struct {
		path, method string
		want         map[string][]string
	}{
		{"/v1/orders/{id}", "get", map[string][]string{
			"204":     {"(not a problem)"},
			"404":     {"order_not_found"},
			"422":     {"invalid_argument"},
			"500":     {"internal_error"},
			"default": nil,
		}},
		{"/v1/orders/{id}/pay", "post", map[string][]string{
			"204":     {"(not a problem)"},
			"403":     {"forbidden"},
			"404":     {"order_not_found"},
			"409":     {"order_already_paid", "order_cancelled"},
			"422":     {"invalid_argument"},
			"500":     {"internal_error"},
			"default": nil,
		}},
		{"/v1/orders", "get", map[string][]string{
			"204":     {"(not a problem)"},
			"500":     {"internal_error"},
			"default": nil,
		}},
	} {
		if got := responses(t, doc, tc.path, tc.method); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %s: responses %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestErrorCodesRefuseWhatIsNotAnErrorCode(t *testing.T) {
	for _, tc := range []struct {
		status int
		codes  []string
		want   string
	}{
		{http.StatusOK, nil, "not an error status"},
		{http.StatusNotFound, []string{"formType_not_found"}, "lower snake_case"},
		{http.StatusNotFound, []string{"not-found"}, "lower snake_case"},
		{http.StatusNotFound, []string{""}, "lower snake_case"},
		{http.StatusUnprocessableEntity, []string{"no_changes"}, "another status"},
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), tc.want) {
					t.Errorf("ErrorCodes(%d, %q): panic %v, want one saying %q", tc.status, tc.codes, r, tc.want)
				}
			}()
			web.ErrorCodes(tc.status, tc.codes...)
		}()
	}
	// 422 with the code of invalid input is what the framework declares
	// anyway, and allowed.
	web.ErrorCodes(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	web.ErrorCodes(http.StatusUnprocessableEntity)
}
