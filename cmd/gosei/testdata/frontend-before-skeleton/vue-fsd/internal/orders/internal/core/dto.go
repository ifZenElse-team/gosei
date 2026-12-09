package core

import (
	"time"

	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei/web"
)

// This file is the HTTP API of the module: what a request may contain and
// what a response looks like. The OpenAPI document is generated from these
// types, and requests are validated against their tags.
//
// API types are separate from the domain model (service.go) on purpose: the
// API is a contract with clients and changes on its own schedule. It is not
// the contract with other modules of the application: that one is api.go of
// the module, next to module.go.

// OrderResponse is how a order looks in the API.
type OrderResponse struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func toResponse(item *Order) OrderResponse {
	return OrderResponse{ID: item.ID, Name: item.Name, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt}
}

// CreateOrderRequest is the body of the request that creates a order.
type CreateOrderRequest struct {
	Name string `json:"name" minLength:"1" maxLength:"200" doc:"Name of the order"`
}

// UpdateOrderRequest is the body of the request that updates a order:
// a member that is absent (or null) is left as it is. At least one must be
// given; an update without any is refused with 409 and the code
// CodeNoChanges.
type UpdateOrderRequest struct {
	Name *string `json:"name,omitempty" minLength:"1" maxLength:"200" doc:"New name of the order"`
}

// changes are the changes the request asks for.
func (r UpdateOrderRequest) changes() Changes {
	return Changes{Name: r.Name}
}

// Inputs and outputs of the operations. An input binds the parts of a
// request by tag (path, query, header) and its JSON body as Body; an output
// carries the response body.

// ListInput is the input of the list operation: a page.
type ListInput struct {
	web.PageQuery
}

// ListOutput is a page of orders, newest first.
type ListOutput struct {
	Body web.Page[OrderResponse]
}

// GetInput is the input of the operation that gets one order.
type GetInput struct {
	ID uuid.UUID `path:"id"`
}

// CreateInput is the input of the operation that creates a order.
type CreateInput struct {
	Body CreateOrderRequest
}

// UpdateInput is the input of the operation that updates a order.
type UpdateInput struct {
	ID   uuid.UUID `path:"id"`
	Body UpdateOrderRequest
}

// DeleteInput is the input of the operation that deletes a order.
type DeleteInput struct {
	ID uuid.UUID `path:"id"`
}

// ItemOutput is one order.
type ItemOutput struct {
	Body OrderResponse
}
