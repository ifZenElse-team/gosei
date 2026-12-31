package gosei

// Permanent marks err as one that trying again cannot help: the work is
// refused for good — an order the other service does not know, a payload
// that makes no sense. The handler of a job (package jobs) or of an event
// (package events) returns it, and the work is parked at once, with err as
// its reason, instead of after its last attempt:
//
//	if order.Cancelled {
//		return gosei.Permanent(errors.New("the order is cancelled"))
//	}
//
// The message and the chain of err stay as they are; nil stays nil.
//
// An error type of its own says the same with a method Permanent() bool.
// Those of package httpclient have it: an answer that refuses the request
// for good is permanent. Retryable takes the word back.
func Permanent(err error) error { return mark(err, true) }

// Retryable marks err as one to try again whatever the errors it wraps say:
// an answer 404 of another service that will know the order in a moment.
// The message and the chain of err stay as they are; nil stays nil.
func Retryable(err error) error { return mark(err, false) }

// IsPermanent reports whether trying again cannot help.
//
// It goes down the chain of err and stops at the first error that says so
// or the opposite: marked with Permanent or Retryable, or with a method
// Permanent() bool. The outermost word decides. An error of which none
// says anything is not permanent.
//
// Where the chain branches — errors.Join, fmt.Errorf with several %w — with
// nothing said above, each branch is judged by the same rule, and the whole
// is permanent only when every branch is: while one of them may succeed,
// trying again helps. A branch that says nothing may succeed, a sentinel
// error joined to another for its name included. Permanent or Retryable
// around the whole decides for all of it.
func IsPermanent(err error) bool {
	for err != nil {
		if p, ok := err.(interface{ Permanent() bool }); ok {
			return p.Permanent()
		}
		switch e := err.(type) {
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		case interface{ Unwrap() []error }:
			branches := 0
			for _, branch := range e.Unwrap() {
				if branch == nil {
					continue
				}
				if !IsPermanent(branch) {
					return false
				}
				branches++
			}
			return branches > 0
		default:
			return false
		}
	}
	return false
}

func mark(err error, permanent bool) error {
	if err == nil {
		return nil
	}
	return &marked{err: err, permanent: permanent}
}

type marked struct {
	err       error
	permanent bool
}

func (e *marked) Error() string   { return e.err.Error() }
func (e *marked) Unwrap() error   { return e.err }
func (e *marked) Permanent() bool { return e.permanent }
