package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

func newBuildCommand(e env) *cobra.Command {
	output := ""
	image := false
	var buildArgs []string
	cmd := &cobra.Command{
		Use:   "build [--image [tag]]",
		Short: "Build the project into one binary, or into its image",
		Long: `Build the project into one binary, or with --image into its image.

A project with a frontend is built in two steps: the frontend first, into
internal/frontend/dist, then the Go binary, which embeds it. The result
serves both the API and the pages. The binary carries the time zones
(the build tag timetzdata), so that the schedules of jobs need nothing of
the machine it runs on.

With --image the same is done by the Dockerfile of the project, in Docker:
docker build --tag <tag> . — <project>:latest without a tag. It refuses a
project the image cannot be built from: a go.mod that replaces a module
with a directory, a frontend without its package-lock.json.`,
		Example: `  gosei build                 # bin/<project>
  gosei build -o shop
  gosei build --image         # the image <project>:latest
  gosei build --image registry.example.com/shop:1.4.0
  gosei build --image --build-arg GO_IMAGE=mirror.gcr.io/library/golang:1.27-alpine3.25`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if image {
				if output != "" {
					return errors.New("--image builds an image, not a file: it takes no --output")
				}
				tag := ""
				if len(args) == 1 {
					tag = args[0]
				}
				return buildImage(cmd.Context(), e, newUI(e), tag, buildArgs)
			}
			if len(args) > 0 {
				return fmt.Errorf("gosei build takes no argument but the tag of --image, got %q", args[0])
			}
			if len(buildArgs) > 0 {
				return errors.New("--build-arg goes with --image")
			}
			return build(cmd.Context(), e, newUI(e), output)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "where to write the binary (default: bin/<project>)")
	cmd.Flags().BoolVar(&image, "image", false, "build the image of the project from its Dockerfile, tagged with the argument (default: <project>:latest)")
	cmd.Flags().StringArrayVar(&buildArgs, "build-arg", nil, "with --image: a build argument of the Dockerfile, `NAME=value` (GO_IMAGE=… for a mirror, GOPROXY=…); repeatable")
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
				return "", installFrontend(ctx, frontend, manager)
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
		// timetzdata: the zone database in the binary, as in the image.
		return "", goTool(ctx, quiet, "build", "-trimpath", "-tags", "timetzdata", "-o", output, ".")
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
