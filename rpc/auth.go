package rpc

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
)

// Access is who may call a gRPC method: Public, SignedIn or Role — the
// declarations of web, for gRPC. A module declares the access of a service
// where it registers it, with With: a default for the service and the
// methods that differ from it.
//
//	func (m *Module) Services(r *rpc.Registrar) {
//		ordersv1.RegisterOrderServiceServer(r.With(rpc.SignedIn(),
//			rpc.Method("Get", rpc.Public()),
//			rpc.Method("Delete", rpc.Role("admin")),
//		), m.grpc)
//	}
//
// The secure default is web's: a method whose service declares nothing
// requires a signed-in user as soon as the application has an
// authenticator (a module implementing auth.Authenticator), and is public
// in an application without one.
//
// The identity of a call is established by the same authenticators as the
// HTTP requests, from the metadata of the call and the address of its peer
// (auth.Resolve): the gateway headers arrive as metadata; the session
// cookie of own accounts does not apply to gRPC, and its authenticator
// simply finds none. The access is checked before the handler; a refusal
// is UNAUTHENTICATED or PERMISSION_DENIED with the errorCode
// "unauthenticated" or "forbidden" as the reason of the ErrorInfo. The
// health service and reflection are never checked.
type Access struct{ rule accessRule }

type accessKind int

const (
	accessPublic accessKind = iota + 1
	accessSignedIn
	accessRole
)

type accessRule struct {
	kind  accessKind
	roles []string
}

func (r accessRule) String() string {
	switch r.kind {
	case accessPublic:
		return "public"
	case accessSignedIn:
		return "signed-in"
	case accessRole:
		return "role:" + strings.Join(r.roles, "|")
	}
	return "?"
}

// Public declares a method anyone may call, with an identity or without
// one; the handler still sees the identity of a caller who has one.
func Public() Access { return Access{accessRule{kind: accessPublic}} }

// SignedIn declares a method for signed-in callers, whatever their roles.
func SignedIn() Access { return Access{accessRule{kind: accessSignedIn}} }

// Role declares a method for signed-in callers with any of the roles. It
// panics on no role or an invalid one.
func Role(roles ...string) Access {
	if len(roles) == 0 {
		panic("rpc.Role: name at least one role")
	}
	if err := auth.CheckRoles(roles); err != nil {
		panic("rpc.Role: " + err.Error())
	}
	return Access{accessRule{kind: accessRole, roles: auth.NormalizeRoles(roles)}}
}

// MethodAccess is the access of one method of a service, given to With.
type MethodAccess struct {
	method string
	access Access
}

// Method declares the access of one method of the service, by its name in
// the proto file ("Get"), overriding the default of the service.
func Method(name string, a Access) MethodAccess { return MethodAccess{method: name, access: a} }

// With returns a registrar whose services are registered with the access
// declared here: service, the default of every method, and methods, the
// ones that differ. Registering a service with a method that it does not
// have panics: a misspelt name must not leave the method at the default.
func (r *Registrar) With(service Access, methods ...MethodAccess) *Registrar {
	if service.rule.kind == 0 {
		panic("rpc.Registrar.With: declare the access of the service with rpc.Public(), rpc.SignedIn() or rpc.Role(…)")
	}
	byMethod := map[string]accessRule{}
	for _, m := range methods {
		if m.access.rule.kind == 0 {
			panic(fmt.Sprintf("rpc.Method(%q): declare its access with rpc.Public(), rpc.SignedIn() or rpc.Role(…)", m.method))
		}
		if _, dup := byMethod[m.method]; dup {
			panic(fmt.Sprintf("rpc.Method(%q) is declared twice", m.method))
		}
		byMethod[m.method] = m.access.rule
	}
	rule := service.rule
	return &Registrar{s: r.s, module: r.module, access: &serviceAccess{service: rule, methods: byMethod}}
}

// serviceAccess is what With declares for the services of a registrar.
type serviceAccess struct {
	service accessRule
	methods map[string]accessRule
}

