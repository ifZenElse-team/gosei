package goseitest_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
)

// TestAChildIsKilledForReal runs an application in a child process — this
// very test, in the child — and kills it while it serves: its Stop hooks
// never run.
func TestAChildIsKilledForReal(t *testing.T) {
	if goseitest.IsChild(t) {
		app := gosei.New(gosei.Config{Name: "child"})
		app.OnStart("announce", func(context.Context) error {
			fmt.Println("serving as", os.Getenv("CHILD_ROLE"))
			return nil
		})
		app.OnStop("goodbye", func(context.Context) error {
			fmt.Println("stopped cleanly")
			return nil
		})
		_ = app.Run(context.Background()) // until killed
		return
	}
	child := goseitest.Child(t, t.Name(), "CHILD_ROLE=victim")
	if line := child.WaitFor(t, "serving as", 60*time.Second); line != "serving as victim" {
		t.Errorf("the line: %q", line)
	}
	child.Kill()
	child.Kill() // a second time is not an error
	if out := child.Output(); strings.Contains(out, "stopped cleanly") {
		t.Errorf("a killed child shut down:\n%s", out)
	}
}

// TestTheChildOfAnotherTest runs a test that exists only to be a child: in
// an ordinary run it does nothing.
func TestTheChildOfAnotherTest(t *testing.T) {
	child := goseitest.Child(t, "TestOnlyAChild")
	child.WaitFor(t, "--- PASS: TestOnlyAChild", 60*time.Second)
	if strings.Contains(child.Output(), "TestAChildIsKilledForReal") {
		t.Errorf("the child ran another test:\n%s", child.Output())
	}
}

func TestOnlyAChild(t *testing.T) {
	if !goseitest.IsChild(t) {
		t.Skip("the child of TestTheChildOfAnotherTest")
	}
	fmt.Println("the child ran")
}
