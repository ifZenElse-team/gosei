package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newProject creates a project with the arguments, without resolving its
// dependencies or installing those of a frontend, and returns its root.
func newProject(t *testing.T, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	r := &recorder{}
	e, out := r.env(dir)
	args = append([]string{"new", "--first-module", "hello", "--resource", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--no-install"}, args...)
	if err := run(context.Background(), args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return filepath.Join(dir, "shop")
}

// Every project has its Dockerfile, shaped by the project, and nothing
// else that ships it: no pipeline, no manifests.
func TestNewWritesTheFilesOfShipping(t *testing.T) {
	root := newProject(t)
	for _, file := range []string{"Dockerfile", ".dockerignore"} {
		has(t, root, file, "# gosei:generated format=1 kind=app sha256=")
	}
	has(t, root, "Dockerfile", "ARG GO_IMAGE=golang:1.27-alpine3.25", "ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot",
		"CGO_ENABLED=0 go build -trimpath -tags timetzdata", "USER 65532:65532", "ENV APP__NAME=shop", "EXPOSE 8080\n",
		`CMD ["/app/shop", "health"]`, `ENTRYPOINT ["/app/shop"]`)
	lacks(t, root, "Dockerfile", "NODE_IMAGE", "9090", "pipeline")
	has(t, root, "README.md", "## Ship", "gosei build --image", "`deployment.md`")
	lacks(t, root, "README.md", "gosei add ci", "PUSH_IMAGE", "deploy/k8s")
	has(t, root, "AGENTS.md", "| `deployment.md` |", "**Never edit what is generated**: `Dockerfile`")

	root = newProject(t, "--db", "pgx", "--auth", "session", "--frontend", "react", "--fsd", "--grpc", "--first-module", "")
	has(t, root, "Dockerfile", "ARG NODE_IMAGE=node:26-alpine3.25", "FROM ${NODE_IMAGE} AS frontend",
		"COPY frontend/package.json frontend/package-lock.json ./", "RUN --mount=type=cache,target=/root/.npm npm ci",
		"COPY --from=frontend /src/internal/frontend/dist ./internal/frontend/dist", "EXPOSE 8080 9090")
	has(t, root, ".dockerignore", "frontend/node_modules", "internal/frontend/dist/*")
	for _, file := range []string{".github", ".gitlab-ci.yml", "deploy"} {
		if exists(filepath.Join(root, file)) {
			t.Errorf("a new project has %s", file)
		}
	}
}

// --ci, --deploy, "gosei add ci" and "gosei add deploy" of v0.6.0 are
// gone, and say so.
func TestPipelinesAndManifestsAreNotGenerated(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"--ci", "github"}, {"--deploy=k8s"}} {
		e, _ := testEnv(dir)
		err := run(context.Background(), append([]string{"new", "--first-module", "hello", "--resource", "x", "--no-tidy", "--git=false", "--yes"}, args...), e)
		if err == nil || !strings.Contains(err.Error(), "unknown flag") || !strings.Contains(err.Error(), noPipelines) {
			t.Errorf("%v: %v", args, err)
		}
	}
	root := newProject(t)
	for _, args := range [][]string{{"add", "ci", "gitlab"}, {"add", "deploy", "k8s"}, {"add", "ci"}} {
		e, _ := testEnv(root)
		if err := run(context.Background(), args, e); err == nil || err.Error() != noPipelines {
			t.Errorf("%v: %v", args, err)
		}
	}
	e, out := testEnv(dir)
	if err := run(context.Background(), []string{"new", "--choices", "--json"}, e); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{`"ci"`, `"deploy"`, "Kubernetes", "GitLab"} {
		if strings.Contains(out.String(), gone) {
			t.Errorf("--choices lists %s:\n%s", gone, out)
		}
	}
}

// The pipelines and manifests an earlier gosei wrote, each with its
// marker, are the project's own files: gosei docs neither reads, rewrites,
// offers nor reports them, and --check passes over them.
func TestPipelinesOfAnEarlierGoseiAreTheProjects(t *testing.T) {
	root := newProject(t, "--db", "pgx")
	files := map[string]string{
		".github/workflows/ci.yml":      "name: ci\non: push\n",
		".gitlab-ci.yml":                "stages: [check]\n",
		"deploy/k8s/kustomization.yaml": "resources:\n  - deployment.yaml\n",
		// Behind: its marker records another text.
		"deploy/k8s/configmap.yaml": strings.Replace(string(stampComment([]byte("kind: ConfigMap\n"), kindApp)), "kind: ConfigMap", "kind: ConfigMap # edited", 1),
	}
	for name, content := range files {
		if !strings.Contains(content, "gosei:generated") {
			content = string(stampComment([]byte(content), kindApp))
		}
		files[name] = content
		write(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	for _, args := range [][]string{{"docs", "--check"}, {"docs"}, {"docs", "--offer"}, {"add", "grpc", "--no-tidy"}} {
		e, out := testEnv(root)
		if err := run(context.Background(), args, e); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		for _, name := range []string{"ci.yml", ".gitlab-ci.yml", "deploy/k8s", "kustomization", "configmap"} {
			if strings.Contains(out.String(), name) {
				t.Errorf("%v mentions %s:\n%s", args, name, out)
			}
		}
	}
	for name, content := range files {
		if read(t, filepath.Join(root, filepath.FromSlash(name))) != content {
			t.Errorf("%s was changed", name)
		}
		if exists(filepath.Join(root, filepath.FromSlash(name)) + ".gosei") {
			t.Errorf("%s.gosei was written", name)
		}
	}
	has(t, root, "Dockerfile", "EXPOSE 8080 9090")
}

func lacks(t *testing.T, root, file string, unwanted ...string) {
	t.Helper()
	content := read(t, filepath.Join(root, filepath.FromSlash(file)))
	for _, u := range unwanted {
		if strings.Contains(content, u) {
			t.Errorf("%s has %q:\n%s", file, u, content)
		}
	}
}

// The files of shipping follow the project while they are unchanged: a
// frontend added later gets its stage in the Dockerfile; an edited file is
// left alone.
func TestTheFilesOfShippingFollowTheProject(t *testing.T) {
	root := newProject(t)
	r := &recorder{}
	e, out := r.env(root)
	if err := run(context.Background(), []string{"add", "frontend", "react", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated Dockerfile and .dockerignore for it") {
		t.Errorf("the output lacks the update of the files of shipping:\n%s", out)
	}
	has(t, root, "Dockerfile", "FROM ${NODE_IMAGE} AS frontend")

	// gosei docs --check names a file of shipping that is behind.
	dockerfileText := read(t, filepath.Join(root, "Dockerfile"))
	body := dockerfileText[:strings.LastIndex(dockerfileText, "# gosei:generated")]
	write(t, filepath.Join(root, "Dockerfile"), string(stampComment([]byte(strings.Replace(body, "AS frontend", "AS old", 1)), kindApp)))
	project, docsOut := testEnv(root)
	err := run(context.Background(), []string{"docs", "--check"}, project)
	if err == nil || !strings.Contains(err.Error(), "Dockerfile behind what gosei writes now") {
		t.Errorf("docs --check: %v\n%s", err, docsOut)
	}
	project, docsOut = testEnv(root)
	if err := run(context.Background(), []string{"docs"}, project); err != nil || !strings.Contains(docsOut.String(), "✔ Updated Dockerfile") {
		t.Errorf("docs: %v\n%s", err, docsOut)
	}
	if read(t, filepath.Join(root, "Dockerfile")) != dockerfileText {
		t.Error("gosei docs did not bring the Dockerfile back")
	}

	// An edited Dockerfile is the project's.
	edited := dockerfileText + "\n# our own line\n"
	write(t, filepath.Join(root, "Dockerfile"), edited)
	e, out = r.env(root)
	if err := run(context.Background(), []string{"add", "grpc", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(t, filepath.Join(root, "Dockerfile")) != edited || !strings.Contains(out.String(), "Dockerfile · edited by hand, left as it is") {
		t.Errorf("an edited Dockerfile was not left alone:\n%s", out)
	}
}

// gosei add docker writes what a project lacks, once, and refuses what it
// has.
func TestAddTheFilesOfShipping(t *testing.T) {
	root := newProject(t, "--db", "pgx")
	for _, f := range []string{"Dockerfile", ".dockerignore"} {
		if err := os.Remove(filepath.Join(root, f)); err != nil {
			t.Fatal(err)
		}
	}
	add := func(args ...string) (string, error) {
		t.Helper()
		r := &recorder{}
		e, out := r.env(root)
		err := run(context.Background(), append([]string{"add"}, args...), e)
		return out.String(), err
	}
	if out, err := add("docker"); err != nil || !strings.Contains(out, "✔ Wrote the Dockerfile and .dockerignore") {
		t.Fatalf("add docker: %v\n%s", err, out)
	}
	has(t, root, "README.md", "gosei build --image")

	for args, want := range map[string]string{
		"docker":       "has a Dockerfile already",
		"docker x":     "takes no variant",
		"docker --fsd": "--fsd lays out a frontend",
	} {
		if _, err := add(strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("add %s: %v, want %q", args, err, want)
		}
	}

	// A file the generator did not write is never overwritten.
	other := newProject(t)
	if err := os.Remove(filepath.Join(other, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(other, ".dockerignore"), "ours\n")
	r := &recorder{}
	e, _ := r.env(other)
	if err := run(context.Background(), []string{"add", "docker"}, e); err == nil || !strings.Contains(err.Error(), ".dockerignore exist already") {
		t.Errorf("add docker over a .dockerignore of the project: %v", err)
	}
	if read(t, filepath.Join(other, ".dockerignore")) != "ours\n" || exists(filepath.Join(other, "Dockerfile")) {
		t.Error("add docker changed the project")
	}
}

// gosei build --image runs docker build on the Dockerfile, and refuses what
// the image cannot be built from.
func TestBuildImage(t *testing.T) {
	ctx := context.Background()
	root := newProject(t)
	r := &recorder{}
	e, out := r.env(root)
	if err := run(ctx, []string{"build", "--image"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t, "git rev-parse HEAD", "docker build --tag shop:latest .")
	if !strings.Contains(out.String(), "✔ Built the image shop:latest") {
		t.Errorf("got:\n%s", out)
	}

	r = &recorder{onRun: func(c command) error {
		if c.name == "git" {
			_, _ = c.stdout.Write([]byte("abc123\n"))
		}
		return nil
	}}
	e, _ = r.env(root)
	if err := run(ctx, []string{"build", "--image", "registry.example.com/shop:1.0"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "git rev-parse HEAD", "docker build --tag registry.example.com/shop:1.0 --build-arg REVISION=abc123 .")

	r = &recorder{}
	e, _ = r.env(root)
	if err := run(ctx, []string{"build", "--image", "--build-arg", "GO_IMAGE=mirror.example.com/golang:1.27", "--build-arg", "GOPROXY=https://proxy.example.com"}, e); err != nil {
		t.Fatal(err)
	}
	r.ran(t, "git rev-parse HEAD", "docker build --tag shop:latest --build-arg GO_IMAGE=mirror.example.com/golang:1.27 --build-arg GOPROXY=https://proxy.example.com .")

	// A project of --local replaces the framework with a directory.
	gomod := read(t, filepath.Join(root, "go.mod"))
	write(t, filepath.Join(root, "go.mod"), gomod+"\nreplace github.com/ifzenelse-team/gosei => /src/gosei\n\nreplace (\n\tgithub.com/ifzenelse-team/gosei/web => ../gosei/web\n\texample.com/fork => example.com/fork v1.2.3\n)\n")
	r = &recorder{}
	e, _ = r.env(root)
	err := run(ctx, []string{"build", "--image"}, e)
	for _, want := range []string{"github.com/ifzenelse-team/gosei => /src/gosei", "github.com/ifzenelse-team/gosei/web => ../gosei/web", "outside the build context"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a local replace: %v, want %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), "example.com/fork") {
		t.Errorf("a replace by a module is not local: %v", err)
	}
	if len(r.calls) > 0 {
		t.Errorf("ran %v", r.calls)
	}
	write(t, filepath.Join(root, "go.mod"), gomod)

	for args, want := range map[string]string{
		"build --image -o x":             "takes no --output",
		"build shop:1":                   "takes no argument but the tag of --image",
		"build --build-arg A=b":          "--build-arg goes with --image",
		"build --image --build-arg nope": "--build-arg takes NAME=value",
	} {
		e, _ = (&recorder{}).env(root)
		if err := run(ctx, strings.Fields(args), e); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", args, err)
		}
	}
	e, _ = (&recorder{missing: map[string]bool{"docker": true}}).env(root)
	if err := run(ctx, []string{"build", "--image"}, e); err == nil || !strings.Contains(err.Error(), "docker is not installed") {
		t.Errorf("without docker: %v", err)
	}

	// A frontend without the lock file its stage installs from.
	front := newProject(t, "--frontend", "vue")
	e, _ = (&recorder{}).env(front)
	if err := run(ctx, []string{"build", "--image"}, e); err == nil || !strings.Contains(err.Error(), "package-lock.json is missing") {
		t.Errorf("without package-lock.json: %v", err)
	}
	if err := os.Remove(filepath.Join(front, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"build", "--image"}, e); err == nil || !strings.Contains(err.Error(), "gosei add docker") {
		t.Errorf("without a Dockerfile: %v", err)
	}
}

// The image is named after the APP__NAME of .env.example, which may differ
// from the directory, or after the directory.
func TestTheNameOfTheImage(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".env.example"), "# application name, added to every log record; required\n# APP__NAME=other\nAPP__NAME=\"shop\"\r\nAPP__LOG_LEVEL=debug\n")
	if name := (templateData{App: "shop-service", ProjectDir: dir}).AppName(); name != "shop" {
		t.Errorf("AppName = %q, want the APP__NAME of .env.example", name)
	}
	if name := (templateData{App: "shop-api", ProjectDir: t.TempDir()}).AppName(); name != "shop-api" {
		t.Errorf("AppName without .env.example = %q", name)
	}
}
