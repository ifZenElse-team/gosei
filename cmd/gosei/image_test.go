package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// The end-to-end test of the image: a project of each kind builds its
// image from the Dockerfile the generator wrote — the one a user gets —
// and the image runs against PostgreSQL in a container: ready, as a user
// without privileges, on a read-only root filesystem, and it stops cleanly
// on docker stop with a request in flight. Before that, the commands of
// the project's pipeline run here, step by step.
//
// Released versions of gosei do not have the code of this tree. The
// Dockerfile downloads gosei like any module, so the test serves this tree
// as a module proxy — every framework module at one version made of the
// content of the tree (frameworkVersion) —, points the project at it and hands the proxy to the build as
// the argument GOPROXY, which the Dockerfile takes for a proxy of one's
// own. Nothing in the generated files changes for the test but go.mod.
//
// It needs Docker. The base images from Docker Hub are pulled from
// GOSEI_TEST_DOCKERHUB_MIRROR — mirror.gcr.io, Google's mirror of Docker
// Hub, unless it says otherwise ("docker.io" pulls from Docker Hub) — the
// same images, passed as the build arguments the Dockerfile has for a
// mirror. The images and containers it creates are named gosei-deploy-*
// and removed.

// frameworkVersion is the version the tree is served at, the same for
// every module: v0.999.0-test-<the first 16 hex digits of the SHA-256 of
// what the modules hold>. It is above every release, so that nothing
// resolves to a released module instead, and a pre-release, which Go
// accepts from a proxy like any version. It must change with the content:
// the module cache — the BuildKit cache mount of /go/pkg/mod, which
// outlives the build — keeps what it downloaded under a version forever,
// and a fixed version would hand the next run the previous tree, refused
// by its go.sum ("checksum mismatch"). Unchanged content keeps its version
// and its entry in the cache; each changed tree adds one, a few megabytes,
// until BuildKit collects the cache or "docker builder prune" clears it.
func frameworkVersion(sum []byte) string {
	return "v0.999.0-test-" + hex.EncodeToString(sum)[:16]
}

