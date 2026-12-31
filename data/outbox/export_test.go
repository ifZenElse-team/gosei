package outbox

import "time"

// HoldOutcomes makes the relay of o call hold before it records the
// outcome of a delivery. Set it before the outbox starts.
func HoldOutcomes(o *Outbox, hold func()) { o.beforeRecord = hold }

// Beats makes o renew the leases of all it holds whenever ticks receives,
// and at no other time. Set it before the outbox starts.
func Beats(o *Outbox, ticks <-chan time.Time) {
	o.nextBeat, o.beatAfter = func() <-chan time.Time { return ticks }, 0
}
