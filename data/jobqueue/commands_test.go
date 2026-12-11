package jobqueue_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
)

func TestJobsStatusWideShowsTheWholeError(t *testing.T) {
	long := strings.Repeat("the mail server at smtp.example.com refused the message: ", 3)
	_, q := start(t, datatest.Config(t), jobqueue.Config{MaxAttempts: 1}, nil, handles(func(context.Context, Send) error {
		return errors.New(long)
	}))
	if err := q.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	out, err := command(t, q, "status")
	if err != nil || strings.Contains(out, long) || !strings.Contains(out, "jobs status --wide") {
		t.Errorf("status: %v\n%s", err, out)
	}
	out, err = command(t, q, "status", "--wide")
	if err != nil || !strings.Contains(out, strings.TrimSpace(long)) || strings.Contains(out, "--wide") {
		t.Errorf("status --wide: %v\n%s", err, out)
	}
}
