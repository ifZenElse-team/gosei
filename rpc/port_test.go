package rpc_test

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/rpc"
)

func TestATakenPortSaysWhatToSet(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	a := goseitest.New()
	a.Use(rpc.New(rpc.Config{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}))
	if err := a.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "is taken") || !strings.Contains(err.Error(), "GRPC__PORT") {
		t.Fatalf("Run: %v", err)
	}
}
