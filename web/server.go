// Package web is the HTTP layer of a gosei application: a server module
// built on Fiber v3 and Huma.
//
// What an application gets by adding the server to its modules:
//
//   - typed operations: requests are validated against, and responses are
//     serialized from, the same Go structs the OpenAPI 3.1 document is
//     generated from — the document cannot drift from the code;
//   - one error shape for the whole API: RFC 9457 problem details with a
//     machine-readable errorCode and the requestId (see Problem);
//   - request id, access log, panic recovery and Prometheus metrics;
//   - /healthz, /readyz (fed by modules implementing gosei.HealthChecker)
//     and /metrics;
//   - the "openapi" and "routes" commands of the application binary;
//   - optionally, a built frontend — a single-page application or a static
//     multi-page site — served next to the API
//     (see WithFrontend).
//
// A module exposes its API by implementing RouteProvider:
//
//	func (m *Module) Routes(r *web.Router) {
//		api := r.Group("/v1/users")
//		huma.Get(api, "/{id}", m.get)
//		huma.Post(api, "", m.create)
//	}
//
// The server discovers such modules itself; register it after them or before
// them, the order does not matter for routing. It does matter for shutdown:
// register the server last, so that it stops accepting requests first.
package web

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/idempotency"
)

// RouteProvider is implemented by modules that have HTTP routes.
type RouteProvider interface {
	Routes(r *Router)
}

// Router is what a module registers its routes on.
type Router struct {
	api   huma.API
	fiber fiber.Router
}

// API returns the Huma API of the application. Operations registered
// through it are tagged with the module name unless they set their own tags.
func (r *Router) API() huma.API { return r.api }

// Group returns the API with a path prefix: every operation registered on
// the result is served under prefix.
func (r *Router) Group(prefix string) huma.API {
	return huma.NewGroup(r.api, prefix)
}

// Fiber returns the underlying Fiber router, for what is not an API
// operation: static files, websockets, server-rendered pages. Routes
// registered here are not part of the OpenAPI document. Every route
// registered on it has its access checked like an operation: declare it
// with an Access before the handlers (see Access); a route that declares
// none gets the default.
func (r *Router) Fiber() fiber.Router { return r.fiber }

// Option customises a Server.
type Option func(*Server)

// WithTitle sets the title of the OpenAPI document. It defaults to the
// application name.
func WithTitle(title string) Option {
	return func(s *Server) { s.title = title }
}

// WithVersion sets the API version in the OpenAPI document.
func WithVersion(version string) Option {
	return func(s *Server) { s.version = version }
}

// WithServers lists the public URLs of the API in the OpenAPI document.
func WithServers(urls ...string) Option {
	return func(s *Server) { s.servers = append(s.servers, urls...) }
}

// WithMiddleware adds Fiber middleware. It runs after the built-in chain
// (request id, access log, metrics, recovery). It does not run for the
// probes and the metrics — GET and HEAD of /healthz, /readyz and /metrics,
// which are answered before it — but does for any other method on those
// paths, which no route answers (a 405, say).
func WithMiddleware(middleware ...fiber.Handler) Option {
	return func(s *Server) { s.middleware = append(s.middleware, middleware...) }
}

// WithViews gives the server a template engine — the view package has one —
// so that handlers render pages with c.Render. With it, errors are shown to
// browsers as a page (the template named "error", when there is one) while
// programs keep getting problem+json.
func WithViews(views fiber.Views) Option {
	return func(s *Server) { s.views = views }
}

// WithSignInPage names the page of the application where a person signs
// in. A browser that opens a plain route for signed-in users without an
// identity is redirected there, with the page to come back to in the query
// parameter "next" (see LocalPath), instead of getting a 401: the path it
// asked for, the page that held a form it posted, or the page a request of
// htmx was sent from — htmx is told with HX-Redirect, whatever it accepts.
// Without a sign-in page, the browser gets the error page.
func WithSignInPage(path string) Option {
	return func(s *Server) { s.signInPage = path }
}

