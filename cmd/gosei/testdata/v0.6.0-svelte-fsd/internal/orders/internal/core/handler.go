package core

import (
	"context"
	"errors"

	"github.com/ifzenelse-team/gosei/web"
)

// Handler serves the module over HTTP.
// It translates between the API types (dto.go) and the service and holds no
// logic of its own. module.go registers its methods as routes.
type Handler struct {
	service *Service
}

// NewHandler creates the handler of the service.
func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

// List returns one page of orders, newest first.
func (h *Handler) List(ctx context.Context, in *ListInput) (*ListOutput, error) {
	items, total, err := h.service.List(ctx, in.Limit(), in.Offset())
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]OrderResponse, len(items))
	for i, item := range items {
		out[i] = toResponse(item)
	}
	return &ListOutput{Body: web.NewPage(out, total, in.PageQuery)}, nil
}

// Get returns one order.
func (h *Handler) Get(ctx context.Context, in *GetInput) (*ItemOutput, error) {
	item, err := h.service.Get(ctx, in.ID)
	if err != nil {
		return nil, mapErr(err)
	}
	return &ItemOutput{Body: toResponse(item)}, nil
}

// Create creates a order.
func (h *Handler) Create(ctx context.Context, in *CreateInput) (*ItemOutput, error) {
	item, err := h.service.Create(ctx, in.Body.Name)
	if err != nil {
		return nil, mapErr(err)
	}
	return &ItemOutput{Body: toResponse(item)}, nil
}

// Update changes a order: the members the request gives.
func (h *Handler) Update(ctx context.Context, in *UpdateInput) (*ItemOutput, error) {
	item, err := h.service.Update(ctx, in.ID, in.Body.changes())
	if err != nil {
		return nil, mapErr(err)
	}
	return &ItemOutput{Body: toResponse(item)}, nil
}

// Delete deletes a order. The answer has no body: 204 No Content.
func (h *Handler) Delete(ctx context.Context, in *DeleteInput) (*struct{}, error) {
	if err := h.service.Delete(ctx, in.ID); err != nil {
		return nil, mapErr(err)
	}
	return nil, nil
}

// The error codes of the module. Clients branch on them, and module.go
// declares them in the OpenAPI document (web.ErrorCodes): never rename one.
// Give every code mapErr answers with a constant here.
const (
	// CodeNotFound answers a request for a order that does not exist, or
	// no longer does.
	CodeNotFound = "order_not_found"
	// CodeNoChanges answers an update that gives nothing to change: a
	// valid request refused, so 409, not invalid input.
	CodeNoChanges = "no_changes"
)

// The codes of the rules of the module's input that the tags cannot
// express: errors[].code of a 422, declared in the OpenAPI document
// (web.FieldCodes). A client tells two rules about one member apart by
// them, never by the message: never rename one.
const (
	// RuleBlank answers a name of spaces only.
	RuleBlank = "blank"
)

// mapErr turns the errors of the service into API errors. Anything not
// listed here is reported as an internal error and its text stays in the
// logs.
func mapErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return web.NotFound(CodeNotFound, "no such order")
	case errors.Is(err, ErrNoChanges):
		return web.Conflict(CodeNoChanges, "the update changes nothing: give at least one member to change")
	case errors.Is(err, ErrBlankName):
		// Invalid input that the service finds: the same answer as a
		// failed tag, with the code of the rule.
		return web.Invalid(web.FieldError("body.name", "must not be blank", nil).WithCode(RuleBlank))
	default:
		return err
	}
}
