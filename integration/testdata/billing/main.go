// Command billing is a service another one calls with its key: the test
// TestTwoServicesAsBinaries builds and runs it.
package main

import (
	"context"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App      gosei.Config
	Web      web.Config
	Services servicekey.Config
}

type quotes struct{}

func (quotes) Name() string { return "quotes" }

type quoteOutput struct {
	Body struct {
		Total  int64  `json:"total"`
		Caller string `json:"caller"`
	}
}

func (quotes) Routes(r *web.Router) {
	huma.Get(r.Group("/v1"), "/quote", func(ctx context.Context, _ *struct{}) (*quoteOutput, error) {
		out := &quoteOutput{}
		out.Body.Total = 4990
		if id, ok := auth.From(ctx); ok {
			out.Body.Caller = id.Name
		}
		return out, nil
	}, func(op *huma.Operation) { op.OperationID = "quote" }, web.Role("service:orders"))
}

func main() {
	var cfg Config
	err := config.Load(&cfg)
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
	app.Use(servicekey.New(cfg.Services), quotes{}, web.New(cfg.Web))
	app.Main()
}
