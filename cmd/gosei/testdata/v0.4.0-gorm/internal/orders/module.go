// Package orders is the orders module.
//
// Files:
//
//	module.go      the module: its name, its routes, its dependencies
//	dto.go         the API contract: request and response types
//	handler.go     the HTTP handlers and error mapping
//	service.go     the logic, and the Repository interface it needs
//	repository.go  the storage behind that interface
//	migrations/    the SQL migrations of the tables the module owns
package orders

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei/data/gormdb"
	"github.com/ifzenelse-team/gosei/web"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Module is the orders module. Give it its dependencies through New.
type Module struct {
	service *Service
}

// New creates the module.
func New(orm *gormdb.DB) *Module {
	return &Module{service: NewService(&repository{orm: orm})}
}

// Name implements gosei.Module.
func (m *Module) Name() string { return "orders" }

// Routes implements web.RouteProvider.
func (m *Module) Routes(r *web.Router) {
	api := r.Group("/v1/orders")

	// The operation IDs name the operations in the OpenAPI document, and so
	// in every client generated from it; the summaries title them in the
	// API documentation, under the tag of the module.
	huma.Get(api, "", m.list, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-list", "List"
	})
	huma.Get(api, "/{id}", m.get, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-get", "Get one by ID"
	})
	huma.Post(api, "", m.create, func(op *huma.Operation) {
		op.OperationID, op.Summary = "orders-create", "Create"
		op.DefaultStatus = http.StatusCreated
	})
}

// Migrations implements data.Migrator: the module ships the migrations of
// its own tables, and they are applied when the application starts.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}
