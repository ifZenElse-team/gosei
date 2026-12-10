package eventstest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/events"
)

// BrokerHarness is the broker of one test of RunBrokerTests.
type BrokerHarness struct {
	// Open returns a client of the broker of the test. Every call returns a
	// new one — as a restarted instance, or another instance, of an
	// application would have — on the same broker, with the same subjects,
	// sharing nothing with the other tests. The suite closes nothing: Open
	// registers the clean-up with t.
	Open func(t *testing.T) events.Broker
	// AckWait is the acknowledgement timeout of the broker: after it, a
	// message whose handler did not return is delivered to another member.
	// Give it several seconds (10 s in the tests of gosei): the suite tells
	// a message handed back from one that timed out by arriving before it,
	// which must not depend on the speed of the machine.
	AckWait time.Duration
}

// RunBrokerTests runs the behaviour every events.Broker must have as
// subtests of t; open is called once per subtest. The suite is the same for
// MemoryBroker and the NATS JetStream adapter; run it for another
// implementation the same way:
//
//	func TestBroker(t *testing.T) {
//		eventstest.RunBrokerTests(t, func(t *testing.T) eventstest.BrokerHarness {
//			prefix := uniquePrefix(t)
//			return eventstest.BrokerHarness{Open: func(t *testing.T) events.Broker { return open(t, prefix) }, AckWait: 10 * time.Second}
//		})
//	}
func RunBrokerTests(t *testing.T, open func(t *testing.T) BrokerHarness) {
	t.Helper()
	for _, tc := range []struct {
		name string
		fn   func(t *testing.T, h BrokerHarness)
	}{
		{"Subject", brokerSubject},
		{"PublishThenConsume", brokerPublishThenConsume},
		{"DuplicateIDIsDropped", brokerDuplicateID},
		{"FailedHandlerIsRetried", brokerFailedHandler},
		{"UnacknowledgedGoesToAnotherMember", brokerUnacknowledged},
		{"DurableGroupResumes", brokerDurableGroup},
		{"EveryGroupGetsEveryMessage", brokerTwoGroups},
		{"MembersOfAGroupShare", brokerCompetingMembers},
		{"ConsumeReturnsWhenTheContextEnds", brokerConsumeEnds},
		{"StoppingFinishesTheMessageInHandAndHandsBackTheRest", brokerStopping},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, open(t)) })
	}
}

// brokerWait is how long the suite waits for something it expects.
const brokerWait = 20 * time.Second

func brokerSubject(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	created, shipped := b.Subject("orders.created"), b.Subject("orders.shipped")
	if !strings.HasSuffix(created, ".orders.created") || created == shipped {
		t.Errorf("subjects %q and %q; want <prefix>.<event name>", created, shipped)
	}
	if b.Subject("orders.created") != created {
		t.Error("Subject is not stable")
	}
}

// received collects what a consumer got.
type received struct {
	mu   sync.Mutex
	msgs []events.BrokerMessage
	ch   chan struct{}
}

func newReceived() *received { return &received{ch: make(chan struct{}, 1)} }

func (r *received) add(m events.BrokerMessage) {
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
	select {
	case r.ch <- struct{}{}:
	default:
	}
}

func (r *received) list() []events.BrokerMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.msgs)
}

// data returns the bodies received, as strings.
func (r *received) data() []string {
	var out []string
	for _, m := range r.list() {
		out = append(out, string(m.Data))
	}
	return out
}

// waitFor waits until cond holds for what was received.
func (r *received) waitFor(t *testing.T, what string, cond func([]events.BrokerMessage) bool) {
	t.Helper()
	deadline := time.After(brokerWait)
	for !cond(r.list()) {
		select {
		case <-r.ch:
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("waited %s for %s; received %q", brokerWait, what, r.data())
		}
	}
}

func count(n int) func([]events.BrokerMessage) bool {
	return func(ms []events.BrokerMessage) bool { return len(ms) >= n }
}

// consume runs Consume in the background until the test ends or stop is
// called; an error of Consume fails the test.
func consume(t *testing.T, b events.Broker, c events.BrokerConsumer, handle func(context.Context, events.BrokerMessage) error) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := b.Consume(ctx, c, handle); err != nil {
			t.Errorf("Consume: %v", err)
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(brokerWait):
				t.Errorf("Consume did not return %s after its context ended", brokerWait)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func declare(t *testing.T, b events.Broker, c events.BrokerConsumer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), brokerWait)
	defer cancel()
	if err := b.Declare(ctx, c); err != nil {
		t.Fatalf("Declare: %v", err)
	}
}

