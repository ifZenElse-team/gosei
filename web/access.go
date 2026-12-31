package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/auth"
)

// Access is who may call an operation or a route: Public, SignedIn, Role
// or Signed. Declare it where the operation is registered, next to its error
// codes:
//
//	huma.Get(api, "/{id}", m.handler.Get, func(op *huma.Operation) {
//		op.OperationID, op.Summary = "orders-get", "Get one by ID"
//	}, web.SignedIn(), web.ErrorCodes(http.StatusNotFound, "order_not_found"))
//
// and on a plain route — a page, a form — before its handler:
//
//	r.Fiber().Get("/orders", web.SignedIn(), m.handler.Page)
//	admin := r.Fiber().Group("/admin", web.Role("admin")) // every route of the group
//
// The secure default: an operation or a plain route that declares nothing
// requires a signed-in user as soon as the application has an
// authenticator (a module implementing auth.Authenticator), and is public
// in an application without one. A forgotten declaration never exposes
// anything.
//
// Access is checked before the handler and before the input is validated:
// an anonymous caller learns nothing about the input of an operation it may
// not call. A refusal is a problem: 401 "unauthenticated" without an
// identity, 403 "forbidden" without the role; both are in the OpenAPI
// document of every operation that can answer them, with the security
// requirement of the operation. A person refused a page in a browser is
// sent to the sign-in page instead (WithSignInPage).
//
// The probes and /metrics are never checked; /docs and the OpenAPI document
// are public whenever they are served (WEB__DOCS); so are the files of the
// frontend (WithFrontend) — the application must load to show its sign-in
// form — and the static files of the view engine. Middleware (Use, WithMiddleware)
// is not a route and is not checked: a middleware that answers a request
// itself must look at auth.From.
type Access func(*huma.Operation)

// accessKey is the key of Operation.Metadata under which an Access records
// the rule.
const accessKey = "gosei.access"

type accessKind int

const (
	accessPublic accessKind = iota + 1
	accessSignedIn
	accessRole
	accessSigned
)

// accessRule is what an Access declares.
type accessRule struct {
	kind     accessKind
	roles    []string
	verifier RequestVerifier // of accessSigned
}

func (r accessRule) String() string {
	switch r.kind {
	case accessPublic:
		return "public"
	case accessSignedIn:
		return "signed-in"
	case accessRole:
		return "role:" + strings.Join(r.roles, "|")
	case accessSigned:
		return "signed"
	}
	return "?"
}

func declare(rule accessRule) Access {
	return func(op *huma.Operation) {
		if op.Metadata == nil {
			op.Metadata = map[string]any{}
		}
		if prev, ok := op.Metadata[accessKey].(accessRule); ok {
			panic(fmt.Sprintf("web: operation %s %s declares its access twice (%s and %s); declare it once", op.Method, op.Path, prev, rule))
		}
		op.Metadata[accessKey] = rule
	}
}

// Public declares an operation or a route anyone may call, with an
// identity or without one. The handler still sees the identity of a caller
// who has one (auth.From).
func Public() Access { return declare(accessRule{kind: accessPublic}) }

// SignedIn declares an operation or a route for signed-in users, whatever
// their roles. It is the default of an application with an authenticator;
// declare it anyway, so that the reader of the code sees it.
func SignedIn() Access { return declare(accessRule{kind: accessSignedIn}) }

// Role declares an operation or a route for signed-in users with any of the
// roles. Roles are plain strings the application defines (auth.ValidRole);
// there is no hierarchy: Role("admin") does not let an "owner" in unless the
// owner also has "admin". It panics on no role or an invalid one.
func Role(roles ...string) Access {
	if len(roles) == 0 {
		panic("web.Role: name at least one role")
	}
	if err := auth.CheckRoles(roles); err != nil {
		panic("web.Role: " + err.Error())
	}
	return declare(accessRule{kind: accessRole, roles: auth.NormalizeRoles(roles)})
}

// ruleOf is the rule an Access declares.
func ruleOf(a Access) accessRule {
	var op huma.Operation
	a(&op)
	return op.Metadata[accessKey].(accessRule)
}

// declaredRule is the rule declared on an operation, if any.
func declaredRule(op *huma.Operation) (accessRule, bool) {
	r, ok := op.Metadata[accessKey].(accessRule)
	return r, ok
}

