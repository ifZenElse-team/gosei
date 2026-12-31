package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/goseitest"
)

// TestTwoServicesAsBinaries runs two services as they run in production —
// each built from its own main package, in its own process — the way a
// test of a system of services in several Go modules does: orders calls
// billing with its key, and billing knows who calls.
func TestTwoServicesAsBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two binaries")
	}
	const key = "0123456789abcdef0123456789abcdef-orders"
	billing := goseitest.Start(t, goseitest.Build(t, "testdata/billing"),
		"APP__NAME=billing", "WEB__HOST=127.0.0.1", "WEB__PORT=0", "SERVICES__KEYS=orders:"+key)
	billingAddr := billing.Address(t, "web.listening", time.Minute)

	orders := goseitest.Start(t, goseitest.Build(t, "testdata/orders"),
		"APP__NAME=orders", "WEB__HOST=127.0.0.1", "WEB__PORT=0", "BILLING__BASE_URL=http://"+billingAddr, "BILLING__KEY="+key)
	ordersAddr := orders.Address(t, "web.listening", time.Minute)

	res, err := http.Post("http://"+ordersAddr+"/v1/orders", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out struct {
		Total  int64  `json:"total"`
		Caller string `json:"caller"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("%d %v", res.StatusCode, err)
	}
	if out.Total != 4990 || out.Caller != "orders" {
		t.Fatalf("%+v", out)
	}

	// Billing refuses a caller without the key: the binaries are not a
	// shortcut around the access.
	direct, err := http.Get("http://" + billingAddr + "/v1/quote")
	if err != nil {
		t.Fatal(err)
	}
	_ = direct.Body.Close()
	if direct.StatusCode != http.StatusUnauthorized {
		t.Fatalf("billing without a key: %d", direct.StatusCode)
	}
}

// TestTwoServicesThatCallEachOther: orders asks billing, which asks orders
// back before it answers. Each knows the address of the other before it
// starts, whichever starts first; the request ID of the client is in the log
// of both.
func TestTwoServicesThatCallEachOther(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two binaries")
	}
	const keyOfOrders, keyOfBilling = "0123456789abcdef0123456789abcdef-orders", "0123456789abcdef0123456789abcdef-billing"
	ordersPort, billingPort := goseitest.FreePort(t), goseitest.FreePort(t)
	billing := goseitest.Start(t, goseitest.Build(t, "testdata/billing"),
		"APP__NAME=billing", "WEB__HOST=127.0.0.1", "WEB__PORT="+billingPort, "SERVICES__KEYS=orders:"+keyOfOrders,
		"ORDERS__BASE_URL=http://127.0.0.1:"+ordersPort, "ORDERS__KEY="+keyOfBilling)
	orders := goseitest.Start(t, goseitest.Build(t, "testdata/orders"),
		"APP__NAME=orders", "WEB__HOST=127.0.0.1", "WEB__PORT="+ordersPort, "SERVICES__KEYS=billing:"+keyOfBilling,
		"BILLING__BASE_URL=http://127.0.0.1:"+billingPort, "BILLING__KEY="+keyOfOrders)
	billing.Address(t, "web.listening", time.Minute)
	orders.Address(t, "web.listening", time.Minute)

	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+ordersPort+"/v1/orders", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Request-Id", "both-ways-1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out struct {
		Total int64 `json:"total"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusCreated || out.Total != 4491 {
		t.Fatalf("%d %+v %v", res.StatusCode, out, err)
	}
	for _, p := range []*goseitest.Process{orders, billing} {
		line := p.WaitFor(t, "http.request.completed", time.Minute)
		if !strings.Contains(line, "both-ways-1") {
			t.Errorf("a request without the request ID of the client: %s", line)
		}
	}
}
