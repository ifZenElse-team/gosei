package web

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/auth"
)

// RequestViews is a template engine that renders with the request at hand,
// so that what every page shows of the request — who is signed in, the
// links they may follow — is not the data of each page. The engine of the
// view package is one. c.Render — of a handler, of the error page — goes
// through RenderRequest when the engine given to WithViews has it, and
// through Render of fiber.Views otherwise.
type RequestViews interface {
	fiber.Views
	// RenderRequest writes the page called name for the request c.
	RenderRequest(c fiber.Ctx, out io.Writer, name string, data any) error
}

// Render renders a page with the engine of WithViews, with the request
// when the engine takes it (RequestViews).
func (c *serverCtx) Render(name string, data any, layouts ...string) error {
	views, ok := c.s.views.(RequestViews)
	if !ok {
		return c.DefaultCtx.Render(name, data, layouts...)
	}
	var buf bytes.Buffer
	if err := views.RenderRequest(c, &buf, name, data); err != nil {
		return err
	}
	c.Set(fiber.HeaderContentType, fiber.MIMETextHTMLCharsetUTF8)
	return c.Send(buf.Bytes())
}

// Status sets the status of the response and returns the context itself,
// so that c.Status(…).Render(…) renders with the request too.
func (c *serverCtx) Status(status int) fiber.Ctx {
	c.DefaultCtx.Status(status)
	return c
}

// routeRule is the access declared for the routes of one path pattern.
type routeRule struct {
	methods  []string // nil for every method
	segments []string // of the pattern: "issues", ":id"; "{id}" of an operation
	rule     accessRule
}

// plainRoute is a route registered on the Fiber router, for the routes
// command.
type plainRoute struct {
	methods []string // nil for every method
	path    string
	rule    accessRule
	limits  []rateLimit
}

func (s *Server) recordRoute(methods []string, path string, rule accessRule) {
	s.routeRules = append(s.routeRules, routeRule{methods: methods, segments: segments(path), rule: rule})
}

func segments(path string) []string {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil
	}
	return strings.Split(path, "/")
}

// Allowed reports whether the identity of the request c may call the route
// or operation that answers method and path ("/people", "/issues/42"; a
// query is ignored): whether its declared access — Public, SignedIn, Role,
// or the default — lets this identity in. It is what a page asks before
// it shows a link or a button, so that what the user sees follows the
// declarations of the routes, written once:
//
//	if web.Allowed(c, http.MethodPost, "/issues/"+id+"/restore") { … }
//
// The templates of the view package ask it with "can" and filter the
// navigation with it. A path no route answers, and a route declared
// Signed (a call of a machine), are not allowed; the documentation, when
// it is served, is. It decides nothing: the route checks its access when
// it is called, whatever a page shows.
func Allowed(c fiber.Ctx, method, path string) bool {
	s := serverOf(c)
	if s == nil {
		return false
	}
	path, _, _ = strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	if s.docsPath(path) {
		return true
	}
	method = strings.ToUpper(method)
	if method == "" {
		method = http.MethodGet
	}
	want := segments(path)
	for _, r := range s.routeRules {
		if !r.answers(method) || !matches(r.segments, want) {
			continue
		}
		switch r.rule.kind {
		case accessPublic:
			return true
		case accessSigned:
			return false
		}
		id, ok := auth.From(c.Context())
		return ok && (r.rule.kind != accessRole || id.HasRole(r.rule.roles...))
	}
	return false
}

func (r routeRule) answers(method string) bool {
	if r.methods == nil {
		return true
	}
	for _, m := range r.methods {
		if m == method || m == http.MethodGet && method == http.MethodHead {
			return true
		}
	}
	return false
}

// matches reports whether the segments of a path match those of a route's
// pattern, the way Fiber routes them: a parameter (":id", "{id}") matches
// one segment, a wildcard ("*", "+") the rest, and literal segments match
// without regard to case.
func matches(pattern, path []string) bool {
	for i, p := range pattern {
		if p == "*" || p == "+" || strings.HasPrefix(p, "*") {
			return p != "+" || i < len(path)
		}
		optional := strings.HasPrefix(p, ":") && strings.HasSuffix(p, "?")
		if i >= len(path) {
			return optional && i == len(pattern)-1
		}
		if strings.HasPrefix(p, ":") || strings.HasPrefix(p, "{") {
			continue
		}
		if !strings.EqualFold(p, path[i]) {
			return false
		}
	}
	return len(pattern) == len(path)
}
