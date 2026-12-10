// Package rpc is the gRPC layer of a gosei application: a server module
// that serves the gRPC services of the modules next to the HTTP API, and a
// client of the services of other applications.
//
// What an application gets by adding the server to its modules:
//
//   - one server in the lifecycle of the application, on its own port
//     (GRPC__PORT), stopped gracefully within the shutdown timeout;
//   - the same cross-cutting behaviour as the HTTP server of the web
//     module, in the same order: request ID and trace ID from the metadata
//     (x-request-id, traceparent), an access log record per call, Prometheus
//     metrics on the /metrics of the HTTP server, recovery from panics;
//   - one error model with HTTP: a service returns web.NotFound,
//     web.Invalid and the like (or the errors of package problem), and the
//     client gets the gRPC status of the same class with the errorCode in
//     an ErrorInfo (see CodeFor);
//   - the identity of every call from the authenticators of the
//     application, as the HTTP server establishes it, and the access
//     declared per method (see Access) checked before the handler;
//   - the standard health service (grpc.health.v1), fed by the modules
//     implementing gosei.HealthChecker, as /readyz is;
//   - server reflection, when Config.Reflection is on;
//   - the "grpc-methods" command of the application binary.
//
// A module serves its gRPC services by implementing ServiceProvider:
//
//	func (m *Module) Services(r *rpc.Registrar) {
//		ordersv1.RegisterOrderServiceServer(r, m.grpc)
//	}
//
// The package is named rpc so that it does not shadow google.golang.org/grpc
// in a file that needs both.
package rpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
)

// ServiceProvider is implemented by modules that serve gRPC services.
type ServiceProvider interface {
	Services(r *Registrar)
}

// Registrar is what a module registers its services on. It is a
// grpc.ServiceRegistrar: hand it to the Register…Server function of the
// generated code.
type Registrar struct {
	s      *Server
	module string
	access *serviceAccess // declared with With; nil for the default
}

// RegisterService implements grpc.ServiceRegistrar. The access of the
// methods of the service is the one declared with With, or the default
// (see Access).
func (r *Registrar) RegisterService(desc *grpc.ServiceDesc, impl any) {
	r.declare(desc)
	r.s.grpc.RegisterService(desc, impl)
	r.s.owners[desc.ServiceName] = r.module
}

// Option customises a Server.
type Option func(*Server)

// WithUnaryInterceptors adds unary interceptors. They run after the
// built-in chain (request ID, access log, metrics, recovery, identity and
// access), in the order
// given, so they see the IDs and the identity in the context, their errors
// are answered in the error model, logged and counted, and their panics
// recovered.
func WithUnaryInterceptors(interceptors ...grpc.UnaryServerInterceptor) Option {
	return func(s *Server) { s.unary = append(s.unary, interceptors...) }
}

// WithStreamInterceptors adds stream interceptors, after the built-in
// chain, as WithUnaryInterceptors does for unary calls.
func WithStreamInterceptors(interceptors ...grpc.StreamServerInterceptor) Option {
	return func(s *Server) { s.stream = append(s.stream, interceptors...) }
}

// Server is the gRPC server module.
type Server struct {
	cfg    Config
	unary  []grpc.UnaryServerInterceptor
	stream []grpc.StreamServerInterceptor

	app             *gosei.App
	log             *slog.Logger
	domain          string
	grpc            *grpc.Server
	owners          map[string]string     // service name → module
	access          map[string]accessRule // full method → declared access
	authenticators  []auth.Authenticator
	metrics         *metrics
	health          *healthServer
	shutdownTimeout time.Duration

	ln      net.Listener
	serving atomic.Bool
	mu      sync.Mutex
}

