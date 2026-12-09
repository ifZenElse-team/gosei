package web_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

type submissionContext struct {
	Page string `json:"page"`
}

type submitInput struct {
	Body struct {
		Context *submissionContext `json:"context,omitempty" doc:"Where the form was sent from; null is the same as absent"`
	}
}

type submitOutput struct {
	Body struct {
		HasContext bool `json:"hasContext"`
	}
}

// submissions takes an optional object.
type submissions struct{}

func (submissions) Name() string { return "submissions" }

func (submissions) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/submissions"), "", func(_ context.Context, in *submitInput) (*submitOutput, error) {
		out := &submitOutput{}
		out.Body.HasContext = in.Body.Context != nil
		return out, nil
	})
}

// A pointer to a struct takes null as absent, without nullable:"true"
// (docs/http.md, Operations).
func TestAnOptionalObjectTakesNull(t *testing.T) {
	c := webtest.New(t, []gosei.Module{submissions{}})
	for body, want := range map[string]bool{
		`{}`:                           false,
		`{"context":null}`:             false,
		`{"context":{"page":"/home"}}`: true,
	} {
		var out submitOutput
		c.With("Content-Type", "application/json").Post("/v1/submissions", body).RequireStatus(http.StatusOK).JSON(&out.Body)
		if out.Body.HasContext != want {
			t.Errorf("%s: hasContext %v", body, out.Body.HasContext)
		}
	}
}