func TestTheImagesOfTheTwoKinds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two images; skipped with -short")
	}
	if out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		t.Skipf("Docker is not usable here (docker info: %v %s); skipping the end-to-end test of the image", err, bytes.TrimSpace(out))
	}
	if _, err := exec.LookPath("buf"); err != nil {
		t.Skip("buf is not installed; skipping the end-to-end test of the image of a service with gRPC (go install github.com/bufbuild/buf/cmd/buf@" + bufVersion + ")")
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed; skipping the end-to-end test of the image of an application with a frontend")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Parallel()

	proxy := serveFramework(t, repo)
	bin := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "gosei"), ".").CombinedOutput(); err != nil {
		t.Fatalf("building gosei: %v\n%s", err, out)
	}

	pg := startContainer(t, "pg", dockerHub("postgres:18"), []string{"-e", "POSTGRES_USER=test", "-e", "POSTGRES_PASSWORD=test", "-e", "POSTGRES_DB=test"})
	waitFor(t, "PostgreSQL", 60*time.Second, func() error {
		return exec.Command("docker", "exec", pg.name, "pg_isready", "-U", "test", "-h", "127.0.0.1").Run()
	})
	nats := startContainer(t, "nats", dockerHub("nats:2-alpine"), nil, "-js")
	databaseURL := "postgres://test:test@" + pg.ip + ":5432/test?sslmode=disable"

	t.Run("app", func(t *testing.T) {
		root := createForImage(t, repo, "shop", "--kind", "app", "--db", "pgx", "--auth", "session", "--frontend", "react", "--fsd", "--ci", "github")
		runPipeline(t, root, bin, ciGitHub)
		image := buildTestImage(t, root, proxy)
		c := runImage(t, image, []string{"-e", "DATABASE__URL=" + databaseURL}, 8080)
		checkContainer(t, c, "shop")

		// The frontend is in the binary.
		page := httpGet(t, c.url("/"), "text/html")
		if !strings.Contains(page, `<div id="app">`) {
			t.Errorf("the start page of the frontend is not served:\n%s", page)
		}
		if asset := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`).FindStringSubmatch(page); asset == nil {
			t.Errorf("the start page names no script:\n%s", page)
		} else {
			httpGet(t, c.url(asset[1]), "*/*")
		}
		stopWithARequestInFlight(t, c, false)
	})

	t.Run("service", func(t *testing.T) {
		root := createForImage(t, repo, "orders", "--kind", "service", "--db", "pgx", "--auth", "gateway", "--grpc", "--broker", "nats", "--ci", "gitlab", "--deploy", "k8s")
		runPipeline(t, root, bin, ciGitLab)
		image := buildTestImage(t, root, proxy)
		c := runImage(t, image, []string{
			"-e", "DATABASE__URL=" + databaseURL,
			"-e", "GATEWAY__TRUSTED_NETWORKS=10.0.0.0/8,172.16.0.0/12,192.168.0.0/16",
			"-e", "BROKER__NATS__URLS=nats://" + nats.ip + ":4222",
			"-e", "BROKER__PREFIX=gosei-deploy", "-e", "BROKER__NATS__STREAM=GOSEI_DEPLOY",
			// What the manifests set: the drain is tested here.
			"-e", "WEB__DRAIN_DELAY=2s",
		}, 8080, 9090)
		checkContainer(t, c, "orders")
		if conn, err := net.DialTimeout("tcp", c.ports[9090], 2*time.Second); err != nil {
			t.Errorf("the gRPC port does not answer: %v", err)
		} else {
			_ = conn.Close()
		}
		stopWithARequestInFlight(t, c, true)
	})
}

// createForImage creates a project on this tree (--local), as the other
// end-to-end tests do.
func createForImage(t *testing.T, repo, name string, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	e, out := testEnv(dir)
	args = append([]string{"new", name, "--module", "example.com/acme/" + name, "--local", repo, "--git=false"}, args...)
	if err := run(context.Background(), args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return filepath.Join(dir, name)
}

// runPipeline runs the commands of the check jobs of the project's
// pipeline in the project, in their order: what the CI will run, here. The
// steps that install gosei and buf are left out — the gosei of this tree
// and the buf of the machine are on the PATH — and so are the services,
// which are the servers of the tests here (GOSEI_TEST_DATABASE_URL,
// GOSEI_TEST_NATS_URL).
func runPipeline(t *testing.T, root, bin, ci string) {
	t.Helper()
	dbURL := os.Getenv("GOSEI_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Error("GOSEI_TEST_DATABASE_URL is not set: the steps of the pipeline need PostgreSQL (make db)")
		return
	}
	env := append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GOSEI_TEST_DATABASE_URL="+dbURL)
	if nats := os.Getenv("GOSEI_TEST_NATS_URL"); nats != "" {
		env = append(env, "GOSEI_TEST_NATS_URL="+nats)
	}
	skip := regexp.MustCompile(`go install .*(cmd/gosei|bufbuild/buf)|^export PATH=|docker run`)

	type step struct{ dir, script string }
	var steps []step
	switch ci {
	case ciGitHub:
		var wf struct {
			Jobs map[string]struct {
				Steps []struct {
					Run string `yaml:"run"`
					Dir string `yaml:"working-directory"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(read(t, filepath.Join(root, filepath.FromSlash(githubWorkflow)))), &wf); err != nil {
			t.Fatal(err)
		}
		for _, s := range wf.Jobs["check"].Steps {
			if s.Run != "" && !skip.MatchString(s.Run) {
				steps = append(steps, step{s.Dir, s.Run})
			}
		}
	case ciGitLab:
		var pipeline map[string]any
		if err := yaml.Unmarshal([]byte(read(t, filepath.Join(root, gitlabPipeline))), &pipeline); err != nil {
			t.Fatal(err)
		}
		for _, job := range []string{"go", "frontend"} {
			var lines []string
			var flatten func([]any)
			flatten = func(items []any) {
				for _, item := range items {
					switch v := item.(type) {
					case string:
						if !skip.MatchString(v) {
							lines = append(lines, v)
						}
					case []any:
						flatten(v)
					}
				}
			}
			if j, ok := pipeline[job].(map[string]any); ok {
				script, _ := j["script"].([]any)
				flatten(script)
			}
			if len(lines) > 0 {
				// One shell for the job, as GitLab runs it: a variable set by a
				// line is seen by the next.
				steps = append(steps, step{"", strings.Join(lines, "\n")})
			}
		}
	}
	commands := 0
	for _, s := range steps {
		commands += strings.Count(strings.TrimSpace(s.script), "\n") + 1
	}
	if commands < 6 {
		t.Fatalf("the pipeline has %d commands to run:\n%v", commands, steps)
	}
	for _, s := range steps {
		cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", s.script)
		cmd.Dir = filepath.Join(root, s.dir)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("the step of the pipeline failed: %s\n%v\n%s", s.script, err, out)
		}
		if strings.Contains(s.script, "go test") && (strings.Contains(string(out), "SKIP") || strings.Contains(string(out), "no test files") && !strings.Contains(string(out), "ok ")) {
			t.Errorf("the tests of the pipeline did not all run:\n%s", out)
		}
	}
	t.Logf("ran the %d commands of the %s pipeline, in %d steps", commands, ci, len(steps))
}

