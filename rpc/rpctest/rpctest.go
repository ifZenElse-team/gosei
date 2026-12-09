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
// The application is run for real: modules go through Init and Start, the
// server listens on a free local port, and everything is shut down when the
// test ends.
package rpctest

import (
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/rpc"
)

// Client is a connection to the application under test.
type Client struct {
	// Conn is connected to the gRPC server of the application: hand it to
	// the generated client of a service.
	Conn *grpc.ClientConn
	// Server is the gRPC server module of the application under test.
	Server *rpc.Server
	// App is the application under test.
	App *gosei.App
}

// New runs an application made of the given modules plus a gRPC server and
// returns a connection to it. Options configure the server. Add a web
// server to the modules to test both transports of one application.
func New(t testing.TB, modules []gosei.Module, opts ...rpc.Option) *Client {
	t.Helper()

	server := rpc.New(rpc.Config{Host: "127.0.0.1"}, opts...)
	app := goseitest.New()
	app.Use(modules...).Use(server)
	goseitest.Run(t, app)

	return &Client{Conn: Dial(t, server.Addr()), Server: server, App: app}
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
