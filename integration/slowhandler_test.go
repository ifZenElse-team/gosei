package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/idemstore"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// slowCheckout asks another service, which hangs, before it stores an order.
type slowCheckout struct {
	db      *data.DB
	asked   chan struct{} // one per handler that waits for the service
	answers chan struct{} // closed when the service answers
}

func (*slowCheckout) Name() string { return "checkout" }

func (m *slowCheckout) Routes(r *web.Router) {
	api := r.Group("/v1")
	huma.Post(api, "/orders", func(ctx context.Context, in *tillInput) (*tillOutput, error) {
		m.asked <- struct{}{}
		<-m.answers
		out := &tillOutput{}
		return out, m.db.Tx(ctx, func(ctx context.Context) error {
			return m.db.Conn(ctx).QueryRow(ctx, `INSERT INTO orders (item) VALUES ($1) RETURNING id`, in.Body.Item).Scan(&out.Body.ID)
		})
	}, func(op *huma.Operation) {
		op.OperationID, op.DefaultStatus = "orders-place", http.StatusCreated
	}, web.Public(), web.Idempotent(time.Hour))
	huma.Get(api, "/orders/count", func(ctx context.Context, _ *struct{}) (*tillOutput, error) {
		out := &tillOutput{}
		return out, m.db.Conn(ctx).QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&out.Body.ID)
	}, func(op *huma.Operation) { op.OperationID = "orders-count" }, web.Public())
}

// TestAHangingServiceLeavesTheDatabaseFree: more keyed requests than the
// pool has connections wait for a service that hangs, and a request that
// needs only the database, and readiness, answer all the same.
func TestAHangingServiceLeavesTheDatabaseFree(t *testing.T) {
	db := datatest.DB(t, tillMigrations)
	m := &slowCheckout{db: db, asked: make(chan struct{}), answers: make(chan struct{})}
	c := webtest.New(t, []gosei.Module{db, idemstore.New(db), m})

	waiting := 3 * int(db.Pool().Stat().MaxConns())
	var wg sync.WaitGroup
	release := sync.OnceFunc(func() { close(m.answers); wg.Wait() })
	defer release()
	for i := range waiting {
		wg.Go(func() {
			if res := c.With(web.HeaderIdempotencyKey, fmt.Sprint("k", i)).Post("/v1/orders", map[string]any{"item": "lamp"}); res.Status != http.StatusCreated {
				t.Errorf("order %d: %d %s", i, res.Status, res.Body)
			}
		})
	}
	for range waiting {
		<-m.asked // with a connection per handler, the one after the last connection never asks
	}
	if held := db.Pool().Stat().AcquiredConns(); held != 0 {
		t.Errorf("%d connections are held while the handlers wait", held)
	}
	c.Get("/v1/orders/count").RequireStatus(http.StatusOK)
	c.Get(web.PathReady).RequireStatus(http.StatusOK)

	release()
	var out tillOutput
	c.Get("/v1/orders/count").RequireStatus(http.StatusOK).JSON(&out.Body)
	if int(out.Body.ID) != waiting {
		t.Fatalf("%d orders, want %d", out.Body.ID, waiting)
	}
}

// TestALostAnswerIsAConflict: the effect committed, the answer did not.
func TestALostAnswerIsAConflict(t *testing.T) {
	db := datatest.DB(t, tillMigrations)
	m := &slowCheckout{db: db, asked: make(chan struct{}, 1), answers: make(chan struct{})}
	close(m.answers)
	c := webtest.New(t, []gosei.Module{db, idemstore.New(db), m}).With(web.HeaderIdempotencyKey, "k")
	lamp := map[string]any{"item": "lamp"}
	c.Post("/v1/orders", lamp).RequireStatus(http.StatusCreated)
	if _, err := db.Pool().Exec(t.Context(), `UPDATE gosei_idempotency SET status = NULL, applied_at = now(), owner = 'dead', leased_until = now()`); err != nil {
		t.Fatal(err)
	}
	p := c.Post("/v1/orders", lamp).RequireProblem(http.StatusConflict, web.CodeIdempotencyAnswerLost)
	if !strings.Contains(p.Detail, "was applied") {
		t.Fatalf("detail %q", p.Detail)
	}
}