// WithClock replaces time.Now as the clock of the rate limits and of the
// time window of signed requests, so that a test moves time on instead of
// sleeping (cachetest.Clock).
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// Server is the HTTP server module.
type Server struct {
	replacedID sync.Once // the first request ID replaced is logged
	cfg        Config
	title      string
	version    string
	servers    []string
	middleware []fiber.Handler
	frontend   fs.FS
	views      fiber.Views
	signInPage string
	now        func() time.Time

	authenticators []auth.Authenticator
	cookieAuth     bool // an authenticator reads a cookie
	crossOrigin    *http.CrossOriginProtection
	allowedOrigins map[string]bool // Config.AllowedOrigins
	docsPaths      []string        // the routes Huma registers for the documentation
	limiter        *limiter
	limited        bool // a route or an operation declares a rate limit

	idempotency       idempotency.Store // the store of the answers of idempotent operations
	idempotencyShared bool              // a module of the application, not the memory of this instance
	idempotentOps     bool              // an operation is declared Idempotent
	signed            []signedRoute     // the routes and operations declared Signed
	routeRules        []routeRule       // the access of every route and operation, in the order of registration
	plainRoutes       []plainRoute      // the routes registered on the Fiber router, not operations: pages, downloads
	binder            *binder

	log             *slog.Logger
	app             *fiber.App
	api             huma.API
	metrics         *metrics
	lists           listFiller
	shutdownTimeout time.Duration

	ln      net.Listener
	serving atomic.Bool
	// draining tells that the application is stopping: /readyz answers
	// 503 and every response closes its connection (see Config.DrainDelay).
	draining atomic.Bool
}

