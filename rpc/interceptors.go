package rpc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/logger"
)

// The metadata keys that carry the IDs of the context between services:
// the HTTP headers of package logger, lower-cased as gRPC metadata keys
// are.
var (
	MetadataRequestID   = strings.ToLower(logger.HeaderRequestID)
	MetadataTraceparent = strings.ToLower(logger.HeaderTraceparent)
)

// MetadataServiceKey is the metadata key that carries the key of the
// calling service (ClientConfig.Key): servicekey.Header, lower-cased.
var MetadataServiceKey = strings.ToLower(servicekey.Header)

// withIDs reads the request ID and the trace ID of the incoming metadata
// into the context: a sane request ID is kept and any other replaced by a
// new one, the trace ID of a valid W3C traceparent is taken and none is
// made up — exactly as the HTTP server does with its headers.
func withIDs(ctx context.Context) (context.Context, string) {
	md, _ := metadata.FromIncomingContext(ctx)
	id := first(md, MetadataRequestID)
	if !logger.ValidRequestID(id) {
		id = newRequestID()
	}
	ctx = logger.WithRequestID(ctx, id)
	if trace, ok := logger.TraceIDFromTraceparent(first(md, MetadataTraceparent)); ok {
		ctx = logger.WithTraceID(ctx, trace)
	}
	return ctx, id
}

func first(md metadata.MD, key string) string {
	if v := md.Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

// newRequestID returns a random UUID (version 4), the form of the request
// IDs the HTTP server generates.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (s *Server) unaryRequestID(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx, id := withIDs(ctx)
	// The client can quote the ID to support; it comes with the headers.
	_ = grpc.SetHeader(ctx, metadata.Pairs(MetadataRequestID, id))
	return handler(ctx, req)
}

func (s *Server) streamRequestID(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx, id := withIDs(ss.Context())
	_ = ss.SetHeader(metadata.Pairs(MetadataRequestID, id))
	return handler(srv, &contextStream{ServerStream: ss, ctx: ctx})
}

// contextStream is a server stream with the context of the interceptors.
type contextStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (c *contextStream) Context() context.Context { return c.ctx }

// statusFor is the status a call that ended with err is answered with
// (see StatusOf). An error of a call whose deadline passed, or that its
// client cancelled, is that, whatever the service made of it: a query
// interrupted by the end of the call is not a failure of the server. A
// deadline that has passed wins over a cancellation, which is how the
// server may first learn of it.
func (s *Server) statusFor(ctx context.Context, err error) *status.Status {
	st := StatusOf(err, s.domain, logger.RequestID(ctx))
	if err == nil || ctx.Err() == nil {
		return st
	}
	switch st.Code() {
	case codes.Internal, codes.Unknown, codes.Canceled, codes.DeadlineExceeded:
	default:
		return st
	}
	ended := ctx.Err()
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		ended = context.DeadlineExceeded
	}
	if errors.Is(ended, context.Canceled) || errors.Is(ended, context.DeadlineExceeded) {
		st = StatusOf(ended, s.domain, logger.RequestID(ctx))
	}
	return st
}

func (s *Server) unaryAccessLog(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	start := time.Now()
	resp, err := handler(ctx, req)
	st := s.statusFor(ctx, err)
	s.logCall(ctx, info.FullMethod, "unary", st, err, time.Since(start))
	if err != nil {
		return nil, st.Err()
	}
	return resp, nil
}

func (s *Server) streamAccessLog(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	start := time.Now()
	err := handler(srv, ss)
	ctx := ss.Context()
	st := s.statusFor(ctx, err)
	s.logCall(ctx, info.FullMethod, streamKind(info), st, err, time.Since(start))
	if err != nil {
		return st.Err()
	}
	return nil
}

func streamKind(info *grpc.StreamServerInfo) string {
	switch {
	case info.IsClientStream && info.IsServerStream:
		return "bidi_stream"
	case info.IsClientStream:
		return "client_stream"
	}
	return "server_stream"
}

// splitMethod splits "/orders.v1.OrderService/Get" into the service and
// the method.
func splitMethod(full string) (service, method string) {
	full = strings.TrimPrefix(full, "/")
	if i := strings.LastIndex(full, "/"); i >= 0 {
		return full[:i], full[i+1:]
	}
	return "unknown", full
}

// logCall writes the record of one call: never its messages or metadata.
// A failure of the server is an error; a deadline that passed a warning;
// the rest — a refused request, a cancelled call — the normal course of
// things.
func (s *Server) logCall(ctx context.Context, fullMethod, kind string, st *status.Status, err error, dur time.Duration) {
	service, method := splitMethod(fullMethod)
	attrs := []slog.Attr{
		slog.String("grpc_service", service),
		slog.String("grpc_method", method),
		slog.String("type", kind),
		slog.String("code", st.Code().String()),
		slog.Int64("latency_ms", dur.Milliseconds()),
	}
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		attrs = append(attrs, slog.String("peer", p.Addr.String()))
	}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if ua := first(md, "user-agent"); ua != "" {
			attrs = append(attrs, slog.String("user_agent", ua))
		}
	}
	if s.cfg.SlowThreshold > 0 && dur >= s.cfg.SlowThreshold {
		attrs = append(attrs, slog.Bool("slow", true))
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	s.log.LogAttrs(ctx, levelFor(st.Code()), "grpc.request.completed", attrs...)
}

func levelFor(c codes.Code) slog.Level {
	switch c {
	case codes.Internal, codes.Unknown, codes.DataLoss, codes.Unavailable:
		return slog.LevelError
	case codes.DeadlineExceeded:
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

func (s *Server) unaryRecovery(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = s.recovered(ctx, info.FullMethod, r)
		}
	}()
	return handler(ctx, req)
}

func (s *Server) streamRecovery(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = s.recovered(ss.Context(), info.FullMethod, r)
		}
	}()
	return handler(srv, ss)
}

// recovered logs a panic with its stack, counts it and returns the error
// the call ends with: an internal error, whose text stays in the log.
func (s *Server) recovered(ctx context.Context, fullMethod string, r any) error {
	service, method := splitMethod(fullMethod)
	s.log.LogAttrs(ctx, slog.LevelError, "grpc.panic.recovered",
		slog.String("panic", fmt.Sprint(r)),
		slog.String("grpc_service", service),
		slog.String("grpc_method", method),
		slog.String("stack", string(debug.Stack())),
	)
	s.metrics.panics.Inc()
	return fmt.Errorf("panic: %v", r)
}
