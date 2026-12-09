package gosei_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestCoreImportsOnlyTheStandardLibrary checks the rule of the core module:
// every package it builds, its tests included, depends on the standard
// library and on packages of the module only.
func TestCoreImportsOnlyTheStandardLibrary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	out, err := exec.Command("go", "list", "-deps", "-test",
		"-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	const module = "github.com/ifzenelse-team/gosei"
	for line := range strings.Lines(string(out)) {
		path, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if path == "" {
			continue
		}
		own := path == module || path == module+".test" || path == module+"_test" || strings.HasPrefix(path, module+"/")
		if !own {
			t.Errorf("the core module depends on %s; it may depend on the standard library only", path)
		}
	}
}
