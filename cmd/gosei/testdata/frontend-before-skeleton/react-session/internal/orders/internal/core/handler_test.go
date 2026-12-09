package core_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"

	"shop/internal/orders"
	"shop/internal/orders/internal/core"
	"shop/migrations"
)

// client runs the module in a real application — assembled by its New, as
// main.go does — and returns an HTTP client for it. Every test gets its own empty database with the migrations
// of the project applied; without GOSEI_TEST_DATABASE_URL the test is skipped.
func client(t *testing.T) *webtest.Client {
	t.Helper()
	db := datatest.DB(t, migrations.Files())
	return webtest.New(t, []gosei.Module{webtest.Auth(), db, orders.New(db)}).As(testUser)
}

// testUser is who the requests of the tests come from: webtest.Auth lets a
// test act as a user without signing in.
const testUser = "0b0e5d2e-0000-4000-8000-000000000001"

func TestSignedInOnly(t *testing.T) {
	c := client(t).Anonymous()
	c.Get("/v1/orders").RequireUnauthenticated()
	c.Post("/v1/orders", core.CreateOrderRequest{Name: "x"}).RequireUnauthenticated()
}

// same reports whether two responses describe the same order in the same
// state.
func same(a, b core.OrderResponse) bool {
	return a.ID == b.ID && a.Name == b.Name && a.CreatedAt.Equal(b.CreatedAt) && a.UpdatedAt.Equal(b.UpdatedAt)
}

func TestCreateGetAndList(t *testing.T) {
	c := client(t)

	var created core.OrderResponse
	c.Post("/v1/orders", core.CreateOrderRequest{Name: "first"}).
		RequireStatus(http.StatusCreated).
		JSON(&created)
	if created.ID == uuid.Nil || created.Name != "first" || created.CreatedAt.IsZero() || !created.UpdatedAt.Equal(created.CreatedAt) {
		t.Fatalf("created: %+v", created)
	}

	var got core.OrderResponse
	c.Get("/v1/orders/" + created.ID.String()).RequireStatus(http.StatusOK).JSON(&got)
	if !same(got, created) {
		t.Fatalf("got %+v, want %+v", got, created)
	}

	c.Post("/v1/orders", map[string]any{"name": "second"}).RequireStatus(http.StatusCreated)
	c.Post("/v1/orders", map[string]any{"name": "third"}).RequireStatus(http.StatusCreated)

	// Newest first, page by page, each item once.
	var names []string
	for page := 1; page <= 3; page++ {
		var p web.Page[core.OrderResponse]
		c.Get(fmt.Sprintf("/v1/orders?pageSize=1&page=%d", page)).RequireStatus(http.StatusOK).JSON(&p)
		if p.Total != 3 || len(p.Items) != 1 {
			t.Fatalf("page %d: %+v", page, p)
		}
		names = append(names, p.Items[0].Name)
	}
	if strings.Join(names, " ") != "third second first" {
		t.Fatalf("the list must be newest first: %v", names)
	}
}

func TestUpdate(t *testing.T) {
	c := client(t)

	var created core.OrderResponse
	c.Post("/v1/orders", map[string]any{"name": "before"}).RequireStatus(http.StatusCreated).JSON(&created)
	path := "/v1/orders/" + created.ID.String()

	var updated core.OrderResponse
	c.Patch(path, map[string]any{"name": "after"}).RequireStatus(http.StatusOK).JSON(&updated)
	if updated.ID != created.ID || updated.Name != "after" || !updated.CreatedAt.Equal(created.CreatedAt) || !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("updated: %+v, created: %+v", updated, created)
	}
	var got core.OrderResponse
	c.Get(path).RequireStatus(http.StatusOK).JSON(&got)
	if !same(got, updated) {
		t.Fatalf("got %+v, want %+v", got, updated)
	}

	// An update that gives nothing to change is refused, and changes
	// nothing. A member that is null is absent.
	for _, body := range []map[string]any{{}, {"name": nil}} {
		p := c.Patch(path, body).RequireStatus(http.StatusConflict).Problem()
		if p.Code != core.CodeNoChanges {
			t.Fatalf("%v: errorCode = %q", body, p.Code)
		}
	}
	c.Get(path).RequireStatus(http.StatusOK).JSON(&got)
	if !same(got, updated) {
		t.Fatalf("a refused update changed %+v into %+v", updated, got)
	}

	// Invalid input: an empty name, an unknown member.
	for _, body := range []map[string]any{{"name": ""}, {"title": "x"}} {
		p := c.Patch(path, body).RequireStatus(http.StatusUnprocessableEntity).Problem()
		if p.Code != web.CodeInvalidArgument || len(p.Errors) == 0 {
			t.Fatalf("%v: %+v", body, p)
		}
	}

	p := c.Patch("/v1/orders/"+uuid.NewString(), map[string]any{"name": "x"}).RequireStatus(http.StatusNotFound).Problem()
	if p.Code != core.CodeNotFound {
		t.Fatalf("errorCode = %q", p.Code)
	}
}

func TestDeleteIsSoft(t *testing.T) {
	c := client(t)

	var kept, deleted core.OrderResponse
	c.Post("/v1/orders", map[string]any{"name": "kept"}).RequireStatus(http.StatusCreated).JSON(&kept)
	c.Post("/v1/orders", map[string]any{"name": "deleted"}).RequireStatus(http.StatusCreated).JSON(&deleted)
	path := "/v1/orders/" + deleted.ID.String()

	if res := c.Delete(path).RequireStatus(http.StatusNoContent); len(res.Body) != 0 {
		t.Fatalf("a delete answers without a body: %s", res.Body)
	}

	// A deleted item is not found, not listed, not counted, and cannot be
	// changed or deleted again.
	for _, res := range []*webtest.Response{
		c.Get(path), c.Patch(path, map[string]any{"name": "x"}), c.Delete(path),
	} {
		if p := res.RequireStatus(http.StatusNotFound).Problem(); p.Code != core.CodeNotFound {
			t.Fatalf("errorCode = %q", p.Code)
		}
	}
	var page web.Page[core.OrderResponse]
	c.Get("/v1/orders").RequireStatus(http.StatusOK).JSON(&page)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != kept.ID {
		t.Fatalf("the list must hold the live item only: %+v", page)
	}

	// The same name can be created again: a new item, with a new ID.
	var again core.OrderResponse
	c.Post("/v1/orders", map[string]any{"name": "deleted"}).RequireStatus(http.StatusCreated).JSON(&again)
	if again.ID == deleted.ID {
		t.Fatalf("created again with the ID of the deleted one: %+v", again)
	}
	c.Get("/v1/orders").RequireStatus(http.StatusOK).JSON(&page)
	if page.Total != 2 {
		t.Fatalf("total = %d, want 2", page.Total)
	}
}

func TestErrors(t *testing.T) {
	c := client(t)

	p := c.Get("/v1/orders/" + uuid.NewString()).RequireStatus(http.StatusNotFound).Problem()
	if p.Code != core.CodeNotFound {
		t.Fatalf("errorCode = %q", p.Code)
	}

	// Invalid input is reported at its location.
	for path, location := range map[string]string{
		"/v1/orders/42":         "path.id",
		"/v1/orders?pagesize=5": "query.pagesize",
	} {
		p := c.Get(path).RequireStatus(http.StatusUnprocessableEntity).Problem()
		if len(p.Errors) != 1 || p.Errors[0].Location != location {
			t.Fatalf("%s: %+v, want an error at %s", path, p.Errors, location)
		}
	}
	c.Post("/v1/orders", map[string]any{"name": ""}).RequireStatus(http.StatusUnprocessableEntity)
}
