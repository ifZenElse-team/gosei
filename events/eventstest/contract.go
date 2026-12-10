package eventstest

import (
	"os"
	"testing"

	"github.com/ifzenelse-team/gosei/events"
)

// CheckContract fails the test when the types evs — the events of another
// service this one decodes, the types of its events.OnExternal handlers —
// read what the contract of that service, the file at path, does not
// promise: an event it does not publish, a member it does not send, one of
// another type, or one the handler requires that it may leave out (see
// events.CheckContract). The file is the publisher's events.json, of which
// the consuming service keeps a copy (contracts/billing.events.json, say);
// when the publisher's contract changes, the copy changes and this test
// tells whether the consumer still reads it:
//
//	func TestTheEventsOfBillingAreReadAsPublished(t *testing.T) {
//		eventstest.CheckContract(t, "../../../../contracts/billing.events.json", core.PaymentCaptured{}, core.PaymentFailed{})
//	}
func CheckContract(t testing.TB, path string, evs ...events.Event) {
	t.Helper()
	contract, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("eventstest: the contract of the publisher: %v; keep a copy of its events.json (gosei events contract --write writes it) in this repository", err)
	}
	if err := events.CheckContract(contract, evs...); err != nil {
		t.Fatalf("%v\n(the contract: %s)", err, path)
	}
}
