package rpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
)

// ClientConfig is the configuration of a Client. Embed it as a section of
// the application config, one per remote service:
//
//	type Config struct {
//		App    gosei.Config
//		Orders rpc.ClientConfig // ORDERS__TARGET, ORDERS__INSECURE, …
//	}
//
// The connection is TLS, verified against the system's certificate
// authorities (or CAFile), unless Insecure is set: plaintext is a
// deliberate setting, never a default.
type ClientConfig struct {
	Target   string        `doc:"address of the remote gRPC server: host:port, or a gRPC target such as dns:///orders:9090"`
	Timeout  time.Duration `default:"10s" doc:"deadline of a unary call whose context has none"`
	Insecure bool          `default:"false" doc:"connect in plaintext, without TLS: for a server on the same machine, in the same pod, or behind a mesh that encrypts the traffic itself"`
	CAFile   string        `doc:"PEM file of the certificate authorities that sign the certificate of the server; empty means the system's"`
}

// DefaultClientTimeout is used when ClientConfig.Timeout is not set.
const DefaultClientTimeout = 10 * time.Second

// Client is a connection to one remote gRPC service. It is a
// grpc.ClientConnInterface, so a generated client takes it as it is:
//
//	orders := rpc.NewClient("orders", cfg.Orders)
//	app.Use(orders, shipping.New(ordersv1.NewOrderServiceClient(orders)))
//
// Every call:
//
//   - carries the IDs of the context: the request ID as x-request-id and a
//     W3C trace ID as traceparent (MetadataRequestID, MetadataTraceparent),
//     the metadata the server of this package reads; inside an HTTP
//     handler, a gRPC handler or an event handler alike, since all of them
//     have the IDs in their context;
//   - gets the deadline ClientConfig.Timeout when it is unary and its
//     context has none — a stream lives as long as its context;
//   - is logged through the application logger (grpc.client.completed):
//     the client, the method, the code and the latency, never messages.
//
// A call is not retried: grpc-go resends by itself only what never reached
// the server (transparent retry), and anything else may have been
// applied.
//
// A Client is a gosei module ("grpcclient.<name>"). Registered with
// app.Use, it logs through the application logger and closes the
// connection when the application stops. Not registered — in a unit test —
// it works the same, logs nothing and is closed with Close.
type Client struct {
	name    string
	timeout time.Duration
	conn    *grpc.ClientConn
	err     error
	log     atomic.Pointer[slog.Logger]

	closeOnce sync.Once
	closeErr  error
}

// NewClient returns a client of the remote service name ("orders"): the
// name is in the name of the module and in every log record (client). It
// panics when name is empty. No connection is opened until the first call;
// an invalid configuration fails Init — the start of the application — and
// every call.
func NewClient(name string, cfg ClientConfig) *Client {
	if name == "" {
		panic(`rpc: NewClient needs the name of the remote service, e.g. rpc.NewClient("orders", cfg.Orders)`)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultClientTimeout
	}
	c := &Client{name: name, timeout: cfg.Timeout}
	c.log.Store(slog.New(slog.DiscardHandler))

	creds, err := transportCredentials(name, cfg)
	if err != nil {
		c.err = err
		return c
	}
	c.conn, err = grpc.NewClient(cfg.Target,
		grpc.WithTransportCredentials(creds),
		grpc.WithChainUnaryInterceptor(c.unary),
		grpc.WithChainStreamInterceptor(c.stream),
	)
	if err != nil {
		c.err = fmt.Errorf("rpc: the target of %q (%s) is not a gRPC target: %v; set TARGET of its configuration section to host:port", name, cfg.Target, err)
	}
	return c
}

// transportCredentials is TLS unless the configuration says plaintext in
// so many words, and refuses a configuration that says both.
func transportCredentials(name string, cfg ClientConfig) (credentials.TransportCredentials, error) {
	if cfg.Target == "" {
		return nil, fmt.Errorf("rpc: the client of %q has no target; set TARGET of its configuration section to host:port of the server", name)
	}
	if cfg.Insecure {
		if cfg.CAFile != "" {
			return nil, fmt.Errorf("rpc: the client of %q is configured both for plaintext (INSECURE) and for TLS (CA_FILE); set one of them", name)
		}
		return insecure.NewCredentials(), nil
	}
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("rpc: the client of %q cannot read its CA_FILE: %w", name, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("rpc: the CA_FILE of the client of %q (%s) holds no PEM certificate", name, cfg.CAFile)
		}
		conf.RootCAs = pool
	}
	return credentials.NewTLS(conf), nil
}