// New creates the server module.
func New(cfg Config, opts ...Option) *Server {
	s := &Server{cfg: cfg, version: "0.0.0", now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Name implements gosei.Module.
func (s *Server) Name() string { return "web" }

// Init builds the Fiber application and collects the routes of all modules.
func (s *Server) Init(app *gosei.App) error {
	name := app.Config().Name
	if s.title == "" {
		s.title = name
	}
	s.log = app.Logger()
	s.shutdownTimeout = app.Config().ShutdownTimeout
	s.metrics = newMetrics(name)
	if err := s.collectAuthenticators(app); err != nil {
		return err
	}
	if err := s.allowOrigins(); err != nil {
		return err
	}
	if s.signInPage != "" && LocalPath(s.signInPage) != s.signInPage {
		return fmt.Errorf("web: WithSignInPage(%q): the sign-in page must be a path of this site, like /sign-in", s.signInPage)
	}
	s.limiter, s.limited, s.signed = newLimiter(app, s.now), false, nil
	s.idempotency, s.idempotencyShared = findIdempotencyStore(app, s.now)
	s.idempotentOps = false
	s.binder, s.routeRules, s.plainRoutes = newBinder(), nil, nil
	if cc := newCacheCollector(app, serviceLabels(name)); cc != nil {
		s.metrics.registry.MustRegister(cc)
	}
	if qc := newQueueCollector(app, serviceLabels(name)); qc != nil {
		s.metrics.registry.MustRegister(qc)
	}
	if cc := newClientCollector(app, serviceLabels(name)); cc != nil {
		s.metrics.registry.MustRegister(cc)
	}

	s.app = fiber.NewWithCustomCtx(s.newServerCtx, fiber.Config{
		AppName:      name,
		ReadTimeout:  s.cfg.ReadTimeout,
		WriteTimeout: s.cfg.WriteTimeout,
		IdleTimeout:  s.cfg.IdleTimeout,
		BodyLimit:    s.cfg.BodyLimit,
		// Fiber hands out strings that point into the buffer of the request,
		// and reuses the buffer for the next one: a value kept after the
		// handler returns — a form field stored in a map, a path parameter
		// passed to a goroutine — would silently change. Copies cost a
		// little; a framework must not have this trap.
		Immutable:    true,
		ErrorHandler: s.errorHandler,
		Views:        s.views,
	})

	// The order matters. The request id comes first so that every later log
	// record carries it. The access log answers errors itself, so that its
	// record has the size of the body the error handler writes. The access
	// log and the metrics wrap recovery, so that both see the 500 of a
	// recovered panic; a panic never unwinds through them.
	s.app.Use(s.closeWhileDraining, s.requestID(), s.accessLog(), s.metrics.middleware(), s.recovery())

	// Before the probes and every refusal, so that a page of an allowed
	// origin can read them.
	if len(s.allowedOrigins) > 0 {
		s.app.Use(s.cors())
	}

	// Probes and metrics are registered ahead of application middleware:
	// the orchestrator and the scraper come without credentials.
	s.app.Get(PathLive, live)
	s.app.Get(PathReady, s.ready(healthChecks(app)))
	s.app.Get(PathMetrics, s.metrics.handler())

	// Who sends the request, for everything but the probes: application
	// middleware already sees the identity.
	s.app.Use(s.identify())

	for _, mw := range s.middleware {
		s.app.Use(mw)
	}

	humaCfg := s.humaConfig()
	s.docsPaths = []string{humaCfg.DocsPath, humaCfg.OpenAPIPath, humaCfg.SchemasPath}
	s.api = newHumaAPI(s.app, humaCfg, s.operationGuard, s.idempotent)
	documentProblem(s.api.OpenAPI())
	s.documentSchemes(s.api.OpenAPI())
	s.api.OpenAPI().OnAddOperation = append(s.api.OpenAPI().OnAddOperation, s.documentErrors)
	for _, m := range app.Modules() {
		p, ok := m.(RouteProvider)
		if !ok {
			continue
		}
		tag := m.Name()
		group := huma.NewGroup(s.api)
		group.UseSimpleModifier(func(op *huma.Operation) {
			if len(op.Tags) == 0 {
				op.Tags = []string{tag}
			}
		})
		if err := s.routes(p, &Router{api: group, fiber: guardedRouter{r: s.app, s: s}}); err != nil {
			return fmt.Errorf("module %q: %w", m.Name(), err)
		}
	}

	// Last, so that it sees only what no route has answered.
	if hasFrontend(s.frontend) {
		s.app.Use(s.frontendHandler(s.frontend))
	} else if s.frontend != nil {
		s.log.Info("web.frontend.not_built", "hint", "the frontend has no index.html and is not served")
		s.app.Use(frontendNotBuilt)
	}
	return nil
}

// routes registers the routes of a module. A member that Huma cannot
// document, found by schemaRegistry while an operation is registered, is
// an error of the module rather than a panic.
func (s *Server) routes(p RouteProvider, r *Router) (err error) {
	defer func() {
		if v := recover(); v != nil {
			e, ok := v.(*nullableObjectError)
			if !ok {
				panic(v)
			}
			err = e
		}
	}()
	p.Routes(r)
	return nil
}

// closeWhileDraining ends the connection of every response once the
// application is stopping, so that a client keeping its connection alive
// opens the next one to an instance that stays.
func (s *Server) closeWhileDraining(c fiber.Ctx) error {
	if s.draining.Load() {
		c.Set(fiber.HeaderConnection, "close")
	}
	return c.Next()
}

// collectAuthenticators finds the modules that implement
// auth.Authenticator, in registration order.
func (s *Server) collectAuthenticators(app *gosei.App) error {
	s.authenticators, s.cookieAuth = nil, false
	seen := map[string]bool{}
	for _, m := range app.Modules() {
		a, ok := m.(auth.Authenticator)
		if !ok {
			continue
		}
		sc := a.Scheme()
		if err := sc.Validate(); err != nil {
			return fmt.Errorf("module %q: %w", m.Name(), err)
		}
		if seen[sc.Name] {
			return fmt.Errorf("web: two authenticators have the scheme %q; each way of signing in is registered once", sc.Name)
		}
		seen[sc.Name] = true
		s.authenticators = append(s.authenticators, a)
		if sc.In == auth.InCookie {
			s.cookieAuth = true
		}
	}
	return nil
}

// Start binds the listening socket, so that a busy port fails the startup
// of the application rather than surfacing later.
func (s *Server) Start(ctx context.Context) error {
	for _, r := range s.signed {
		if c, ok := r.verifier.(readyChecker); ok {
			if err := c.ready(); err != nil {
				return fmt.Errorf("web: %s is Signed, but %w", r.name, err)
			}
		}
	}
	if s.cfg.DrainDelay < 0 || s.cfg.DrainDelay > 0 && s.cfg.DrainDelay >= s.shutdownTimeout {
		return fmt.Errorf("web: the drain delay (%s) must be shorter than the shutdown timeout of the application (%s), which it is taken from", s.cfg.DrainDelay, s.shutdownTimeout)
	}
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("web: the port of %s is taken — by another application, or another service started with the same defaults; set WEB__PORT (0 picks a free port): %w", addr, err)
	}
	if err != nil {
		return err
	}
	s.ln = ln
	s.log.InfoContext(ctx, "web.listening", "address", ln.Addr().String(), "docs", s.cfg.Docs)
	if s.idempotentOps && !s.idempotencyShared {
		s.log.WarnContext(ctx, "web.idempotency.local",
			"message", "the application has no idempotency store: the answers of the operations declared web.Idempotent are kept in the memory of each instance, after their effect; register the store on PostgreSQL (data/idemstore) to keep them with it")
	}
	if s.limited && s.limiter.shared == nil {
		s.log.WarnContext(ctx, "web.ratelimit.local",
			"message", "the application has no cache store: rate limits are counted in the memory of each instance, so their limits are per instance; register a cache store (the Redis store for several instances) to share them")
	}
	return nil
}

// Run serves requests until ctx is cancelled, then drains: for the drain
// delay of the configuration /readyz answers 503 while requests are still
// served, each response closing its connection. Then it stops accepting
// requests and waits for those in flight for what is left of the shutdown
// timeout of the application.
func (s *Server) Run(ctx context.Context) error {
	s.serving.Store(true)
	served := make(chan error, 1)
	go func() {
		served <- s.app.Listener(s.ln, fiber.ListenConfig{DisableStartupMessage: true})
	}()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	s.draining.Store(true)
	remaining := s.shutdownTimeout
	if delay := s.cfg.DrainDelay; delay > 0 {
		s.log.Info("web.draining", "delay", delay.String())
		select {
		case err := <-served:
			return err
		case <-time.After(delay):
		}
		remaining -= delay
	}
	err := s.app.ShutdownWithTimeout(remaining)
	// A shutdown that comes before the server began to accept on the
	// socket closes nothing, and the server would then accept for ever:
	// closing the socket ends it (an accept on it returns at once).
	_ = s.ln.Close()
	if err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return <-served
}

// Stop releases the socket if the application failed between Start and Run.
func (s *Server) Stop(context.Context) error {
	if s.ln != nil && !s.serving.Load() {
		return s.ln.Close()
	}
	return nil
}

// Addr returns the address the server listens on, or "" before Start. With
// port 0 in the config this is how to learn the port the system chose.
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Fiber returns the Fiber application. It is nil before Init.
func (s *Server) Fiber() *fiber.App { return s.app }

// API returns the Huma API. It is nil before Init.
func (s *Server) API() huma.API { return s.api }

// Registerer returns the Prometheus registry served at /metrics, for modules
// to add their own collectors. It is nil before Init.
func (s *Server) Registerer() prometheus.Registerer {
	if s.metrics == nil {
		return nil
	}
	return s.metrics.registry
}

// Commands implements gosei.CommandProvider.
func (s *Server) Commands() []gosei.Command {
	return []gosei.Command{
		{Name: "openapi", Summary: "print the OpenAPI document (-o file, -json)", Run: s.openapiCommand},
		{Name: "routes", Summary: "list the API operations and the plain routes (pages, downloads)", Run: s.routesCommand},
		{Name: "health", Summary: "ask the running server for /healthz (--ready: /readyz); fails unless it answers 200 — a container's HEALTHCHECK", Run: s.healthCommand},
	}
}

// healthCommand asks the server of this configuration, running in another
// process, for its liveness probe — or with --ready for its readiness
// probe — and fails unless it answers 200. It is the health check of a
// container whose image has no shell and no curl: the binary checks
// itself.
func (s *Server) healthCommand(ctx context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(out)
	ready := fs.Bool("ready", false, "ask "+PathReady+" instead of "+PathLive)
	timeout := fs.Duration("timeout", 3*time.Second, "time allowed for the answer")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if s.cfg.Port == 0 {
		return errors.New("web: the port of the server is 0, chosen when it starts: health cannot know it")
	}
	host := s.cfg.Host
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		// The server listens on every address; this process is next to it.
		host = "127.0.0.1"
	}
	path := PathLive
	if *ready {
		path = PathReady
	}
	url := "http://" + net.JoinHostPort(host, strconv.Itoa(s.cfg.Port)) + path
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("web: %s: %w", url, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("web: %s answered %d: %s", url, res.StatusCode, bytes.TrimSpace(body))
	}
	_, err = fmt.Fprintf(out, "%s\n", bytes.TrimSpace(body))
	return err
}

