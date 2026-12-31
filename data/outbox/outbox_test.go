package outbox_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
)

// Created is the event of the tests.
type Created struct {
	ID   int64
	Name string
}

func (Created) EventName() string { return "orders.created" }

// Cancelled is an event most tests have no subscriber for.
type Cancelled struct{ ID int64 }

func (Cancelled) EventName() string { return "orders.cancelled" }

// subscriber is a module that handles Created with handle.
type subscriber struct {
	name   string
	handle func(ctx context.Context, e Created) error
}

func (m *subscriber) Name() string { return m.name }
func (m *subscriber) Subscribe(s *events.Subscriptions) {
	events.On(s, m.handle)
}

// log records deliveries: event ID → the attempts that reached the handler.
type log struct {
	mu  sync.Mutex
	got map[string][]events.Delivery
	ids []int64
}

func newLog() *log { return &log{got: map[string][]events.Delivery{}} }

func (l *log) handle(ctx context.Context, e Created) error {
	d, _ := events.DeliveryFrom(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got[d.ID] = append(l.got[d.ID], d)
	l.ids = append(l.ids, e.ID)
	return nil
}

func (l *log) orderIDs() []int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]int64(nil), l.ids...)
}

// fast is a configuration for tests: quick retries, a short lease.
var fast = outbox.Config{PollInterval: 200 * time.Millisecond, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond, MaxAttempts: 3}

// start runs an application of the database cfg, the modules and an
// outbox, and returns the database and the outbox.
func start(t *testing.T, dbCfg data.Config, cfg outbox.Config, modules ...gosei.Module) (*data.DB, *outbox.Outbox) {
	t.Helper()
	db := data.New(dbCfg)
	box := outbox.New(db, cfg)
	app := goseitest.New()
	app.Use(db).Use(modules...).Use(box)
	goseitest.Run(t, app)
	return db, box
}

func wait(t *testing.T, box *outbox.Outbox) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := box.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

// waitParked is wait where something is parked; it returns what Wait says.
func waitParked(t *testing.T, box *outbox.Outbox) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := box.Wait(ctx)
	if !errors.Is(err, events.ErrParked) {
		t.Fatalf("Wait with something parked: %v", err)
	}
	return err.Error()
}