func publish(t *testing.T, b events.Broker, subject string, bodies ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), brokerWait)
	defer cancel()
	for _, body := range bodies {
		if err := b.Publish(ctx, events.BrokerMessage{ID: events.NewID(), Subject: subject, Data: []byte(body)}); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
}

func bodies(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`{"%s":%d}`, prefix, i)
	}
	return out
}

func brokerPublishThenConsume(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created"), RetryDelay: 50 * time.Millisecond}
	declare(t, b, c)

	ctx, cancel := context.WithTimeout(context.Background(), brokerWait)
	defer cancel()
	id := events.NewID()
	if err := b.Publish(ctx, events.BrokerMessage{ID: id, Subject: c.Subject, Data: []byte(`{"n":0}`)}); err != nil {
		t.Fatal(err)
	}
	publish(t, b, c.Subject, `{"n":1}`, `{"n":2}`)
	// Another subject is not received.
	publish(t, b, b.Subject("orders.shipped"), `{"shipped":1}`)

	got := newReceived()
	consume(t, b, c, func(_ context.Context, m events.BrokerMessage) error { got.add(m); return nil })
	got.waitFor(t, "three messages", count(3))
	ms := got.list()
	if !slices.Equal(got.data(), []string{`{"n":0}`, `{"n":1}`, `{"n":2}`}) {
		t.Errorf("received %q; want the three messages in order", got.data())
	}
	if ms[0].Subject != c.Subject {
		t.Errorf("subject %q, want %q", ms[0].Subject, c.Subject)
	}
	if ms[0].ID != "" && ms[0].ID != id {
		t.Errorf("ID %q, want %q (or none)", ms[0].ID, id)
	}
	if err := b.Publish(ctx, events.BrokerMessage{ID: events.NewID(), Subject: c.Subject, Data: []byte(`{"n":3}`)}); err != nil {
		t.Fatal(err)
	}
	got.waitFor(t, "a message published while consuming", count(4))
}

func brokerDuplicateID(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created"), RetryDelay: 50 * time.Millisecond}
	declare(t, b, c)
	ctx, cancel := context.WithTimeout(context.Background(), brokerWait)
	defer cancel()
	id := events.NewID()
	for range 3 { // a relay publishing again after a crash
		if err := b.Publish(ctx, events.BrokerMessage{ID: id, Subject: c.Subject, Data: []byte(`{"copy":true}`)}); err != nil {
			t.Fatalf("Publish of a duplicate: %v", err)
		}
	}
	// From another client, as another instance of the publisher would.
	if err := h.Open(t).Publish(ctx, events.BrokerMessage{ID: id, Subject: c.Subject, Data: []byte(`{"copy":true}`)}); err != nil {
		t.Fatalf("Publish of a duplicate by another client: %v", err)
	}
	publish(t, b, c.Subject, `{"after":true}`)

	got := newReceived()
	consume(t, b, c, func(_ context.Context, m events.BrokerMessage) error { got.add(m); return nil })
	got.waitFor(t, "the message after the duplicates", count(2))
	time.Sleep(100 * time.Millisecond)
	if !slices.Equal(got.data(), []string{`{"copy":true}`, `{"after":true}`}) {
		t.Errorf("received %q; want one copy, then the next message", got.data())
	}
}

func brokerFailedHandler(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created"), RetryDelay: 100 * time.Millisecond}
	declare(t, b, c)
	publish(t, b, c.Subject, `{"fails":"twice"}`, `{"fails":"never"}`)

	var mu sync.Mutex
	attempts := map[string][]time.Time{}
	got := newReceived()
	consume(t, b, c, func(_ context.Context, m events.BrokerMessage) error {
		mu.Lock()
		attempts[string(m.Data)] = append(attempts[string(m.Data)], time.Now())
		n := len(attempts[string(m.Data)])
		mu.Unlock()
		if string(m.Data) == `{"fails":"twice"}` && n <= 2 {
			return errors.New("the database is down")
		}
		got.add(m)
		return nil
	})
	got.waitFor(t, "both messages handled", count(2))
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	failing, healthy := attempts[`{"fails":"twice"}`], attempts[`{"fails":"never"}`]
	if len(failing) != 3 || len(healthy) != 1 {
		t.Fatalf("attempts: %d of the failing message (want 3), %d of the other (want 1)", len(failing), len(healthy))
	}
	if gap := failing[1].Sub(failing[0]); gap < c.RetryDelay*8/10 {
		t.Errorf("redelivered after %s; want the RetryDelay of %s", gap, c.RetryDelay)
	}
}