// buildTestImage points go.mod of the project at the framework the proxy
// serves and builds the image of its Dockerfile, as it is.
func buildTestImage(t *testing.T, root string, proxy *frameworkProxy) string {
	t.Helper()
	// Instead of the checkout: the same code at proxy.version. The
	// module cache of the test is its own, filled from the one of the
	// machine, so that the version served here never reaches the latter.
	cache := t.TempDir()
	goEnv := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOMODCACHE="+cache,
		"GONOSUMDB=github.com/ifzenelse-team/gosei", "GOPROXY="+proxy.local+",file://"+filepath.ToSlash(hostModCache(t))+",https://proxy.golang.org")
	t.Cleanup(func() {
		clean := exec.Command("go", "clean", "-modcache")
		clean.Env = goEnv
		_ = clean.Run()
	})
	edit := []string{"mod", "edit"}
	for _, m := range proxy.modules {
		if requiresModule(root, m.path) {
			edit = append(edit, "-dropreplace="+m.path, "-require="+m.path+"@"+proxy.version)
		}
	}
	for _, args := range [][]string{edit, {"mod", "tidy"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir, cmd.Env = root, goEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	if problems := imageProblems(root); len(problems) > 0 {
		t.Fatalf("the project is not ready for its image: %v", problems)
	}

	image := "gosei-deploy-" + filepath.Base(root) + "-" + randomSuffix()
	args := []string{"build", "--progress=plain", "--tag", image,
		"--add-host=host.docker.internal:host-gateway",
		"--build-arg", "GOPROXY=" + proxy.docker + ",https://proxy.golang.org",
		"--build-arg", "REVISION=test",
		// The images of Docker Hub, through the prefix the pipelines pass.
		"--build-arg", "IMAGE_PREFIX=" + dockerHubPrefix()}
	for _, arg := range dockerfileArgs(t, filepath.Join(root, "Dockerfile")) {
		if !strings.HasPrefix(arg[1], "${IMAGE_PREFIX}") {
			args = append(args, "--build-arg", arg[0]+"="+dockerHub(arg[1]))
		}
	}
	args = append(args, ".")
	start := time.Now()
	cmd := exec.Command("docker", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker build: %v\n%s", err, tail(out, 80))
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "--force", image).Run() })
	size, _ := exec.Command("docker", "image", "inspect", "--format", "{{.Size}}", image).Output()
	t.Logf("built %s in %s, %s bytes", image, time.Since(start).Round(time.Second), bytes.TrimSpace(size))
	return image
}

// dockerfileArgs reads the ARG lines of the images from a Dockerfile:
// name and default.
func dockerfileArgs(t *testing.T, file string) [][2]string {
	t.Helper()
	var args [][2]string
	for _, m := range regexp.MustCompile(`(?m)^ARG (\w+_IMAGE)=(\S+)$`).FindAllStringSubmatch(read(t, file), -1) {
		args = append(args, [2]string{m[1], m[2]})
	}
	if len(args) == 0 {
		t.Fatalf("%s names no image in an ARG", file)
	}
	return args
}

