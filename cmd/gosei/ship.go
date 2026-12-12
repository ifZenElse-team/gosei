package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Shipping a project: its image, the Dockerfile and .dockerignore every
// project gets. They are generated files like README.md and AGENTS.md:
// each ends with a marker (stamp.go), in a comment, and "gosei add" and
// "gosei docs" regenerate it while it is unchanged — a frontend added later
// gets its stage in the Dockerfile, a new gosei moves the base images.
// Whether a project has them is never stored: projectState reads it from
// the files. Pipelines and manifests of a deployment are the work of
// whoever operates the service; gosei writes none, and those an earlier
// gosei wrote are the project's own files, which the CLI does not read.

// The images the Dockerfile names. They are pinned and move with the
// CLI: to update them, take the current tags (Docker Hub for golang and
// node; gcr.io/distroless for the runtime), change
// them here, and run the end-to-end tests of the image
// (TestTheImagesOfTheTwoKinds), which build and run them.
const (
	// goImageVariant follows the Go version of the project's go.mod:
	// golang:1.27-alpine3.25 — a patch release of Go is a security fix,
	// so the image follows the patch releases of its minor version.
	goImageVariant = "alpine3.25"
	// nodeImage builds a JavaScript frontend: the active LTS, which the
	// frontend templates need at least 22.18 of (Steiger).
	nodeImage = "node:26-alpine3.25"
	// runtimeImage runs the binary: no shell, no package manager, the CA
	// certificates, and the user nonroot (65532).
	runtimeImage = "gcr.io/distroless/static-debian13:nonroot"
	// runtimeUser is the user of runtimeImage, by number: an orchestrator
	// can verify that a numeric user is not root.
	runtimeUser = "65532"
)

// defaultGoVersion is the Go version of a project whose go.mod does not
// say one: the one "gosei new" writes.
const defaultGoVersion = "1.27"

// goToolchain is the toolchain line "gosei new" writes into go.mod: the
// first patch release of defaultGoVersion without the vulnerabilities of
// the standard library the changelog names (GO-2026-7052, GO-2026-7038).
// With GOTOOLCHAIN=auto, the default, an older go switches to it; a newer
// one is used as it is; GOTOOLCHAIN=local ignores it. The go line stays
// defaultGoVersion: the code needs no more.
const goToolchain = "go1.27.5"

// The ports of the image: the defaults of web.Config and rpc.Config, which
// apply in a container that sets none.
const (
	imageHTTPPort = 8080
	imageGRPCPort = 9090
)

// shipDirs are the templates of the generated files of shipping, each a
// directory rendered at the root of the project.
var shipDirs = []string{"templates/ship/docker"}

// shipFiles lists the generated files of shipping by their path in a
// project, each with the template directory it comes from.
func shipFiles() map[string]string {
	files := map[string]string{}
	for _, dir := range shipDirs {
		_ = fs.WalkDir(templates, dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files[outputName(strings.TrimPrefix(p, dir+"/"))] = dir
			}
			return nil
		})
	}
	return files
}

// shipFilesIn lists the generated files of shipping the project at dir has,
// in the order of shipDirs.
func shipFilesIn(dir string) []string {
	var names []string
	for _, tdir := range shipDirs {
		_ = fs.WalkDir(templates, tdir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			name := outputName(strings.TrimPrefix(p, tdir+"/"))
			if exists(filepath.Join(dir, filepath.FromSlash(name))) {
				names = append(names, name)
			}
			return nil
		})
	}
	return names
}

// outputName is the path a template is written at: without ".tmpl", and
// with the dot of every segment spelled dot_ given back (files and
// directories starting with a dot are not embedded).
func outputName(rel string) string {
	rel = strings.TrimSuffix(rel, ".tmpl")
	segments := strings.Split(rel, "/")
	for i, s := range segments {
		if strings.HasPrefix(s, "dot_") {
			segments[i] = "." + strings.TrimPrefix(s, "dot_")
		}
	}
	return path.Join(segments...)
}

