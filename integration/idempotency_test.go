package integration_test

import (
	"context"
	"net/http"
	"testing"
	"testing/fstest"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/idemstore"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

var tillMigrations = fstest.MapFS{
	"00001_orders.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE orders (id bigserial PRIMARY KEY, item text NOT NULL);
-- +goose Down
DROP TABLE orders;
`)},
}

type orderPlaced struct {
	ID int64 `json:"id"`
}

func (orderPlaced) EventName() string { return "orders.placed" }

// till is a module whose idempotent operation writes a row and publishes
// an event in its own transaction, and refuses an item named "refused"
// after writing it.
type till struct {
	db  *data.DB
	pub events.Publisher
}

func (*till) Name() string { return "orders" }

type tillInput struct {
	Body struct {
		Item string `json:"item"`
	}
}

type tillOutput struct {
	Body struct {
		ID int64 `json:"id"`
	}
}

func (m *till) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/orders", func(ctx context.Context, in *tillInput) (*tillOutput, error) {
		out := &tillOutput{}
		err := m.db.Tx(ctx, func(ctx context.Context) error {
			if err := m.db.Conn(ctx).QueryRow(ctx, `INSERT INTO orders (item) VALUES ($1) RETURNING id`, in.Body.Item).Scan(&out.Body.ID); err != nil {
				return err
			}
			return m.pub.Publish(ctx, orderPlaced{ID: out.Body.ID})
		})
		if err != nil {
			return nil, err
		}
		if in.Body.Item == "refused" {
			return nil, web.Conflict("refused", "no")
		}
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID, op.DefaultStatus = "orders-place", http.StatusCreated
	}, web.Public(), web.Idempotent(time.Hour))
}

// TestAnIdempotentOperationOnPostgreSQL: a repeat gives the answer and
// writes nothing — the answer of a refusal too, when what the handler wrote
// is committed.
func TestAnIdempotentOperationOnPostgreSQL(t *testing.T) {
	db := datatest.DB(t, tillMigrations)
	box := outbox.New(db, outbox.Config{})
	c := webtest.New(t, []gosei.Module{db, idemstore.New(db), &till{db: db, pub: box}, box})
	count := func(sql string) int {
		var n int
		if err := db.Pool().QueryRow(context.Background(), sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The handler commits, then refuses: the repeat gets the refusal, not a
	// second row.
	refused := c.With(web.HeaderIdempotencyKey, "r1")
	refused.Post("/v1/orders", map[string]any{"item": "refused"}).RequireProblem(http.StatusConflict, "refused")
	refused.Post("/v1/orders", map[string]any{"item": "refused"}).RequireProblem(http.StatusConflict, "refused")
	if o, e := count(`SELECT count(*) FROM orders`), count(`SELECT count(*) FROM gosei_outbox_unheard`); o != 1 || e != 1 {
		t.Fatalf("a refusal: %d orders, %d events", o, e)
	}

	var first, again tillOutput
	c.With(web.HeaderIdempotencyKey, "k1").Post("/v1/orders", map[string]any{"item": "lamp"}).RequireStatus(http.StatusCreated).JSON(&first.Body)
	res := c.With(web.HeaderIdempotencyKey, "k1").Post("/v1/orders", map[string]any{"item": "lamp"}).RequireStatus(http.StatusCreated)
	res.JSON(&again.Body)
	if again.Body.ID != first.Body.ID || res.Header.Get(web.HeaderIdempotencyReplayed) != "true" {
		t.Fatalf("first %d, again %d", first.Body.ID, again.Body.ID)
	}
	if o, e, i := count(`SELECT count(*) FROM orders WHERE item = 'lamp'`), count(`SELECT count(*) FROM gosei_outbox_unheard`), count(`SELECT count(*) FROM gosei_idempotency`); o != 1 || e != 2 || i != 2 { // with those of the refusal
		t.Fatalf("%d orders, %d events, %d answers", o, e, i)
	}

	// A commit that fails: no answer kept, the repeat runs.
	datatest.FailNextCommit(t, db, "orders")
	c.With(web.HeaderIdempotencyKey, "k2").Post("/v1/orders", map[string]any{"item": "chair"}).RequireStatus(http.StatusInternalServerError)
	c.With(web.HeaderIdempotencyKey, "k2").Post("/v1/orders", map[string]any{"item": "chair"}).RequireStatus(http.StatusCreated)
	if count(`SELECT count(*) FROM orders WHERE item = 'chair'`) != 1 {
		t.Fatal("the chair is not there once")
	}
}
