package rpc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	testpb "google.golang.org/grpc/interop/grpc_testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/rpc"
	"github.com/ifzenelse-team/gosei/rpc/rpctest"
)

const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"

// logBuffer collects the JSON records of a logger written from several
// goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// records returns the records whose message starts with prefix.
func (b *logBuffer) records(t *testing.T, prefix string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("a log line is not JSON: %v\n%s", err, line)
		}
		if msg, _ := rec["msg"].(string); strings.HasPrefix(msg, prefix) {
			out = append(out, rec)
		}
	}
	return out
}

// waitRecords waits until there are n records with the prefix: the access
// log is written after the answer has left.
func (b *logBuffer) waitRecords(t *testing.T, prefix string, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		recs := b.records(t, prefix)
		if len(recs) >= n || time.Now().After(deadline) {
			if len(recs) < n {
				t.Fatalf("%d records %q, want %d:\n%s", len(recs), prefix, n, b.String())
			}
			return recs
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// seen is what a handler found in its context.
type seen struct {
	requestID string
	traceID   string
}

// service is the test service of grpc-go, served by a module. Every
// method runs handle, which decides how the call ends.
type service struct {
	testpb.UnimplementedTestServiceServer

	mu     sync.Mutex
	seen   []seen
	handle func(ctx context.Context) error
}

func (s *service) Name() string { return "testing" }

func (s *service) Services(r *rpc.Registrar) { testpb.RegisterTestServiceServer(r, s) }

func (s *service) run(ctx context.Context) error {
	s.mu.Lock()
	s.seen = append(s.seen, seen{logger.RequestID(ctx), logger.TraceID(ctx)})
	handle := s.handle
	s.mu.Unlock()
	if handle == nil {
		return nil
	}
	return handle(ctx)
}

func (s *service) last() seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[len(s.seen)-1]
}

func (s *service) UnaryCall(ctx context.Context, req *testpb.SimpleRequest) (*testpb.SimpleResponse, error) {
	if err := s.run(ctx); err != nil {
		return nil, err
	}
	return &testpb.SimpleResponse{Payload: &testpb.Payload{Body: req.GetPayload().GetBody()}}, nil
}

func (s *service) StreamingOutputCall(_ *testpb.StreamingOutputCallRequest, stream grpc.ServerStreamingServer[testpb.StreamingOutputCallResponse]) error {
	if err := s.run(stream.Context()); err != nil {
		return err
	}
	return stream.Send(&testpb.StreamingOutputCallResponse{})
}

func (s *service) StreamingInputCall(stream grpc.ClientStreamingServer[testpb.StreamingInputCallRequest, testpb.StreamingInputCallResponse]) error {
	for {
		if _, err := stream.Recv(); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
	}
	if err := s.run(stream.Context()); err != nil {
		return err
	}
	return stream.SendAndClose(&testpb.StreamingInputCallResponse{})
}

func (s *service) FullDuplexCall(stream grpc.BidiStreamingServer[testpb.StreamingOutputCallRequest, testpb.StreamingOutputCallResponse]) error {
	if err := s.run(stream.Context()); err != nil {
		return err
	}
	for {
		if _, err := stream.Recv(); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if err := stream.Send(&testpb.StreamingOutputCallResponse{}); err != nil {
			return err
		}
	}
}

// app runs an application named "shop" made of the modules and a gRPC
// server, logging into the returned buffer, and returns the server.
func app(t *testing.T, cfg rpc.Config, modules ...gosei.Module) (*rpc.Server, *logBuffer) {
	t.Helper()
	cfg.Host = "127.0.0.1"
	server := rpc.New(cfg)
	logs := &logBuffer{}
	a := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Service: "shop", Level: slog.LevelDebug, Output: logs})))
	a.Use(modules...).Use(server)
	goseitest.Run(t, a)
	return server, logs
}

func testClient(t *testing.T, server *rpc.Server) testpb.TestServiceClient {
	return testpb.NewTestServiceClient(rpctest.Dial(t, server.Addr()))
}
