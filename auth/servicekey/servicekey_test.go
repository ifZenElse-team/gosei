package servicekey_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

type request map[string]string

func (r request) Header(name string) string { return r[name] }
func (r request) Cookie(string) string      { return "" }
func (r request) RemoteAddr() string        { return "10.0.0.9" }

const (
	ordersKey  = "0123456789abcdef0123456789abcdef-orders"
	ordersNext = "0123456789abcdef0123456789abcdef-orders-next"
	reportsKey = "0123456789abcdef0123456789abcdef-reports"
)

func started(t *testing.T, cfg servicekey.Config) (*servicekey.Authenticator, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	app := gosei.New(gosei.Config{Name: "billing"}, gosei.WithLogger(logger.New(logger.Config{Output: logs})))
	a := servicekey.New(cfg)
	if err := a.Init(app); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, logs
}

func TestAKeyIsTheIdentityOfItsService(t *testing.T) {
	a, _ := started(t, servicekey.Config{Keys: []string{"orders:" + ordersKey, "orders:" + ordersNext, " reports:" + reportsKey}})
	for key, name := range map[string]string{ordersKey: "orders", ordersNext: "orders", reportsKey: "reports"} {
		id, err := a.Authenticate(context.Background(), request{servicekey.Header: key})
		if err != nil {
			t.Fatal(err)
		}
		if id.UserID != "service:"+name || id.Name != name || !id.HasRole("service") || !id.HasRole("service:"+name) || len(id.Roles) != 2 {
			t.Errorf("identity %+v", id)
		}
	}
	// No key: not a service, to this authenticator.
	if id, err := a.Authenticate(context.Background(), request{"X-User-ID": "x"}); id != nil || err != nil {
		t.Errorf("without a key: %+v, %v", id, err)
	}
}

// TestNoKeyLeaves: an unknown key is refused, never anonymous, and no key
// — the one sent or one configured — is in the refusal or the log.
func TestNoKeyLeaves(t *testing.T) {
	a, logs := started(t, servicekey.Config{Keys: []string{"orders:" + ordersKey}})
	sent := strings.ToUpper(ordersKey)
	id, err := a.Authenticate(context.Background(), request{servicekey.Header: sent})
	if id != nil || !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("an unknown key: %+v, %v", id, err)
	}
	// A key that is a prefix of a known one is not that one.
	if _, err := a.Authenticate(context.Background(), request{servicekey.Header: ordersKey[:32]}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("a prefix of a key: %v", err)
	}
	for _, secret := range []string{ordersKey, sent, ordersKey[:32]} {
		if strings.Contains(err.Error(), secret) || strings.Contains(logs.String(), secret) {
			t.Fatalf("a key left: %v / %s", err, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "auth.servicekey.unknown") {
		t.Errorf("the refusal is not logged: %s", logs.String())
	}

	// Nor in what the configuration says of a malformed one.
	var cfg struct{ Services servicekey.Config }
	env := map[string]string{"SERVICES__KEYS": "orders:short-secret-1,reports-" + reportsKey + ",shipping:" + ordersKey + ",billing:" + ordersKey}
	err = config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok }))
	if err == nil {
		t.Fatal("malformed keys load")
	}
	for _, want := range []string{"SERVICES__KEYS", "the key of orders is shorter than 32", "pair 2 is not name:key", "shipping and billing have the same key"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%v: no %q", err, want)
		}
	}
	for _, secret := range []string{"short-secret-1", reportsKey, ordersKey} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the error holds a key: %v", err)
		}
	}
}

func TestItDoesNotStartWithoutAKey(t *testing.T) {
	a := servicekey.New(servicekey.Config{})
	if err := a.Init(goseitest.New()); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "SERVICES__KEYS") {
		t.Fatalf("Start: %v", err)
	}
}

func TestCheckKey(t *testing.T) {
	for key, ok := range map[string]bool{"": true, ordersKey: true, "short": false, ordersKey + ",x": false, ordersKey + " ": false} {
		if got := servicekey.CheckKey(key) == ""; got != ok {
			t.Errorf("CheckKey(%q) = %q", key, servicekey.CheckKey(key))
		}
	}
}