// defaultRule is the rule of what declares nothing.
func (s *Server) defaultRule() accessRule {
	if len(s.authenticators) > 0 {
		return accessRule{kind: accessSignedIn}
	}
	return accessRule{kind: accessPublic}
}

// ruleFor is the rule an operation is checked with.
func (s *Server) ruleFor(op *huma.Operation) accessRule {
	if r, ok := declaredRule(op); ok {
		return r
	}
	return s.defaultRule()
}

// check decides the access of a request: nil, or the refusal.
func (s *Server) check(c fiber.Ctx, rule accessRule) error {
	switch rule.kind {
	case accessPublic:
		return nil
	case accessSigned:
		return s.verifySignature(c, rule.verifier)
	}
	ctx := c.Context()
	id, ok := auth.From(ctx)
	if !ok {
		return auth.ErrUnauthenticated
	}
	if rule.kind == accessRole && !id.HasRole(rule.roles...) {
		return auth.Deny("this needs the role " + strings.Join(rule.roles, " or "))
	}
	return nil
}

// --- the authentication of requests -------------------------------------

// fiberRequest is a request as an authenticator sees it.
type fiberRequest struct{ c fiber.Ctx }

func (r fiberRequest) Header(name string) string { return r.c.Get(name) }
func (r fiberRequest) Cookie(name string) string { return r.c.Cookies(name) }
func (r fiberRequest) RemoteAddr() string        { return r.c.RequestCtx().RemoteIP().String() }

type clientIPKey struct{}

// ClientIP returns the address of the client of the request the context
// belongs to, as the access log records it: the peer, or — with
// WEB__TRUST_PROXY — the address the proxy forwards. It is "" outside a
// request.
func ClientIP(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return ip
}

// codeCrossSite is the errorCode of an unsafe cross-site request refused
// by the protection against cross-site request forgery.
const codeCrossSite = "cross_site_request"

// identify establishes the identity of every request but the probes: it
// asks the authenticators, puts the identity into the context (and its user
// ID into the logs), and refuses unsafe cross-site requests where cookies
// authenticate.
func (s *Server) identify() fiber.Handler {
	return func(c fiber.Ctx) error {
		ctx := context.WithValue(c.Context(), clientIPKey{}, s.clientIP(c))
		request := &Request{c: c}
		ctx = context.WithValue(ctx, requestKey{}, request)
		failed := true // unless a handler returns without an error
		defer func() { request.answered(failed) }()
		next := func() error {
			err := c.Next()
			failed = err != nil
			return err
		}
		if len(s.authenticators) == 0 {
			c.SetContext(ctx)
			return next()
		}
		id, scheme, err := auth.Resolve(ctx, s.authenticators, fiberRequest{c})
		if err != nil {
			c.SetContext(ctx)
			return err
		}
		if id != nil {
			ctx = auth.With(ctx, *id)
		}
		c.SetContext(ctx)
		// A browser sends cookies by itself, also with a request a foreign
		// site makes it send. Where cookies authenticate, an unsafe request
		// from another site is refused — unless a header, which a browser
		// never sends by itself, established the identity.
		if s.cookieAuth && (id == nil || scheme.In == auth.InCookie) {
			if err := s.crossSite(c); err != nil {
				return err
			}
		}
		return next()
	}
}