func count(t *testing.T, db *data.DB, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCommittedEventsAreDeliveredRolledBackOnesAreNot(t *testing.T) {
	got := newLog()
	db, box := start(t, datatest.Config(t), fast, &subscriber{"mail", got.handle})
	ctx := context.Background()
	if _, err := db.Pool().Exec(ctx, "CREATE TABLE orders (id bigint PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}

	place := func(id int64, fail bool) error {
		return db.Tx(ctx, func(ctx context.Context) error {
			if _, err := db.Conn(ctx).Exec(ctx, "INSERT INTO orders VALUES ($1)", id); err != nil {
				return err
			}
			if err := box.Publish(ctx, Created{ID: id}); err != nil {
				return err
			}
			if fail {
				return errors.New("payment refused")
			}
			return nil
		})
	}
	if err := place(1, false); err != nil {
		t.Fatal(err)
	}
	if err := place(2, true); err == nil {
		t.Fatal("the transaction did not fail")
	}
	if err := place(3, false); err != nil {
		t.Fatal(err)
	}
	wait(t, box)

	ids := got.orderIDs()
	slices.Sort(ids)
	if !slices.Equal(ids, []int64{1, 3}) {
		t.Errorf("delivered orders %v; want 1 and 3, not the rolled back 2", ids)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_events"); n != 2 {
		t.Errorf("%d events stored, want 2", n)
	}
}

func TestPublishWithoutATransaction(t *testing.T) {
	got := newLog()
	_, box := start(t, datatest.Config(t), fast, &subscriber{"mail", got.handle})
	if err := box.Publish(context.Background(), Created{ID: 1}, Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	wait(t, box)
	if ids := got.orderIDs(); len(ids) != 2 {
		t.Errorf("delivered %v", ids)
	}
}

func TestTheHandlerGetsTheEventIDAndTheRequestID(t *testing.T) {
	type seen struct {
		d         events.Delivery
		requestID string
		err       error
	}
	ch := make(chan seen, 1)
	_, box := start(t, datatest.Config(t), fast, &subscriber{"mail", func(ctx context.Context, e Created) error {
		d, _ := events.DeliveryFrom(ctx)
		ch <- seen{d, logger.RequestID(ctx), ctx.Err()}
		return nil
	}})
	ctx, cancel := context.WithCancel(logger.WithRequestID(context.Background(), "req-7"))
	if err := box.Publish(ctx, Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	cancel() // the request ends before the delivery
	s := <-ch
	if s.d.ID == "" || s.d.Event != "orders.created" || s.d.Subscriber != "mail:orders.created" || s.d.Attempt != 1 || s.d.PublishedAt.IsZero() {
		t.Errorf("delivery %+v", s.d)
	}
	if s.requestID != "req-7" || s.err != nil {
		t.Errorf("request ID %q, context error %v", s.requestID, s.err)
	}
}

func TestEventWithoutSubscribersIsNotStored(t *testing.T) {
	db, box := start(t, datatest.Config(t), fast)
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatalf("an event nobody subscribes to: %v", err)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_events"); n != 0 {
		t.Errorf("%d events stored", n)
	}
}

// An event nobody subscribes to is delivered to nobody: it is not stored,
// but that it was published is — with the transaction, so a rolled-back
// one is not counted —, "events status" counts it, and the first one is
// logged at WARN, once.
func TestAnEventNobodySubscribesToIsCountedAndLoggedOnce(t *testing.T) {
	var out syncBuffer
	db := data.New(datatest.Config(t))
	box := outbox.New(db, fast)
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.New(logger.Config{Output: &out, Format: logger.FormatText})))
	app.Use(db, &subscriber{"mail", newLog().handle}, box)
	goseitest.Run(t, app)

	ctx := context.Background()
	for range 2 {
		if err := box.Publish(ctx, Cancelled{ID: 1}); err != nil {
			t.Fatal(err)
		}
	}
	err := db.Tx(ctx, func(ctx context.Context) error {
		if err := box.Publish(ctx, Cancelled{ID: 2}, Created{ID: 2}); err != nil {
			t.Fatal(err)
		}
		return errors.New("rolled back")
	})
	if err == nil {
		t.Fatal("the transaction was not rolled back")
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_events"); n != 0 {
		t.Errorf("%d events stored", n)
	}
	log := out.String()
	if strings.Count(log, "events.unheard") != 1 || !strings.Contains(log, "level=WARN msg=events.unheard event=orders.cancelled") {
		t.Errorf("want one warning about orders.cancelled:\n%s", log)
	}
	status, err := command(t, box, "status")
	if err != nil || !strings.Contains(status, "Published while no module subscribed to them") || !regexp.MustCompile(`\norders\.cancelled +2 +20`).MatchString(status) {
		t.Errorf("events status: %v\n%s", err, status)
	}
}

// An event whose transaction rolls back was never published: it is not
// logged as published, nor as unheard; once one commits, it is.
func TestARolledBackEventIsNotLogged(t *testing.T) {
	var out syncBuffer
	db := data.New(datatest.Config(t))
	box := outbox.New(db, fast)
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.New(logger.Config{Output: &out, Format: logger.FormatText, Level: slog.LevelDebug})))
	app.Use(db, &subscriber{"mail", newLog().handle}, box)
	goseitest.Run(t, app)

	ctx := context.Background()
	err := db.Tx(ctx, func(ctx context.Context) error {
		if err := box.Publish(ctx, Cancelled{ID: 1}, Created{ID: 1}); err != nil {
			t.Fatal(err)
		}
		if log := out.String(); strings.Contains(log, "events.published") || strings.Contains(log, "events.unheard") {
			t.Errorf("logged before the commit:\n%s", log)
		}
		return errors.New("rolled back")
	})
	if err == nil {
		t.Fatal("the transaction was not rolled back")
	}
	if log := out.String(); strings.Contains(log, "events.published") || strings.Contains(log, "events.unheard") {
		t.Errorf("a rolled-back event is logged:\n%s", log)
	}

	if err := db.Tx(ctx, func(ctx context.Context) error { return box.Publish(ctx, Cancelled{ID: 2}, Created{ID: 2}) }); err != nil {
		t.Fatal(err)
	}
	log := out.String()
	if !strings.Contains(log, "msg=events.published event=orders.cancelled") || !strings.Contains(log, "msg=events.published event=orders.created") ||
		strings.Count(log, "msg=events.unheard event=orders.cancelled") != 1 {
		t.Errorf("a committed event is not logged:\n%s", log)
	}
}

