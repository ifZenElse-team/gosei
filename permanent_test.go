package gosei_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ifzenelse-team/gosei"
)

// refused is an error that knows whether trying again can help, as the
// errors of httpclient do.
type refused struct{ permanent bool }

func (refused) Error() string     { return "refused" }
func (r refused) Permanent() bool { return r.permanent }

func TestPermanentErrors(t *testing.T) {
	cause := errors.New("the card is gone")
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":                              {nil, false},
		"an ordinary error":                {cause, false},
		"marked":                           {gosei.Permanent(cause), true},
		"marked and wrapped":               {fmt.Errorf("charge: %w", gosei.Permanent(cause)), true},
		"an error that says so":            {fmt.Errorf("charge: %w", refused{true}), true},
		"an error that says the opposite":  {refused{false}, false},
		"the outermost word: try again":    {gosei.Retryable(fmt.Errorf("charge: %w", refused{true})), false},
		"the outermost word: do not again": {gosei.Permanent(gosei.Retryable(cause)), true},
	} {
		if got := gosei.IsPermanent(tc.err); got != tc.want {
			t.Errorf("%s: IsPermanent = %v, want %v", name, got, tc.want)
		}
	}
	for _, err := range []error{gosei.Permanent(cause), gosei.Retryable(cause)} {
		if !errors.Is(err, cause) || err.Error() != cause.Error() {
			t.Errorf("the mark changed the error: %v", err)
		}
	}
	if gosei.Permanent(nil) != nil || gosei.Retryable(nil) != nil {
		t.Error("a mark made an error of nil")
	}
}

// Several failures at once — a handler with a call per recipient — are
// permanent only when each of them is, in whatever order they come.
func TestPermanentOfJoinedErrors(t *testing.T) {
	cause := errors.New("unavailable")
	yes, no := gosei.Permanent(errors.New("unknown recipient")), refused{false}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"all permanent":                      {errors.Join(yes, refused{true}), true},
		"one, permanent":                     {errors.Join(yes), true},
		"one, silent":                        {errors.Join(cause), false},
		"permanent, then silent":             {errors.Join(yes, cause), false},
		"silent, then permanent":             {errors.Join(cause, yes), false},
		"permanent, then to be tried again":  {errors.Join(yes, no), false},
		"to be tried again, then permanent":  {errors.Join(no, yes), false},
		"in the middle":                      {errors.Join(yes, cause, yes), false},
		"wrapped branches":                   {errors.Join(fmt.Errorf("a: %w", yes), fmt.Errorf("b: %w", yes)), true},
		"a wrapped join":                     {fmt.Errorf("send: %w", errors.Join(yes, cause)), false},
		"a wrapped join, all permanent":      {fmt.Errorf("send: %w", errors.Join(yes, yes)), true},
		"nested, one silent":                 {errors.Join(yes, errors.Join(yes, cause)), false},
		"nested, all permanent":              {errors.Join(yes, errors.Join(yes, yes)), true},
		"a branch taken back":                {errors.Join(yes, gosei.Retryable(yes)), false},
		"a branch marked over a mixed join":  {errors.Join(yes, gosei.Permanent(errors.Join(yes, cause))), true},
		"several %w":                         {fmt.Errorf("%w; %w", yes, yes), true},
		"several %w, one silent":             {fmt.Errorf("%w: %w", cause, yes), false},
		"the whole marked permanent":         {gosei.Permanent(errors.Join(cause, no)), true},
		"the whole marked to be tried again": {gosei.Retryable(errors.Join(yes, yes)), false},
		"the marked whole, wrapped":          {fmt.Errorf("send: %w", gosei.Permanent(errors.Join(cause, no))), true},
		"a join of nothing":                  {branches{}, false},
		"a join of nil errors":               {branches{nil, nil}, false},
		"a join with a nil error":            {branches{nil, yes}, true},
	} {
		if got := gosei.IsPermanent(tc.err); got != tc.want {
			t.Errorf("%s: IsPermanent = %v, want %v", name, got, tc.want)
		}
	}
}

// branches is an error of several, as a library may write its own.
type branches []error

func (branches) Error() string     { return "several" }
func (b branches) Unwrap() []error { return b }
