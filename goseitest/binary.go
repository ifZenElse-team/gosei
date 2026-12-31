package goseitest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// Build builds the application whose main package is in dir — another
// service of the system, in another Go module say — with go build, and
// returns the path of the binary, in a directory of the test. It fails the
// test, with what go build said, when the build fails.
//
// It is how a test runs several services as they run in production, each
// its own binary with its own database (datatest.Config gives one):
//
//	billing := goseitest.Start(t, goseitest.Build(t, "../billing"),
//		"WEB__PORT=0", "DATABASE__URL="+datatest.Config(t).URL, "SERVICES__KEYS=orders:"+key)
//	baseURL := "http://" + billing.Address(t, "web.listening", 60*time.Second)
//
// Services that call each other get their ports from FreePort.
func Build(t testing.TB, dir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), filepath.Base(filepath.Clean(dir)))
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("goseitest: build %s: %v\n%s", dir, err, out)
	}
	return bin
}

// Start runs the binary in a process of its own, with env (NAME=value)
// added to the environment of this one, and returns it: WaitFor, Address,
// Kill and Output work as for Child. The process is killed, if it still
// runs, when the test ends; when the test fails, its output is printed
// through t.Log. A test that kills it and starts it again sees what a
// crash does to the other services.
func Start(t testing.TB, binary string, env ...string) *Process {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = append(os.Environ(), env...)
	p := &Process{cmd: cmd, out: &childOutput{changed: make(chan struct{})}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.out
	if err := cmd.Start(); err != nil {
		t.Fatalf("goseitest: start %s: %v", binary, err)
	}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		p.Kill()
		if t.Failed() {
			t.Logf("the output of %s:\n%s", binary, p.Output())
		}
	})
	return p
}

var addressAttr = regexp.MustCompile(`"?address"?[=:]"?([^"\s,}]+)`)

// Address waits for the log record named record — web.listening,
// say — and returns its address: what a server listening on a
// port the system picked (WEB__PORT=0) tells.
func (p *Process) Address(t testing.TB, record string, timeout time.Duration) string {
	t.Helper()
	line := p.WaitFor(t, record, timeout)
	m := addressAttr.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("goseitest: the record %s has no address: %s", record, line)
	}
	return m[1]
}
