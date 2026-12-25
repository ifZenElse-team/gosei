package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/gofiber/fiber/v3"
)

// Request is the HTTP request a context belongs to, for code below the
// handler that has the context alone — a module that signs people in, for
// one, which reads and sets a cookie whether it is called by an operation
// or by a plain route:
//
//	r, ok := web.RequestOf(ctx) // ok is false outside a request
//	agent := r.Header("User-Agent")
//	err := r.SetCookie(&http.Cookie{…})
//
// It serves until the request is answered: kept longer — by a goroutine
// the handler started — it knows nothing and sets nothing. It is safe for
// concurrent use.
type Request struct {
	mu      sync.Mutex
	c       fiber.Ctx // nil once the request is answered
	cookies []string
}

type requestKey struct{}

// RequestOf returns the request the context belongs to, and false outside
// one: in a job, in the handler of an event, in a command.
func RequestOf(ctx context.Context) (*Request, bool) {
	r, ok := ctx.Value(requestKey{}).(*Request)
	return r, ok
}

// Header returns the first value of the header, case-insensitively, or "".
func (r *Request) Header(name string) string {
	return r.read(func(c fiber.Ctx) string { return c.Get(name) })
}

// Cookie returns the value of the cookie the request carries, or "".
func (r *Request) Cookie(name string) string {
	return r.read(func(c fiber.Ctx) string { return c.Cookies(name) })
}

// RemoteAddr is the IP address of the peer that sent the request: the
// direct connection. ClientIP is the client behind a trusted proxy.
func (r *Request) RemoteAddr() string {
	return r.read(func(c fiber.Ctx) string { return fiberRequest{c}.RemoteAddr() })
}

// TLS reports whether the connection of the request is encrypted. Behind a
// proxy that ends TLS it is not.
func (r *Request) TLS() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.c != nil && r.c.RequestCtx().IsTLS()
}

func (r *Request) read(value func(fiber.Ctx) string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c == nil {
		return ""
	}
	return strings.Clone(value(r.c))
}

// SetCookie sets a cookie with the answer to the request, if that is a
// success or a redirect: an answer with an error (4xx, 5xx) sets none, so
// that what failed leaves nothing in the browser. It returns an error for
// a cookie that is not valid, and once the request is answered.
func (r *Request) SetCookie(cookie *http.Cookie) error {
	if err := cookie.Valid(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.c == nil {
		return errors.New("web: a cookie is set after the request was answered")
	}
	r.cookies = append(r.cookies, cookie.String())
	return nil
}

// answered ends the use of the request and sets its cookies on the answer.
// failed tells that a handler returned an error, which is answered later.
func (r *Request) answered(failed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.c
	r.c = nil
	if failed || c.Response().StatusCode() >= http.StatusBadRequest {
		return
	}
	for _, cookie := range r.cookies {
		c.Response().Header.Add(fiber.HeaderSetCookie, cookie)
	}
}
