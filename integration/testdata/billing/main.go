// Command billing is a service another one calls with its key: the test
// TestTwoServicesAsBinaries builds and runs it.
package main

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App      gosei.Config
	Web      web.Config
	Services servicekey.Config
	Orders   httpclient.Config // empty: no discounts
}

// quotes asks orders for the discount of a quote, when it is configured.
type quotes struct{ orders *httpclient.Client }

func (quotes) Name() string { return "quotes" }

type quoteOutput struct {
	Body struct {
		Total  int64  `json:"total"`
		Caller string `json:"caller"`
	}
}

func (m quotes) Routes(r *web.Router) {
	huma.Get(r.Group("/v1"), "/quote", func(ctx context.Context, _ *struct{}) (*quoteOutput, error) {
		out := &quoteOutput{}
		out.Body.Total = 4990
		if id, ok := auth.From(ctx); ok {
			out.Body.Caller = id.Name
		}
		if m.orders != nil {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/discount", nil)
			if err != nil {
				return nil, err
			}
			var discount struct {
				Percent int64 `json:"percent"`
			}
			if err := m.orders.DoJSON(req, &discount); err != nil {
				return nil, err
			}
			out.Body.Total -= out.Body.Total * discount.Percent / 100
		}
		return out, nil
	}, func(op *huma.Operation) { op.OperationID = "quote" }, web.Role("service:orders"))
}

func main() {
	var cfg Config
	err := config.Load(&cfg)
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
	var module quotes
	if cfg.Orders.BaseURL != "" {
		module.orders = httpclient.New("orders", cfg.Orders)
		app.Use(module.orders)
	}
	app.Use(servicekey.New(cfg.Services), module, web.New(cfg.Web))
	app.Main()
}