func (s *Server) openapiCommand(_ context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
	fs.SetOutput(out)
	file := fs.String("o", "", "write to `file` instead of the standard output")
	asJSON := fs.Bool("json", false, "print JSON instead of YAML")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	var (
		data []byte
		err  error
	)
	if *asJSON {
		data, err = s.api.OpenAPI().MarshalJSON()
	} else {
		data, err = s.api.OpenAPI().YAML()
	}
	if err != nil {
		return err
	}
	if *file != "" {
		return os.WriteFile(*file, data, 0o644)
	}
	_, err = out.Write(data)
	return err
}

func (s *Server) routesCommand(_ context.Context, out io.Writer, _ []string) error {
	type row struct{ method, path, id, tags, access, limits string }
	var rows []row
	limitText := func(ls []rateLimit) string {
		limits := make([]string, 0, len(ls))
		for _, l := range ls {
			limits = append(limits, l.String())
		}
		if len(limits) == 0 {
			return "-"
		}
		return strings.Join(limits, ",")
	}
	for path, item := range s.api.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			"GET": item.Get, "POST": item.Post, "PUT": item.Put, "PATCH": item.Patch,
			"DELETE": item.Delete, "HEAD": item.Head, "OPTIONS": item.Options,
		} {
			if op != nil {
				rows = append(rows, row{method, path, op.OperationID, fmt.Sprint(op.Tags), s.ruleFor(op).String(), limitText(limitsOf(op))})
			}
		}
	}
	// The plain routes — pages, downloads — are not operations and not in
	// the OpenAPI document; they are listed with their access and limits,
	// with no operation ("-") and "(route)" for tags. The columns stay those
	// of earlier versions, which scripts read.
	for _, r := range s.plainRoutes {
		methods := r.methods
		if methods == nil {
			methods = []string{"ALL"}
		}
		for _, m := range methods {
			rows = append(rows, row{m, r.path, "-", "(route)", r.rule.String(), limitText(r.limits)})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].path != rows[j].path {
			return rows[i].path < rows[j].path
		}
		return rows[i].method < rows[j].method
	})

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "METHOD\tPATH\tOPERATION\tTAGS\tACCESS\tLIMIT")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.method, r.path, r.id, r.tags, r.access, r.limits)
	}
	return w.Flush()
}
