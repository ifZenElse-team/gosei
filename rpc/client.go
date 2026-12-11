package rpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/config"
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
//
// An empty Target is "not configured": the client starts and every call
// fails. An application that cannot do without the service marks it
// required (`required:"TARGET"` on the section).
type ClientConfig struct {
	Target      string        `doc:"address of the remote gRPC server: host:port, or one target of a resolver of grpc-go (dns:///, unix:); not a list of addresses"`
	Timeout     time.Duration `default:"10s" doc:"total time of one unary call: every attempt and the waits between them; the deadline of the caller's context when that is earlier"`
	MaxAttempts int           `default:"3" doc:"attempts of a call of a method declared safe to retry (rpc.Retry in main.go); 1 turns retries off"`
	Insecure    bool          `default:"false" doc:"connect in plaintext, without TLS: for a server on the same machine, in the same pod, or behind a mesh that encrypts the traffic itself"`
	CAFile      string        `doc:"PEM file of the certificate authorities that sign the certificate of the server; empty means the system's"`
	Key         string        `secret:"true" doc:"the key of this application at the remote service (SERVICES__KEYS there), sent with every call; empty sends none"`
}

// Validate implements config.Validator: the shape of what is given. That
// the CA file can be read is checked by Start.
func (c *ClientConfig) Validate() error {
	var errs []error
	if c.Insecure && c.CAFile != "" {
		errs = append(errs, config.Invalid("CAFile", "is TLS, and INSECURE of the section is plaintext; set one of them"))
	}
	if problem := servicekey.CheckKey(c.Key); problem != "" {
		errs = append(errs, config.Invalid("Key", problem))
	}
	return errors.Join(errs...)
}

// Defaults of ClientConfig.
const (
	DefaultClientTimeout     = 10 * time.Second
	DefaultClientMaxAttempts = 3
)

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
//   - carries the key of this application at the remote service
//     (ClientConfig.Key) when one is configured, as x-service-key;
//   - when it is unary, has one deadline: ClientConfig.Timeout for all of
//     its attempts, or the deadline of its context when that is earlier —
//     a stream lives as long as its context;
//   - is logged through the application logger (grpc.client.completed),
//     one record per attempt: the client, the method, the code, the
//     latency and the attempt, never messages or metadata;
//   - is counted in the metrics of the application (grpc_client_*), when
//     a module serves them.
//
// A unary call of a method declared with Retry is tried again when it is
// answered UNAVAILABLE, up to ClientConfig.MaxAttempts times, with a
// backoff, never past its deadline.
//
// A call is never held waiting for a connection: while the other service
// cannot be reached it fails UNAVAILABLE at once. The connection is made
// again with a backoff of at most 5 seconds, and at once when a call finds
// it failed (at most every 100 ms), so that the calls after the service
// returns reach it. Any other call is not retried: grpc-go
// resends by itself only what never reached the server (transparent
// retry), and anything else may have been applied.
//
// The error of a unary call carries the gRPC status (status.Code,
// rpc.Problem read it) and the problem the HTTP server answers when a
// handler returns it as it is: see CallProblem.
//
// A Client is a gosei module ("grpcclient.<name>"). Registered with
// app.Use, it logs through the application logger and closes the
// connection when the application stops. Not registered — in a unit test —
// it works the same, logs nothing and is closed with Close.
type Client struct {
	name        string
	timeout     time.Duration
	maxAttempts int
	retry       map[string]bool // full methods safe to retry
	key         string
	conn        *grpc.ClientConn
	err         error
	unset       bool // no target: not configured, which does not fail the start
	log         atomic.Pointer[slog.Logger]
	app         *gosei.App
	metrics     *clientMetrics

	closeOnce sync.Once
	closeErr  error

	lastReconnect atomic.Int64 // unix nanoseconds of the last reconnect a call asked for
}

// ClientOption customises a Client.
type ClientOption func(*clientOptions)

type clientOptions struct {
	retry []string
	dial  []grpc.DialOption
}

// Retry declares the methods of the remote service that are safe to call
// again — applying one twice is applying it once: a read, or a write with
// a key of idempotency in its request —, by their full names, which the
// generated code declares:
//
//	billing := rpc.NewClient("billing", cfg.Billing, rpc.Retry(
//		billingv1.BillingService_Quote_FullMethodName,
//		billingv1.BillingService_Authorize_FullMethodName, // the request carries its key
//	))
//
// A call of such a method answered UNAVAILABLE — the server is not there,
// is stopping, or says so — is tried again (see Client). It panics on a name
// that is not a full method name ("/package.Service/Method").
func Retry(methods ...string) ClientOption {
	for _, m := range methods {
		service, name := splitMethod(m)
		if !strings.HasPrefix(m, "/") || service == "unknown" || service == "" || name == "" {
			panic(fmt.Sprintf("rpc.Retry(%q): name a method by its full name, /package.Service/Method — the <Service>_<Method>_FullMethodName constant of the generated code", m))
		}
	}
	return func(o *clientOptions) { o.retry = append(o.retry, methods...) }
}

