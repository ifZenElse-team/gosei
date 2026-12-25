package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// cookies sets a cookie from the context alone, in an operation and in a
// plain route, and keeps the request for later.
type cookies struct{ kept chan *web.Request }

func (cookies) Name() string { return "cookies" }

func (m cookies) set(ctx context.Context) error {
	r, ok := web.RequestOf(ctx)
	if !ok {
		return web.NotFound("no_request", "the context has no request")
	}
	m.kept <- r
	return r.SetCookie(&http.Cookie{Name: "seen", Value: r.Cookie("given") + r.Header("X-Word") + r.RemoteAddr()})
}

func (m cookies) Routes(r *web.Router) {
	huma.Post(r.API(), "/v1/set", func(ctx context.Context, _ *struct{}) (*struct{}, error) { return nil, m.set(ctx) })
	huma.Post(r.API(), "/v1/refuse", func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		if err := m.set(ctx); err != nil {
			return nil, err
		}
		return nil, web.Conflict("refused", "no")
	})
	r.Fiber().Post("/set", func(c fiber.Ctx) error {
		if err := m.set(c.Context()); err != nil {
			return err
		}
		return c.SendString("ok")
	})
	r.Fiber().Post("/refuse", func(c fiber.Ctx) error {
		if err := m.set(c.Context()); err != nil {
			return err
		}
		return web.Conflict("refused", "no")
	})
	r.Fiber().Post("/page", func(c fiber.Ctx) error {
		if err := m.set(c.Context()); err != nil {
			return err
		}
		return c.Status(http.StatusUnprocessableEntity).SendString("the form again")
	})
}

func TestTheRequestOfAContext(t *testing.T) {
	m := cookies{kept: make(chan *web.Request, 1)}
	// The same with an authenticator and without one.
	for _, modules := range [][]gosei.Module{{m}, {webtest.Auth(), m}} {
		c := webtest.New(t, modules)
		if len(modules) > 1 {
			c = c.As("ann")
		}
		c = c.With("Cookie", "given=a").With("X-Word", "b")
		for path, want := range map[string]string{"/v1/set": "seen=ab127.0.0.1", "/set": "seen=ab127.0.0.1", "/v1/refuse": "", "/refuse": "", "/page": ""} {
			if got := c.Post(path, nil).Header.Get("Set-Cookie"); got != want {
				t.Errorf("%s set %q, want %q", path, got, want)
			}
			// Answered, the request knows and sets nothing.
			r := <-m.kept
			if err := r.SetCookie(&http.Cookie{Name: "late", Value: "x"}); err == nil || !strings.Contains(err.Error(), "answered") {
				t.Errorf("%s: a late cookie: %v", path, err)
			}
			if r.Header("X-Word") != "" || r.Cookie("given") != "" || r.RemoteAddr() != "" || r.TLS() {
				t.Errorf("%s: the answered request still has values", path)
			}
			if err := r.SetCookie(&http.Cookie{Name: "not valid"}); err == nil {
				t.Error("an invalid cookie is taken")
			}
		}
	}
	// Refused before a handler runs, it is answered as well: an
	// authenticator that kept the context holds nothing of the next request.
	k := &refuser{}
	webtest.New(t, []gosei.Module{k}).With("X-Word", "b").Get("/any").RequireUnauthenticated()
	if k.request == nil || k.word != "b" || k.request.Header("X-Word") != "" {
		t.Errorf("the refused request: %+v", k)
	}
	if _, ok := web.RequestOf(t.Context()); ok {
		t.Error("a request outside a request")
	}
}

// refuser is an authenticator that refuses every request, keeping it.
type refuser struct {
	request *web.Request
	word    string
}

func (*refuser) Name() string { return "refuser" }

func (*refuser) Scheme() auth.Scheme {
	return auth.Scheme{Name: "refuser", In: auth.InHeader, Param: "X-Word"}
}

func (k *refuser) Authenticate(ctx context.Context, _ auth.Request) (*auth.Identity, error) {
	k.request, _ = web.RequestOf(ctx)
	k.word = k.request.Header("X-Word")
	return nil, auth.Refuse("no")
}
