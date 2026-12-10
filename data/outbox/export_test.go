package outbox

// HoldOutcomes makes the relay of o call hold before it records the
// outcome of a delivery. Set it before the outbox starts.
func HoldOutcomes(o *Outbox, hold func()) { o.beforeRecord = hold }
