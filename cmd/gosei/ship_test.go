package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// newProject creates a project with the arguments, without resolving its
// dependencies or installing those of a frontend, and returns its root.
func newProject(t *testing.T, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	r := &recorder{}
	e, out := r.env(dir)
	args = append([]string{"new", "shop", "--module", "example.com/acme/shop", "--git=false", "--no-tidy", "--no-install"}, args...)
	if err := run(context.Background(), args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return filepath.Join(dir, "shop")
}

// Every project has its Dockerfile, shaped by the project; the CI and the
// manifests are what --ci and --deploy choose.
func TestNewWritesTheFilesOfShipping(t *testing.T) {
	root := newProject(t)
	for _, file := range []string{"Dockerfile", ".dockerignore"} {
		has(t, root, file, "# gosei:generated format=1 kind=app sha256=")
	}
	has(t, root, "Dockerfile", `ARG IMAGE_PREFIX=""`, "ARG GO_IMAGE=${IMAGE_PREFIX}golang:1.27-alpine3.25", "ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot",
		"CGO_ENABLED=0 go build -trimpath -tags timetzdata", "USER 65532:65532", "ENV APP__NAME=shop", "EXPOSE 8080\n",
		`CMD ["/app/shop", "health"]`, `ENTRYPOINT ["/app/shop"]`)
	lacks(t, root, "Dockerfile", "NODE_IMAGE", "9090")
	for _, file := range []string{githubWorkflow, gitlabPipeline, k8sDir} {
		if exists(filepath.Join(root, filepath.FromSlash(file))) {
			t.Errorf("a project without --ci and --deploy has %s", file)
		}
	}
	has(t, root, "README.md", "## Ship", "gosei build --image", "No CI: `gosei add ci github`", "`deployment.md`")
	has(t, root, "AGENTS.md", "| `deployment.md` |", "gosei build --image", "`Dockerfile`, `.dockerignore` — are generated")

	root = newProject(t, "--db", "pgx", "--auth", "session", "--frontend", "react", "--fsd", "--grpc", "--first-module", "", "--ci", "github", "--deploy", "k8s")
	has(t, root, "Dockerfile", "ARG NODE_IMAGE=${IMAGE_PREFIX}node:26-alpine3.25", "FROM ${NODE_IMAGE} AS frontend",
		"COPY frontend/package.json frontend/package-lock.json ./", "RUN --mount=type=cache,target=/root/.npm npm ci",
		"COPY --from=frontend /src/internal/frontend/dist ./internal/frontend/dist", "EXPOSE 8080 9090")
	has(t, root, ".dockerignore", "frontend/node_modules", "internal/frontend/dist/*")
	has(t, root, githubWorkflow, "actions/checkout@v7", "actions/setup-go@v7", `go-version: "1.27.x"`, "actions/setup-node@v7", "image: ${{ vars.IMAGE_PREFIX }}postgres:18",
		"GOSEI_TEST_DATABASE_URL: postgres://test:test@localhost:5432/test?sslmode=disable",
		`go install "github.com/ifzenelse-team/gosei/cmd/gosei@$(go list -m -f '{{.Version}}' github.com/ifzenelse-team/gosei)"`,
		"go install github.com/bufbuild/buf/cmd/buf@"+bufVersion, "gosei gen proto --check", "gosei gen api --check",
		"npm run lint:fsd", "npm test", "docker/build-push-action@v7", "vars.PUSH_IMAGE == 'true'",
		"IMAGE_PREFIX=${{ vars.IMAGE_PREFIX }}")
	has(t, root, "deploy/k8s/deployment.yaml", "replicas: 2", "readOnlyRootFilesystem: true", "runAsUser: 65532", "path: /readyz",
		"name: grpc", "containerPort: 9090", "terminationGracePeriodSeconds: 20")
	has(t, root, "deploy/k8s/configmap.yaml", `WEB__DRAIN_DELAY: "5s"`, `AUTH__LOCAL_HTTP: "false"`, `GRPC__PORT: "9090"`,
		`GRPC__REFLECTION: "false"`, `APP__LOG_FORMAT: "json"`, `# DATABASE__HOST: "127.0.0.1" # the value of .env.example, for development`)
	lacks(t, root, "deploy/k8s/configmap.yaml", "DATABASE__PASSWORD", "DATABASE__URL")
	has(t, root, "deploy/k8s/secret.example.yaml", `DATABASE__URL: ""`, `DATABASE__PASSWORD: ""`)
	has(t, root, "README.md", "`.github/workflows/ci.yml` — GitHub Actions", "`deploy/k8s/` — manifests for Kubernetes")

	// A service behind a gateway, with a broker, on GitLab.
	root = newProject(t, "--kind", "service", "--db", "pgx", "--broker", "nats", "--first-module", "", "--ci", "gitlab")
	has(t, root, gitlabPipeline, "workflow:", "- name: ${IMAGE_PREFIX}nats:2-alpine", `command: ["-js"]`, "GOSEI_TEST_NATS_URL: nats://nats:4222",
		"build-image:", "image: ${IMAGE_PREFIX}docker:29", "- name: ${IMAGE_PREFIX}docker:29-dind\n      alias: docker",
		`IMAGE_PREFIX: ""`, `--build-arg IMAGE_PREFIX="$IMAGE_PREFIX"`, "image: ${IMAGE_PREFIX}golang:1.27\n",
		"PUSH_IMAGE", "# gosei:generated format=1 kind=service ")
	lacks(t, root, gitlabPipeline, "frontend:")

	// Without a database one instance: the modules keep their data in memory.
	root = newProject(t, "--deploy", "k8s")
	has(t, root, "deploy/k8s/deployment.yaml", "replicas: 1")
	has(t, root, "deploy/k8s/secret.example.yaml", "stringData: {}")

	dir := t.TempDir()
	for _, args := range [][]string{{"--ci", "jenkins"}, {"--deploy", "helm"}} {
		e, _ := testEnv(dir)
		err := run(context.Background(), append([]string{"new", "x", "--no-tidy", "--git=false"}, args...), e)
		if err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Errorf("%v: %v", args, err)
		}
	}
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
// frontend added later gets its stage in the Dockerfile and its steps in
// the pipeline; an edited file is left alone.
func TestTheFilesOfShippingFollowTheProject(t *testing.T) {
	root := newProject(t, "--ci", "github")
	r := &recorder{}
	e, out := r.env(root)
	if err := run(context.Background(), []string{"add", "frontend", "react", "--no-install"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "✔ Updated Dockerfile, .dockerignore and .github/workflows/ci.yml for it") {
		t.Errorf("the output lacks the update of the files of shipping:\n%s", out)
	}
	has(t, root, "Dockerfile", "FROM ${NODE_IMAGE} AS frontend")
	has(t, root, githubWorkflow, "npm run check")

	// An edited Dockerfile is the project's.
	edited := read(t, filepath.Join(root, "Dockerfile")) + "\n# our own line\n"
	write(t, filepath.Join(root, "Dockerfile"), edited)
	e, out = r.env(root)
	if err := run(context.Background(), []string{"add", "grpc", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if read(t, filepath.Join(root, "Dockerfile")) != edited || !strings.Contains(out.String(), "Dockerfile · edited by hand, left as it is") {
		t.Errorf("an edited Dockerfile was not left alone:\n%s", out)
	}
	has(t, root, githubWorkflow, "gosei gen proto --check")

	// gosei docs --check names a file of shipping that is behind.
	workflow := read(t, filepath.Join(root, filepath.FromSlash(githubWorkflow)))
	body := workflow[:strings.LastIndex(workflow, "# gosei:generated")]
	write(t, filepath.Join(root, filepath.FromSlash(githubWorkflow)), string(stampComment([]byte(strings.Replace(body, "name: ci", "name: old", 1)), kindApp)))
	project, docsOut := testEnv(root)
	err := run(context.Background(), []string{"docs", "--check"}, project)
	if err == nil || !strings.Contains(err.Error(), ".github/workflows/ci.yml behind what gosei writes now") {
		t.Errorf("docs --check: %v\n%s", err, docsOut)
	}
	project, docsOut = testEnv(root)
	if err := run(context.Background(), []string{"docs"}, project); err != nil || !strings.Contains(docsOut.String(), "✔ Updated .github/workflows/ci.yml") {
		t.Errorf("docs: %v\n%s", err, docsOut)
	}
	if read(t, filepath.Join(root, filepath.FromSlash(githubWorkflow))) != workflow {
		t.Error("gosei docs did not bring the workflow back")
	}
}

// gosei add docker, ci and deploy write what a project lacks, once, and
// refuse what it has.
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

	// The pipeline without a Dockerfile checks; with it, it builds the image too.
	if out, err := add("ci", "gitlab"); err != nil || !strings.Contains(out, "✔ Wrote .gitlab-ci.yml") || !strings.Contains(out, "no Dockerfile: gosei add docker") {
		t.Fatalf("add ci gitlab: %v\n%s", err, out)
	}
	lacks(t, root, gitlabPipeline, "build-image:")
	if out, err := add("docker"); err != nil || !strings.Contains(out, "✔ Wrote the Dockerfile and .dockerignore") || !strings.Contains(out, "✔ Updated .gitlab-ci.yml for it") {
		t.Fatalf("add docker: %v\n%s", err, out)
	}
	has(t, root, gitlabPipeline, "build-image:")
	has(t, root, "README.md", "`.gitlab-ci.yml` — GitLab CI", "gosei build --image")
	if out, err := add("deploy", "k8s"); err != nil || !strings.Contains(out, "✔ Wrote the manifests in deploy/k8s") {
		t.Fatalf("add deploy k8s: %v\n%s", err, out)
	}
	has(t, root, "deploy/k8s/kustomization.yaml", "- deployment.yaml")
	has(t, root, "README.md", "`deploy/k8s/` — manifests")

	for args, want := range map[string]string{
		"docker":       "has a Dockerfile already",
		"ci github":    "has a pipeline already (GitLab CI, .gitlab-ci.yml)",
		"deploy k8s":   "has manifests already",
		"ci":           "gosei add ci github|gitlab",
		"ci jenkins":   "jenkins",
		"deploy helm":  "helm",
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

// The ConfigMap and the Secret are read from .env.example: the secrets go
// to the Secret, without values.
func TestTheSettingsOfTheManifests(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".env.example"), `# The configuration …

# application name, added to every log record; required
APP__NAME=shop
# debug, info, warn or error
APP__LOG_LEVEL=debug

# base URL of the notifier; e.g. http://notifier:8080; required
NOTIFIER__BASE_URL=http://127.0.0.1:9000
# token of the notifier; secret: never a real one here
# NOTIFIER__TOKEN=
# timeout of a call
# NOTIFIER__TIMEOUT=5s
# networks the gateway connects from, comma-separated
GATEWAY__TRUSTED_NETWORKS=127.0.0.1/32
# header with the roles of the user
GATEWAY__ROLES_HEADER=X-User-Role
# the gateway's roles as the application's
GATEWAY__ROLE_MAP=system_user:admin
# header with the name of the user
# GATEWAY__NAME_HEADER=X-User-Name

# database host
DATABASE__HOST=127.0.0.1
# database port
DATABASE__PORT=55490
# the analytics service; empty: tracking is off
TRACKING__BASE_URL=
# the mail server
SMTP__HOST=localhost
# the billing service; required
BILLING__BASE_URL=http://billing:8080
`)
	d := templateData{App: "shop-service", ProjectDir: dir}
	var got []string
	for _, e := range d.ConfigMap() {
		got = append(got, strings.Join([]string{e.Name, e.Value, map[bool]string{true: "set", false: "commented"}[e.Active], e.Note}, "|"))
	}
	want := []string{
		"APP__NAME|shop|set|",
		"APP__LOG_LEVEL|info|set|",
		`NOTIFIER__BASE_URL||set|required: set it; .env.example has "http://127.0.0.1:9000", for development`,
		"NOTIFIER__TIMEOUT|5s|commented|",
		"GATEWAY__TRUSTED_NETWORKS||set|" + neededToServe["GATEWAY__TRUSTED_NETWORKS"],
		"GATEWAY__ROLES_HEADER|X-User-Role|set|as in .env.example",
		"GATEWAY__ROLE_MAP|system_user:admin|set|as in .env.example",
		"GATEWAY__NAME_HEADER|X-User-Name|commented|",
		"DATABASE__HOST|127.0.0.1|commented|" + noteForDevelopment,
		"DATABASE__PORT|55490|commented|" + noteForDevelopment,
		"TRACKING__BASE_URL||commented|",
		"SMTP__HOST|localhost|commented|" + noteForDevelopment,
		"BILLING__BASE_URL|http://billing:8080|set|required; as in .env.example",
	}
	if !slices.Equal(got, want) {
		t.Errorf("ConfigMap:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if name := d.AppName(); name != "shop" {
		t.Errorf("AppName = %q, want the APP__NAME of .env.example", name)
	}
	if name := (templateData{App: "shop-api", ProjectDir: t.TempDir()}).AppName(); name != "shop-api" {
		t.Errorf("AppName without .env.example = %q", name)
	}
	if keys := d.SecretKeys(); len(keys) != 1 || keys[0].Name != "NOTIFIER__TOKEN" || keys[0].Doc != "token of the notifier" {
		t.Errorf("SecretKeys: %+v", keys)
	}
}

// The YAML the generator writes parses, the pipeline of GitLab has the shape
// GitLab reads, and — where the tools are installed — actionlint, kubectl
// kustomize and kubeconform accept the files. What ran is logged.
func TestTheFilesOfShippingAreValid(t *testing.T) {
	variants := map[string][]string{
		"app":     {"--db", "pgx", "--auth", "session", "--frontend", "react", "--fsd", "--first-module", ""},
		"service": {"--kind", "service", "--db", "pgx", "--grpc", "--broker", "nats", "--first-module", ""},
		"bare":    {"--first-module", ""},
	}
	for name, args := range variants {
		for _, ci := range []string{ciGitHub, ciGitLab} {
			root := newProject(t, append(args, "--ci", ci, "--deploy", "k8s")...)
			var files []string
			for _, f := range shipFilesIn(root) {
				if strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml") {
					files = append(files, f)
				}
			}
			for _, f := range files {
				var doc map[string]any
				if err := yaml.Unmarshal([]byte(read(t, filepath.Join(root, filepath.FromSlash(f)))), &doc); err != nil {
					t.Errorf("%s %s: %s does not parse: %v", name, ci, f, err)
				}
			}
			switch ci {
			case ciGitHub:
				lintWorkflow(t, root)
			case ciGitLab:
				checkGitLabPipeline(t, name, read(t, filepath.Join(root, gitlabPipeline)))
			}
			if ci == ciGitHub {
				validateManifests(t, name, root)
			}
		}
	}
}

func lintWorkflow(t *testing.T, root string) {
	t.Helper()
	actionlint, err := exec.LookPath("actionlint")
	if err != nil {
		t.Log("actionlint is not installed: the workflow is only parsed (go install github.com/rhysd/actionlint/cmd/actionlint@latest)")
		return
	}
	cmd := exec.Command(actionlint, "-no-color", filepath.FromSlash(githubWorkflow))
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("actionlint: %v\n%s", err, out)
	}
}

// checkGitLabPipeline checks what can be checked offline: the keywords of
// the top level, that every job has a stage that is declared and a script,
// and that no job takes the name of a keyword.
func checkGitLabPipeline(t *testing.T, name, text string) {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	keywords := map[string]bool{"workflow": true, "stages": true, "variables": true, "default": true, "include": true}
	reserved := map[string]bool{"image": true, "services": true, "cache": true, "before_script": true, "after_script": true, "pages": false}
	stages, _ := doc["stages"].([]any)
	jobs := 0
	for key, value := range doc {
		if keywords[key] || strings.HasPrefix(key, ".") {
			continue
		}
		if reserved[key] {
			t.Errorf("%s: a job is named %q, a keyword of GitLab", name, key)
			continue
		}
		job, ok := value.(map[string]any)
		if !ok {
			t.Errorf("%s: %q is neither a keyword nor a job", name, key)
			continue
		}
		jobs++
		if !slices.Contains(stages, job["stage"]) {
			t.Errorf("%s: job %q has the stage %v, not one of %v", name, key, job["stage"], stages)
		}
		if _, ok := job["script"].([]any); !ok {
			t.Errorf("%s: job %q has no script", name, key)
		}
		for k := range job {
			if !slices.Contains([]string{"stage", "image", "services", "variables", "cache", "before_script", "script"}, k) {
				t.Errorf("%s: job %q has %q, which the generator does not write", name, key, k)
			}
		}
	}
	if jobs == 0 {
		t.Errorf("%s: no job", name)
	}
}

func validateManifests(t *testing.T, name, root string) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(k8sDir))
	var rendered []byte
	if kubectl, err := exec.LookPath("kubectl"); err == nil {
		out, err := exec.Command(kubectl, "kustomize", dir).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: kubectl kustomize: %v\n%s", name, err, out)
		}
		rendered = out
	} else {
		t.Log("kubectl is not installed: the manifests are not rendered with Kustomize")
	}
	kubeconform, err := exec.LookPath("kubeconform")
	if err != nil {
		t.Log("kubeconform is not installed: the manifests are not checked against the schemas of Kubernetes (github.com/yannh/kubeconform)")
		return
	}
	files := []string{"-"}
	cmd := exec.Command(kubeconform, append([]string{"-strict", "-summary"}, files...)...)
	if rendered == nil {
		cmd = exec.Command(kubeconform, "-strict", "-summary", "-ignore-filename-pattern", "kustomization", dir)
	} else {
		cmd.Stdin = bytes.NewReader(rendered)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s: kubeconform: %v\n%s", name, err, out)
	}
	// The Secret is a template, outside the resources: checked on its own.
	if out, err := exec.Command(kubeconform, "-strict", filepath.Join(dir, "secret.example.yaml"), filepath.Join(dir, "ingress.yaml")).CombinedOutput(); err != nil {
		t.Errorf("%s: kubeconform of the templates: %v\n%s", name, err, out)
	}
}
