package outbox_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/logger"
)

func TestStatusWideShowsTheWholeError(t *testing.T) {
	long := "events: payments.failed from billing carries no \"orderId\", which core.PaymentFailed requires: the publisher renamed or removed it"
	_, box := start(t, datatest.Config(t), outbox.Config{MaxAttempts: 1}, failing("orders", errors.New(long)))
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, box)

	out, err := command(t, box, "status")
	if err != nil || strings.Contains(out, long) || !strings.Contains(out, long[:77]+"...") || !strings.Contains(out, "events status --wide") {
		t.Errorf("status: %v\n%s", err, out)
	}
	out, err = command(t, box, "status", "--wide")
	if err != nil || !strings.Contains(out, long) || strings.Contains(out, "--wide") {
		t.Errorf("status --wide: %v\n%s", err, out)
	}
	if _, err := command(t, box, "status", "--all"); err == nil {
		t.Error("status --all: no error")
	}
}

// execute runs the events command in an application of its own on the
// database, with input as what a person types (none: no terminal).
func execute(t *testing.T, cfg data.Config, input *string, args ...string) (string, error) {
	t.Helper()
	db := data.New(cfg)
	var out bytes.Buffer
	opts := []gosei.Option{gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out), gosei.WithStdin(strings.NewReader(""), false)}
	if input != nil {
		opts[2] = gosei.WithStdin(strings.NewReader(*input), true)
	}
	app := gosei.New(gosei.Config{Name: "test"}, opts...)
	app.Use(db, failing("billing", nil), &subscriber{"mail", newLog().handle}, outbox.New(db, outbox.Config{}))
	err := app.Execute(context.Background(), append([]string{"events"}, args...))
	return out.String(), err
}

func TestDiscardDeletesTheFailedDeliveriesItNamesAfterAsking(t *testing.T) {
	cfg := datatest.Config(t)
	billingDown, mailDown := errors.New("billing is down"), errors.New("mail is down")
	db, box := start(t, cfg, outbox.Config{MaxAttempts: 1}, failing("billing", billingDown), failing("mail", mailDown))
	for id := range int64(2) {
		if err := box.Publish(context.Background(), Created{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	waitParked(t, box)
	failed := func(sub string) int {
		return count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'failed' AND subscriber = $1", sub)
	}
	if failed("billing:orders.created") != 2 || failed("mail:orders.created") != 2 {
		t.Fatal("the deliveries did not fail")
	}

	// Without a terminal, nothing is deleted without --yes.
	out, err := execute(t, cfg, nil, "discard", "billing")
	if !errors.Is(err, gosei.ErrNotConfirmed) || !strings.Contains(out, "Discarding deletes 2 failed deliveries of billing for good") || !strings.Contains(out, "billing is down") {
		t.Fatalf("without a terminal: %v\n%s", err, out)
	}
	if failed("billing:orders.created") != 2 {
		t.Fatal("deleted without --yes")
	}

	// "no" changes nothing.
	no := "n\n"
	out, err = execute(t, cfg, &no, "discard", "billing")
	if err != nil || !strings.Contains(out, "Delete them? [y/N]") || !strings.Contains(out, "nothing deleted") {
		t.Fatalf("no: %v\n%s", err, out)
	}
	if failed("billing:orders.created") != 2 || failed("mail:orders.created") != 2 {
		t.Fatal("a no deleted something")
	}

	// One event: its failed deliveries of every subscriber.
	var eventID string
	if err := db.Pool().QueryRow(context.Background(), "SELECT id::text FROM gosei_outbox_events ORDER BY published_at, id LIMIT 1").Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	yes := "yes\n"
	out, err = execute(t, cfg, &yes, "discard", strings.ToUpper(eventID))
	if err != nil || !strings.Contains(out, "deleted 2 of them") {
		t.Fatalf("an event: %v\n%s", err, out)
	}
	if failed("billing:orders.created") != 1 || failed("mail:orders.created") != 1 {
		t.Fatal("discarding an event deleted more than its deliveries")
	}

	// A subscriber, with --yes: the deliveries of the others stay.
	out, err = execute(t, cfg, nil, "discard", "--yes", "billing:orders.created")
	if err != nil || !strings.Contains(out, "deleted 1 of them") {
		t.Fatalf("--yes: %v\n%s", err, out)
	}
	if failed("billing:orders.created") != 0 || failed("mail:orders.created") != 1 {
		t.Fatal("discarding a subscriber deleted the deliveries of another")
	}
	out, err = execute(t, cfg, nil, "discard", "billing")
	if err != nil || out != "no failed delivery of billing: nothing to discard\n" {
		t.Fatalf("nothing left: %v %q", err, out)
	}
	if _, err := execute(t, cfg, nil, "discard", "nobody"); err == nil || !strings.Contains(err.Error(), `"nobody"`) {
		t.Fatalf("an unknown subscriber: %v", err)
	}
	if _, err := execute(t, cfg, nil, "discard"); err == nil {
		t.Fatal("discard of nothing named")
	}

	// A subscriber the application no longer has: its pending deliveries,
	// which nothing here delivers, are discarded too; "events status"
	// says so.
	if _, err := db.Pool().Exec(context.Background(), `WITH e AS (INSERT INTO gosei_outbox_events (id, name, payload)
		VALUES (gen_random_uuid(), 'orders.created', '{}') RETURNING id)
		INSERT INTO gosei_outbox_deliveries (event_id, subscriber) SELECT id, 'gone:orders.created' FROM e`); err != nil {
		t.Fatal(err)
	}
	out, err = execute(t, cfg, nil, "status")
	if err != nil || !strings.Contains(out, "events discard <subscriber>") || strings.Contains(out, "DELETE FROM") {
		t.Fatalf("status of a removed subscriber: %v\n%s", err, out)
	}
	out, err = execute(t, cfg, nil, "discard", "--yes", "gone")
	if err != nil || !strings.Contains(out, "Discarding deletes 1 delivery (failed, or to a subscriber not in this application) of gone") ||
		!strings.Contains(out, "deleted 1 of them") {
		t.Fatalf("a removed subscriber: %v\n%s", err, out)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE subscriber = 'gone:orders.created'"); n != 0 {
		t.Errorf("%d deliveries of the removed subscriber left", n)
	}
}