// crossSite refuses an unsafe request a browser sends from another origin:
// by its Sec-Fetch-Site header, or — from a browser too old to send one —
// by an Origin that differs from the Host. The origins of
// Config.AllowedOrigins pass. Safe methods and requests
// without either header (programs) pass. It is http.CrossOriginProtection
// applied to the request.
func (s *Server) crossSite(c fiber.Ctx) error {
	switch c.Method() {
	case fiber.MethodGet, fiber.MethodHead, fiber.MethodOptions:
		return nil
	}
	req := &http.Request{Method: c.Method(), Host: string(c.Request().Host()), Header: http.Header{}}
	for _, name := range []string{"Sec-Fetch-Site", "Origin"} {
		if v := c.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
	if err := s.crossOrigin.Check(req); err != nil {
		return Forbidden(codeCrossSite, "a request from another site may not change anything here; send it from the application's own pages")
	}
	return nil
}

// --- plain routes -----------------------------------------------------------

// Refusal answers a request that the guard of a plain route refuses, in
// place of the error handler. See OnRefusal.
type Refusal func(c fiber.Ctx, p *Problem) error

// OnRefusal declares, among the handlers of a plain route, how the route
// answers a request it refuses before its handlers run: over a rate limit
// (429 rate_limited, with Retry-After already set), without the access it
// declares, or with a bad signature. A form posted by a browser answers
// with its page again and a message, rather than with the error page:
//
//	f.Post("/subscribe", web.Public(), web.RateLimit(5, time.Minute, web.ByIP()),
//		web.OnRefusal(func(c fiber.Ctx, p *web.Problem) error {
//			return c.Status(p.Status).Render("subscribe", form{Email: c.FormValue("email"), Error: p.Detail})
//		}), h.subscribe)
//
// render gets the problem the error handler would have answered with. It
// is not called for an error of the route's own handlers, and a browser
// that is not signed in is still sent to the sign-in page of
// WithSignInPage. It is declared on a route, once, not on a Group or in
// Use.
func OnRefusal(render func(c fiber.Ctx, p *Problem) error) Refusal {
	if render == nil {
		panic("web.OnRefusal: give the function that answers a refused request")
	}
	return render
}

func splitRefusal(args []any) (Refusal, []any) {
	var (
		refusal Refusal
		rest    = make([]any, 0, len(args))
	)
	for _, a := range args {
		r, ok := a.(Refusal)
		if !ok {
			rest = append(rest, a)
			continue
		}
		if refusal != nil {
			panic("web: a route declares OnRefusal twice; declare it once")
		}
		refusal = r
	}
	return refusal, rest
}

// guard is the handler that checks the rate limits and the access of a
// plain route before its handlers; refused answers what it refuses, when
// the route declares OnRefusal.
func (s *Server) guard(rule accessRule, limits []rateLimit, refused Refusal) fiber.Handler {
	if len(limits) > 0 {
		s.limited = true
	}
	if rule.kind == accessSigned {
		s.signed = append(s.signed, signedRoute{"a plain route", rule.verifier})
	}
	if rule.kind == accessPublic && len(limits) == 0 {
		return func(c fiber.Ctx) error { return c.Next() }
	}
	refuse := func(c fiber.Ctx, err error) error {
		if refused == nil {
			return err
		}
		return refused(c, problemFor(err))
	}
	return func(c fiber.Ctx) error {
		if err := s.checkLimits(c, c.Method()+" "+c.Route().Path, limits); err != nil {
			return refuse(c, err)
		}
		err := s.check(c, rule)
		if err == nil {
			return c.Next()
		}
		// htmx accepts "*/*": it is a page all the same.
		htmx := c.Get("HX-Request") == "true"
		if s.signInPage != "" && errors.Is(err, auth.ErrUnauthenticated) && (htmx || acceptsHTML(c)) {
			target := s.signInPage + "?next=" + url.QueryEscape(s.pageOf(c, htmx))
			if htmx {
				// htmx follows this header; it would swap a redirect.
				c.Set("HX-Redirect", target)
				return err
			}
			return c.Redirect().Status(fiber.StatusSeeOther).To(target)
		}
		return refuse(c, err)
	}
}

// pageOf is where a person refused for want of an identity goes back to
// after signing in: the page they were on, a path of this site that a GET
// answers. That is the page asked for; for a request htmx sends — a
// fragment, a poll — the page it was sent from; for a form posted, the page
// that held it, since its own path may answer a POST only. "/" when there
// is no such page.
func (s *Server) pageOf(c fiber.Ctx, htmx bool) string {
	from := ""
	switch get := c.Method() == fiber.MethodGet || c.Method() == fiber.MethodHead; {
	case htmx && c.Get("HX-Current-URL") != "":
		from = c.Get("HX-Current-URL")
	case get:
		return LocalPath(string(c.Request().RequestURI()))
	default:
		from = c.Get(fiber.HeaderReferer)
	}
	u, err := url.Parse(from)
	if err != nil || !strings.EqualFold(u.Host, string(c.Request().Host())) || u.Path == s.signInPage {
		return "/"
	}
	want := segments(u.EscapedPath())
	for _, r := range s.plainRoutes {
		if r.methods != nil && !slices.Contains(r.methods, fiber.MethodGet) || !matches(segments(r.path), want) {
			continue
		}
		return LocalPath(u.RequestURI())
	}
	return "/"
}

// LocalPath returns next when it is a path of this site — what a sign-in
// page may send the user back to — and "/" otherwise: an absolute URL, a
// path starting with "//" or "/\" (which browsers read as another host), or
// anything that is not a path is never followed.
func LocalPath(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return "/"
		}
	}
	return next
}

