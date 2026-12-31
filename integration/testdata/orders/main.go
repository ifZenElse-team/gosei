// Command orders is a service that calls billing with its key: the test
// TestTwoServicesAsBinaries builds and runs it.
package main

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/web"
)

type Config struct {
	App      gosei.Config
	Web      web.Config
	Services servicekey.Config
	Billing  httpclient.Config `required:"BASE_URL"`
}

type orders struct{ billing *httpclient.Client }

func (orders) Name() string { return "orders" }

type placeOutput struct {
	Body struct {
		Total  int64  `json:"total"`
		Caller string `json:"caller"`
	}
}

type discountOutput struct {
	Body struct {
		Percent int64 `json:"percent"`
	}
}

func (m orders) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/orders", func(ctx context.Context, _ *struct{}) (*placeOutput, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/quote", nil)
		if err != nil {
			return nil, err
		}
		out := &placeOutput{}
		if err := m.billing.DoJSON(req, &out.Body); err != nil {
			return nil, err
		}
		return out, nil
	}, func(op *huma.Operation) { op.OperationID, op.DefaultStatus = "place", http.StatusCreated }, web.Public())
	huma.Get(r.Group("/v1"), "/discount", func(context.Context, *struct{}) (*discountOutput, error) {
		out := &discountOutput{}
		out.Body.Percent = 10
		return out, nil
	}, func(op *huma.Operation) { op.OperationID = "discount" }, web.Role("service:billing"))
}

func main() {
	var cfg Config
	err := config.Load(&cfg)
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
	billing := httpclient.New("billing", cfg.Billing)
	if cfg.Services.Keys != nil { // nobody calls this service without a key
		app.Use(servicekey.New(cfg.Services))
	}
	app.Use(billing, orders{billing: billing}, web.New(cfg.Web))
	app.Main()
}
