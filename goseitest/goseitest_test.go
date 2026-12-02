package goseitest_test

import (
	"context"
	"testing"

	"github.com/ifzenelse-team/gosei/goseitest"
)

func TestRunStartsAndStopsTheApplication(t *testing.T) {
	var events []string
	t.Run("lifetime of a test", func(t *testing.T) {
		app := goseitest.New()
		app.OnStart("resource.open", func(context.Context) error { events = append(events, "start"); return nil })
		app.OnStop("resource.close", func(context.Context) error { events = append(events, "stop"); return nil })

		goseitest.Run(t, app)
		if len(events) != 1 || events[0] != "start" {
			t.Fatalf("Run must return after the start phase: %v", events)
		}
	})
	if len(events) != 2 || events[1] != "stop" {
		t.Fatalf("the application must be stopped when the test ends: %v", events)
	}
}