// guardedRouter is the Fiber router a module registers plain routes on:
// every route gets the check of its access — the one it declares with an
// Access among its handlers, the one of its group, or the default.
type guardedRouter struct {
	r      fiber.Router
	s      *Server
	prefix string      // the prefix of the group, for the record of the routes
	group  *accessRule // the access declared on the group, if any
	limits []rateLimit // the rate limits declared on the group
}

var _ fiber.Router = guardedRouter{}

func (g guardedRouter) wrap(r fiber.Router) fiber.Router {
	return guardedRouter{r: r, s: g.s, prefix: g.prefix, group: g.group, limits: g.limits}
}

// handlers takes the Access and the Limits out of the arguments of a route
// on the path with the methods, records its access (Allowed) and puts the
// guard in front of the rest.
func (g guardedRouter) handlers(methods []string, path string, handler any, handlers []any) (any, []any) {
	limits, args := splitLimits(append([]any{handler}, handlers...))
	for _, l := range g.limits {
		if !slices.Contains(limits, l) {
			limits = append(limits, l)
		}
	}
	refused, args := splitRefusal(args)
	rule, rest := splitAccess(args)
	switch {
	case rule != nil:
	case g.group != nil:
		rule = g.group
	default:
		r := g.s.defaultRule()
		rule = &r
	}
	if len(rest) == 0 {
		panic("web: a route declares its access or a rate limit but has no handler")
	}
	g.s.recordRoute(methods, g.prefix+path, *rule)
	g.s.plainRoutes = append(g.s.plainRoutes, plainRoute{methods: methods, path: g.prefix + path, rule: *rule, limits: limits})
	return g.s.guard(*rule, limits, refused), rest
}

func splitAccess(args []any) (*accessRule, []any) {
	var (
		rule *accessRule
		rest = make([]any, 0, len(args))
	)
	for _, a := range args {
		access, ok := a.(Access)
		if !ok {
			rest = append(rest, a)
			continue
		}
		r := ruleOf(access)
		if rule != nil {
			panic(fmt.Sprintf("web: a route declares its access twice (%s and %s); declare it once", rule, r))
		}
		rule = &r
	}
	return rule, rest
}

func (g guardedRouter) route(methods []string, path string, add func(handler any, handlers ...any) fiber.Router, handler any, handlers []any) fiber.Router {
	first, rest := g.handlers(methods, path, handler, handlers)
	return g.wrap(add(first, rest...))
}

// Use registers middleware, which is not checked. An Access or a Limit
// among its arguments is refused: declare it on a route or a group.
func (g guardedRouter) Use(args ...any) fiber.Router {
	if slices.ContainsFunc(args, func(a any) bool { _, ok := a.(Access); return ok }) {
		panic("web: Use registers middleware, which has no access of its own; declare the access on the routes or on a Group")
	}
	if slices.ContainsFunc(args, func(a any) bool { _, ok := a.(Limit); return ok }) {
		panic("web: Use registers middleware; declare a rate limit on the routes or on a Group")
	}
	if slices.ContainsFunc(args, func(a any) bool { _, ok := a.(Refusal); return ok }) {
		panic("web: Use registers middleware; declare OnRefusal on a route")
	}
	return g.wrap(g.r.Use(args...))
}

