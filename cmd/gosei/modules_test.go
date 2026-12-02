package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// gosei modules runs the archtest program of the project's own version of
// gosei; what it prints is the answer.
func TestModulesRunsTheProjectsCheck(t *testing.T) {
	root, r := plainProject(t)
	r.onRun = func(c command) error {
		fmt.Fprint(c.stdout, "orders  (contract in api.go, the rest closed in internal/)\n")
		return nil
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"modules"}, "go run " + archtestCommand},
		{[]string{"modules", "--check"}, "go run " + archtestCommand + " -check"},
		{[]string{"modules", "--json"}, "go run " + archtestCommand + " -json"},
	} {
		r.calls = nil
		e, out := r.env(root)
		if err := run(context.Background(), tc.args, e); err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, out)
		}
		if !slices.Equal(r.calls, []string{tc.want}) {
			t.Errorf("%v ran %q", tc.args, r.calls)
		}
		if !strings.Contains(out.String(), "orders  (contract in api.go") {
			t.Errorf("the output of the program must reach the person:\n%s", out)
		}
	}
	if archtestCommand != "github.com/ifzenelse-team/gosei/archtest/cmd/archtest" {
		t.Errorf("the program is %s", archtestCommand)
	}
}

func TestModulesExplainsFailures(t *testing.T) {
	root, r := plainProject(t)
	ctx := context.Background()

	// Violations: the program has listed them and exits with status 1.
	r.fail = map[string]string{"go run": "exit status 1\n"}
	e, out := r.env(root)
	err := run(ctx, []string{"modules", "--check"}, e)
	if err == nil || !strings.Contains(err.Error(), "the module boundaries are broken: see the violations above") {
		t.Errorf("--check with violations: %v\n%s", err, out)
	}

	// A project on a gosei without archtest: go's own words, for v0.4.0.
	r.fail = map[string]string{"go run": "no required module provides package " + archtestCommand + "; to add it:\n\tgo get " + archtestCommand + "\n"}
	e, _ = r.env(root)
	err = run(ctx, []string{"modules"}, e)
	if err == nil || !strings.Contains(err.Error(), "has no architecture check") || !strings.Contains(err.Error(), `"go get github.com/ifzenelse-team/gosei@latest`) {
		t.Errorf("old gosei: %v", err)
	}

	// Anything else: what go said.
	r.fail = map[string]string{"go run": "main.go:3:1: syntax error\n"}
	e, _ = r.env(root)
	if err := run(ctx, []string{"modules"}, e); err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Errorf("a broken project: %v", err)
	}

	// Outside a project.
	e, _ = r.env(t.TempDir())
	if err := run(ctx, []string{"modules"}, e); err == nil || !strings.Contains(err.Error(), "not a Go project") {
		t.Errorf("outside a project: %v", err)
	}
	if err := run(ctx, []string{"modules", "extra"}, e); err == nil {
		t.Error("modules takes no arguments")
	}
}
