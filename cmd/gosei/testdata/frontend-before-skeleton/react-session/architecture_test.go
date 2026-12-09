package main

import (
	"testing"

	"github.com/ifzenelse-team/gosei/archtest"
)

// TestArchitecture checks the boundaries between the modules: every table
// belongs to a module, foreign keys between modules follow the
// dependencies and never cascade, no module reaches past the contract of
// another or queries its tables. It reads the sources and needs no
// database. "gosei modules --check" runs the same check; "Modules and their
// boundaries" in the guide (docs/modules.md) explains the rules.
func TestArchitecture(t *testing.T) {
	archtest.Verify(t, ".")
}
