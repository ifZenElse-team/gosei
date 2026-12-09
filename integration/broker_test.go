package integration_test

// Two services through NATS JetStream: orders announces orders.created
// through its outbox, billing reacts to it with an event of its own
// declaration. Each has its own PostgreSQL database.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/events/nats"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
)

// --- orders, the publishing service ---

// OrderCreated is the public event of orders, in its contract.
type OrderCreated struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (OrderCreated) EventName() string { return "orders.created" }

// OrderAudited is an event orders keeps to itself.
type OrderAudited struct {
	ID int64 `json:"id"`
}

func (OrderAudited) EventName() string { return "orders.audited" }

var ordersMigrations = fstest.MapFS{
	"00001_orders.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL);
-- +goose Down
DROP TABLE orders;
`)},
}

type ordersModule struct {
	db     *data.DB
	events events.Publisher
}

func (*ordersModule) Name() string { return "orders" }

type placeInput struct {
	Body struct {
		Name string `json:"name"`
	}
}

type placeOutput struct {
	Body struct {
		ID int64 `json:"id"`
	}
}

func (m *ordersModule) Routes(r *web.Router) {
	huma.Post(r.Group("/v1"), "/orders", func(ctx context.Context, in *placeInput) (*placeOutput, error) {
		out := &placeOutput{}
		err := m.db.Tx(ctx, func(ctx context.Context) error {
			if err := m.db.Conn(ctx).QueryRow(ctx, "INSERT INTO orders (name) VALUES ($1) RETURNING id", in.Body.Name).Scan(&out.Body.ID); err != nil {
				return err
			}
			return m.events.Publish(ctx, OrderCreated{ID: out.Body.ID, Name: in.Body.Name}, OrderAudited{ID: out.Body.ID})
		})
		return out, err
	})
}

// --- billing, the reacting service ---

// orderCreated is billing's own declaration of the event of orders: the
// stable name and the fields it reads.
type orderCreated struct {
	ID int64 `json:"id"`
}

func (orderCreated) EventName() string { return "orders.created" }

var billingMigrations = fstest.MapFS{
	"00001_invoices.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE invoices (event_id uuid PRIMARY KEY, order_id bigint NOT NULL);
-- +goose Down
DROP TABLE invoices;
`)},
}

type billingModule struct {
	db    *data.DB
	log   *slog.Logger
	calls atomic.Int32
}

func (*billingModule) Name() string { return "billing" }

func (m *billingModule) Init(app *gosei.App) error {
	m.log = app.Logger()
	return nil
}

func (m *billingModule) Subscribe(s *events.Subscriptions) {
	events.OnExternal(s, m.orderCreated)
}

func (m *billingModule) orderCreated(ctx context.Context, e orderCreated) error {
	m.calls.Add(1)
	d, _ := events.DeliveryFrom(ctx)
	if _, err := m.db.Conn(ctx).Exec(ctx, "INSERT INTO invoices VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING", d.ID, e.ID); err != nil {
		return err
	}
	m.log.InfoContext(ctx, "billing.invoiced", "order", e.ID, "source", d.Source)
	return nil
}

// --- the services ---

