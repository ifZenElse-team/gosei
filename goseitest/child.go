package goseitest

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// childVariable names, in the environment of a process started by Child,
// the test it runs.
const childVariable = "GOSEI_TEST_CHILD"

// Child starts the test name of the running test binary in a process of
// its own, with env (NAME=value) added to the environment of this one, and
// returns it — so that a test can kill an instance of the application for
// real, in the middle of its work, and see what the others make of it:
//
//	func TestACrashMidJob(t *testing.T) {
//		if goseitest.IsChild(t) {
//			runTheInstanceThatIsKilled() // blocks, until killed
//			return
//		}
//		child := goseitest.Child(t, t.Name(), "DATABASE__URL="+cfg.URL)
//		child.WaitFor(t, "running", 30*time.Second)
//		child.Kill()
//		// start another instance and check what it does
//	}
//
// The child runs the test name alone (-test.run) and in verbose mode, so
// what it prints and logs is in Output. In the child, IsChild reports true
// for that test only; everywhere else — an ordinary run of the tests —
// false. The child is killed, if it still runs, when the test ends; when
// the test fails, its output is printed through t.Log.
func Child(t testing.TB, name string, env ...string) *Process {
	t.Helper()
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	cmd := exec.Command(os.Args[0], "-test.run="+strings.Join(parts, "/"), "-test.v", "-test.count=1")
	cmd.Env = append(append(os.Environ(), env...), childVariable+"="+name)
	p := &Process{cmd: cmd, out: &childOutput{changed: make(chan struct{})}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.out
	if err := cmd.Start(); err != nil {
		t.Fatalf("goseitest: start the child running %s: %v", name, err)
	}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		p.Kill()
		if t.Failed() {
			t.Logf("the output of the child running %s:\n%s", name, p.Output())
		}
	})
	return p
}

// IsChild reports whether this process is the child Child started to run
// the test t.
func IsChild(t testing.TB) bool {
	return os.Getenv(childVariable) == t.Name()
}

// Process is a process a test started: a child running a test (Child), or a
// service (Start).
type Process struct {
	cmd  *exec.Cmd
	out  *childOutput
	done chan struct{} // closed when the process has ended
	err  error         // of Wait, once done is closed
}

// WaitFor waits until a line of what the child wrote so far contains text,
// and returns that line. It fails the test when the child ends first or
// the timeout passes.
func (p *Process) WaitFor(t testing.TB, text string, timeout time.Duration) string {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		output, changed := p.out.read()
		for line := range strings.SplitSeq(output, "\n") {
			if strings.Contains(line, text) {
				return line
			}
		}
		select {
		case <-changed:
		case <-p.done:
			if output, _ := p.out.read(); strings.Contains(output, text) {
				continue // written just before the end
			}
			t.Fatalf("goseitest: the child ended (%v) before it wrote %q:\n%s", p.err, text, p.Output())
		case <-deadline.C:
			t.Fatalf("goseitest: the child did not write %q within %s:\n%s", text, timeout, p.Output())
		}
	}
}

// Kill kills the child at once — SIGKILL on Unix: no shutdown, no deferred
// function, as a crash or the OOM killer would — and waits until it has
// ended. Killing a child that has ended is not an error.
func (p *Process) Kill() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Kill()
	<-p.done
}

// Output returns what the child has written so far, its standard output
// and standard error together.
func (p *Process) Output() string {
	output, _ := p.out.read()
	return output
}

// childOutput collects what a child writes, and tells when it grows.
type childOutput struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{} // closed, and replaced, by every write
}

func (o *childOutput) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.buf.Write(b)
	close(o.changed)
	o.changed = make(chan struct{})
	return n, err
}

// read returns what was written and a channel closed by the next write.
func (o *childOutput) read() (string, <-chan struct{}) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String(), o.changed
}
