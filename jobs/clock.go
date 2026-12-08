package jobs

import "time"

// Clock is the time as the implementations of Enqueuer see it: when a job
// is due, when a retry is, when a schedule ticks, how many jobs a rate
// limit lets start. The system clock is the default; a test gives a
// jobstest.Clock, which moves only when told, to test delays and schedules
// without sleeping.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// WakeAt returns a channel that receives once the clock shows t or
	// later — at once if it already does. A wake-up is asked for a moment,
	// not after a duration, so that a clock moved between computing the
	// moment and asking for it cannot postpone it.
	WakeAt(t time.Time) <-chan time.Time
}

// SystemClock returns the clock of the system.
func SystemClock() Clock { return systemClock{} }

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) WakeAt(t time.Time) <-chan time.Time { return time.After(time.Until(t)) }
