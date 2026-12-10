package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// office has pages for everybody, for the signed-in, for admins, and an
// operation for admins.
type office struct{}

func (office) Name() string { return "office" }

func (office) Routes(r *web.Router) {
	ok := func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) }
	f := r.Fiber()
	f.Get("/", web.Public(), ok)
	f.Get("/issues", ok) // the default: signed in
	f.Get("/issues/new", web.Role("admin"), ok)
	f.Get("/issues/:id", web.SignedIn(), ok)
	f.Post("/issues/:id/restore", web.Role("admin"), ok)
	admin := f.Group("/people", web.Role("admin"))
	admin.Get("", ok)
	admin.Get("/:id", ok)
	huma.Delete(r.Group("/v1/issues"), "/{id}", func(context.Context, *struct {
		ID string `path:"id"`
	}) (*struct{}, error) {
		return nil, nil
	}, web.Role("admin"))

	// What a page may show: one line per route asked, "y" or "n".
	f.Get("/allowed", web.Public(), func(c fiber.Ctx) error {
		var out strings.Builder
		for _, route := range strings.Split(c.Query("routes"), ",") {
			method, path, _ := strings.Cut(route, " ")
			if web.Allowed(c, method, path) {
				out.WriteString("y")
			} else {
				out.WriteString("n")
			}
		}
		return c.SendString(out.String())
	})
}

func TestAllowedFollowsTheDeclaredAccess(t *testing.T) {
	c := webtest.New(t, []gosei.Module{webtest.Auth(), office{}})
	routes := strings.Join([]string{
		"GET /", "GET /issues", "GET /issues?status=open", "GET /issues/new", "GET /issues/42", "HEAD /ISSUES/42/",
		"POST /issues/42/restore", "GET /issues/42/restore", "GET /people", "GET /people/7",
		"DELETE /v1/issues/9", "GET /nowhere",
	}, ",")
	ask := func(c *webtest.Client) string {
		return string(c.Get("/allowed?routes=" + strings.ReplaceAll(routes, " ", "%20")).RequireStatus(http.StatusOK).Body)
	}

	for who, want := range map[string]string{
		"anonymous": "ynnnnnnnnnnn",
		"member":    "yyynyynnnnnn",
		"admin":     "yyyyyyynyyyn",
	} {
		client := c
		switch who {
		case "member":
			client = c.As("ann")
		case "admin":
			client = c.As("bob", "admin")
		}
		if got := ask(client); got != want {
			t.Errorf("%s: got %s, want %s for %s", who, got, want, routes)
		}
	}
}
