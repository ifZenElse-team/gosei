package goseitest_test

import (
	"net"
	"testing"

	"github.com/ifzenelse-team/gosei/goseitest"
)

func TestFreePortsAreFreeAndDifferent(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		port := goseitest.FreePort(t)
		if seen[port] {
			t.Fatalf("port %s twice", port)
		}
		seen[port] = true
		l, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
	}
}
