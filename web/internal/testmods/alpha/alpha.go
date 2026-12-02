// Package alpha is a test module. Together with its sibling it declares types
// with the same names, as modules of a real application do.
package alpha

import (
	"context"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei/web"
)

type Item struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type listInput struct {
	web.PageQuery
}

type listOutput struct {
	Body web.Page[Item]
}

type Module struct{}

func (Module) Name() string { return "alpha" }

func (Module) Routes(r *web.Router) {
	huma.Get(r.Group("/v1/alpha"), "/items", func(_ context.Context, in *listInput) (*listOutput, error) {
		return &listOutput{Body: web.NewPage([]Item{{ID: in.Offset(), Name: "alpha"}}, 41, in.PageQuery)}, nil
	})
}