// dockerHub is where the test pulls an image of Docker Hub from (see
// GOSEI_TEST_DOCKERHUB_MIRROR); an image of another registry is pulled
// from it.
func dockerHub(image string) string {
	first, _, hasSlash := strings.Cut(image, "/")
	if hasSlash && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return image
	}
	mirror := os.Getenv("GOSEI_TEST_DOCKERHUB_MIRROR")
	switch mirror {
	case "":
		mirror = "mirror.gcr.io"
	case "docker.io":
		return image
	}
	if !hasSlash {
		image = "library/" + image
	}
	return mirror + "/" + image
}

// dockerHubPrefix is the IMAGE_PREFIX of the Dockerfile that pulls the
// images of Docker Hub from where dockerHub does.
func dockerHubPrefix() string {
	return strings.TrimSuffix(dockerHub("x"), "x")
}

func hostModCache(t *testing.T) string {
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(strings.TrimSpace(string(out)), "cache", "download")
}

type container struct {
	name  string
	ip    string         // on the default bridge
	ports map[int]string // container port → host address
	t     *testing.T
}

func (c container) url(path string) string { return "http://" + c.ports[8080] + path }

// startContainer runs an image on the default bridge (docker compose cannot
// make networks everywhere), named gosei-deploy-<role>-…, removed at the
// end of the test.
func startContainer(t *testing.T, role, image string, opts []string, args ...string) container {
	t.Helper()
	name := "gosei-deploy-" + role + "-" + randomSuffix()
	runArgs := append(append([]string{"run", "--detach", "--name", name}, opts...), image)
	runArgs = append(runArgs, args...)
	if out, err := exec.Command("docker", runArgs...).CombinedOutput(); err != nil {
		t.Fatalf("docker run %s: %v\n%s", image, err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "--force", "--volumes", name).Run() })
	ip, err := exec.Command("docker", "inspect", "--format", "{{.NetworkSettings.Networks.bridge.IPAddress}}", name).Output()
	if err != nil || strings.TrimSpace(string(ip)) == "" {
		t.Fatalf("the address of %s: %v %s", name, err, ip)
	}
	return container{name: name, ip: strings.TrimSpace(string(ip)), ports: map[int]string{}, t: t}
}

// runImage runs the image as an orchestrator would: a read-only root
// filesystem, the settings in the environment, the ports published on the
// loopback; and waits until it is ready.
func runImage(t *testing.T, image string, env []string, ports ...int) container {
	t.Helper()
	opts := append([]string{"--read-only"}, env...)
	for _, p := range ports {
		opts = append(opts, "--publish", fmt.Sprintf("127.0.0.1::%d", p))
	}
	start := time.Now()
	c := startContainer(t, "run", image, opts)
	for _, p := range ports {
		out, err := exec.Command("docker", "port", c.name, fmt.Sprint(p)).Output()
		if err != nil {
			t.Fatalf("docker port: %v", err)
		}
		c.ports[p] = strings.TrimSpace(strings.Split(string(out), "\n")[0])
	}
	err := waitForErr(90*time.Second, func() error {
		res, err := http.Get(c.url("/readyz"))
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("/readyz: %d %s", res.StatusCode, body)
		}
		return nil
	})
	if err != nil {
		logs, _ := exec.Command("docker", "logs", c.name).CombinedOutput()
		t.Fatalf("the container did not get ready: %v\n%s", err, tail(logs, 60))
	}
	t.Logf("%s ready in %s", image, time.Since(start).Round(100*time.Millisecond))
	return c
}

