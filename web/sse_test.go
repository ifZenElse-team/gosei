package web_test

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
)

// Tick is the message of the stream of events of the test.
type Tick struct {
	N int `json:"n"`
}

// ticking is a module with an operation that sends server-sent events.
type ticking struct{ release chan struct{} }

func (ticking) Name() string { return "ticking" }

func (m ticking) Routes(r *web.Router) {
	op := huma.Operation{OperationID: "ticks", Method: http.MethodGet, Path: "/ticks"}
	web.Public()(&op) // the way the guide declares the access of a stream
	sse.Register(r.Group("/v1"), op, map[string]any{"tick": Tick{}},
		func(ctx context.Context, _ *struct{}, send sse.Sender) {
			_ = send.Data(Tick{N: 1})
			<-m.release
			_ = send.Data(Tick{N: 2})
		})
}

// TestServerSentEvents sends events through Huma's sse package: each
// arrives when it is sent, and the request is logged when the stream ends.
func TestServerSentEvents(t *testing.T) {
	logs := &records{}
	m := ticking{release: make(chan struct{})}
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := gosei.New(gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(slog.New(logs)))
	app.Use(m).Use(server)
	goseitest.Run(t, app)

	res, err := http.Get("http://" + server.Addr() + "/v1/ticks")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type %q", ct)
	}
	r := bufio.NewReader(res.Body)
	var first string
	for !strings.HasPrefix(first, "data:") {
		if first, err = r.ReadString('\n'); err != nil {
			t.Fatalf("before the first event: %v", err)
		}
	}
	if strings.TrimSpace(first) != `data: {"n":1}` {
		t.Errorf("first event %q", first)
	}
	close(m.release)
	rest, _ := io.ReadAll(r)
	if !strings.Contains(string(rest), `data: {"n":2}`) {
		t.Errorf("the rest of the stream: %q", rest)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if rec, ok := logs.find("/v1/ticks"); ok {
			if got := attrInt(rec, "bytes"); got <= 0 {
				t.Errorf("bytes=%d for the stream of events", got)
			}
			return
		}
	}
	t.Fatal("the stream of events was not logged when it ended")
}
