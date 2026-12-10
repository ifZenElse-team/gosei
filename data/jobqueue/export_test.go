package jobqueue

// ClaimDue is the statement that claims jobs, for the measurement of its
// plan.
const ClaimDue = claimDue

// HoldOutcomes makes the recorder of q call hold before it writes a batch
// of outcomes. Set it before the queue starts.
func HoldOutcomes(q *Queue, hold func()) { q.beforeWrite = hold }