// noPipelines answers --ci, --deploy, "gosei add ci" and "gosei add
// deploy", which v0.6.0 had.
const noPipelines = "gosei no longer generates pipelines or manifests of a deployment: they are the work of whoever operates the service; deployment.md of the gosei guide says what the image needs"

// dockerfile is the file that tells a project has its image.
const dockerfile = "Dockerfile"

// goDirective reads the Go version of go.mod in dir as major.minor —
// "1.27" of "go 1.27.0" — or returns defaultGoVersion.
func goDirective(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return defaultGoVersion
	}
	m := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`).FindSubmatch(data)
	if m == nil {
		return defaultGoVersion
	}
	return string(m[1])
}

// requiresModule reports whether go.mod in dir requires the module.
func requiresModule(dir, module string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	return err == nil && regexp.MustCompile(`(?m)^\s*(require\s+)?`+regexp.QuoteMeta(module)+`\s+v`).Match(data)
}

// directoryReplaces lists the replace directives of go.mod in dir that point
// at a directory, as "module => directory": an image cannot build them,
// the directory is not in the build context.
func directoryReplaces(dir string) []string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil
	}
	var found []string
	inBlock := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "//"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		switch {
		case line == "replace (":
			inBlock = true
			continue
		case inBlock && line == ")":
			inBlock = false
			continue
		case strings.HasPrefix(line, "replace "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "replace "))
		case !inBlock:
			continue
		}
		left, right, ok := strings.Cut(line, "=>")
		if !ok {
			continue
		}
		target := strings.Fields(right)
		// A module replaced by a module has a version; a directory does not.
		if len(target) == 1 && (strings.HasPrefix(target[0], ".") || filepath.IsAbs(target[0]) || strings.HasPrefix(target[0], "/")) {
			found = append(found, strings.Fields(left)[0]+" => "+target[0])
		}
	}
	return found
}

// AppName is the name of the application the image sets (APP__NAME): the
// one .env.example gives, which may differ from the last element of the
// module path, or the latter.
func (d templateData) AppName() string {
	if d.ProjectDir != "" {
		data, err := os.ReadFile(filepath.Join(d.ProjectDir, ".env.example"))
		if err == nil {
			if m := regexp.MustCompile(`(?m)^APP__NAME=(.*)$`).FindSubmatch(data); m != nil {
				if name := unquoteDotenv(string(m[1])); name != "" {
					return name
				}
			}
		}
	}
	return d.App
}

// GoImage is the image the Go stage of the Dockerfile builds in.
func (d templateData) GoImage() string {
	v := d.GoVersion
	if v == "" {
		v = defaultGoVersion
	}
	return "golang:" + v + "-" + goImageVariant
}

// NodeImage is the image the frontend stage of the Dockerfile builds in.
func (d templateData) NodeImage() string { return nodeImage }

// RuntimeImage is the image the binary runs in.
func (d templateData) RuntimeImage() string { return runtimeImage }

// RuntimeUser is the numeric user the binary runs as.
func (d templateData) RuntimeUser() string { return runtimeUser }

// HTTPPort and GRPCPortInImage are the ports the server listens on in the
// image, where no .env sets them.
func (d templateData) HTTPPort() int        { return imageHTTPPort }
func (d templateData) GRPCPortInImage() int { return imageGRPCPort }

func unquoteDotenv(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// imageProblems tells why the image of the project at dir cannot be built
// as the Dockerfile says, or returns nil: a module replaced by a directory
// outside the build context, a frontend without the lock file its stage
// installs from, a package manager other than npm.
func imageProblems(dir string) []string {
	var problems []string
	for _, r := range directoryReplaces(dir) {
		problems = append(problems, fmt.Sprintf("go.mod replaces %s, a directory outside the build context: the image builds against released versions only (remove the replace, require a version: see \"An unreleased framework\" in docs/cli.md)", r))
	}
	if hasFrontend(dir) {
		front := filepath.Join(dir, frontendDir)
		switch m := packageManager(front); {
		case m != "npm":
			problems = append(problems, fmt.Sprintf("the frontend uses %s: the Dockerfile builds it with npm; change its frontend stage by hand", m))
		case !exists(filepath.Join(front, "package-lock.json")):
			problems = append(problems, "frontend/package-lock.json is missing: the image installs exactly what it locks (npm ci); run \"npm install\" in frontend/ and commit it")
		}
	}
	return problems
}

// buildImage is "gosei build --image": docker build of the project's
// Dockerfile, tagged, with the commit as a label when git knows it and the
// build arguments given.
func buildImage(ctx context.Context, e env, u *ui, tag string, buildArgs []string) error {
	modulePath, err := projectModulePath(e.dir)
	if err != nil {
		return err
	}
	if !exists(filepath.Join(e.dir, dockerfile)) {
		return errors.New(`the project has no Dockerfile: "gosei add docker" writes it`)
	}
	if problems := imageProblems(e.dir); len(problems) > 0 {
		return errors.New("the image cannot be built:\n  " + strings.Join(problems, "\n  "))
	}
	if !e.has("docker") {
		return errors.New("docker is not installed; it builds the image")
	}
	if tag == "" {
		tag = path.Base(modulePath) + ":latest"
	}
	var output bytes.Buffer
	quiet := e
	quiet.stdout, quiet.stderr = &output, &output
	args := []string{"build", "--tag", tag}
	var rev bytes.Buffer
	if e.has("git") && e.exec(ctx, command{dir: e.dir, name: "git", args: []string{"rev-parse", "HEAD"}, stdout: &rev, stderr: &bytes.Buffer{}}) == nil && strings.TrimSpace(rev.String()) != "" {
		args = append(args, "--build-arg", "REVISION="+strings.TrimSpace(rev.String()))
	}
	for _, a := range buildArgs {
		if name, _, ok := strings.Cut(a, "="); !ok || name == "" {
			return fmt.Errorf("--build-arg takes NAME=value, got %q", a)
		}
		args = append(args, "--build-arg", a)
	}
	args = append(args, ".")
	err = u.step("Building the image", "Built the image "+tag, func() (string, error) {
		return "", quiet.tool(ctx, "docker", args...)
	})
	if err != nil {
		return withOutput(err, output.String())
	}
	return nil
}

// renderShip writes the generated files of shipping the project described
// by data has: the image, where data.Docker.
func renderShip(target string, data templateData) error {
	if !data.Docker {
		return nil
	}
	return render("templates/ship/docker", target, data)
}

// addShipTo is "gosei add docker": it writes the Dockerfile and
// .dockerignore of a project that lacks them.
func addShipTo(e env, u *ui, state projectState, o addOptions) error {
	if o.Variant != "" {
		return fmt.Errorf("gosei add docker takes no variant, got %q", o.Variant)
	}
	if state.docker {
		return errors.New("the project has a Dockerfile already; gosei docs keeps it current while it is unchanged")
	}
	before := state.data()
	after := before
	after.Docker = true
	dir := "templates/ship/docker"
	u.answered("Image", "Dockerfile")
	fmt.Fprintln(u.out)

	// Nothing of the project is overwritten: a file of the same name that
	// the generator did not write stays, and the command stops.
	var taken []string
	_ = renderEach(dir, after, func(rel string, _ []byte) error {
		if exists(filepath.Join(e.dir, filepath.FromSlash(rel))) {
			taken = append(taken, rel)
		}
		return nil
	})
	if len(taken) > 0 {
		return fmt.Errorf("%s exist already; move them away or remove them first", joinAnd(taken))
	}
	if err := render(dir, e.dir, after); err != nil {
		return err
	}
	u.done("Wrote the Dockerfile and .dockerignore")
	// The documents follow: they describe the image now.
	refreshDocs(e.dir, u, before, after)
	remember(e, e.dir)

	var facts [][2]string
	for _, p := range imageProblems(e.dir) {
		facts = append(facts, [2]string{"Before building", p})
	}
	u.outro("the Dockerfile is added", []string{"gosei build --image  # docker build --tag " + state.app + ":latest ."}, append(facts,
		[2]string{"Runs as", "user " + runtimeUser + ", read-only root filesystem, port " + fmt.Sprint(imageHTTPPort)},
		[2]string{"Guide", "deployment.md of the gosei guide"}))
	return nil
}