func brokerUnacknowledged(t *testing.T, h BrokerHarness) {
	first, second := h.Open(t), h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: first.Subject("orders.created"), RetryDelay: 50 * time.Millisecond}
	declare(t, first, c)
	publish(t, first, c.Subject, `{"n":1}`)

	// The first member takes the message and dies before acknowledging it.
	taken := make(chan struct{})
	release := make(chan struct{})
	stop := consume(t, first, c, func(ctx context.Context, m events.BrokerMessage) error {
		close(taken)
		<-release
		return errors.New("killed")
	})
	select {
	case <-taken:
	case <-time.After(brokerWait):
		t.Fatal("the first member received nothing")
	}
	got := newReceived()
	consume(t, second, c, func(_ context.Context, m events.BrokerMessage) error { got.add(m); return nil })
	started := time.Now()
	go func() {
		// The process dies: its context ends, the handler returns late.
		time.Sleep(50 * time.Millisecond)
		close(release)
	}()
	stop()
	got.waitFor(t, "the message at the second member", count(1))
	if waited := time.Since(started); waited > h.AckWait+brokerWait/2 {
		t.Errorf("redelivered after %s; the acknowledgement timeout is %s", waited, h.AckWait)
	}
}

func brokerDurableGroup(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created"), RetryDelay: 50 * time.Millisecond}
	declare(t, b, c)
	publish(t, b, c.Subject, `{"n":1}`)
	got := newReceived()
	stop := consume(t, b, c, func(_ context.Context, m events.BrokerMessage) error { got.add(m); return nil })
	got.waitFor(t, "the first message", count(1))
	stop()

	// While no member runs, messages are kept for the group.
	publish(t, b, c.Subject, `{"n":2}`, `{"n":3}`)
	restarted := h.Open(t)
	again := newReceived()
	consume(t, restarted, c, func(_ context.Context, m events.BrokerMessage) error { again.add(m); return nil })
	again.waitFor(t, "the messages published while stopped", count(2))
	time.Sleep(100 * time.Millisecond)
	if !slices.Equal(again.data(), []string{`{"n":2}`, `{"n":3}`}) {
		t.Errorf("after the restart: %q; want the two messages published while stopped, not the first again", again.data())
	}
}

func brokerTwoGroups(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	subject := b.Subject("orders.created")
	billing := events.BrokerConsumer{Group: "billing", Subject: subject, RetryDelay: 50 * time.Millisecond}
	shipping := events.BrokerConsumer{Group: "shipping", Subject: subject, RetryDelay: 50 * time.Millisecond}
	declare(t, b, billing)
	declare(t, b, shipping)
	want := bodies("n", 10)
	publish(t, b, subject, want...)

	gotBilling, gotShipping := newReceived(), newReceived()
	consume(t, b, billing, func(_ context.Context, m events.BrokerMessage) error { gotBilling.add(m); return nil })
	consume(t, h.Open(t), shipping, func(_ context.Context, m events.BrokerMessage) error { gotShipping.add(m); return nil })
	gotBilling.waitFor(t, "every message at billing", count(len(want)))
	gotShipping.waitFor(t, "every message at shipping", count(len(want)))
	if !slices.Equal(gotBilling.data(), want) || !slices.Equal(gotShipping.data(), want) {
		t.Errorf("billing %q, shipping %q; want each all of %q", gotBilling.data(), gotShipping.data(), want)
	}

	// A group declared later gets what is published from then on.
	late := events.BrokerConsumer{Group: "late", Subject: subject, RetryDelay: 50 * time.Millisecond}
	declare(t, b, late)
	publish(t, b, subject, `{"late":1}`)
	gotLate := newReceived()
	consume(t, b, late, func(_ context.Context, m events.BrokerMessage) error { gotLate.add(m); return nil })
	gotLate.waitFor(t, "the message published after the late group", count(1))
	time.Sleep(100 * time.Millisecond)
	if !slices.Equal(gotLate.data(), []string{`{"late":1}`}) {
		t.Errorf("the late group got %q; want only what was published after it was declared", gotLate.data())
	}
}