// declare records the access of every method of a service as it is
// registered.
func (r *Registrar) declare(desc *grpc.ServiceDesc) {
	if r.access == nil {
		return
	}
	var names []string
	for _, m := range desc.Methods {
		names = append(names, m.MethodName)
	}
	for _, m := range desc.Streams {
		names = append(names, m.StreamName)
	}
	for name := range r.access.methods {
		if !slices.Contains(names, name) {
			panic(fmt.Sprintf("rpc: the service %s has no method %q (it has %s)", desc.ServiceName, name, strings.Join(names, ", ")))
		}
	}
	for _, name := range names {
		rule := r.access.service
		if m, ok := r.access.methods[name]; ok {
			rule = m
		}
		r.s.access["/"+desc.ServiceName+"/"+name] = rule
	}
}

// collectAuthenticators finds the modules that implement
// auth.Authenticator, in registration order, as the HTTP server does.
func (s *Server) collectAuthenticators(app *gosei.App) error {
	s.authenticators = nil
	seen := map[string]bool{}
	for _, m := range app.Modules() {
		a, ok := m.(auth.Authenticator)
		if !ok {
			continue
		}
		sc := a.Scheme()
		if err := sc.Validate(); err != nil {
			return fmt.Errorf("rpc: module %q: %w", m.Name(), err)
		}
		if seen[sc.Name] {
			return fmt.Errorf("rpc: two authenticators have the scheme %q; each way of signing in is registered once", sc.Name)
		}
		seen[sc.Name] = true
		s.authenticators = append(s.authenticators, a)
	}
	return nil
}

// ruleFor is the access of a method: declared, or the default.
func (s *Server) ruleFor(fullMethod string) accessRule {
	if r, ok := s.access[fullMethod]; ok {
		return r
	}
	if len(s.authenticators) > 0 {
		return accessRule{kind: accessSignedIn}
	}
	return accessRule{kind: accessPublic}
}

// unchecked reports whether a method is never behind authentication: the
// health service and reflection.
func unchecked(fullMethod string) bool {
	service, _ := splitMethod(fullMethod)
	return service == grpc_health_v1.Health_ServiceDesc.ServiceName || strings.HasPrefix(service, "grpc.reflection.")
}

// metadataRequest is a call as an authenticator sees it: its metadata for
// headers (keys are lower case), no cookies, the address of the peer.
type metadataRequest struct {
	md   metadata.MD
	peer string
}

func (r metadataRequest) Header(name string) string { return first(r.md, strings.ToLower(name)) }
func (r metadataRequest) Cookie(string) string      { return "" }
func (r metadataRequest) RemoteAddr() string        { return r.peer }

// authorize establishes the identity of a call and checks the access of
// its method. It returns the context with the identity, or the refusal.
func (s *Server) authorize(ctx context.Context, fullMethod string) (context.Context, error) {
	if unchecked(fullMethod) {
		return ctx, nil
	}
	if len(s.authenticators) > 0 {
		md, _ := metadata.FromIncomingContext(ctx)
		req := metadataRequest{md: md}
		if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
			req.peer = p.Addr.String()
			if host, _, err := net.SplitHostPort(req.peer); err == nil {
				req.peer = host
			}
		}
		id, _, err := auth.Resolve(ctx, s.authenticators, req)
		if err != nil {
			return ctx, err
		}
		if id != nil {
			ctx = auth.With(ctx, *id)
		}
	}
	rule := s.ruleFor(fullMethod)
	if rule.kind == accessPublic {
		return ctx, nil
	}
	id, ok := auth.From(ctx)
	if !ok {
		return ctx, auth.ErrUnauthenticated
	}
	if rule.kind == accessRole && !id.HasRole(rule.roles...) {
		return ctx, auth.Deny("this needs the role " + strings.Join(rule.roles, " or "))
	}
	return ctx, nil
}

func (s *Server) unaryAuth(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx, err := s.authorize(ctx, info.FullMethod)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

func (s *Server) streamAuth(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx, err := s.authorize(ss.Context(), info.FullMethod)
	if err != nil {
		return err
	}
	return handler(srv, &contextStream{ServerStream: ss, ctx: ctx})
}