// New creates the server module.
func New(cfg Config, opts ...Option) *Server {
	s := &Server{cfg: cfg, owners: map[string]string{}, access: map[string]accessRule{}}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Name implements gosei.Module.
func (s *Server) Name() string { return "grpc" }

// Init builds the gRPC server and collects the services of all modules.
func (s *Server) Init(app *gosei.App) error {
	s.app = app
	s.log = app.Logger()
	s.domain = app.Config().Name
	s.shutdownTimeout = app.Config().ShutdownTimeout
	s.metrics = newMetrics(s.domain)
	s.metrics.server = s
	if err := s.collectAuthenticators(app); err != nil {
		return err
	}

	// The order is web's: the request ID first, so that every later record
	// carries it; the access log and the metrics around recovery, so that
	// both see the INTERNAL of a recovered panic. What the application adds
	// comes last. The identity is established and the access of the method
	// checked right after recovery, as the HTTP server does: what the
	// application adds already sees the identity.
	unary := append([]grpc.UnaryServerInterceptor{
		s.unaryRequestID, s.unaryAccessLog, s.metrics.unary, s.unaryRecovery, s.unaryAuth,
	}, s.unary...)
	stream := append([]grpc.StreamServerInterceptor{
		s.streamRequestID, s.streamAccessLog, s.metrics.stream, s.streamRecovery, s.streamAuth,
	}, s.stream...)

	opts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(unary...),
		grpc.ChainStreamInterceptor(stream...),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: s.cfg.KeepaliveMinTime,
			// A client may keep an idle connection alive: refusing its
			// pings would only make it reconnect.
			PermitWithoutStream: true,
		}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: s.cfg.KeepaliveTime, Timeout: s.cfg.KeepaliveTimeout}),
	}
	if s.cfg.MaxRecvMsgSize > 0 {
		opts = append(opts, grpc.MaxRecvMsgSize(s.cfg.MaxRecvMsgSize))
	}
	if s.cfg.MaxSendMsgSize > 0 {
		opts = append(opts, grpc.MaxSendMsgSize(s.cfg.MaxSendMsgSize))
	}
	s.grpc = grpc.NewServer(opts...)

	for _, m := range app.Modules() {
		if p, ok := m.(ServiceProvider); ok {
			p.Services(&Registrar{s: s, module: m.Name()})
		}
	}

	s.health = newHealthServer(s, app)
	s.grpc.RegisterService(&grpc_health_v1.Health_ServiceDesc, s.health)
	s.owners[grpc_health_v1.Health_ServiceDesc.ServiceName] = s.Name()
	if s.cfg.Reflection {
		reflection.Register(s.grpc)
		for name := range s.grpc.GetServiceInfo() {
			if strings.HasPrefix(name, "grpc.reflection.") {
				s.owners[name] = s.Name()
			}
		}
	}
	return nil
}

// Start binds the listening socket, so that a busy port fails the startup
// of the application, and registers the metrics with the HTTP server.
func (s *Server) Start(ctx context.Context) error {
	s.registerMetrics(ctx)
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("rpc: the port of %s is taken — by another application, or another service started with the same defaults; set GRPC__PORT (0 picks a free port): %w", addr, err)
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	s.log.InfoContext(ctx, "grpc.listening", "address", ln.Addr().String(), "reflection", s.cfg.Reflection)
	return nil
}

// Run serves calls until ctx is cancelled, then stops gracefully: it
// refuses new calls, waits for the ones in flight for as long as the
// shutdown timeout of the application allows and cancels what is left.
func (s *Server) Run(ctx context.Context) error {
	s.serving.Store(true)
	served := make(chan error, 1)
	go func() { served <- s.grpc.Serve(s.ln) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	// Watchers of the health service would hold the graceful stop up until
	// the deadline: they are told the server is going and released.
	s.health.shutdown()
	stopped := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(stopped)
	}()
	timer := time.NewTimer(s.shutdownTimeout)
	defer timer.Stop()
	select {
	case <-stopped:
	case <-timer.C:
		s.grpc.Stop()
		<-stopped
		s.log.Warn("grpc.stop.forced", "reason", fmt.Sprintf("calls still running after %s were cancelled", s.shutdownTimeout))
	}
	if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// Stop releases the socket if the application failed between Start and Run.
func (s *Server) Stop(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil && !s.serving.Load() {
		return s.ln.Close()
	}
	return nil
}

// Addr returns the address the server listens on, or "" before Start. With
// port 0 in the config this is how to learn the port the system chose.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// GRPC returns the underlying grpc.Server. It is nil before Init.
func (s *Server) GRPC() *grpc.Server { return s.grpc }

// Commands implements gosei.CommandProvider.
func (s *Server) Commands() []gosei.Command {
	return []gosei.Command{
		{Name: "grpc-methods", Summary: "list the gRPC methods", Run: s.methodsCommand},
	}
}

func (s *Server) methodsCommand(_ context.Context, out io.Writer, _ []string) error {
	type row struct{ method, kind, module, access string }
	var rows []row
	for service, info := range s.grpc.GetServiceInfo() {
		for _, m := range info.Methods {
			kind := "unary"
			switch {
			case m.IsClientStream && m.IsServerStream:
				kind = "bidi stream"
			case m.IsClientStream:
				kind = "client stream"
			case m.IsServerStream:
				kind = "server stream"
			}
			full := "/" + service + "/" + m.Name
			access := s.ruleFor(full).String()
			if unchecked(full) {
				access = "public"
			}
			rows = append(rows, row{full, kind, s.owners[service], access})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].method < rows[j].method })

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "METHOD\tTYPE\tMODULE\tACCESS")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.method, r.kind, r.module, r.access)
	}
	return w.Flush()
}