type service struct {
	app    *gosei.App
	db     *data.DB
	box    *outbox.Outbox
	server *web.Server
	logs   *logBuffer
	stop   func()
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// run starts app and returns a function that stops it; the test stops it
// at the end if it is still running.
func run(t *testing.T, app *gosei.App) func() {
	t.Helper()
	started := make(chan struct{})
	app.OnStart("test.started", func(context.Context) error { close(started); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(ctx) }()
	select {
	case <-started:
	case err := <-stopped:
		cancel()
		t.Fatalf("the application did not start: %v", err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			if tr, ok := http.DefaultTransport.(interface{ CloseIdleConnections() }); ok {
				tr.CloseIdleConnections()
			}
			cancel()
			if err := <-stopped; err != nil {
				t.Errorf("shutdown of %s: %v", app.Config().Name, err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func newApp(name string, logs *logBuffer) *gosei.App {
	return gosei.New(gosei.Config{Name: name, Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: logs, Level: slog.LevelDebug})))
}

// natsURL returns the server of the tests, or skips.
func natsURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("GOSEI_TEST_NATS_URL")
	if url == "" {
		t.Skip("GOSEI_TEST_NATS_URL is not set; skipping a test that needs NATS (make nats)")
	}
	nc, err := natsgo.Connect(url, natsgo.Timeout(time.Second))
	if err != nil {
		t.Skipf("no NATS server answers at %s; skipping (make nats)", url)
	}
	nc.Close()
	return url
}

// natsPrefix returns a prefix of subjects of its own for the test; its
// stream is deleted at the end.
func natsPrefix(t *testing.T, url string) string {
	t.Helper()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	p := "gosei-it-" + hex.EncodeToString(b)
	t.Cleanup(func() {
		nc, err := natsgo.Connect(url)
		if err != nil {
			return
		}
		defer nc.Close()
		js, _ := jetstream.New(nc)
		_ = js.DeleteStream(context.Background(), strings.ToUpper(p))
	})
	return p
}

var fastEvents = outbox.Config{PollInterval: 200 * time.Millisecond, MinBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond, MaxAttempts: 5}

func brokerConfig(prefix, url string) nats.Config {
	return nats.Config{BrokerConfig: events.BrokerConfig{Prefix: prefix}, NATS: nats.Settings{URLs: []string{url}, AckWait: 2 * time.Second}}
}

func startOrders(t *testing.T, dbCfg data.Config, prefix, url string) *service {
	t.Helper()
	logs := &logBuffer{}
	dbCfg.MaxConns = 4
	db := data.New(dbCfg, data.WithMigrations(ordersMigrations))
	broker := nats.New(brokerConfig(prefix, url))
	box := outbox.New(db, fastEvents, outbox.WithBroker(broker, OrderCreated{}))
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := newApp("orders", logs)
	app.Use(db, broker, &ordersModule{db: db, events: box}, box, server)
	return &service{app: app, db: db, box: box, server: server, logs: logs, stop: run(t, app)}
}

func startBilling(t *testing.T, dbCfg data.Config, broker events.Broker, extra ...gosei.Module) (*service, *billingModule) {
	t.Helper()
	logs := &logBuffer{}
	dbCfg.MaxConns = 4
	db := data.New(dbCfg, data.WithMigrations(billingMigrations))
	box := outbox.New(db, fastEvents, outbox.WithBroker(broker))
	app := newApp("billing", logs)
	billing := &billingModule{db: db}
	app.Use(db).Use(extra...).Use(billing, box)
	return &service{app: app, db: db, box: box, logs: logs, stop: run(t, app)}, billing
}

func place(t *testing.T, s *service, name, requestID string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "http://"+s.server.Addr()+"/v1/orders", strings.NewReader(`{"name":"`+name+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if requestID != "" {
		req.Header.Set(logger.HeaderRequestID, requestID)
		req.Header.Set(logger.HeaderTraceparent, "00-"+traceOf(requestID)+"-00f067aa0ba902b7-01")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("POST /v1/orders: %d %s", res.StatusCode, body)
	}
}

// traceOf is a W3C trace ID made of a request ID, for the tests.
func traceOf(requestID string) string {
	h := hex.EncodeToString([]byte(requestID + "................"))
	return h[:32]
}

func invoices(t *testing.T, s *service) int {
	t.Helper()
	var n int
	if err := s.db.Pool().QueryRow(context.Background(), "SELECT count(*) FROM invoices").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func waitInvoices(t *testing.T, s *service, n int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for invoices(t, s) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d invoices after 30s, want %d", invoices(t, s), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitRelayed(t *testing.T, s *service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.box.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, s *service) string {
	t.Helper()
	var out bytes.Buffer
	if err := s.box.Commands()[0].Run(context.Background(), &out, []string{"status"}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestTwoServicesThroughNATS(t *testing.T) {
	url := natsURL(t)
	prefix := natsPrefix(t, url)
	ordersDB, billingDB := datatest.Config(t), datatest.Config(t)

	// billing first: its consumer group exists from its start on.
	brokerB := nats.New(brokerConfig(prefix, url))
	billing, _ := startBilling(t, billingDB, brokerB, brokerB)

	px := newProxy(t, strings.TrimPrefix(url, "nats://"))
	orders := startOrders(t, ordersDB, prefix, "nats://"+px.addr())

	// 1. A request to orders makes billing invoice, with the request ID of
	// the request in billing's log.
	place(t, orders, "lamp", "req-two-services-01")
	waitInvoices(t, billing, 1)
	var invoiced map[string]any
	for line := range strings.SplitSeq(billing.logs.String(), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(line), &r) == nil && r["msg"] == "billing.invoiced" {
			invoiced = r
		}
	}
	if invoiced["request_id"] != "req-two-services-01" || invoiced["trace_id"] != traceOf("req-two-services-01") || invoiced["source"] != "orders" {
		t.Errorf("the record of billing: %v\nlog:\n%s", invoiced, billing.logs.String())
	}
	// The internal event did not leave orders: no delivery to the broker,
	// nothing sent. (It is listed among the events published to nobody:
	// no module of orders subscribes to it.)
	for _, line := range strings.Split(status(t, orders), "\n") {
		if strings.Contains(line, "orders.audited") && (strings.Contains(line, "broker:") || strings.HasPrefix(line, "out")) {
			t.Errorf("orders.audited is relayed:\n%s", status(t, orders))
		}
	}

	// 2. billing is down while orders publishes; it catches up when it
	// starts again.
	billing.stop()
	for i := range 3 {
		place(t, orders, fmt.Sprintf("while billing is down %d", i), "")
	}
	waitRelayed(t, orders)
	brokerB = nats.New(brokerConfig(prefix, url))
	billing, module := startBilling(t, billingDB, brokerB, brokerB)
	waitInvoices(t, billing, 4)

	// 3. The broker connection of orders is cut: requests are still
	// served, the events wait in its outbox, and flow when it is back.
	px.cut()
	for i := range 2 {
		place(t, orders, fmt.Sprintf("while the broker is away %d", i), "")
	}
	res, err := http.Get("http://" + orders.server.Addr() + web.PathReady)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Errorf("readiness of orders while the broker is away: %v %v", res, err)
	}
	if res != nil {
		_ = res.Body.Close()
	}
	time.Sleep(500 * time.Millisecond)
	if out := status(t, orders); !strings.Contains(out, "broker:orders.created") || invoices(t, billing) != 4 {
		t.Errorf("while the broker is away: %d invoices\n%s", invoices(t, billing), out)
	}
	px.restore()
	waitInvoices(t, billing, 6)
	waitRelayed(t, billing)
	time.Sleep(300 * time.Millisecond)
	if n := invoices(t, billing); n != 6 {
		t.Errorf("%d invoices, want 6", n)
	}
	if n := module.calls.Load(); n != 5 { // the instance started in step 2
		t.Errorf("the handler of the second billing instance ran %d times for the 5 events since its start", n)
	}
	if !strings.Contains(orders.logs.String(), `"msg":"events.broker.unavailable"`) ||
		!strings.Contains(orders.logs.String(), `"msg":"events.broker.available"`) {
		t.Errorf("orders did not log the outage:\n%s", orders.logs.String())
	}
}

// lossyBroker loses the acknowledgement of the first delivery of every
// message: the inbox stores it, then the broker delivers it again, as when
// the process dies between the two.
type lossyBroker struct {
	*nats.Broker
	mu   sync.Mutex
	seen map[string]bool
}

func (b *lossyBroker) Consume(ctx context.Context, c events.BrokerConsumer, handle func(context.Context, events.BrokerMessage) error) error {
	return b.Broker.Consume(ctx, c, func(ctx context.Context, m events.BrokerMessage) error {
		if err := handle(ctx, m); err != nil {
			return err
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.seen[m.ID] {
			b.seen[m.ID] = true
			return errors.New("killed before the acknowledgement")
		}
		return nil
	})
}

// Two instances of billing in one consumer group, each losing
// acknowledgements: every event is invoiced once, its handler run once.
func TestInstancesOfAServiceHandleEachEventOnce(t *testing.T) {
	url := natsURL(t)
	prefix := natsPrefix(t, url)
	billingDB := datatest.Config(t)
	var modules []*billingModule
	var billing *service
	for range 2 {
		b := nats.New(brokerConfig(prefix, url))
		s, m := startBilling(t, billingDB, &lossyBroker{Broker: b, seen: map[string]bool{}}, b)
		billing = s
		modules = append(modules, m)
	}
	orders := startOrders(t, datatest.Config(t), prefix, url)
	const n = 30
	for i := range n {
		place(t, orders, fmt.Sprintf("order %d", i), "")
	}
	waitInvoices(t, billing, n)
	waitRelayed(t, billing)
	time.Sleep(time.Second)
	calls := modules[0].calls.Load() + modules[1].calls.Load()
	if calls != n || invoices(t, billing) != n {
		t.Errorf("%d handler calls and %d invoices for %d events", calls, invoices(t, billing), n)
	}
	if !strings.Contains(billing.logs.String(), `"msg":"events.duplicate"`) {
		t.Error("no redelivery was recognised: the test lost no acknowledgement")
	}
}

// TestARelayKilledMidPublishLosesNothing kills orders with SIGKILL after
// NATS stored an event and before the outbox recorded it: the next
// instance publishes it again, and the stream drops the copy.
func TestARelayKilledMidPublishLosesNothing(t *testing.T) {
	if os.Getenv("BROKER_CRASH_DB") != "" {
		crashingOrders()
		return
	}
	url := natsURL(t)
	prefix := natsPrefix(t, url)
	dbCfg := datatest.Config(t)
	child := exec.Command(os.Args[0], "-test.run=^TestARelayKilledMidPublishLosesNothing$")
	child.Env = append(os.Environ(), "BROKER_CRASH_DB="+dbCfg.URL, "BROKER_CRASH_PREFIX="+prefix, "BROKER_CRASH_NATS="+url)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	killer := time.AfterFunc(2*time.Minute, func() { _ = child.Process.Kill() })
	defer killer.Stop()
	lines := bufio.NewScanner(stdout)
	var published string
	for lines.Scan() {
		if id, ok := strings.CutPrefix(lines.Text(), "published "); ok {
			published = id
			break
		}
	}
	if published == "" {
		_ = child.Process.Kill()
		t.Fatalf("the instance did not publish: %v", lines.Err())
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()

	orders := startOrders(t, dbCfg, prefix, url)
	waitRelayed(t, orders)

	nc, err := natsgo.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	st, err := js.Stream(t.Context(), strings.ToUpper(prefix))
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 3 {
		t.Errorf("%d messages in the stream, want each of the 3 events once", info.State.Msgs)
	}
	var relayed int
	if err := orders.db.Pool().QueryRow(t.Context(),
		"SELECT count(*) FROM gosei_outbox_deliveries WHERE subscriber = 'broker:orders.created' AND state = 'delivered'").Scan(&relayed); err != nil {
		t.Fatal(err)
	}
	if relayed != 3 {
		t.Errorf("%d events recorded as relayed, want 3", relayed)
	}
}

// stalling publishes to NATS, then stalls forever after the second event:
// the process is killed there.
type stalling struct {
	*nats.Broker
	n atomic.Int32
}

func (s *stalling) Publish(ctx context.Context, m events.BrokerMessage) error {
	if err := s.Broker.Publish(ctx, m); err != nil {
		return err
	}
	if s.n.Add(1) == 2 {
		fmt.Printf("published %s\n", m.ID)
		select {}
	}
	return nil
}

// crashingOrders is the process the test above kills.
func crashingOrders() {
	dbCfg := data.Config{URL: os.Getenv("BROKER_CRASH_DB"), Migrate: true, MaxConns: 4}
	db := data.New(dbCfg, data.WithMigrations(ordersMigrations))
	b := nats.New(brokerConfig(os.Getenv("BROKER_CRASH_PREFIX"), os.Getenv("BROKER_CRASH_NATS")))
	box := outbox.New(db, outbox.Config{PollInterval: time.Hour}, outbox.WithBroker(&stalling{Broker: b}, OrderCreated{}))
	app := gosei.New(gosei.Config{Name: "orders"}, gosei.WithLogger(logger.Discard()))
	orders := &ordersModule{db: db, events: box}
	app.Use(db, b, orders, box)
	app.OnStart("publish", func(ctx context.Context) error {
		// Three events in one transaction: the relay takes them in one
		// batch.
		return db.Tx(ctx, func(ctx context.Context) error {
			for i := range 3 {
				if err := box.Publish(ctx, OrderCreated{ID: int64(i)}); err != nil {
					return err
				}
			}
			return nil
		})
	})
	_ = app.Run(context.Background())
	os.Exit(1)
}

// proxy is a TCP proxy to the NATS server that a test can cut.
type proxy struct {
	target string
	ln     net.Listener
	mu     sync.Mutex
	down   bool
	conns  []net.Conn
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{target: target, ln: ln}
	t.Cleanup(func() { _ = ln.Close(); p.cut() })
	go p.serve()
	return p
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

func (p *proxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		down := p.down
		p.mu.Unlock()
		if down {
			_ = c.Close()
			continue
		}
		s, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, s)
		p.mu.Unlock()
		go func() { _, _ = io.Copy(s, c); _ = s.Close() }()
		go func() { _, _ = io.Copy(c, s); _ = c.Close() }()
	}
}

func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = true
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

func (p *proxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = false
}
