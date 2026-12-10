// Package idempotencytest holds the behaviour every idempotency.Store must
// have, which the tests of each store run.
package idempotencytest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/idempotency"
)

// Harness is a store under test.
type Harness struct {
	Store idempotency.Store
	// Expire makes every answer the store keeps older than its TTL.
	Expire func(t *testing.T)
}

// RunStoreTests runs the behaviour of a store; open returns a new, empty
// one for every test.
func RunStoreTests(t *testing.T, open func(t *testing.T) Harness) {
	for name, test := range map[string]func(*testing.T, Harness){
		"a repeat gets the kept answer":           repeat,
		"another request with the key is refused": mismatch,
		"an answer not kept leaves nothing":       notKept,
		"a concurrent repeat is refused":          concurrent,
		"an answer is forgotten after its TTL":    expiry,
		"keys are apart":                          apart,
	} {
		t.Run(name, func(t *testing.T) { test(t, open(t)) })
	}
}

func request(key, fingerprint string) idempotency.Request {
	return idempotency.Request{Key: key, Fingerprint: fingerprint, TTL: time.Hour}
}

func answer(status int, body string) func(context.Context) (idempotency.Response, bool) {
	return func(context.Context) (idempotency.Response, bool) {
		return idempotency.Response{Status: status, Header: http.Header{"Content-Type": {"application/json"}, "Location": {"/v1/orders/1"}}, Body: []byte(body)},
			status >= 200 && status < 300
	}
}

func once(t *testing.T, h Harness, r idempotency.Request, fn func(context.Context) (idempotency.Response, bool)) (idempotency.Response, bool, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return h.Store.Once(ctx, r, fn)
}

func repeat(t *testing.T, h Harness) {
	res, replayed, err := once(t, h, request("k1", "f1"), answer(201, `{"id":1}`))
	if err != nil || replayed || res.Status != 201 {
		t.Fatalf("first: %+v %v %v", res, replayed, err)
	}
	ran := false
	res, replayed, err = once(t, h, request("k1", "f1"), func(ctx context.Context) (idempotency.Response, bool) {
		ran = true
		return answer(201, `{"id":2}`)(ctx)
	})
	if err != nil || !replayed || ran {
		t.Fatalf("repeat: replayed %v, ran %v, %v", replayed, ran, err)
	}
	if res.Status != 201 || string(res.Body) != `{"id":1}` || res.Header.Get("Location") != "/v1/orders/1" || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("repeat: %+v", res)
	}
}

func mismatch(t *testing.T, h Harness) {
	if _, _, err := once(t, h, request("k1", "f1"), answer(201, `{}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := once(t, h, request("k1", "f2"), answer(201, `{}`)); !errors.Is(err, idempotency.ErrMismatch) {
		t.Fatalf("another request: %v", err)
	}
}

func notKept(t *testing.T, h Harness) {
	if _, _, err := once(t, h, request("k1", "f1"), answer(503, `{}`)); err != nil {
		t.Fatal(err)
	}
	res, replayed, err := once(t, h, request("k1", "f1"), answer(201, `{"id":1}`))
	if err != nil || replayed || res.Status != 201 {
		t.Fatalf("after an answer not kept: %+v %v %v", res, replayed, err)
	}
}

func concurrent(t *testing.T, h Harness) {
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, err := h.Store.Once(context.Background(), request("k1", "f1"), func(ctx context.Context) (idempotency.Response, bool) {
			close(started)
			<-release
			return answer(201, `{"id":1}`)(ctx)
		})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the first request: %v", err)
	}
	_, _, err := once(t, h, request("k1", "f1"), answer(201, `{"id":2}`))
	close(release)
	if !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("a repeat during the first: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if res, replayed, err := once(t, h, request("k1", "f1"), answer(201, `{"id":3}`)); err != nil || !replayed || string(res.Body) != `{"id":1}` {
		t.Fatalf("after the first: %+v %v %v", res, replayed, err)
	}
}

func expiry(t *testing.T, h Harness) {
	if _, _, err := once(t, h, request("k1", "f1"), answer(201, `{"id":1}`)); err != nil {
		t.Fatal(err)
	}
	h.Expire(t)
	res, replayed, err := once(t, h, request("k1", "f2"), answer(201, `{"id":2}`))
	if err != nil || replayed || string(res.Body) != `{"id":2}` {
		t.Fatalf("after the TTL: %+v %v %v", res, replayed, err)
	}
}

func apart(t *testing.T, h Harness) {
	if _, _, err := once(t, h, request("k1", "f1"), answer(201, `{"id":1}`)); err != nil {
		t.Fatal(err)
	}
	res, replayed, err := once(t, h, request("k2", "f1"), answer(201, `{"id":2}`))
	if err != nil || replayed || string(res.Body) != `{"id":2}` {
		t.Fatalf("another key: %+v %v %v", res, replayed, err)
	}
}
