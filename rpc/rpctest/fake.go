package rpctest

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/ifzenelse-team/gosei/rpc"
)

// Fake is a fake of a remote gRPC service, for the test of a module that
// calls it through an rpc.Client. It answers unary calls as scripted and
// records every call it received, so that the test asserts what the module
// sent:
//
//	orders := rpctest.NewFake(t)
//	orders.On(ordersv1.OrderService_Get_FullMethodName, rpctest.Reply(&ordersv1.GetResponse{…}))
//
//	client := rpc.NewClient("orders", orders.Config())
//	c := webtest.New(t, []gosei.Module{client, shipping.New(ordersv1.NewOrderServiceClient(client))})
//	c.Post("/v1/shipments", …).RequireStatus(http.StatusCreated)
//
//	call := orders.Wait(t, 1)[0]
//	// call.Method, call.Metadata.Get("x-request-id"), call.Decode(t, &ordersv1.GetRequest{})
//
// It needs no generated code of the service: it takes any method. It is
// safe for concurrent use.
type Fake struct {
	// Addr is the address of the fake, e.g. 127.0.0.1:53121.
	Addr string

	mu      sync.Mutex
	server  *grpc.Server // nil while down
	scripts map[string]*script
	calls   []Call
	changed chan struct{} // closed and replaced on every call
}

// Call is one call the fake received.
type Call struct {
	// Method is the full method name: /orders.v1.OrderService/Get.
	Method   string
	Metadata metadata.MD
	// Body is the request message in its wire form.
	Body []byte
}

// Decode decodes the request message into m and fails the test when it
// does not decode.
func (c Call) Decode(t testing.TB, m proto.Message) {
	t.Helper()
	if err := proto.Unmarshal(c.Body, m); err != nil {
		t.Fatalf("the request of %s does not decode into %T: %v", c.Method, m, err)
	}
}

// Response is one scripted answer: a message, or an error.
type Response struct {
	msg proto.Message
	err error
	// Delay holds the answer back, to test deadlines; it ends early when
	// the client gives up.
	Delay time.Duration
}

// Reply is an answer with the message m.
func Reply(m proto.Message) Response { return Response{msg: m} }

// Fail is an answer with an error, answered as the gRPC server of package
// rpc answers it: web.NotFound("order_not_found", …) becomes NOT_FOUND
// with the errorCode in its ErrorInfo; a status.Error is sent as it is.
func Fail(err error) Response { return Response{err: err} }

type script struct {
	responses []Response
	next      int
}

// NewFake starts a fake of a remote service that is stopped when the test
// ends. Until On scripts a method, it answers every call UNIMPLEMENTED.
func NewFake(t testing.TB) *Fake {
	t.Helper()
	f := &Fake{Addr: "127.0.0.1:0", scripts: map[string]*script{}, changed: make(chan struct{})}
	if err := f.listen(); err != nil {
		t.Fatalf("rpctest: %v", err)
	}
	t.Cleanup(func() { _ = f.SetDown(true) })
	return f
}

// listen serves at Addr; f.mu is held or the fake is not shared yet.
func (f *Fake) listen() error {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", f.Addr)
	if err != nil {
		return err
	}
	f.Addr = ln.Addr().String()
	f.server = grpc.NewServer(grpc.UnknownServiceHandler(f.serve), grpc.ForceServerCodec(rawCodec{}))
	go func(s *grpc.Server) { _ = s.Serve(ln) }(f.server)
	return nil
}

// SetDown(true) takes the fake away, as a remote service that stopped: it
// closes its connections and stops listening, so that a call fails
// UNAVAILABLE and a new connection is refused. SetDown(false) brings it back
// at the same Addr with its scripts and the calls it recorded. It is how a
// test shows what a client does while the service it calls is down, and
// after it returns. It fails only when the address cannot be listened on
// again (another process took the port).
func (f *Fake) SetDown(down bool) error {
	f.mu.Lock()
	if !down {
		defer f.mu.Unlock()
		if f.server != nil {
			return nil
		}
		if err := f.listen(); err != nil {
			return fmt.Errorf("rpctest: the fake cannot listen at %s again: %w", f.Addr, err)
		}
		return nil
	}
	server := f.server
	f.server = nil
	f.mu.Unlock()
	if server != nil {
		server.Stop() // its handlers take f.mu
	}
	return nil
}

// Config returns the configuration of a client of the fake: its address
// in plaintext.
func (f *Fake) Config() rpc.ClientConfig {
	return rpc.ClientConfig{Target: f.Addr, Insecure: true}
}

// On scripts the answers to the calls of method, a full method name
// ("/orders.v1.OrderService/Get"; the generated code declares them as
// …_FullMethodName). The answers are given in order, one per call; the last
// one is repeated. Scripting a method again replaces its answers.
func (f *Fake) On(method string, responses ...Response) {
	if len(responses) == 0 {
		panic("rpctest: On needs at least one answer")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts[method] = &script{responses: responses}
}

// Calls returns the calls received so far, in the order they came.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Wait returns the calls received once there are at least n, and fails the
// test when they have not come within 10 seconds: for calls made in the
// background, by an event handler say.
func (f *Fake) Wait(t testing.TB, n int) []Call {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		f.mu.Lock()
		got, changed := len(f.calls), f.changed
		f.mu.Unlock()
		if got >= n {
			return f.Calls()
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatalf("rpctest: %d calls came within 10s, want %d", got, n)
			return nil
		}
	}
}

func (f *Fake) serve(_ any, stream grpc.ServerStream) error {
	ctx := stream.Context()
	method, _ := grpc.MethodFromServerStream(stream)
	var body frame
	if err := stream.RecvMsg(&body); err != nil {
		return err
	}
	md, _ := metadata.FromIncomingContext(ctx)

	f.mu.Lock()
	f.calls = append(f.calls, Call{Method: method, Metadata: md.Copy(), Body: body})
	close(f.changed)
	f.changed = make(chan struct{})
	sc := f.scripts[method]
	var res Response
	if sc != nil {
		res = sc.responses[min(sc.next, len(sc.responses)-1)]
		sc.next++
	}
	f.mu.Unlock()

	if sc == nil {
		return status.Errorf(codes.Unimplemented, "rpctest: the fake has no answer scripted for %s; script one with On", method)
	}
	if res.Delay > 0 {
		select {
		case <-time.After(res.Delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if res.err != nil {
		return rpc.StatusOf(res.err, "fake", "").Err()
	}
	return stream.SendMsg(res.msg)
}

// frame is a message in its wire form.
type frame []byte

// rawCodec lets the fake take a request without knowing its type and send
// a scripted message of any type.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error) {
	switch m := v.(type) {
	case *frame:
		return *m, nil
	case proto.Message:
		return proto.Marshal(m)
	}
	return nil, fmt.Errorf("rpctest: cannot encode %T", v)
}

func (rawCodec) Unmarshal(data []byte, v any) error {
	switch m := v.(type) {
	case *frame:
		*m = append((*m)[:0], data...)
		return nil
	case proto.Message:
		return proto.Unmarshal(data, m)
	}
	return fmt.Errorf("rpctest: cannot decode into %T", v)
}

func (rawCodec) Name() string { return "proto" }