// WithDialOptions adds options of grpc-go to the connection, for what the
// client does not cover: interceptors of your own
// (grpc.WithChainUnaryInterceptor, which run inside those of the client,
// once per attempt), a policy of load balancing
// (grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`)
// with a dns:/// target), credentials per call
// (grpc.WithPerRPCCredentials), a client certificate (in place of
// INSECURE and CA_FILE: grpc.WithTransportCredentials). They are applied
// after the client's own.
func WithDialOptions(opts ...grpc.DialOption) ClientOption {
	return func(o *clientOptions) { o.dial = append(o.dial, opts...) }
}

// NewClient returns a client of the remote service name ("orders"): the
// name is in the name of the module and in every log record (client). It
// panics when name is empty. No connection is opened until the first call;
// an invalid configuration fails Start — the start of the application —
// and every call, and a configuration without a target every call.
func NewClient(name string, cfg ClientConfig, opts ...ClientOption) *Client {
	if name == "" {
		panic(`rpc: NewClient needs the name of the remote service, e.g. rpc.NewClient("orders", cfg.Orders)`)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultClientTimeout
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultClientMaxAttempts
	}
	var o clientOptions
	for _, opt := range opts {
		opt(&o)
	}
	c := &Client{name: name, timeout: cfg.Timeout, maxAttempts: cfg.MaxAttempts, retry: map[string]bool{}, key: cfg.Key, metrics: newClientMetrics(name)}
	for _, m := range o.retry {
		c.retry[m] = true
	}
	c.log.Store(slog.New(slog.DiscardHandler))

	creds, err := transportCredentials(name, cfg)
	if err == nil && servicekey.CheckKey(cfg.Key) != "" {
		// The key is never quoted.
		err = fmt.Errorf("rpc: the KEY of the client of %q %s", name, servicekey.CheckKey(cfg.Key))
	}
	if err != nil {
		c.err, c.unset = err, cfg.Target == ""
		return c
	}
	dial := append([]grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: reconnectBackoff}),
		grpc.WithChainUnaryInterceptor(c.unary),
		grpc.WithChainStreamInterceptor(c.stream),
	}, o.dial...)
	c.conn, err = grpc.NewClient(cfg.Target, dial...)
	if err == nil {
		err = checkTarget(c.conn)
	}
	if err != nil {
		c.err = fmt.Errorf("rpc: the target of %q (%s) %v; set TARGET of its configuration section to host:port, or a target of a resolver of grpc-go", name, cfg.Target, err)
	}
	return c
}

