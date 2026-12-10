package web_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// orderDesk places orders: an idempotent operation that counts its runs,
// answers 503 while busy and waits for hold when it is set.
type orderDesk struct {
	runs atomic.Int32
	busy atomic.Bool
	mu   sync.Mutex
	hold chan struct{}
	in   chan struct{}
}

func (*orderDesk) Name() string { return "orders" }

type placeInput struct {
	Body struct {
		Item string `json:"item"`
	}
}

type placeOutput struct {
	Location string `header:"Location"`
	Body     struct {
		N    int32  `json:"n"`
		Item string `json:"item"`
	}
}

func (d *orderDesk) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/orders", func(ctx context.Context, in *placeInput) (*placeOutput, error) {
		d.mu.Lock()
		hold, entered := d.hold, d.in
		d.mu.Unlock()
		if hold != nil {
			close(entered)
			<-hold
		}
		if d.busy.Load() {
			return nil, web.Error(http.StatusServiceUnavailable, "busy", "try again")
		}
		out := &placeOutput{}
		out.Body.N = d.runs.Add(1)
		out.Body.Item = in.Body.Item
		out.Location = "/v1/orders/1"
		if k := web.IdempotencyKey(ctx); k != "" && k != "k-1" && k != "k-2" && k != "k-3" && k != "shared" {
			return nil, web.Error(http.StatusTeapot, "key", k)
		}
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID, op.DefaultStatus = "orders-place", http.StatusCreated
	}, web.SignedIn(), web.Idempotent(time.Hour))
}

func idempotentApp(t *testing.T) (*webtest.Client, *orderDesk) {
	t.Helper()
	desk := &orderDesk{}
	return webtest.New(t, []gosei.Module{webtest.Auth(), desk}), desk
}

const otherUser = "0b0e5d2e-0000-4000-8000-00000000000b"

func TestARepeatGetsTheFirstAnswer(t *testing.T) {
	c, desk := idempotentApp(t)
	as := c.As(alice).With(web.HeaderIdempotencyKey, "k-1")
	lamp := map[string]any{"item": "lamp"}

	first := as.Post("/v1/orders", lamp).RequireStatus(http.StatusCreated)
	again := as.Post("/v1/orders", lamp).RequireStatus(http.StatusCreated)
	if string(again.Body) != string(first.Body) || again.Header.Get("Location") != "/v1/orders/1" ||
		again.Header.Get(web.HeaderIdempotencyReplayed) != "true" || first.Header.Get(web.HeaderIdempotencyReplayed) != "" ||
		!strings.HasPrefix(again.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("first %s %v, again %s %v", first.Body, first.Header, again.Body, again.Header)
	}
	if desk.runs.Load() != 1 {
		t.Fatalf("ran %d times", desk.runs.Load())
	}

	// Another body with the key: refused.
	as.Post("/v1/orders", map[string]any{"item": "chair"}).RequireProblem(http.StatusUnprocessableEntity, web.CodeIdempotencyKeyReused)
	if web.IdempotencyKey(context.Background()) != "" {
		t.Fatal("a key outside a request")
	}
	// Without a key, every request runs.
	c.As(alice).Post("/v1/orders", lamp).RequireStatus(http.StatusCreated)
	c.As(alice).Post("/v1/orders", lamp).RequireStatus(http.StatusCreated)
	if desk.runs.Load() != 3 {
		t.Fatalf("ran %d times", desk.runs.Load())
	}
	// A malformed key.
	c.As(alice).With(web.HeaderIdempotencyKey, strings.Repeat("k", 256)).Post("/v1/orders", lamp).RequireProblem(http.StatusBadRequest, "bad_request")
}

// TestAKeyBelongsToItsCaller: the answer kept for one user is never given
// to another who sends the same key.
func TestAKeyBelongsToItsCaller(t *testing.T) {
	c, desk := idempotentApp(t)
	lamp := map[string]any{"item": "lamp"}
	var a, b placeOutput
	c.As(alice).With(web.HeaderIdempotencyKey, "shared").Post("/v1/orders", lamp).RequireStatus(http.StatusCreated).JSON(&a.Body)
	res := c.As(otherUser).With(web.HeaderIdempotencyKey, "shared").Post("/v1/orders", lamp).RequireStatus(http.StatusCreated)
	res.JSON(&b.Body)
	if a.Body.N == b.Body.N || res.Header.Get(web.HeaderIdempotencyReplayed) != "" || desk.runs.Load() != 2 {
		t.Fatalf("alice got %d, bob %d (replayed %q)", a.Body.N, b.Body.N, res.Header.Get(web.HeaderIdempotencyReplayed))
	}
	// Access is checked first: an anonymous caller is refused, not served.
	c.Anonymous().With(web.HeaderIdempotencyKey, "shared").Post("/v1/orders", lamp).RequireUnauthenticated()
}

func TestAnAnswerThatIsNotASuccessIsNotKept(t *testing.T) {
	c, desk := idempotentApp(t)
	as := c.As(alice).With(web.HeaderIdempotencyKey, "k-2")
	desk.busy.Store(true)
	as.Post("/v1/orders", map[string]any{"item": "lamp"}).RequireProblem(http.StatusServiceUnavailable, "busy")
	desk.busy.Store(false)
	res := as.Post("/v1/orders", map[string]any{"item": "lamp"}).RequireStatus(http.StatusCreated)
	if res.Header.Get(web.HeaderIdempotencyReplayed) != "" || desk.runs.Load() != 1 {
		t.Fatalf("replayed %q, %d runs", res.Header.Get(web.HeaderIdempotencyReplayed), desk.runs.Load())
	}
}

func TestARepeatWhileTheFirstRunsIsRefused(t *testing.T) {
	c, desk := idempotentApp(t)
	as := c.As(alice).With(web.HeaderIdempotencyKey, "k-3")
	desk.mu.Lock()
	desk.hold, desk.in = make(chan struct{}), make(chan struct{})
	entered, hold := desk.in, desk.hold
	desk.mu.Unlock()

	first := make(chan int, 1)
	go func() { first <- as.Post("/v1/orders", map[string]any{"item": "lamp"}).Status }()
	<-entered
	desk.mu.Lock()
	desk.hold = nil
	desk.mu.Unlock()
	as.Post("/v1/orders", map[string]any{"item": "lamp"}).RequireProblem(http.StatusConflict, web.CodeIdempotencyKeyInUse)
	close(hold)
	if s := <-first; s != http.StatusCreated {
		t.Fatalf("the first: %d", s)
	}
}

func TestAnIdempotentOperationIsDocumented(t *testing.T) {
	var out strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(webtest.Auth(), &orderDesk{}, web.New(web.Config{}))
	if err := app.Execute(context.Background(), []string{"openapi", "-json"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"name":"Idempotency-Key"`, web.CodeIdempotencyKeyInUse, web.CodeIdempotencyKeyReused} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the document lacks %s", want)
		}
	}
}

func TestAnswersKeptPerInstanceAreLogged(t *testing.T) {
	c, _ := idempotentApp(t)
	if n := strings.Count(strings.Join(goseitest.Logs(c.App, ""), "\n"), "web.idempotency.local"); n != 1 {
		t.Errorf("web.idempotency.local logged %d times; want once", n)
	}
}
