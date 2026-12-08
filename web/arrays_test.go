package web_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// lists has lists in requests and responses.
type lists struct{}

func (lists) Name() string { return "lists" }

type ListsRequest struct {
	Tags   []string `json:"tags" minItems:"1"`
	Labels []string `json:"labels,omitempty" nullable:"true"`
	Others []string `json:"others,omitempty" minItems:"1"`
}

type ListsEntry struct {
	Values []int `json:"values"`
}

type ListsResponse struct {
	Tags     []string              `json:"tags"`
	Optional []string              `json:"optional,omitempty"`
	Nullable []string              `json:"nullable" nullable:"true"`
	Entries  []ListsEntry          `json:"entries"`
	Pointer  *ListsEntry           `json:"pointer"`
	ByName   map[string]ListsEntry `json:"byName"`
	hidden   []string
}

type listsInput struct {
	Body ListsRequest
}

type listsOutput struct {
	Body ListsResponse
}

type listsPageOutput struct {
	Body web.Page[ListsEntry]
}

// shared is returned by every request; filling its lists for the response
// must not change it.
var shared = ListsResponse{
	Entries: []ListsEntry{{}},
	Pointer: &ListsEntry{},
	ByName:  map[string]ListsEntry{"a": {}},
	hidden:  nil,
}

func (lists) Routes(r *web.Router) {
	api := r.Group("/v1/lists")
	huma.Post(api, "", func(_ context.Context, in *listsInput) (*listsOutput, error) {
		return &listsOutput{Body: ListsResponse{Tags: in.Body.Tags}}, nil
	})
	huma.Get(api, "/empty", func(context.Context, *struct{}) (*listsOutput, error) {
		return &listsOutput{Body: shared}, nil
	})
	huma.Get(api, "/page", func(context.Context, *struct{}) (*listsPageOutput, error) {
		return &listsPageOutput{Body: web.NewPage([]ListsEntry{{}}, 1, web.PageQuery{})}, nil
	})
}

// A list in the document is an array, not an array or null, unless its tag
// says nullable:"true".
func TestArraysAreNotNullableUnlessTheTagSays(t *testing.T) {
	schemas := document(t, lists{})["components"].(map[string]any)["schemas"].(map[string]any)
	request := schemas["Web_testListsRequest"].(map[string]any)["properties"].(map[string]any)
	response := schemas["Web_testListsResponse"].(map[string]any)["properties"].(map[string]any)
	for name, s := range map[string]any{
		"request tags":     request["tags"],
		"response tags":    response["tags"],
		"response entries": response["entries"],
	} {
		if typ := s.(map[string]any)["type"]; typ != "array" {
			t.Errorf("%s: type %v, want array", name, typ)
		}
	}
	for name, s := range map[string]any{"request labels": request["labels"], "response nullable": response["nullable"]} {
		if typ := s.(map[string]any)["type"]; !reflect.DeepEqual(typ, []any{"array", "null"}) {
			t.Errorf("%s: type %v, want [array null]", name, typ)
		}
	}
}

// null is not a list: it does not get past minItems. An optional member
// (omitempty) that is null is absent, as Huma takes any optional member.
func TestNullIsRefusedWhereAListIsExpected(t *testing.T) {
	c := webtest.New(t, []gosei.Module{lists{}})

	p := c.Post("/v1/lists", map[string]any{"tags": nil}).RequireStatus(http.StatusUnprocessableEntity).Problem()
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.tags" {
		t.Errorf("null tags: %+v", p.Errors)
	}
	c.Post("/v1/lists", map[string]any{"tags": []string{}}).RequireStatus(http.StatusUnprocessableEntity)
	c.Post("/v1/lists", map[string]any{"tags": []string{"a"}, "labels": nil}).RequireStatus(http.StatusOK)
	c.Post("/v1/lists", map[string]any{"tags": []string{"a"}, "others": nil}).RequireStatus(http.StatusOK)
	c.Post("/v1/lists", map[string]any{"tags": []string{"a"}, "others": []string{}}).RequireStatus(http.StatusUnprocessableEntity)
}

// A nil list in a response is sent as [] wherever the document says it is
// an array: in the body, inside items, behind pointers and in maps — and
// as null where the tag allows it, or not at all with omitempty.
func TestNilListsAreSentAsEmptyArrays(t *testing.T) {
	c := webtest.New(t, []gosei.Module{lists{}})

	var body map[string]any
	c.Get("/v1/lists/empty").RequireStatus(http.StatusOK).JSON(&body)
	want := map[string]any{
		"tags":     []any{},
		"nullable": nil,
		"entries":  []any{map[string]any{"values": []any{}}},
		"pointer":  map[string]any{"values": []any{}},
		"byName":   map[string]any{"a": map[string]any{"values": []any{}}},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body:\n%#v\nwant:\n%#v", body, want)
	}
	if shared.Tags != nil || shared.Entries[0].Values != nil || shared.Pointer.Values != nil || shared.ByName["a"].Values != nil {
		t.Errorf("the value the handler returned was changed: %+v", shared)
	}

	c.Get("/v1/lists/page").RequireStatus(http.StatusOK).JSON(&body)
	if items := body["items"].([]any); !reflect.DeepEqual(items, []any{map[string]any{"values": []any{}}}) {
		t.Errorf("items of a page: %#v", items)
	}
}