// checkTarget refuses what grpc-go accepts and every call then fails on: a
// target that falls to the DNS resolver — no scheme, or one grpc-go has
// no resolver for, such as ipv4: — and is not an address it resolves.
func checkTarget(conn *grpc.ClientConn) error {
	u, err := url.Parse(conn.CanonicalTarget())
	if err != nil || u.Scheme != "dns" {
		return nil // another resolver, of grpc-go or given in WithDialOptions
	}
	endpoint := resolver.Target{URL: *u}.Endpoint()
	if strings.Contains(endpoint, ",") {
		return errors.New("is neither host:port nor a target of a resolver of grpc-go (dns, unix, passthrough); a list of addresses is not one: give a DNS name that resolves to every instance, with round_robin")
	}
	if _, err := netip.ParseAddr(endpoint); err == nil {
		return nil
	}
	if _, port, err := net.SplitHostPort(endpoint); err == nil && port != "" {
		return nil
	}
	if _, _, err := net.SplitHostPort(endpoint + ":443"); err == nil {
		return nil // no port: grpc-go dials 443
	}
	return errors.New("is neither host:port nor a target of a resolver of grpc-go (dns, unix, passthrough)")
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

// Init takes the logger of the application.
func (c *Client) Init(app *gosei.App) error {
	c.app = app
	c.log.Store(app.Logger())
	return nil
}

// Start fails when the configuration is invalid: plaintext and TLS at
// once, a CA file that cannot be read or holds no certificate, a target
// that is not one, a malformed key. A client without a target starts; its
// calls fail. It registers the metrics of the client with the module that
// serves metrics, when there is one.
func (c *Client) Start(ctx context.Context) error {
	if c.err != nil && !c.unset {
		return c.err
	}
	c.metrics.register(ctx, c.app, c.log.Load())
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

// outgoing adds the IDs of the context, and the key of the client, to the
// metadata of a call.
func (c *Client) outgoing(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	var pairs []string
	if c.key != "" && len(md.Get(MetadataServiceKey)) == 0 {
		pairs = append(pairs, MetadataServiceKey, c.key)
	}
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
	ctx = c.outgoing(ctx)
	// One deadline for every attempt: the timeout of the client, or the
	// deadline of the caller when it is earlier.
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	start := time.Now()
	retry := c.retry[method]
	for attempt := 1; ; attempt++ {
		started := time.Now()
		err := invoker(ctx, method, req, reply, cc, opts...)
		wait, again := time.Duration(0), false
		if retry && attempt < c.maxAttempts {
			wait, again = retryAfter(ctx, err, attempt)
		}
		c.reconnect(cc, err)
		c.logCall(ctx, method, err, time.Since(started), attempt, wait, again)
		if !again {
			c.metrics.observe(method, err, time.Since(start))
			return callErr(err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			c.metrics.observe(method, err, time.Since(start))
			return callErr(err)
		}
	}
}

// Backoff between attempts, as the HTTP client's: the wait before attempt
// n+1 is drawn from [d/2, d) with d = minBackoff·2^(n-1), at most
// maxBackoff.
const (
	minBackoff = 100 * time.Millisecond
	maxBackoff = 2 * time.Second
)

// The connection is made again after a failure with grpc-go's backoff
// (BaseDelay·1.6ⁿ, ±20%), from the backoff of the retries up to
// reconnectMaxDelay — not grpc-go's two minutes, which leave a caller
// answering 503 for tens of seconds after the other service is back.
var reconnectBackoff = backoff.Config{
	BaseDelay:  minBackoff,
	Multiplier: backoff.DefaultConfig.Multiplier,
	Jitter:     backoff.DefaultConfig.Jitter,
	MaxDelay:   reconnectMaxDelay,
}

const reconnectMaxDelay = 5 * time.Second

// reconnect makes a call that found no connection — UNAVAILABLE said by
// grpc-go, not answered by a server, which sends details — start a new one
// at once instead of after the rest of the backoff, so that the next
// attempt, or the next call, reaches a service that is back. It does so at
// most once per minBackoff, so that a service that stays down is not
// dialled at the rate of the calls.
func (c *Client) reconnect(cc *grpc.ClientConn, err error) {
	if status.Code(err) != codes.Unavailable || len(status.Convert(err).Details()) > 0 {
		return
	}
	now := time.Now().UnixNano()
	last := c.lastReconnect.Load()
	if now-last < int64(minBackoff) || !c.lastReconnect.CompareAndSwap(last, now) {
		return
	}
	cc.ResetConnectBackoff()
}

// retryAfter decides whether a call of a method safe to retry that ended
// with err is tried again, and after what wait: UNAVAILABLE only, and never
// when the wait would pass the deadline.
func retryAfter(ctx context.Context, err error, attempt int) (time.Duration, bool) {
	if status.Code(err) != codes.Unavailable || ctx.Err() != nil {
		return 0, false
	}
	d := minBackoff << (attempt - 1)
	if d > maxBackoff || d <= 0 {
		d = maxBackoff
	}
	wait := d/2 + rand.N(d/2)
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
		return 0, false
	}
	return wait, true
}

func (c *Client) stream(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	ctx = c.outgoing(ctx)
	start := time.Now()
	s, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		c.reconnect(cc, err)
		c.logCall(ctx, method, err, time.Since(start), 1, 0, false)
		c.metrics.observe(method, err, time.Since(start))
		return nil, err
	}
	return &loggedStream{ClientStream: s, done: func(err error) {
		c.logCall(ctx, method, err, time.Since(start), 1, 0, false)
		c.metrics.observe(method, err, time.Since(start))
	}}, nil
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

// logCall writes the record of one attempt. A call the server answered is
// information whatever its code — what a NOT_FOUND means is for the caller
// to decide —, except the codes of a failure of the server or of the way to
// it; a call its caller cancelled, and an attempt that is tried again, are
// warnings.
func (c *Client) logCall(ctx context.Context, method string, err error, latency time.Duration, attempt int, wait time.Duration, retry bool) {
	code := status.Code(err)
	service, name := splitMethod(method)
	attrs := []slog.Attr{
		slog.String("client", c.name),
		slog.String("grpc_service", service),
		slog.String("grpc_method", name),
		slog.String("code", code.String()),
		slog.Int64("latency_ms", latency.Milliseconds()),
		slog.Int("attempt", attempt),
	}
	msg, level := "grpc.client.completed", slog.LevelInfo
	switch code {
	case codes.OK:
	case codes.Canceled:
		msg, level = "grpc.client.failed", slog.LevelWarn
	case codes.Internal, codes.Unknown, codes.DataLoss, codes.Unavailable, codes.DeadlineExceeded:
		msg, level = "grpc.client.failed", slog.LevelError
	}
	if retry {
		level = slog.LevelWarn
		attrs = append(attrs, slog.Int64("retry_in_ms", wait.Milliseconds()))
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", status.Convert(err).Message()))
	}
	c.log.Load().LogAttrs(ctx, level, msg, attrs...)
}
