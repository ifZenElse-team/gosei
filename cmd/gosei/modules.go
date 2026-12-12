package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// archtestCommand is the program of the core module that describes and
// checks the modules of a project (package archtest). The CLI does not
// import the core module — it is installed on its own, at its own version —
// so it runs the program in the project, at the version of gosei the
// project requires: the analysis is the one the project's architecture
// test runs, never a copy.
const archtestCommand = corePath + "/archtest/cmd/archtest"

func newModulesCommand(e env) *cobra.Command {
	var check, asJSON bool
	cmd := &cobra.Command{
		Use:   "modules",
		Short: "List the modules of the project, what each depends on, its tables and events",
		Long: `List the modules of the project: for each, its shape — one package with
its contract in api.go; a contract and a closed part
(internal/<name>/internal/), as gosei v0.5.0 to v0.8.0 generated them; or
flat, without a contract — the modules it
depends on (whose root package it imports), the tables it owns (named
after it), and — when it has any — the events it publishes with who
receives each (the subscribing modules, the broker, or no subscriber), the
events it subscribes to, and the kinds of jobs it executes. Events and jobs
are read from the sources: an event in the contract of a module is
published by it; "events status" of the application shows what ran.

With --check the command lists what breaks the boundaries between the
modules — a table of no module, a foreign key between modules against the
dependency or with CASCADE / SET NULL, an import past a contract, a use of
what another module's api.go does not declare, a query on another module's
table — and fails when there is any. It is the check the
architecture test of the project (architecture_test.go) runs.

The command runs "go run ` + archtestCommand + `" in the
project, so it uses the version of gosei the project requires.`,
		Example: `  gosei modules
  gosei modules --check
  gosei modules --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return modules(cmd.Context(), e, check, asJSON)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "list the violations of the module boundaries and fail when there is any")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the description as JSON (archtest.Project)")
	return cmd
}

func modules(ctx context.Context, e env, check, asJSON bool) error {
	if _, err := projectModulePath(e.dir); err != nil {
		return err
	}
	args := []string{"run", archtestCommand}
	if check {
		args = append(args, "-check")
	}
	if asJSON {
		args = append(args, "-json")
	}
	// The output of the program is the answer; what go itself says goes to
	// the person only when something failed.
	var stderr bytes.Buffer
	err := e.exec(ctx, command{dir: e.dir, name: "go", args: args, stdout: e.stdout, stderr: &stderr})
	if err == nil {
		return nil
	}
	said := strings.TrimSpace(stderr.String())
	switch {
	case missingArchtest(said):
		return fmt.Errorf("the version of gosei this project requires has no architecture check (package archtest): "+
			"upgrade gosei in the project — \"go get %s@latest\" with the other gosei modules it requires, to the same version — then run the command again", corePath)
	case check && said == "exit status 1":
		return errors.New("the module boundaries are broken: see the violations above")
	}
	if said == "" {
		return err
	}
	return fmt.Errorf("%w\n\n%s", err, said)
}

// missingArchtest reports whether go says that the project's version of
// gosei has no archtest program.
func missingArchtest(said string) bool {
	if !strings.Contains(said, "archtest") {
		return false
	}
	for _, s := range []string{"does not contain package", "no required module provides package", "cannot find module providing package", "is not in std"} {
		if strings.Contains(said, s) {
			return true
		}
	}
	return false
}