// checkContainer checks what every image promises: it runs as nonroot on a
// root filesystem it could not write to, and its health check works
// without a shell.
func checkContainer(t *testing.T, c container, app string) {
	t.Helper()
	inspect := func(format string) string {
		out, err := exec.Command("docker", "inspect", "--format", format, c.name).Output()
		if err != nil {
			t.Fatalf("docker inspect: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if user := inspect("{{.Config.User}}"); user != runtimeUser+":"+runtimeUser {
		t.Errorf("the image runs as %q, want %s:%s", user, runtimeUser, runtimeUser)
	}
	if ro := inspect("{{.HostConfig.ReadonlyRootfs}}"); ro != "true" {
		t.Errorf("the root filesystem is not read-only: %s", ro)
	}
	// The process itself, as the kernel sees it.
	if out, err := exec.Command("docker", "top", c.name, "-o", "pid,user,args").CombinedOutput(); err != nil || !strings.Contains(string(out), runtimeUser) {
		t.Errorf("the process does not run as %s: %v\n%s", runtimeUser, err, out)
	}
	out, err := exec.Command("docker", "exec", c.name, "/app/"+app, "health").CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"status":"up"`) {
		t.Errorf("the health command in the container: %v\n%s", err, out)
	}
	if logs, _ := exec.Command("docker", "logs", c.name).CombinedOutput(); bytes.Contains(logs, []byte("read-only file system")) {
		t.Errorf("the application tried to write:\n%s", logs)
	}
}

// stopWithARequestInFlight sends docker stop while a request is being
// sent: its body arrives after the signal. The request must be answered,
// the container must exit with 0 well within the shutdown timeout, and —
// with a drain delay — readiness must go down first.
func stopWithARequestInFlight(t *testing.T, c container, drains bool) {
	t.Helper()
	conn, err := net.Dial("tcp", c.ports[8080])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	body := `{"name":"in flight"}`
	fmt.Fprintf(conn, "POST /v1/hello HTTP/1.1\r\nHost: test\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body[:5])

	stopped := make(chan error, 1)
	asked := time.Now()
	go func() { stopped <- exec.Command("docker", "stop", "--time", "30", c.name).Run() }()

	if drains {
		// From a new connection: readiness says the instance is leaving.
		err := waitForErr(5*time.Second, func() error {
			res, err := http.Get(c.url("/readyz"))
			if err != nil {
				return err
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(b, []byte("shutting down")) {
				return fmt.Errorf("/readyz: %d %s", res.StatusCode, b)
			}
			return nil
		})
		if err != nil {
			t.Errorf("readiness did not go down on SIGTERM: %v", err)
		}
	} else {
		time.Sleep(time.Second) // the signal has arrived
	}
	if _, err := io.WriteString(conn, body[5:]); err != nil {
		t.Errorf("the rest of the request in flight: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "HTTP/1.1 ") {
		t.Errorf("the request in flight was not answered: %q %v", status, err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("docker stop: %v", err)
	}
	took := time.Since(asked)
	code, _ := exec.Command("docker", "inspect", "--format", "{{.State.ExitCode}}", c.name).Output()
	logs, _ := exec.Command("docker", "logs", c.name).CombinedOutput()
	if strings.TrimSpace(string(code)) != "0" {
		t.Errorf("the container exited with %s:\n%s", code, tail(logs, 40))
	}
	if took > 12*time.Second {
		t.Errorf("stopping took %s; the shutdown timeout is 15s, a clean stop takes a fraction", took)
	}
	if !bytes.Contains(logs, []byte(`"msg":"app.stopped"`)) || bytes.Contains(logs, []byte(`"level":"ERROR"`)) {
		t.Errorf("the log of the stop:\n%s", tail(logs, 40))
	}
	t.Logf("answered %q during the stop; stopped in %s with exit code %s", strings.TrimSpace(status), took.Round(100*time.Millisecond), bytes.TrimSpace(code))
}

func httpGet(t *testing.T, url, accept string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Accept", accept)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Errorf("GET %s: %d %s", url, res.StatusCode, body)
	}
	return string(body)
}

func waitFor(t *testing.T, what string, limit time.Duration, check func() error) {
	t.Helper()
	if err := waitForErr(limit, check); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func waitForErr(limit time.Duration, check func() error) error {
	deadline := time.Now().Add(limit)
	for {
		err := check()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func randomSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func tail(out []byte, lines int) string {
	all := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

// --- this tree as a module proxy ---------------------------------------------

type frameworkModule struct {
	path string // the module path
	dir  string // its directory in the checkout
	src  []byte // go.mod as in the checkout
	mod  []byte // go.mod, pointing at the other modules at the version served
	zip  []byte
}

type frameworkProxy struct {
	version string // frameworkVersion of the tree
	modules []*frameworkModule
	local   string // the address for the go command of the test
	docker  string // the address for a build in Docker
}

// serveFramework serves the framework modules of the checkout at repo as a
// module proxy (the GOPROXY protocol), at frameworkVersion. Everything
// else is not found, and the go command goes on to the next proxy.
func serveFramework(t *testing.T, repo string) *frameworkProxy {
	t.Helper()
	p := &frameworkProxy{}
	// The version is the hash of every file of every module, by its path:
	// the same tree, the same version.
	sum := sha256.New()
	for _, dir := range []string{"", "web", "rpc", "data", "data/gormdb", "cache/redis", "events/nats", "auth/session"} {
		path := corePath
		if dir != "" {
			path += "/" + dir
		}
		m := &frameworkModule{path: path, dir: filepath.Join(repo, filepath.FromSlash(dir))}
		files, err := moduleFiles(m.dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, rel := range files {
			content, err := os.ReadFile(filepath.Join(m.dir, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatal(err)
			}
			if rel == "go.mod" {
				m.src = content
			}
			fmt.Fprintf(sum, "%s\x00%s\x00%d\x00", path, rel, len(content))
			sum.Write(content)
		}
		p.modules = append(p.modules, m)
	}
	p.version = frameworkVersion(sum.Sum(nil))
	for _, m := range p.modules {
		m.mod = releasedGoMod(m.src, p.version)
		var err error
		if m.zip, err = moduleZip(m, p.version); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("the tree is served at %s", p.version)

	mux := http.NewServeMux()
	var mu sync.Mutex
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for _, m := range p.modules {
			rest, ok := strings.CutPrefix(r.URL.Path, "/"+m.path+"/@v/")
			if !ok {
				continue
			}
			switch rest {
			case "list":
				fmt.Fprintln(w, p.version)
			case p.version + ".info":
				_ = json.NewEncoder(w).Encode(map[string]string{"Version": p.version, "Time": "2099-01-01T00:00:00Z"})
			case p.version + ".mod":
				_, _ = w.Write(m.mod)
			case p.version + ".zip":
				_, _ = w.Write(m.zip)
			default:
				http.NotFound(w, r)
			}
			return
		}
		http.NotFound(w, r)
	})
	// On every address: a build in Docker reaches it through the gateway of
	// its network (host.docker.internal).
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	port := l.Addr().(*net.TCPAddr).Port
	p.local = fmt.Sprintf("http://127.0.0.1:%d", port)
	p.docker = fmt.Sprintf("http://host.docker.internal:%d", port)
	return p
}

// releasedGoMod is go.mod of a framework module as a release has it: the
// other framework modules required at the version of the release, no
// replace into the repository.
func releasedGoMod(gomod []byte, release string) []byte {
	var out []string
	inReplace := false
	version := regexp.MustCompile(`^(\s*(?:require\s+)?` + regexp.QuoteMeta(corePath) + `(?:/[\w./-]+)?\s+)v\S+(.*)$`)
	for _, line := range strings.Split(string(gomod), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "replace (":
			inReplace = true
			continue
		case inReplace:
			if trimmed == ")" {
				inReplace = false
			}
			continue
		case strings.HasPrefix(trimmed, "replace "):
			continue
		}
		out = append(out, version.ReplaceAllString(line, "${1}"+release+"${2}"))
	}
	return []byte(strings.Join(out, "\n"))
}

// moduleFiles lists the files of the module in dir that its zip holds,
// by their slash-separated path, sorted: not the directories of other
// modules, hidden directories, node_modules or symlinks.
func moduleFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || exists(filepath.Join(p, "go.mod")) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			files = append(files, rel)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// moduleZip makes the zip of a module as the module proxy serves it: its
// files under module@version/, go.mod pointing at the version.
func moduleZip(m *frameworkModule, version string) ([]byte, error) {
	files, err := moduleFiles(m.dir)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	prefix := m.path + "@" + version + "/"
	for _, rel := range files {
		w, err := zw.Create(prefix + rel)
		if err != nil {
			return nil, err
		}
		content := m.mod
		if rel != "go.mod" {
			if content, err = os.ReadFile(filepath.Join(m.dir, filepath.FromSlash(rel))); err != nil {
				return nil, err
			}
		}
		if _, err := w.Write(content); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
