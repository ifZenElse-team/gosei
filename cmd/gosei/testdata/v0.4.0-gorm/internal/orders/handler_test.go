package orders_test

import (
	"net/http"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/gormdb"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"

	"shop/internal/orders"
)

// client runs the module in a real application and returns an HTTP client
// for it. Every test gets its own empty database with the migrations
// of the module applied; without GOSEI_TEST_DATABASE_URL the test is skipped.
func client(t *testing.T) *webtest.Client {
	t.Helper()
	db := data.New(datatest.Config(t))
	orm := gormdb.New(db)
	return webtest.New(t, []gosei.Module{db, orm, orders.New(orm)})
}

func TestCreateGetAndList(t *testing.T) {
	c := client(t)

	var created orders.OrderResponse
	c.Post("/v1/orders", orders.CreateOrderRequest{Name: "first"}).
		RequireStatus(http.StatusCreated).
		JSON(&created)
	if created.ID == 0 || created.Name != "first" || created.CreatedAt.IsZero() {
		t.Fatalf("created: %+v", created)
	}

	var got orders.OrderResponse
	c.Get("/v1/orders/1").RequireStatus(http.StatusOK).JSON(&got)
	if got.ID != created.ID || got.Name != created.Name || !got.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("got %+v, want %+v", got, created)
	}

	c.Post("/v1/orders", map[string]any{"name": "second"}).RequireStatus(http.StatusCreated)

	var page web.Page[orders.OrderResponse]
	c.Get("/v1/orders?pageSize=1&page=2").RequireStatus(http.StatusOK).JSON(&page)
	if page.Total != 2 || len(page.Items) != 1 || page.Items[0].Name != "second" {
		t.Fatalf("page: %+v", page)
	}
}

func TestErrors(t *testing.T) {
	c := client(t)

	p := c.Get("/v1/orders/42").RequireStatus(http.StatusNotFound).Problem()
	if p.Code != "order_not_found" {
		t.Fatalf("errorCode = %q", p.Code)
	}

	c.Post("/v1/orders", map[string]any{"name": ""}).RequireStatus(http.StatusUnprocessableEntity)
}
