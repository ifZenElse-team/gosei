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

// node is a tagged union, as a rule language has: of its members one is
// set. Any keeps "absent" (nil) and "empty" ([]) apart with omitzero;
// Some, with omitempty, does not.
type node struct {
	Any    []*node `json:"any,omitzero" maxItems:"5"`
	Some   []*node `json:"some,omitempty"`
	Not    *node   `json:"not,omitempty"`
	Status string  `json:"status,omitempty"`
}

type nodes struct{}

func (nodes) Name() string { return "nodes" }

type nodeIO struct {
	Body node
}

// Routes answers the node it is sent, as it decoded it.
func (nodes) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/nodes"), "", func(_ context.Context, in *nodeIO) (*nodeIO, error) {
		return in, nil
	})
}

// A nil slice tagged omitzero is absent from a response and an empty one is
// []: a member that is absent in a request is answered absent, one sent as
// [] is answered []. With omitempty both are absent. Either way the member
// is optional in the document and an array, never null.
func TestOmitzeroKeepsAbsentAndEmptyListsApart(t *testing.T) {
	c := webtest.New(t, []gosei.Module{nodes{}})
	for _, tc := range []struct {
		name string
		sent map[string]any
		want map[string]any
	}{
		{"absent", map[string]any{"status": "a"}, map[string]any{"status": "a"}},
		{"empty", map[string]any{"any": []any{}}, map[string]any{"any": []any{}}},
		{"empty with omitempty", map[string]any{"some": []any{}}, map[string]any{}},
		{"nested", map[string]any{"not": map[string]any{"any": []any{map[string]any{"status": "b"}}}},
			map[string]any{"not": map[string]any{"any": []any{map[string]any{"status": "b"}}}}},
	} {
		var got map[string]any
		c.Post("/v1/nodes", tc.sent).RequireStatus(http.StatusOK).JSON(&got)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: sent %v, answered %v, want %v", tc.name, tc.sent, got, tc.want)
		}
	}

	schema := document(t, nodes{})["components"].(map[string]any)["schemas"].(map[string]any)["Web_testNode"].(map[string]any)
	if required, ok := schema["required"]; ok {
		t.Errorf("an omitted member is required: %v", required)
	}
	member := schema["properties"].(map[string]any)["any"].(map[string]any)
	if member["type"] != "array" {
		t.Errorf("any: %v, want an array, never null", member)
	}
}
