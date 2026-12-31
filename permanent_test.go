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
		"joined":                           {errors.Join(cause, gosei.Permanent(cause)), true},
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
