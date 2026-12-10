package outbox_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/goseitest"
)

// holdingOutcomes returns a hold for outbox.HoldOutcomes: every outcome waits
// until release is called, and says on writing that it waits. Defer
// release, so that the stop at the end of the test does not wait for it.
func holdingOutcomes() (hold func(), writing <-chan struct{}, release func()) {
	w, r := make(chan struct{}, 100), make(chan struct{})
	var once sync.Once
	return func() {
			select {
			case w <- struct{}{}:
			default:
			}
			<-r
		}, w, func() {
			once.Do(func() { close(r) })
		}
}

// heldOutbox starts an outbox of three workers and a lease of 200ms whose
// outcomes wait for hold.
func heldOutbox(t *testing.T, cfg data.Config, hold func(), got *log) (*data.DB, *outbox.Outbox, func() []string) {
	t.Helper()
	cfg.MaxConns = 4
	db := data.New(cfg)
	box := outbox.New(db, outbox.Config{Workers: 3, Timeout: 100 * time.Millisecond, PollInterval: 50 * time.Millisecond})
	if hold != nil {
		outbox.HoldOutcomes(box, hold)
	}
	app := goseitest.New()
	app.Use(db, &subscriber{"mail", got.handle}, box)
	goseitest.Run(t, app)
	return db, box, func() []string { return goseitest.Logs(app, "") }
}

// leaseOver waits until the lease of every pending delivery has run out
// on the clock of the database.
func leaseOver(t *testing.T, db *data.DB) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'pending' AND next_attempt_at > now()") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the lease did not run out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAnInstanceNeverTakesBackADeliveryItHolds: the handler has returned
// and the outcome waits — a slow database — past the lease. The other
// workers of the instance leave the delivery alone: it is handled once.
func TestAnInstanceNeverTakesBackADeliveryItHolds(t *testing.T) {
	got := newLog()
	hold, writing, release := holdingOutcomes()
	defer release()
	db, box, logs := heldOutbox(t, datatest.Config(t), hold, got)
	ctx := context.Background()
	if err := box.Publish(ctx, Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	<-writing
	leaseOver(t, db)
	// The other worker is free: a claim that takes the second delivery
	// would have taken the first, older and due, before it.
	if err := box.Publish(ctx, Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !slices.Contains(got.orderIDs(), 2) {
		if time.Now().After(deadline) {
			t.Fatal("the second event was not handled")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ids := got.orderIDs(); !slices.Equal(ids, []int64{1, 2}) {
		t.Fatalf("while the outcome waited: handled %v; the delivery held was taken back", ids)
	}
	release()
	wait(t, box)
	if ids := got.orderIDs(); !slices.Equal(ids, []int64{1, 2}) {
		t.Errorf("handled %v, want each event once", ids)
	}
	delivered := 0
	for _, line := range logs() {
		if strings.Contains(line, "msg=events.delivered") {
			delivered++
		}
	}
	if delivered != 2 {
		t.Errorf("%d events.delivered records, want 2", delivered)
	}
}

// TestALateDeliveryOutcomeChangesNothing: another instance takes back a
// delivery whose outcome waits past the lease, as at least once wants;
// the late outcome then changes nothing, and is not logged as delivered.
func TestALateDeliveryOutcomeChangesNothing(t *testing.T) {
	cfg := datatest.Config(t)
	got := newLog()
	hold, writing, release := holdingOutcomes()
	defer release()
	db, slow, slowLogs := heldOutbox(t, cfg, hold, got)
	if err := slow.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	<-writing
	leaseOver(t, db)
	_, other, _ := heldOutbox(t, cfg, nil, got)
	wait(t, other)
	release()
	stopped, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := slow.Stop(stopped); err != nil { // returns once its outcome is written
		t.Fatal(err)
	}
	got.mu.Lock()
	for _, ds := range got.got {
		if len(ds) != 2 || ds[1].Attempt != 2 {
			t.Errorf("delivered as %+v; want the first attempt, then the second taken back", ds)
		}
	}
	got.mu.Unlock()
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'delivered' AND attempts = 2"); n != 1 {
		t.Errorf("%d deliveries recorded as the second attempt, want 1", n)
	}
	superseded := 0
	for _, line := range slowLogs() {
		if strings.Contains(line, "msg=events.delivered") {
			t.Errorf("an outcome not recorded is logged as delivered: %s", line)
		}
		if strings.Contains(line, "msg=events.superseded") && strings.Contains(line, "attempt=1") {
			superseded++
		}
	}
	if superseded != 1 {
		t.Errorf("%d events.superseded records for the late outcome, want 1", superseded)
	}
}
