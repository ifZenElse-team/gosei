package outbox_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/internal/relay"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/goseitest"
)

// TestTheLeaseOfARunningDeliveryIsRenewed: at a beat the instance renews the
// lease of what it holds; a delivery another instance took meanwhile it
// gives up — the handler is cancelled, and its outcome changes nothing. The
// test makes the beats, and the time that passes between them.
func TestTheLeaseOfARunningDeliveryIsRenewed(t *testing.T) {
	db := data.New(datatest.Config(t))
	box := outbox.New(db, outbox.Config{Workers: 1, Timeout: time.Hour})
	ticks := make(chan time.Time)
	outbox.Beats(box, ticks)
	running, ended := make(chan struct{}), make(chan error, 1)
	app := goseitest.New()
	app.Use(db, &subscriber{"mail", func(ctx context.Context, _ Created) error {
		close(running)
		<-ctx.Done()
		ended <- context.Cause(ctx)
		return ctx.Err()
	}}, box)
	goseitest.Run(t, app)
	if err := box.Publish(context.Background(), Created{ID: 1}); err != nil {
		t.Fatal(err)
	}
	<-running
	left := func(from, to time.Duration) int {
		return count(t, db, `SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'pending'
			AND next_attempt_at - now() BETWEEN $1 * interval '1 second' AND $2 * interval '1 second'`, from.Seconds(), to.Seconds())
	}
	if left(0, relay.Lease) != 1 {
		t.Errorf("the claim leases the delivery for more than %s", relay.Lease)
	}
	// The lease is over, and nobody took the delivery yet.
	set := func(sql string) {
		t.Helper()
		if _, err := db.Pool().Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	set(`UPDATE gosei_outbox_deliveries SET next_attempt_at = now() - interval '1 hour'`)
	ticks <- time.Time{}
	ticks <- time.Time{} // taken once the first beat is over
	if left(0, relay.Lease) != 1 {
		t.Error("a beat did not renew the lease")
	}

	// Another instance takes it.
	set(`UPDATE gosei_outbox_deliveries SET attempts = attempts + 1, next_attempt_at = now() + interval '1 hour'`)
	ticks <- time.Time{}
	if cause := <-ended; cause != relay.ErrLeaseLost {
		t.Errorf("the handler was cancelled because of %v", cause)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !slices.ContainsFunc(goseitest.Logs(app, ""), func(l string) bool { return strings.Contains(l, "msg=events.superseded") }) {
		if time.Now().After(deadline) {
			t.Fatal("the outcome of the handler that lost its lease is not superseded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if left(50*time.Minute, time.Hour) != 1 {
		t.Error("the delivery of the other instance was changed")
	}
}

// A failure that says trying again cannot help parks the delivery at the
// first attempt, and says so; any other is retried.
func TestAPermanentFailureIsParkedAtOnce(t *testing.T) {
	db, box := start(t, datatest.Config(t), fast, &subscriber{"mail", func(_ context.Context, e Created) error {
		err := errors.New("no such recipient\x00 \xff")
		if e.ID == 1 {
			return fmt.Errorf("send: %w", gosei.Permanent(err))
		}
		return gosei.Retryable(gosei.Permanent(err))
	}})
	if err := box.Publish(context.Background(), Created{ID: 1}, Created{ID: 2}); err != nil {
		t.Fatal(err)
	}
	if said := waitParked(t, box); !strings.Contains(said, "\n  orders.created to mail:orders.created, attempt 1: permanent: send: no such recipient") ||
		!strings.Contains(said, "\n  orders.created to mail:orders.created, attempt 3: no such recipient") {
		t.Errorf("Wait says %q", said)
	}
	for attempts, lastError := range map[int]string{1: "permanent: send: no such recipient ", 3: "no such recipient "} {
		if n := count(t, db, "SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'failed' AND attempts = $1 AND last_error = $2", attempts, lastError); n != 1 {
			t.Errorf("%d deliveries parked after %d attempts with %q, want 1", n, attempts, lastError)
		}
	}
}
