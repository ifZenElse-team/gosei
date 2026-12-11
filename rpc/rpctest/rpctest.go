// Package rpctest runs a gosei application with a gRPC server for the
// duration of a test and gives the test a connection to it; and stands up
// a fake of a remote gRPC service for the test of a module that calls one.
//
//	func TestGetOrder(t *testing.T) {
//		c := rpctest.New(t, []gosei.Module{orders.New()})
//		client := ordersv1.NewOrderServiceClient(c.Conn)
//		_, err := client.Get(t.Context(), &ordersv1.GetRequest{Id: 42})
//		if d, _ := rpc.Problem(err); d.Code != "order_not_found" { … }
//	}
//
// A test calls as a user without signing in: add Auth() to the modules
// and make the call with the context of As.
//
//	c := rpctest.New(t, []gosei.Module{rpctest.Auth(), orders.New()})
//	_, err := client.Delete(c.As(t.Context(), userID, "admin"), req)
//
// The application is run for real: modules go through Init and Start, the
// server listens on a free local port, and everything is shut down when the
// test ends.
package rpctest

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/authtest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/rpc"
)

// Client is a connection to the application under test.
type Client struct {
	t testing.TB

	// Conn is connected to the gRPC server of the application: hand it to
	// the generated client of a service.
	Conn *grpc.ClientConn
	// Server is the gRPC server module of the application under test.
	Server *rpc.Server
	// App is the application under test.
	App *gosei.App
}

// New runs an application made of the given modules plus a gRPC server and
// returns a connection to it. Options configure the server. To test both
// transports of one application, add its web server to the modules and
// reach it with webtest.Connect(t, c.App, server).
func New(t testing.TB, modules []gosei.Module, opts ...rpc.Option) *Client {
	t.Helper()

	server := rpc.New(rpc.Config{Host: "127.0.0.1"}, opts...)
	app := goseitest.New()
	app.Use(modules...).Use(server)
	goseitest.Run(t, app)

	return &Client{t: t, Conn: Dial(t, server.Addr()), Server: server, App: app}
}

// Dial returns a plaintext connection to the gRPC server at addr, closed
// when the test ends.
func Dial(t testing.TB, addr string) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("rpctest: connect to %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// Auth returns the authenticator of tests (package authtest), the one
// webtest.Auth returns: add it to the modules to use As. Like any
// authenticator, it makes the methods that declare no access require a
// signed-in caller.
func Auth() *authtest.Authenticator { return authtest.New() }

// ConnAs returns a connection to the server of the application whose
// every call comes from the user with the ID and the roles, without
// signing in: hand it to a generated client. The application must have
// Auth() among its modules. It is closed when the test ends.
func (c *Client) ConnAs(userID string, roles ...string) *grpc.ClientConn {
	c.t.Helper()
	md := metadata.MD{}
	if v, _ := metadata.FromOutgoingContext(c.As(context.Background(), userID, roles...)); v != nil {
		md = v
	}
	unary := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(metadata.NewOutgoingContext(ctx, metadata.Join(md, outgoing(ctx))), method, req, reply, cc, opts...)
	}
	stream := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(metadata.NewOutgoingContext(ctx, metadata.Join(md, outgoing(ctx))), desc, cc, method, opts...)
	}
	conn, err := grpc.NewClient(c.Server.Addr(), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(unary), grpc.WithStreamInterceptor(stream))
	if err != nil {
		c.t.Fatalf("rpctest: connect to %s: %v", c.Server.Addr(), err)
	}
	c.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func outgoing(ctx context.Context) metadata.MD {
	md, _ := metadata.FromOutgoingContext(ctx)
	return md
}

// As returns a context whose calls come from the user with the ID and the
// roles, without signing in. The application must have Auth() among its
// modules; As fails the test otherwise.
func (c *Client) As(ctx context.Context, userID string, roles ...string) context.Context {
	c.t.Helper()
	var a *authtest.Authenticator
	for _, m := range c.App.Modules() {
		if v, ok := m.(*authtest.Authenticator); ok {
			a = v
		}
	}
	if a == nil {
		c.t.Fatalf("rpctest: As needs the authenticator of tests: add rpctest.Auth() to the modules of rpctest.New")
	}
	value, err := a.Value(userID, roles...)
	if err != nil {
		c.t.Fatalf("rpctest: As(%q): %v", userID, err)
	}
	return metadata.AppendToOutgoingContext(ctx, authtest.Header, value)
}