// syncBuffer is a bytes.Buffer safe for the goroutines of a logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPublishRefusesAnInvalidEvent(t *testing.T) {
	_, box := start(t, datatest.Config(t), fast, &subscriber{"mail", newLog().handle})
	if err := box.Publish(context.Background(), badName{}); err == nil || !strings.Contains(err.Error(), "lower-case words") {
		t.Errorf("Publish: %v", err)
	}
}

type badName struct{}

func (badName) EventName() string { return "" }

// command runs the events command and returns its output.
func command(t *testing.T, box *outbox.Outbox, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := box.Commands()[0].Run(context.Background(), &out, args)
	return out.String(), err
}

func TestFailuresAreRetriedParkedAndRetriedOnRequest(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	var attempts atomic.Int32
	failing := &subscriber{"billing", func(ctx context.Context, e Created) error {
		attempts.Add(1)
		if broken.Load() {
			return fmt.Errorf("the billing service is down\nsecond line")
		}
		return nil
	}}
	healthy := newLog()
	db, box := start(t, datatest.Config(t), fast, failing, &subscriber{"mail", healthy.handle})

	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, box) // returns when billing is parked

	if n := attempts.Load(); n != 3 {
		t.Errorf("%d attempts, want MaxAttempts = 3", n)
	}
	if ids := healthy.orderIDs(); len(ids) != 1 {
		t.Errorf("the healthy subscriber got %v: a failing one must not hold it back or re-run it", ids)
	}
	var state, lastErr string
	if err := db.Pool().QueryRow(context.Background(),
		"SELECT state, last_error FROM gosei_outbox_deliveries WHERE subscriber = 'billing:orders.created'").Scan(&state, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || lastErr != "the billing service is down" {
		t.Errorf("parked as %q with %q", state, lastErr)
	}

	out, err := command(t, box, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"SUBSCRIBER              PENDING  RETRYING  FAILED  DELIVERED\nbilling:orders.created  0        0         1       0\nmail:orders.created     0        0         0       1\n",
		"Deliveries with errors, newest first:",
		"orders.created  billing:orders.created  failed  3         -             the billing service is down",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("events status lacks %q:\n%s", want, out)
		}
	}

	// Still parked: nothing retries it until asked.
	time.Sleep(100 * time.Millisecond)
	if n := attempts.Load(); n != 3 {
		t.Errorf("a parked delivery was retried: %d attempts", n)
	}

	broken.Store(false)
	if _, err := command(t, box, "retry", "nobody"); err == nil || !strings.Contains(err.Error(), `no subscriber or module "nobody"`) {
		t.Errorf("retry of an unknown subscriber: %v", err)
	}
	out, err = command(t, box, "retry", "billing")
	if err != nil || out != "re-queued 1 failed delivery of billing\n" {
		t.Fatalf("retry: %v %q", err, out)
	}
	wait(t, box)
	if n := attempts.Load(); n != 4 {
		t.Errorf("%d attempts after the retry, want 4", n)
	}
	out, err = command(t, box, "status")
	if err != nil || !strings.Contains(out, "billing:orders.created  0        0         0       1\n") || strings.Contains(out, "with errors") {
		t.Errorf("status after the retry: %v\n%s", err, out)
	}
	if ids := healthy.orderIDs(); len(ids) != 1 {
		t.Errorf("the retry re-ran the healthy subscriber: %v", ids)
	}
}

func TestAPanicIsAFailure(t *testing.T) {
	db, box := start(t, datatest.Config(t), outbox.Config{MaxAttempts: 1},
		&subscriber{"mail", func(context.Context, Created) error { panic("nil map") }})
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, box)
	var lastErr string
	if err := db.Pool().QueryRow(context.Background(), "SELECT last_error FROM gosei_outbox_deliveries WHERE state = 'failed'").Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if lastErr != "panic: nil map" {
		t.Errorf("last error %q", lastErr)
	}
}