func (g guardedRouter) Get(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodGet}, path, func(h any, hs ...any) fiber.Router { return g.r.Get(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Head(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodHead}, path, func(h any, hs ...any) fiber.Router { return g.r.Head(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Post(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodPost}, path, func(h any, hs ...any) fiber.Router { return g.r.Post(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Put(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodPut}, path, func(h any, hs ...any) fiber.Router { return g.r.Put(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Delete(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodDelete}, path, func(h any, hs ...any) fiber.Router { return g.r.Delete(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Connect(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodConnect}, path, func(h any, hs ...any) fiber.Router { return g.r.Connect(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Options(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodOptions}, path, func(h any, hs ...any) fiber.Router { return g.r.Options(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Trace(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodTrace}, path, func(h any, hs ...any) fiber.Router { return g.r.Trace(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Patch(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodPatch}, path, func(h any, hs ...any) fiber.Router { return g.r.Patch(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Query(path string, handler any, handlers ...any) fiber.Router {
	return g.route([]string{fiber.MethodQuery}, path, func(h any, hs ...any) fiber.Router { return g.r.Query(path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) Add(methods []string, path string, handler any, handlers ...any) fiber.Router {
	return g.route(methods, path, func(h any, hs ...any) fiber.Router { return g.r.Add(methods, path, h, hs...) }, handler, handlers)
}

func (g guardedRouter) All(path string, handler any, handlers ...any) fiber.Router {
	return g.route(nil, path, func(h any, hs ...any) fiber.Router { return g.r.All(path, h, hs...) }, handler, handlers)
}

// Group returns a group of routes. An Access among its handlers is the
// access of every route of the group that declares none of its own; a
// Limit applies to every route of the group, counted per route; the other
// handlers are middleware of the group.
func (g guardedRouter) Group(prefix string, handlers ...any) fiber.Router {
	if slices.ContainsFunc(handlers, func(a any) bool { _, ok := a.(Refusal); return ok }) {
		panic("web: a Group has no OnRefusal; declare it on a route")
	}
	limits, args := splitLimits(handlers)
	rule, rest := splitAccess(args)
	inner := guardedRouter{r: g.r.Group(prefix, rest...), s: g.s, prefix: g.prefix + prefix, group: g.group, limits: append(slices.Clone(g.limits), limits...)}
	if rule != nil {
		inner.group = rule
	}
	return inner
}

func (g guardedRouter) Domain(host string) fiber.Router { return g.wrap(g.r.Domain(host)) }

func (g guardedRouter) Route(prefix string, fn func(router fiber.Router), name ...string) fiber.Router {
	inner := g
	inner.prefix += prefix
	return g.wrap(g.r.Route(prefix, func(r fiber.Router) { fn(inner.wrap(r)) }, name...))
}

func (g guardedRouter) RouteChain(path string) fiber.Register {
	return guardedRegister{reg: g.r.RouteChain(path), g: g, path: path}
}

func (g guardedRouter) Name(name string) fiber.Router { return g.wrap(g.r.Name(name)) }

// guardedRegister is RouteChain with the checks of guardedRouter.
type guardedRegister struct {
	reg  fiber.Register
	g    guardedRouter
	path string
}

func (r guardedRegister) chain(methods []string, add func(handler any, handlers ...any) fiber.Register, handler any, handlers []any) fiber.Register {
	first, rest := r.g.handlers(methods, r.path, handler, handlers)
	return guardedRegister{reg: add(first, rest...), g: r.g, path: r.path}
}

func (r guardedRegister) All(handler any, handlers ...any) fiber.Register {
	return r.chain(nil, r.reg.All, handler, handlers)
}

func (r guardedRegister) Get(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodGet}, r.reg.Get, handler, handlers)
}

func (r guardedRegister) Head(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodHead}, r.reg.Head, handler, handlers)
}

func (r guardedRegister) Post(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodPost}, r.reg.Post, handler, handlers)
}

func (r guardedRegister) Put(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodPut}, r.reg.Put, handler, handlers)
}

func (r guardedRegister) Delete(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodDelete}, r.reg.Delete, handler, handlers)
}

func (r guardedRegister) Connect(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodConnect}, r.reg.Connect, handler, handlers)
}

func (r guardedRegister) Options(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodOptions}, r.reg.Options, handler, handlers)
}

func (r guardedRegister) Trace(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodTrace}, r.reg.Trace, handler, handlers)
}

func (r guardedRegister) Patch(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodPatch}, r.reg.Patch, handler, handlers)
}

func (r guardedRegister) Query(handler any, handlers ...any) fiber.Register {
	return r.chain([]string{fiber.MethodQuery}, r.reg.Query, handler, handlers)
}

func (r guardedRegister) Add(methods []string, handler any, handlers ...any) fiber.Register {
	return r.chain(methods, func(h any, hs ...any) fiber.Register { return r.reg.Add(methods, h, hs...) }, handler, handlers)
}

func (r guardedRegister) RouteChain(path string) fiber.Register {
	return guardedRegister{reg: r.reg.RouteChain(path), g: r.g, path: path}
}

func (r guardedRegister) Name(name string) fiber.Register {
	return guardedRegister{reg: r.reg.Name(name), g: r.g, path: r.path}
}

// --- operations ---------------------------------------------------------------

// operationGuard checks the rate limits and then the access of an
// operation, in the adapter, before Huma reads and validates its input.
// The routes Huma registers for itself — the documentation, the OpenAPI
// document, the schemas — are public: they are served only when WEB__DOCS
// turns them on.
func (s *Server) operationGuard(op *huma.Operation) func(fiber.Ctx) error {
	if s.docsPath(op.Path) {
		return nil
	}
	refuseRawJSON(op)
	rule := s.ruleFor(op)
	limits := limitsOf(op)
	if len(limits) > 0 {
		s.limited = true
	}
	route := op.Method + " " + op.Path
	s.recordRoute([]string{op.Method}, op.Path, rule)
	if rule.kind == accessSigned {
		s.signed = append(s.signed, signedRoute{"the operation " + route, rule.verifier})
	}
	if rule.kind == accessPublic && len(limits) == 0 {
		return nil
	}
	return func(c fiber.Ctx) error {
		if err := s.checkLimits(c, route, limits); err != nil {
			return err
		}
		return s.check(c, rule)
	}
}

// docsPath reports whether path is one of the routes of the documentation.
func (s *Server) docsPath(path string) bool {
	for _, p := range s.docsPaths {
		if p != "" && (path == p || strings.HasPrefix(path, p+".") || strings.HasPrefix(path, p+"/")) {
			return true
		}
	}
	return false
}

// documentAccess gives an operation, as it is added to the document, its
// security requirement and the refusals it can answer with.
func (s *Server) documentAccess(op *huma.Operation, codes map[int][]string) {
	if len(s.authenticators) == 0 {
		if r, ok := declaredRule(op); ok && r.kind == accessSigned {
			documentSigned(op, r.verifier, codes)
			return
		}
		if r, ok := declaredRule(op); ok && r.kind != accessPublic {
			// Declared for users, in an application nobody can sign in to.
			codes[http.StatusUnauthorized] = append(codes[http.StatusUnauthorized], auth.CodeUnauthenticated)
		}
		if r, ok := declaredRule(op); ok && r.kind == accessRole {
			codes[http.StatusForbidden] = append(codes[http.StatusForbidden], auth.CodeForbidden)
		}
		return
	}
	rule := s.ruleFor(op)
	if rule.kind == accessSigned {
		documentSigned(op, rule.verifier, codes)
	}
	var roles []string
	if rule.kind == accessRole {
		roles = rule.roles
	}
	requirement := make([]map[string][]string, 0, len(s.authenticators)+1)
	if rule.kind == accessPublic || rule.kind == accessSigned {
		// Anonymous, or with a credential: the handler sees the identity.
		requirement = append(requirement, map[string][]string{})
	}
	for _, a := range s.authenticators {
		r := slices.Clone(roles)
		if r == nil {
			r = []string{}
		}
		requirement = append(requirement, map[string][]string{a.Scheme().Name: r})
	}
	op.Security = requirement

	// Every authenticator may refuse a credential it cannot accept, on any
	// operation.
	codes[http.StatusUnauthorized] = append(codes[http.StatusUnauthorized], auth.CodeUnauthenticated)
	if rule.kind == accessRole {
		codes[http.StatusForbidden] = append(codes[http.StatusForbidden], auth.CodeForbidden)
	}
	if s.cookieAuth && unsafeMethod(op.Method) {
		codes[http.StatusForbidden] = append(codes[http.StatusForbidden], codeCrossSite)
	}
}

func unsafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// documentSchemes puts the schemes of the authenticators into the
// components of the document.
func (s *Server) documentSchemes(doc *huma.OpenAPI) {
	if len(s.authenticators) == 0 {
		return
	}
	if doc.Components.SecuritySchemes == nil {
		doc.Components.SecuritySchemes = map[string]*huma.SecurityScheme{}
	}
	for _, a := range s.authenticators {
		sc := a.Scheme()
		doc.Components.SecuritySchemes[sc.Name] = &huma.SecurityScheme{
			Type:        "apiKey",
			In:          sc.In,
			Name:        sc.Param,
			Description: sc.Description,
		}
	}
}
