package web_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// slugs records the path parameters its operations receive.
type slugs struct {
	mu   sync.Mutex
	seen []string
}

func (*slugs) Name() string { return "slugs" }

func (s *slugs) record(route, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, route+" "+value)
}

func (s *slugs) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seen) == 0 {
		return ""
	}
	return s.seen[len(s.seen)-1]
}

type slugInput struct {
	Slug string `path:"slug"`
}

func (s *slugs) Routes(r *web.Router) {
	api := r.Group("/v1/slugs")
	huma.Get(api, "/by-slug/{slug}", func(_ context.Context, in *slugInput) (*struct{}, error) {
		s.record("one", in.Slug)
		return nil, nil
	})
	huma.Get(api, "/by-slug/{slug}/notes", func(_ context.Context, in *slugInput) (*struct{}, error) {
		s.record("notes", in.Slug)
		return nil, nil
	})
	r.Fiber().Get("/plain/:slug", func(c fiber.Ctx) error {
		s.record("plain", c.Params("slug"))
		return c.SendStatus(http.StatusNoContent)
	})
}

// A path parameter reaches an operation decoded, the way a client meant it.
// Routes are matched before the parameter is decoded, so an encoded slash
// stays inside its segment and cannot reach another route.
func TestPathParametersAreDecoded(t *testing.T) {
	s := &slugs{}
	c := webtest.New(t, []gosei.Module{s})

	for _, tc := range []struct{ path, want string }{
		{"/v1/slugs/by-slug/plain", "one plain"},
		{"/v1/slugs/by-slug/a%20b", "one a b"},
		{"/v1/slugs/by-slug/caf%C3%A9", "one café"},
		{"/v1/slugs/by-slug/100%25", "one 100%"},
		{"/v1/slugs/by-slug/a%2Fb", "one a/b"},
		{"/v1/slugs/by-slug/x%2Fnotes", "one x/notes"},
		{"/v1/slugs/by-slug/a%2Fb/notes", "notes a/b"},
		{"/v1/slugs/by-slug/..%2F..%2Fadmin", "one ../../admin"},
		// Paths match case-insensitively and with a trailing slash (Fiber's
		// defaults); the value keeps its case.
		{"/V1/Slugs/By-Slug/MiXed/", "one MiXed"},
	} {
		c.Get(tc.path).RequireStatus(http.StatusNoContent)
		if got := s.last(); got != tc.want {
			t.Errorf("GET %s: the handler got %q, want %q", tc.path, got, tc.want)
		}
	}

	// A broken escape is the client's mistake, answered before the handler.
	// Go's client refuses to send one, so the request line is written as is.
	before := s.last()
	req, err := http.NewRequest(http.MethodGet, c.URL("/"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Opaque = "/v1/slugs/by-slug/a%zzb"
	req.Close = true // no idle connection to hold up the shutdown
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest || s.last() != before {
		t.Errorf("a malformed escape: status %d, handler saw %q", res.StatusCode, s.last())
	}

	// Plain Fiber routes are Fiber's: c.Params is the raw segment.
	c.Get("/plain/a%20b").RequireStatus(http.StatusNoContent)
	if got := s.last(); got != "plain a%20b" {
		t.Errorf("plain route: %q", got)
	}
}
