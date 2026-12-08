package web_test

import (
	"net/http"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/internal/testmods/alpha"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// A query parameter the operation does not declare is invalid input, like
// an unknown member of a body: a typo must not silently give the first page.
func TestUnknownQueryParametersAreRefused(t *testing.T) {
	c := webtest.New(t, []gosei.Module{alpha.Module{}, &notes{}})

	c.Get("/v1/alpha/items?page=2&pageSize=5").RequireStatus(http.StatusOK)

	p := c.Get("/v1/alpha/items?pagesize=5&limit=0").RequireStatus(http.StatusUnprocessableEntity).Problem()
	if p.Code != web.CodeInvalidArgument || len(p.Errors) != 2 {
		t.Fatalf("problem: %+v", p)
	}
	locations := map[string]bool{}
	for _, d := range p.Errors {
		locations[d.Location] = true
	}
	if !locations["query.pagesize"] || !locations["query.limit"] {
		t.Errorf("locations: %v", locations)
	}

	// What is not an operation of a module takes any query: the probes,
	// the metrics and plain routes — and the documentation.
	for _, path := range []string{"/healthz?x=1", "/readyz?x=1", "/metrics?x=1", "/plain?x=1"} {
		c.Get(path).RequireStatus(http.StatusOK)
	}
	server := web.New(web.Config{Host: "127.0.0.1", Docs: true})
	app := goseitest.New()
	app.Use(&notes{}, server)
	goseitest.Run(t, app)
	for _, path := range []string{"/docs?x=1", "/openapi.json?x=1", "/schemas/Problem.json?x=1"} {
		res, err := http.Get("http://" + server.Addr() + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", path, res.StatusCode)
		}
	}
}