func brokerCompetingMembers(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created"), RetryDelay: 50 * time.Millisecond}
	declare(t, b, c)
	want := bodies("n", 40)
	publish(t, b, c.Subject, want...)

	all := newReceived()
	var mu sync.Mutex
	by := map[int]int{}
	for member := range 2 {
		consume(t, h.Open(t), c, func(_ context.Context, m events.BrokerMessage) error {
			time.Sleep(20 * time.Millisecond) // a handler that takes time
			mu.Lock()
			by[member]++
			mu.Unlock()
			all.add(m)
			return nil
		})
	}
	all.waitFor(t, "every message", count(len(want)))
	time.Sleep(200 * time.Millisecond)
	got := all.data()
	slices.Sort(got)
	sorted := slices.Clone(want)
	slices.Sort(sorted)
	if !slices.Equal(got, sorted) {
		t.Errorf("the members received %d messages; want each of the %d once", len(got), len(want))
	}
	mu.Lock()
	defer mu.Unlock()
	if by[0] == 0 || by[1] == 0 {
		t.Errorf("one member got every message: %v", by)
	}
}

func brokerConsumeEnds(t *testing.T, h BrokerHarness) {
	b := h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: b.Subject("orders.created"), RetryDelay: 50 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Consume(ctx, c, func(context.Context, events.BrokerMessage) error { return nil }) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Consume returned %v when its context ended; want nil", err)
		}
	case <-time.After(brokerWait):
		t.Fatal("Consume did not return when its context ended")
	}
}

// brokerStopping stops a member while it handles the first of several
// messages: the one in hand is finished — its handler's context is not
// cancelled — and acknowledged; the others go to another member at once,
// not after the acknowledgement timeout.
func brokerStopping(t *testing.T, h BrokerHarness) {
	first, second := h.Open(t), h.Open(t)
	c := events.BrokerConsumer{Group: "billing", Subject: first.Subject("orders.created"), RetryDelay: h.AckWait}
	declare(t, first, c)
	want := bodies("n", 5)
	publish(t, first, c.Subject, want...)

	taken := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var handled []string
	var cancelled error
	stop := consume(t, first, c, func(ctx context.Context, m events.BrokerMessage) error {
		once.Do(func() {
			close(taken)
			<-release
			mu.Lock()
			cancelled = ctx.Err()
			mu.Unlock()
		})
		mu.Lock()
		handled = append(handled, string(m.Data))
		mu.Unlock()
		return nil
	})
	select {
	case <-taken:
	case <-time.After(brokerWait):
		t.Fatal("the first member received nothing")
	}
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	// Consume waits for the message in hand: the stop cannot have
	// returned before the handler is released.
	select {
	case <-stopped:
		t.Fatal("Consume returned while its handler was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-stopped
	mu.Lock()
	inHand, err := slices.Clone(handled), cancelled
	mu.Unlock()
	if err != nil {
		t.Errorf("the context of the handler in hand was cancelled when Consume's ended: %v", err)
	}
	if len(inHand) == 0 || inHand[0] != want[0] {
		t.Fatalf("the first member handled %q; want the first message, finished", inHand)
	}

	got := newReceived()
	started := time.Now()
	consume(t, second, c, func(_ context.Context, m events.BrokerMessage) error { got.add(m); return nil })
	rest := len(want) - len(inHand)
	if rest > 0 {
		got.waitFor(t, "the messages the first member did not handle", count(rest))
		if waited := time.Since(started); waited >= h.AckWait {
			t.Errorf("the messages the first member held came after %s; they are handed back at once, before the acknowledgement timeout of %s", waited, h.AckWait)
		}
	}
	time.Sleep(100 * time.Millisecond)
	all := append(inHand, got.data()...)
	slices.Sort(all)
	if !slices.Equal(all, want) {
		t.Errorf("first member %q, second %q; want each message once", inHand, got.data())
	}
}
