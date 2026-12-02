package orders

import (
	"time"

	"github.com/ifzenelse-team/gosei/web"
)

// This file is the API contract of the module: what a request may contain
// and what a response looks like. The OpenAPI document is generated from
// these types, and requests are validated against their tags.
//
// API types are separate from the domain model (service.go) on purpose: the
// API is a contract with clients and changes on its own schedule.

// OrderResponse is how a order looks in the API.
type OrderResponse struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

func toResponse(item *Order) OrderResponse {
	return OrderResponse{ID: item.ID, Name: item.Name, CreatedAt: item.CreatedAt}
}

// CreateOrderRequest is the body of the request that creates a order.
type CreateOrderRequest struct {
	Name string `json:"name" minLength:"1" maxLength:"200" doc:"Name of the order"`
}

// Inputs and outputs of the operations. An input binds the parts of a
// request by tag (path, query, header) and its JSON body as Body; an output
// carries the response body.

type listInput struct {
	web.PageQuery
}

type listOutput struct {
	Body web.Page[OrderResponse]
}

type getInput struct {
	ID int64 `path:"id" minimum:"1"`
}

type createInput struct {
	Body CreateOrderRequest
}

type itemOutput struct {
	Body OrderResponse
}