// Name implements gosei.Module: "grpcclient.<name>".
func (c *Client) Name() string { return "grpcclient." + c.name }

// Init takes the logger of the application and fails when the
// configuration is invalid.
func (c *Client) Init(app *gosei.App) error {
	if c.err != nil {
		return c.err
	}
	c.log.Store(app.Logger())
	return nil
}

// Stop closes the connection: calls still running end with CANCELLED.
func (c *Client) Stop(context.Context) error { return c.Close() }

// Close closes the connection. It is safe to call more than once.
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	c.closeOnce.Do(func() { c.closeErr = c.conn.Close() })
	return c.closeErr
}

// Conn returns the underlying connection, nil when the configuration is
// invalid.
func (c *Client) Conn() *grpc.ClientConn { return c.conn }

// Invoke implements grpc.ClientConnInterface.
func (c *Client) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if c.err != nil {
		return c.err
	}
	return c.conn.Invoke(ctx, method, args, reply, opts...)
}

// NewStream implements grpc.ClientConnInterface.
func (c *Client) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.conn.NewStream(ctx, desc, method, opts...)
}

// outgoing adds the IDs of the context to the metadata of a call.
func outgoing(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	var pairs []string
	if id := logger.RequestID(ctx); id != "" && len(md.Get(MetadataRequestID)) == 0 {
		pairs = append(pairs, MetadataRequestID, id)
	}
	if tp, ok := logger.Traceparent(logger.TraceID(ctx)); ok && len(md.Get(MetadataTraceparent)) == 0 {
		pairs = append(pairs, MetadataTraceparent, tp)
	}
	if len(pairs) == 0 {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, pairs...)
}

func (c *Client) unary(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	ctx = outgoing(ctx)
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	start := time.Now()
	err := invoker(ctx, method, req, reply, cc, opts...)
	c.logCall(ctx, method, err, time.Since(start))
	return err
}

func (c *Client) stream(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	ctx = outgoing(ctx)
	start := time.Now()
	s, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		c.logCall(ctx, method, err, time.Since(start))
		return nil, err
	}
	return &loggedStream{ClientStream: s, done: func(err error) { c.logCall(ctx, method, err, time.Since(start)) }}, nil
}

// loggedStream logs its call once it ends: when a receive returns the end
// of the stream or an error.
type loggedStream struct {
	grpc.ClientStream
	once sync.Once
	done func(error)
}

func (s *loggedStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if err != nil {
		end := err
		if errors.Is(err, io.EOF) {
			end = nil
		}
		s.once.Do(func() { s.done(end) })
	}
	return err
}

// logCall writes the record of one call. A call the server answered is
// information whatever its code — what a NOT_FOUND means is for the caller
// to decide —, except the codes of a failure of the server or of the way to
// it; a call its caller cancelled is a warning.
func (c *Client) logCall(ctx context.Context, method string, err error, latency time.Duration) {
	code := status.Code(err)
	service, name := splitMethod(method)
	attrs := []slog.Attr{
		slog.String("client", c.name),
		slog.String("grpc_service", service),
		slog.String("grpc_method", name),
		slog.String("code", code.String()),
		slog.Int64("latency_ms", latency.Milliseconds()),
	}
	msg, level := "grpc.client.completed", slog.LevelInfo
	switch code {
	case codes.OK:
	case codes.Canceled:
		msg, level = "grpc.client.failed", slog.LevelWarn
	case codes.Internal, codes.Unknown, codes.DataLoss, codes.Unavailable, codes.DeadlineExceeded:
		msg, level = "grpc.client.failed", slog.LevelError
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", status.Convert(err).Message()))
	}
	c.log.Load().LogAttrs(ctx, level, msg, attrs...)
}
