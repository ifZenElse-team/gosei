package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// probeModule fails in the phase PROBE_FAIL names; its command "probe"
// fails with PROBE_FAIL=command.
const probeModule = `package probe

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/ifzenelse-team/gosei"
)

type Module struct{}

func New() *Module { return &Module{} }

func (*Module) Name() string { return "probe" }

func (*Module) Init(*gosei.App) error { return fail("init") }

func (*Module) Start(context.Context) error { return fail("start") }

func (*Module) Commands() []gosei.Command {
	return []gosei.Command{{Name: "probe", Summary: "fails with PROBE_FAIL=command", Run: func(context.Context, io.Writer, []string) error {
		return fail("command")
	}}}
}

func fail(phase string) error {
	if os.Getenv("PROBE_FAIL") == phase {
		return errors.New("the probe fails in " + phase)
	}
	return nil
}
`

// TestAFailureOfTheRealBinaryIsReportedOnce builds a generated service
// behind a gateway, with a module that fails on demand, and runs its binary
// the way a newcomer does: every failure exits with status 1, is printed
// once on the standard error and, while serving, logged with its module.
// The commands run without the trust of the gateway, which only serving
// needs.
func TestAFailureOfTheRealBinaryIsReportedOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project; skipped with -short")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx := context.Background()
	e, out := testEnv(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--local", repo, "--git=false", "--auth", "gateway"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	write(t, filepath.Join(root, "internal", "probe", "probe.go"), probeModule)
	main := read(t, filepath.Join(root, "main.go"))
	main = strings.Replace(main, "\t\t// gosei:modules", "\t\tprobe.New(),\n\t\t// gosei:modules", 1)
	main = strings.Replace(main, "import (\n", "import (\n\t\"example.com/acme/shop/internal/probe\"\n", 1)
	write(t, filepath.Join(root, "main.go"), main)
	binary := filepath.Join(dir, "shop-binary")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, output)
	}

	// The binary runs in a directory without .env, with the settings of
	// each case only: a fresh checkout on a server.
	empty := t.TempDir()
	start := func(t *testing.T, args []string, env ...string) (stdout, stderr string, code int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = empty
		for _, kv := range os.Environ() {
			if name, _, _ := strings.Cut(kv, "="); !strings.Contains(name, "__") && name != "PROBE_FAIL" {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, append([]string{"APP__NAME=shop", "WEB__PORT=0", "WEB__HOST=127.0.0.1"}, env...)...)
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exit):
			code = exit.ExitCode()
		default:
			t.Fatalf("%v\nstdout:\n%s\nstderr:\n%s", err, &o, &e)
		}
		return o.String(), e.String(), code
	}

	const secret = "GATEWAY__SECRET=a-secret-of-the-gateway"
	for _, tc := range []struct {
		name string
		args []string
		env  []string
		// stderr is printed once for a person; record is the log record of
		// the failure on the standard output, when serving.
		stderr, record string
	}{
		{"a start without the trust of the gateway", nil, nil,
			"error: start auth-gateway: gateway: nothing tells the gateway from a client", `"msg":"app.start.failed","service":"shop","env":"local","module":"auth-gateway"`},
		{"a failing Init", nil, []string{secret, "PROBE_FAIL=init"},
			"error: init probe: the probe fails in init", `"msg":"app.init.failed","service":"shop","env":"local","module":"probe","err":"the probe fails in init"`},
		{"a failing Start", nil, []string{secret, "PROBE_FAIL=start"},
			"error: start probe: the probe fails in start", `"msg":"app.start.failed","service":"shop","env":"local","module":"probe","err":"the probe fails in start"`},
		{"a failing configuration", nil, []string{secret, "WEB__PORT=eighty"},
			"configuration:\nWEB__PORT: invalid int \"eighty\"", `"msg":"app.config.failed"`},
		{"a failing command", []string{"probe"}, []string{"PROBE_FAIL=command"},
			"error: the probe fails in command", ""},
		{"an Init failing under a command", []string{"routes"}, []string{"PROBE_FAIL=init"},
			"error: init probe: the probe fails in init", ""},
		{"an unknown command", []string{"nonsense"}, nil,
			`error: unknown command "nonsense"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := start(t, tc.args, tc.env...)
			if code != 1 {
				t.Fatalf("exit status %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if n := strings.Count(stderr, tc.stderr); n != 1 {
				t.Errorf("the standard error has %q %d times, want once:\n%s", tc.stderr, n, stderr)
			}
			if tc.record != "" && !strings.Contains(stdout, tc.record) {
				t.Errorf("the log lacks %s:\n%s", tc.record, stdout)
			}
		})
	}

	// The commands need neither the gateway's trust nor anything else only
	// serving needs.
	stdout, stderr, code := start(t, []string{"routes"})
	if code != 0 || !strings.Contains(stdout, "/v1/hello") {
		t.Errorf("routes without the trust of the gateway: status %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}
