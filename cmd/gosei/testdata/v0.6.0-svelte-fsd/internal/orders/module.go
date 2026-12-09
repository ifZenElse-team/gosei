// Package orders is the orders module.
//
// This package is what main.go assembles and what other modules may use:
// the module value and its contract. Everything else is in internal/core,
// which the Go compiler closes to every other module of the project.
//
//	module.go          the module: its name, its routes, what it is made of
//	api.go             its contract: what other modules may use
//	internal/core/     the closed part:
//	  dto.go           the API types: request and response bodies
//	  handler.go       the HTTP handlers and the error mapping
//	  service.go       the logic, and the Repository interface it needs
//	  repository.go    the storage behind that interface
package orders

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"

	"shop/internal/orders/internal/core"
)

// Module is the orders module. Give it its dependencies through New.
type Module struct {
	handler *core.Handler
}

// New creates the module.
func New(db *data.DB) *Module {
	service := core.NewService(core.NewRepository(db))
	return &Module{handler: core.NewHandler(service)}
}

// Name implements gosei.Module.
func (m *Module) Name() string { return "orders" }

// Routes implements web.RouteProvider.
func (m *Module) Routes(r *web.Router) {
	api := r.Group("/v1/orders")

	// The operation IDs name the operations in the OpenAPI document, and so
	// in every client generated from it; the summaries title them in the
	// API documentation, under the tag of the module. web.ErrorCodes
	// declares the codes an operation answers with besides those of the
	// framework (invalid input, internal error); web.FieldCodes the codes
	// of the rules its invalid input may break (errors[].code).
	//
	// Access: every operation and page here is for signed-in users
	// (web.SignedIn). Make one public with web.Public(), or limit it to a
	// role of internal/access with web.Role(access.Admin). One that
	// declares nothing is for signed-in users too, but declare it: the
	// reader sees it here.
	huma.Get(api, "", m.handler.List, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-list", "List"
	}, web.SignedIn())
	huma.Get(api, "/{id}", m.handler.Get, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-get", "Get one by ID"
	}, web.SignedIn(), web.ErrorCodes(http.StatusNotFound, core.CodeNotFound))
	huma.Post(api, "", m.handler.Create, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-create", "Create"
		op.DefaultStatus = http.StatusCreated
	}, web.SignedIn(), web.FieldCodes(http.StatusUnprocessableEntity, core.RuleBlank))
	huma.Patch(api, "/{id}", m.handler.Update, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-update", "Update"
	},
		web.SignedIn(),
		web.FieldCodes(http.StatusUnprocessableEntity, core.RuleBlank),
		web.ErrorCodes(http.StatusNotFound, core.CodeNotFound),
		web.ErrorCodes(http.StatusConflict, core.CodeNoChanges),
	)
	huma.Delete(api, "/{id}", m.handler.Delete, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-delete", "Delete"
		op.DefaultStatus = http.StatusNoContent
	}, web.SignedIn(), web.ErrorCodes(http.StatusNotFound, core.CodeNotFound))
}
