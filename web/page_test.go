package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/alpha"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// empties answers with pages that hold nothing, built in every way.
type empties struct{}

func (empties) Name() string { return "empties" }

type pageOutput struct {
	Body web.Page[alpha.Item]
}

func (empties) Routes(r *web.Router) {
	api := r.Group("/v1/empties")
	huma.Get(api, "/new", func(context.Context, *struct{}) (*pageOutput, error) {
		return &pageOutput{Body: web.NewPage[alpha.Item](nil, 0, web.PageQuery{})}, nil
	})
	huma.Get(api, "/literal", func(context.Context, *struct{}) (*pageOutput, error) {
		return &pageOutput{Body: web.Page[alpha.Item]{Page: 1, PageSize: 20}}, nil
	})
}

// items is never null: not in the schema, and not in a response, however
// the page was built.
func TestPageItemsAreNeverNull(t *testing.T) {
	doc := document(t, alpha.Module{})
	schema := doc["components"].(map[string]any)["schemas"].(map[string]any)["PageAlphaItem"].(map[string]any)
	items := schema["properties"].(map[string]any)["items"].(map[string]any)
	if items["type"] != "array" {
		t.Errorf("the schema of items allows %v, want array alone", items["type"])
	}
	if !reflect.DeepEqual(schema["required"], []any{"items", "total", "page", "pageSize"}) {
		t.Errorf("required: %v", schema["required"])
	}

	c := webtest.New(t, []gosei.Module{empties{}})
	for _, path := range []string{"/v1/empties/new", "/v1/empties/literal"} {
		var body map[string]any
		c.Get(path).RequireStatus(http.StatusOK).JSON(&body)
		if got, ok := body["items"].([]any); !ok || len(got) != 0 {
			t.Errorf("%s: items = %#v, want []", path, body["items"])
		}
	}

	data, err := json.Marshal(web.Page[int]{})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"items":[],"total":0,"page":0,"pageSize":0}` {
		t.Errorf("the zero page: %s", data)
	}
}
