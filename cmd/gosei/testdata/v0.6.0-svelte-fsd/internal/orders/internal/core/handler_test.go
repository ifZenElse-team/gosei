package core_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/auth/session/sessiontest"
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
//
// The requests come from a user of the accounts, created for the test
// (sessiontest.User), so that a table of the module may refer to
// gosei_auth_users (id); webtest.Auth lets the test act as them without
// signing in.
func client(t *testing.T) *webtest.Client {
	t.Helper()
	db := datatest.DB(t, migrations.Files())
	c := webtest.New(t, []gosei.Module{webtest.Auth(), db, session.New(db, session.Config{}), orders.New(db)})
	return c.As(sessiontest.User(t, c.App).ID)
}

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
		c.Patch(path, body).RequireProblem(http.StatusConflict, core.CodeNoChanges)
	}
	c.Get(path).RequireStatus(http.StatusOK).JSON(&got)
	if !same(got, updated) {
		t.Fatalf("a refused update changed %+v into %+v", updated, got)
	}

	// Invalid input: an empty name, an unknown member.
	for _, body := range []map[string]any{{"name": ""}, {"title": "x"}} {
		p := c.Patch(path, body).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		if len(p.Errors) == 0 {
			t.Fatalf("%v: %+v", body, p)
		}
	}
	// A name of spaces only breaks a rule of the service, reported like a
	// failed tag, with the code of the rule.
	p := c.Patch(path, map[string]any{"name": "   "}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.name" || p.Errors[0].Code != core.RuleBlank {
		t.Fatalf("a blank name: %+v", p)
	}

	c.Patch("/v1/orders/"+uuid.NewString(), map[string]any{"name": "x"}).RequireProblem(http.StatusNotFound, core.CodeNotFound)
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
		res.RequireProblem(http.StatusNotFound, core.CodeNotFound)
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

	c.Get("/v1/orders/"+uuid.NewString()).RequireProblem(http.StatusNotFound, core.CodeNotFound)

	// Invalid input is reported at its location.
	for path, location := range map[string]string{
		"/v1/orders/42":         "path.id",
		"/v1/orders?pagesize=5": "query.pagesize",
	} {
		p := c.Get(path).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		if len(p.Errors) != 1 || p.Errors[0].Location != location {
			t.Fatalf("%s: %+v, want an error at %s", path, p.Errors, location)
		}
	}
	c.Post("/v1/orders", map[string]any{"name": ""}).RequireStatus(http.StatusUnprocessableEntity)

	// A rule of the service: a name of spaces only is refused at its
	// location with the code of the rule, and a name is stored without the
	// spaces around it.
	p := c.Post("/v1/orders", map[string]any{"name": " \t "}).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
	if len(p.Errors) != 1 || p.Errors[0].Location != "body.name" || p.Errors[0].Code != core.RuleBlank {
		t.Fatalf("a blank name: %+v", p)
	}
	var created core.OrderResponse
	c.Post("/v1/orders", map[string]any{"name": "  spaced  "}).RequireStatus(http.StatusCreated).JSON(&created)
	if created.Name != "spaced" {
		t.Fatalf("name = %q, want it without the spaces around it", created.Name)
	}
}