func TestTheCommand(t *testing.T) {
	_, box := start(t, datatest.Config(t), fast, &subscriber{"mail", newLog().handle})
	if out, err := command(t, box); err == nil || !strings.Contains(out, "Usage: events <action>") {
		t.Errorf("no action: %v\n%s", err, out)
	}
	if _, err := command(t, box, "replay"); err == nil || !strings.Contains(err.Error(), `unknown action "replay"`) {
		t.Errorf("unknown action: %v", err)
	}
	out, err := command(t, box, "retry")
	if err != nil || out != "re-queued 0 failed deliveries\n" {
		t.Errorf("retry with nothing failed: %v %q", err, out)
	}
	out, err = command(t, box, "status")
	if err != nil || out != "SUBSCRIBER           PENDING  RETRYING  FAILED  DELIVERED\nmail:orders.created  0        0         0       0\n" {
		t.Errorf("status: %v\n%q", err, out)
	}
}

func TestTheCommandRunsWithoutStart(t *testing.T) {
	cfg := datatest.Config(t)
	start(t, cfg, fast) // creates the tables

	db := data.New(cfg)
	box := outbox.New(db, outbox.Config{})
	var out bytes.Buffer
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(db, &subscriber{"mail", newLog().handle}, box)
	if err := app.Execute(context.Background(), []string{"events", "status"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "mail:orders.created  0") {
		t.Errorf("events status:\n%s", out.String())
	}
}

func TestDeliveriesToAnUnknownSubscriberDoNotWedgeTheRelay(t *testing.T) {
	cfg := datatest.Config(t)
	got := newLog()
	// An earlier version had a second subscriber, since removed: its
	// delivery is in the table. (Run as a command, the application stores
	// the event without starting a relay that would deliver it.)
	{
		db := data.New(cfg)
		box := outbox.New(db, fast)
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
		app.Use(db, &subscriber{"audit", newLog().handle}, box)
		if err := app.Execute(context.Background(), []string{"migrate", "up"}); err != nil {
			t.Fatal(err)
		}
		if err := db.Connected(context.Background(), func(ctx context.Context) error {
			return box.Publish(ctx, Created{ID: 1})
		}); err != nil {
			t.Fatal(err)
		}
	}

	db, box := start(t, cfg, fast, &subscriber{"mail", got.handle})
	if err := box.Publish(context.Background(), Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	wait(t, box)
	if ids := got.orderIDs(); len(ids) != 1 || ids[0] != 2 {
		t.Errorf("delivered %v", ids)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE subscriber = 'audit:orders.created' AND state = 'pending' AND attempts = 0"); n != 1 {
		t.Errorf("the delivery of the removed subscriber was touched: %d", n)
	}
	out, err := command(t, box, "status")
	if err != nil || !strings.Contains(out, "audit:orders.created (not subscribed in this application)  1") ||
		!strings.Contains(out, "delete them with\nevents discard <subscriber>.") {
		t.Errorf("status: %v\n%s", err, out)
	}
}

func TestDeliveredEventsAreDeletedAfterTheRetention(t *testing.T) {
	cfg := fast
	cfg.Retention = time.Millisecond
	cfg.MaxAttempts = 1
	db, box := start(t, datatest.Config(t), cfg,
		&subscriber{"mail", newLog().handle},
		&subscriber{"billing", func(ctx context.Context, e Created) error {
			if e.ID == 2 {
				return errors.New("refused")
			}
			return nil
		}})
	if err := box.Publish(context.Background(), Created{ID: 1}, Created{ID: 2}, Cancelled{ID: 3}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, box)

	// The relay prunes every second at this retention.
	deadline := time.Now().Add(15 * time.Second)
	for {
		deliveries := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries")
		evs := count(t, db, "SELECT count(*) FROM gosei_outbox_events")
		unheard := count(t, db, "SELECT count(*) FROM gosei_outbox_unheard")
		if deliveries == 1 && evs == 1 && unheard == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the retention: %d deliveries, %d events, %d events published to nobody; want the failed one and its event", deliveries, evs, unheard)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'failed'"); n != 1 {
		t.Error("a failed delivery was deleted")
	}
}

// TestSeveralRelaysDeliverEachDeliveryOnce runs four instances of an
// application on one database: without failures, every delivery reaches
// the handler exactly once.
func TestSeveralRelaysDeliverEachDeliveryOnce(t *testing.T) {
	cfg := datatest.Config(t)
	got := newLog()
	var boxes []*outbox.Outbox
	var by [4]atomic.Int32 // deliveries by instance
	for i := range 4 {
		_, box := start(t, cfg, outbox.Config{Workers: 4, PollInterval: 100 * time.Millisecond}, &subscriber{"mail", func(ctx context.Context, e Created) error {
			by[i].Add(1)
			return got.handle(ctx, e)
		}})
		boxes = append(boxes, box)
	}
	const n = 200
	var publishers sync.WaitGroup
	for i, box := range boxes {
		publishers.Go(func() {
			for j := range n / len(boxes) {
				if err := box.Publish(context.Background(), Created{ID: int64(i*1000 + j)}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	publishers.Wait()
	wait(t, boxes[0])

	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.got) != n {
		t.Errorf("%d events delivered, want %d", len(got.got), n)
	}
	for id, ds := range got.got {
		if len(ds) != 1 {
			t.Errorf("event %s delivered %d times", id, len(ds))
		}
	}
	working := 0
	for i := range by {
		if by[i].Load() > 0 {
			working++
		}
	}
	if working < 2 {
		t.Errorf("one instance did all the work: %v %v %v %v", by[0].Load(), by[1].Load(), by[2].Load(), by[3].Load())
	}
}

// TestADeliveryInterruptedByACrashIsDeliveredAgain kills a process in the
// middle of a delivery, with SIGKILL: nothing of it is recorded, and the
// next instance delivers the event once its lease runs out.
func TestADeliveryInterruptedByACrashIsDeliveredAgain(t *testing.T) {
	if url := os.Getenv("OUTBOX_CRASH_URL"); url != "" {
		crashingInstance(url)
		return
	}
	cfg := datatest.Config(t)
	child := exec.Command(os.Args[0], "-test.run=^TestADeliveryInterruptedByACrashIsDeliveredAgain$")
	child.Env = append(os.Environ(), "OUTBOX_CRASH_URL="+cfg.URL)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	var eventID string
	for lines.Scan() {
		if id, ok := strings.CutPrefix(lines.Text(), "handling "); ok {
			eventID = id
			break
		}
	}
	if eventID == "" {
		_ = child.Process.Kill()
		t.Fatalf("the instance did not start the delivery: %v", lines.Err())
	}
	if err := child.Process.Kill(); err != nil { // SIGKILL: no shutdown at all
		t.Fatal(err)
	}
	_ = child.Wait()

	got := newLog()
	_, box := start(t, cfg, outbox.Config{Timeout: 250 * time.Millisecond, PollInterval: 100 * time.Millisecond}, &subscriber{"mail", got.handle})
	wait(t, box)
	got.mu.Lock()
	defer got.mu.Unlock()
	ds := got.got[eventID]
	if len(got.got) != 1 || len(ds) != 1 || ds[0].Attempt != 2 {
		t.Errorf("after the crash: %+v", got.got)
	}
}

// crashingInstance is the process killed by the test above: it publishes an
// event and blocks in its handler.
func crashingInstance(url string) {
	db := data.New(data.Config{URL: url, Migrate: true})
	box := outbox.New(db, outbox.Config{Workers: 1, Timeout: 250 * time.Millisecond, PollInterval: 100 * time.Millisecond})
	app := gosei.New(gosei.Config{Name: "crashing"}, gosei.WithLogger(logger.Discard()))
	app.Use(db, &subscriber{"mail", func(ctx context.Context, e Created) error {
		d, _ := events.DeliveryFrom(ctx)
		fmt.Printf("handling %s\n", d.ID)
		select {} // until killed
	}}, box)
	app.OnStart("publish", func(ctx context.Context) error {
		go func() { _ = box.Publish(context.Background(), Created{ID: 1}) }()
		return nil
	})
	_ = app.Run(context.Background())
	os.Exit(1)
}

// running runs the application until the test calls the returned stop,
// which cancels its context — SIGTERM — and returns what Run returned.
func running(t *testing.T, a *gosei.App) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(cancel)
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			t.Fatal("the application did not stop")
			return nil
		}
	}
}

// TestAHandlerRunningAtTheShutdownFinishes stops an application while a
// handler runs: the stop waits for it, and its delivery is recorded.
func TestAHandlerRunningAtTheShutdownFinishes(t *testing.T) {
	cfg := datatest.Config(t)
	taken, release := make(chan struct{}), make(chan struct{})
	db := data.New(cfg)
	box := outbox.New(db, outbox.Config{Workers: 1})
	a := gosei.New(gosei.Config{Name: "shop", ShutdownTimeout: time.Minute}, gosei.WithLogger(logger.Discard()))
	a.Use(db, &subscriber{"mail", func(ctx context.Context, e Created) error {
		close(taken)
		<-release
		return ctx.Err()
	}}, box)
	a.OnStart("publish", func(context.Context) error {
		go func() { _ = box.Publish(context.Background(), Created{ID: 1}) }()
		return nil
	})
	stop := running(t, a)
	<-taken
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	close(release)
	if err := <-stopped; err != nil {
		t.Fatalf("the shutdown failed: %v", err)
	}
	check, _ := start(t, cfg, outbox.Config{})
	if n := count(t, check, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'delivered' AND attempts = 1"); n != 1 {
		t.Errorf("%d deliveries recorded as delivered; want the one whose handler finished during the shutdown", n)
	}
}

// TestADeliveryCutByTheShutdownIsReleased stops the outbox at its
// deadline while a handler runs that ignores its cancelled context: the
// handler is abandoned, and its delivery given back — the attempt not
// counted, due at once — before Stop returns, so that another instance
// delivers it now, not after the lease. The deadline is a context that has
// ended: nothing depends on how fast the machine is.
func TestADeliveryCutByTheShutdownIsReleased(t *testing.T) {
	cfg := datatest.Config(t)
	taken, never := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(never) })
	// A lease of two minutes, which the other instance must not wait for.
	_, box := start(t, cfg, outbox.Config{Workers: 1, Timeout: time.Minute}, &subscriber{"mail", func(ctx context.Context, e Created) error {
		close(taken)
		<-never // deaf to the cancellation
		return nil
	}})
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	<-taken
	deadline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := box.Stop(deadline); err == nil || !strings.Contains(err.Error(), "1 deliveries released") {
		t.Errorf("the stop returned %v; want the handler cut and its delivery released", err)
	}

	conn, err := pgx.Connect(context.Background(), cfg.URL)
	if err != nil {
		t.Fatal(err)
	}
	var attempts int
	var due bool
	err = conn.QueryRow(context.Background(), "SELECT attempts, next_attempt_at <= now() FROM gosei_outbox_deliveries").Scan(&attempts, &due)
	_ = conn.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 0 || !due {
		t.Errorf("after the stop: %d attempts, due now %v; want the attempt given back and the delivery due", attempts, due)
	}

	got := newLog()
	_, box2 := start(t, cfg, outbox.Config{Timeout: time.Minute, PollInterval: time.Minute}, &subscriber{"mail", got.handle})
	ctx, cancelWait := context.WithTimeout(context.Background(), 30*time.Second) // well under the lease
	defer cancelWait()
	if err := box2.Wait(ctx); err != nil {
		t.Fatalf("the other instance did not deliver the event before the lease: %v", err)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	for _, ds := range got.got {
		if len(ds) != 1 || ds[0].Attempt != 1 {
			t.Errorf("deliveries at the other instance: %+v; want one, the first attempt", ds)
		}
	}
}

// TestAnIdleOutboxStopsAfterItsDeadline: a deadline already over when an
// instance holding nothing stops interrupts nothing — no error, nothing
// reported as cut.
func TestAnIdleOutboxStopsAfterItsDeadline(t *testing.T) {
	_, box := start(t, datatest.Config(t), fast, &subscriber{"mail", newLog().handle})
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	wait(t, box) // delivered: nothing in hand
	deadline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := box.Stop(deadline); err != nil {
		t.Errorf("an idle outbox failed to stop: %v", err)
	}
}

// Renamed is Created as another version of the application has it: the ID
// is a text.
type Renamed struct{ ID string }

func (Renamed) EventName() string { return "orders.created" }

// A payload that does not decode into the type of the handler is parked at
// the first attempt, with an error that says why: retrying cannot help.
func TestAnEventThatDoesNotDecodeIsParkedAtOnce(t *testing.T) {
	got := newLog()
	db, box := start(t, datatest.Config(t), fast, &subscriber{"mail", got.handle})
	if err := box.Publish(context.Background(), Renamed{ID: "seven"}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, box)
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'failed' AND attempts = 1 AND last_error LIKE '%orders.created does not decode into%'"); n != 1 {
		t.Errorf("%d deliveries parked at the first attempt, want 1", n)
	}
	if ids := got.orderIDs(); len(ids) != 0 {
		t.Errorf("the handler got %v", ids)
	}
}
