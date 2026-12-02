package orders

import (
	"context"
	"errors"

	"github.com/ifzenelse-team/gosei/web"
)

// The handlers translate between the API types (dto.go) and the service.
// They hold no logic of their own.

func (m *Module) list(ctx context.Context, in *listInput) (*listOutput, error) {
	items, total, err := m.service.List(ctx, in.Limit(), in.Offset())
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]OrderResponse, len(items))
	for i, item := range items {
		out[i] = toResponse(item)
	}
	return &listOutput{Body: web.NewPage(out, total, in.PageQuery)}, nil
}

func (m *Module) get(ctx context.Context, in *getInput) (*itemOutput, error) {
	item, err := m.service.Get(ctx, in.ID)
	if err != nil {
		return nil, mapErr(err)
	}
	return &itemOutput{Body: toResponse(item)}, nil
}

func (m *Module) create(ctx context.Context, in *createInput) (*itemOutput, error) {
	item, err := m.service.Create(ctx, in.Body.Name)
	if err != nil {
		return nil, mapErr(err)
	}
	return &itemOutput{Body: toResponse(item)}, nil
}

// mapErr turns the errors of the service into API errors. Anything not
// listed here is reported as an internal error and its text stays in the
// logs.
func mapErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return web.NotFound("order_not_found", "no such order")
	default:
		return err
	}
}
