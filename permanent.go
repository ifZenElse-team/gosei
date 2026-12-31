package gosei

import "errors"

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

// IsPermanent reports whether trying again cannot help. Of the errors in
// the chain of err that say so — marked with Permanent or Retryable, or
// with a method Permanent() bool —, the outermost decides; an error of
// which none does is not permanent.
func IsPermanent(err error) bool {
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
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
