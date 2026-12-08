package rpc

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
)

// healthWatchInterval is how often a watch of the health service checks
// again.
const healthWatchInterval = 5 * time.Second

type healthCheck struct {
	name  string
	check func(context.Context) error
}

// healthServer is the standard health service (grpc.health.v1) driven by
// the modules implementing gosei.HealthChecker — the checks of /readyz.
// The service "" is the application: SERVING when every check passes. A
// module name is that module alone; the name of a served gRPC service is
// the application again, since the service serves when the application
// does. Any other name is NOT_FOUND.
type healthServer struct {
	healthpb.UnimplementedHealthServer

	s       *Server
	checks  []healthCheck
	timeout time.Duration

	stopOnce sync.Once
	stopping chan struct{}
}

func newHealthServer(s *Server, app *gosei.App) *healthServer {
	h := &healthServer{s: s, timeout: s.cfg.HealthTimeout, stopping: make(chan struct{})}
	if h.timeout <= 0 {
		h.timeout = 2 * time.Second
	}
	for _, m := range app.Modules() {
		if hc, ok := m.(gosei.HealthChecker); ok {
			h.checks = append(h.checks, healthCheck{name: m.Name(), check: hc.CheckHealth})
		}
	}
	return h
}

// shutdown makes every check NOT_SERVING and ends the watches.
func (h *healthServer) shutdown() {
	h.stopOnce.Do(func() { close(h.stopping) })
}

func (h *healthServer) stopped() bool {
	select {
	case <-h.stopping:
		return true
	default:
		return false
	}
}

// status runs the checks the service name stands for, concurrently and
// within one timeout.
func (h *healthServer) status(ctx context.Context, service string) (healthpb.HealthCheckResponse_ServingStatus, error) {
	checks := h.checks
	if service != "" {
		if _, served := h.s.owners[service]; !served {
			checks = nil
			for _, c := range h.checks {
				if c.name == service {
					checks = []healthCheck{c}
				}
			}
			if checks == nil && !h.isModule(service) {
				return healthpb.HealthCheckResponse_SERVICE_UNKNOWN, status.Errorf(codes.NotFound, "unknown service %q: ask for \"\" (the application), a module or a served gRPC service", service)
			}
		}
	}
	if h.stopped() {
		return healthpb.HealthCheckResponse_NOT_SERVING, nil
	}
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	failed := make([]bool, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() { failed[i] = c.check(ctx) != nil })
	}
	wg.Wait()
	for _, f := range failed {
		if f {
			return healthpb.HealthCheckResponse_NOT_SERVING, nil
		}
	}
	return healthpb.HealthCheckResponse_SERVING, nil
}

// isModule reports whether name is a module of the application; a module
// without checks is SERVING.
func (h *healthServer) isModule(name string) bool {
	for _, m := range h.s.app.Modules() {
		if m.Name() == name {
			return true
		}
	}
	return false
}

// Check implements grpc_health_v1.HealthServer.
func (h *healthServer) Check(ctx context.Context, req *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	st, err := h.status(ctx, req.GetService())
	if err != nil {
		return nil, err
	}
	return &healthpb.HealthCheckResponse{Status: st}, nil
}

// List implements grpc_health_v1.HealthServer: the status of the
// application (""), of every module with a check and of every served gRPC
// service.
func (h *healthServer) List(ctx context.Context, _ *healthpb.HealthListRequest) (*healthpb.HealthListResponse, error) {
	out := &healthpb.HealthListResponse{Statuses: map[string]*healthpb.HealthCheckResponse{}}
	names := []string{""}
	for _, c := range h.checks {
		names = append(names, c.name)
	}
	for service := range h.s.owners {
		names = append(names, service)
	}
	for _, name := range names {
		st, err := h.status(ctx, name)
		if err != nil {
			return nil, err
		}
		out.Statuses[name] = &healthpb.HealthCheckResponse{Status: st}
	}
	return out, nil
}

// Watch implements grpc_health_v1.HealthServer: it sends the status, then
// every change of it, checking every few seconds, until the client goes or
// the server stops. An unknown service is SERVICE_UNKNOWN, as the protocol
// asks of a watch.
func (h *healthServer) Watch(req *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	ctx := stream.Context()
	last := healthpb.HealthCheckResponse_ServingStatus(-1)
	ticker := time.NewTicker(healthWatchInterval)
	defer ticker.Stop()
	for {
		st, _ := h.status(ctx, req.GetService())
		if st != last {
			if err := stream.Send(&healthpb.HealthCheckResponse{Status: st}); err != nil {
				return err
			}
			last = st
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.stopping:
			if last != healthpb.HealthCheckResponse_NOT_SERVING {
				_ = stream.Send(&healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_NOT_SERVING})
			}
			return status.Error(codes.Unavailable, "the server is stopping")
		case <-ticker.C:
		}
	}
}
