package goseitest

import (
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"testing"
)

// The ports FreePort hands out: below those the systems give to outgoing
// connections (from 32768 on Linux, from 49152 on macOS and Windows), so
// that no connection takes one between FreePort and the start of the
// service, or while a test has the service down.
const (
	firstPort = 20000
	lastPort  = 32000
)

var (
	handedMu sync.Mutex
	handed   = map[int]bool{}
)

// FreePort returns a TCP port of 127.0.0.1 nothing listens on, a different
// one at every call: for services that call each other, where each must know
// the address of the other before either runs, and for one that is started
// again at the same address. A single service listens on a port the system
// picks (WEB__PORT=0) and tells it with Address.
//
//	ordersPort, billingPort := goseitest.FreePort(t), goseitest.FreePort(t)
//	goseitest.Start(t, billing, "WEB__PORT="+billingPort, "ORDERS__BASE_URL=http://127.0.0.1:"+ordersPort)
//	goseitest.Start(t, orders, "WEB__PORT="+ordersPort, "BILLING__BASE_URL=http://127.0.0.1:"+billingPort)
func FreePort(t testing.TB) string {
	t.Helper()
	handedMu.Lock()
	defer handedMu.Unlock()
	for range 1000 {
		port := firstPort + rand.IntN(lastPort-firstPort)
		if handed[port] {
			continue
		}
		// Both the address a test uses and all of them, the default of
		// WEB__HOST.
		if !free("127.0.0.1", port) || !free("", port) {
			continue
		}
		handed[port] = true
		return strconv.Itoa(port)
	}
	t.Fatalf("goseitest: no free port between %d and %d", firstPort, lastPort)
	return ""
}

func free(host string, port int) bool {
	l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	return l.Close() == nil
}
