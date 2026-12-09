package gosei_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
)

// failing is a module that fails in the phase GOSEI_TEST_FAIL names.
type failing struct{}

func (failing) Name() string { return "broken" }

func (failing) Init(*gosei.App) error { return failIn("init") }

func (failing) Start(context.Context) error { return failIn("start") }

func (failing) Run(ctx context.Context) error {
	if err := failIn("run"); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (failing) Commands() []gosei.Command {
	return []gosei.Command{{Name: "dump", Summary: "a command that fails", Run: func(context.Context, io.Writer, []string) error {
		return failIn("command")
	}}}
}

func failIn(phase string) error {
	if os.Getenv("GOSEI_TEST_FAIL") == phase {
		return errors.New(phase + " went wrong")
	}
	return nil
}

// TestMain runs the tests, or — in the process TestMainReportsEveryFailureOnce
// starts, with GOSEI_TEST_MAIN set — an application through App.Main, with
// the arguments after "--" as its command line.
func TestMain(m *testing.M) {
	if os.Getenv("GOSEI_TEST_MAIN") != "1" {
		os.Exit(m.Run())
	}
	var cfg struct {
		App  gosei.Config
		Port int `env:"PORT" default:"1"`
	}
	err := config.Load(&cfg, config.WithFiles())
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err)).Use(failing{})
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			break
		}
	}
	app.Main()
	os.Exit(0)
}

func TestMainReportsEveryFailureOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
		args []string
		// stderr is the one line printed for a person; record is the log
		// record of the failure, in the standard output while serving.
		stderr, record string
	}{
		{"init", []string{"GOSEI_TEST_FAIL=init"}, nil, "error: init broken: init went wrong", `"msg":"app.init.failed","service":"shop","env":"local","module":"broken","err":"init went wrong"`},
		{"start", []string{"GOSEI_TEST_FAIL=start"}, nil, "error: start broken: start went wrong", `"msg":"app.start.failed","service":"shop","env":"local","module":"broken","err":"start went wrong"`},
		{"run", []string{"GOSEI_TEST_FAIL=run"}, nil, "error: run broken: run went wrong", `"msg":"app.run.failed","service":"shop","env":"local","module":"broken","err":"run went wrong"`},
		{"configuration", []string{"PORT=eighty"}, nil, "configuration:\nPORT: invalid int \"eighty\"", `"msg":"app.config.failed"`},
		{"command", []string{"GOSEI_TEST_FAIL=command"}, []string{"dump"}, "error: command went wrong", ""},
		{"init of a command", []string{"GOSEI_TEST_FAIL=init"}, []string{"dump"}, "error: init broken: init went wrong", ""},
		{"unknown command", nil, []string{"nonsense"}, `error: unknown command "nonsense"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"--"}, tc.args...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), append([]string{"GOSEI_TEST_MAIN=1", "APP__NAME=shop"}, tc.env...)...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("exit: %v, want status 1\nstdout:\n%s\nstderr:\n%s", err, &stdout, &stderr)
			}
			if n := strings.Count(stderr.String(), tc.stderr); n != 1 {
				t.Errorf("the standard error has %q %d times, want once:\n%s", tc.stderr, n, &stderr)
			}
			if strings.Count(stderr.String(), "went wrong") > 1 {
				t.Errorf("the standard error repeats the error:\n%s", &stderr)
			}
			if tc.record != "" && !strings.Contains(stdout.String(), tc.record) {
				t.Errorf("the log lacks %s:\n%s", tc.record, &stdout)
			}
		})
	}
}
