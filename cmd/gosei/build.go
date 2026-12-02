package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

func newBuildCommand(e env) *cobra.Command {
	output := ""
	cmd := &cobra.Command{
		Use:   "build",
		Short: "Build the project into one binary",
		Long: `Build the project into one binary.

A project with a frontend is built in two steps: the frontend first, into
internal/frontend/dist, then the Go binary, which embeds it. The result
serves both the API and the pages.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return build(cmd.Context(), e, newUI(e), output)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "where to write the binary (default: bin/<project>)")
	return cmd
}

func build(ctx context.Context, e env, u *ui, output string) error {
	modulePath, err := projectModulePath(e.dir)
	if err != nil {
		return err
	}
	if output == "" {
		output = filepath.Join("bin", filepath.Base(modulePath))
		if runtime.GOOS == "windows" {
			output += ".exe"
		}
	}

	// The tools are noisy; their output is shown only if one fails.
	var toolOutput bytes.Buffer
	quiet := e
	quiet.stdout, quiet.stderr = &toolOutput, &toolOutput
	failed := func(err error) error {
		if out := strings.TrimSpace(toolOutput.String()); out != "" {
			return fmt.Errorf("%w\n\n%s", err, out)
		}
		return err
	}

	if hasFrontend(e.dir) {
		frontend := quiet
		frontend.dir = filepath.Join(e.dir, frontendDir)
		manager := packageManager(frontend.dir)
		if !e.has(manager) {
			return fmt.Errorf("%s is not installed; it builds the frontend in %s/", manager, frontendDir)
		}
		if !exists(filepath.Join(frontend.dir, "node_modules")) {
			err := u.step("Installing frontend dependencies", "Installed frontend dependencies", func() (string, error) {
				return "", frontend.tool(ctx, manager, "install")
			})
			if err != nil {
				return failed(err)
			}
		}
		err := u.step("Building the frontend", "Built the frontend", func() (string, error) {
			return "", frontend.tool(ctx, manager, "run", "build")
		})
		if err != nil {
			return failed(err)
		}
	}

	err = u.step("Building the binary", "Built "+output, func() (string, error) {
		return "", goTool(ctx, quiet, "build", "-trimpath", "-o", output, ".")
	})
	if err != nil {
		return failed(err)
	}
	return nil
}

// hasFrontend reports whether the project in dir has a frontend.
func hasFrontend(dir string) bool {
	return exists(filepath.Join(dir, frontendDir, "package.json"))
}
