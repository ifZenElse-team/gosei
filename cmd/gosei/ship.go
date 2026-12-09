package main

import (
	"bufio"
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

// Shipping a project: the image (Dockerfile and .dockerignore, which every
// project gets), the pipeline of its CI (--ci github|gitlab) and its
// manifests for Kubernetes (--deploy k8s). They are generated files like
// README.md and AGENTS.md: each ends with a marker (stamp.go), in a
// comment, and "gosei add" and "gosei docs" regenerate it while it is
// unchanged — a frontend added later gets its stage in the Dockerfile, a
// new gosei moves the base images. The shape of the project is never
// stored: projectState reads which of them it has from the files.

// CI choices of a project.
const (
	ciNone   = "none"
	ciGitHub = "github"
	ciGitLab = "gitlab"
)

// Deployment choices of a project.
const (
	deployNone = "none"
	deployK8s  = "k8s"
)

// The images the generated files name. They are pinned and move with the
// CLI: to update them, take the current tags (Docker Hub for golang, node,
// postgres, redis and nats; gcr.io/distroless for the runtime), change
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
	// nodeVersion is the same Node.js for the CI.
	nodeVersion = "26"
	// runtimeImage runs the binary: no shell, no package manager, the CA
	// certificates, and the user nonroot (65532).
	runtimeImage = "gcr.io/distroless/static-debian13:nonroot"
	// runtimeUser is the user of runtimeImage, by number: Kubernetes
	// verifies runAsNonRoot only on a numeric user.
	runtimeUser = "65532"

	// The services of the CI, and Docker in Docker for the image on GitLab.
	postgresImage   = "postgres:18"
	redisImage      = "redis:8-alpine"
	natsImage       = "nats:2-alpine"
	dockerImage     = "docker:29"
	dockerDindImage = "docker:29-dind"
)

// defaultGoVersion is the Go version of a project whose go.mod does not
// say one: the one "gosei new" writes.
const defaultGoVersion = "1.27"

// The ports of the image: the defaults of web.Config and rpc.Config, which
// apply in a container that sets none.
const (
	imageHTTPPort = 8080
	imageGRPCPort = 9090
)

// shipDirs are the templates of the generated files of shipping, each a
// directory rendered at the root of the project.
var shipDirs = []string{"templates/ship/docker", "templates/ship/github", "templates/ship/gitlab", "templates/ship/k8s"}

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

// Where the generated files of shipping are, and how a project tells it
// has them.
const (
	dockerfile     = "Dockerfile"
	githubWorkflow = ".github/workflows/ci.yml"
	gitlabPipeline = ".gitlab-ci.yml"
	k8sDir         = "deploy/k8s"
)

// projectCI tells which CI the project at dir has, by its file.
func projectCI(dir string) string {
	switch {
	case exists(filepath.Join(dir, filepath.FromSlash(githubWorkflow))):
		return ciGitHub
	case exists(filepath.Join(dir, gitlabPipeline)):
		return ciGitLab
	}
	return ciNone
}

// projectDeploy tells whether the project at dir has manifests for
// Kubernetes.
func projectDeploy(dir string) string {
	if exists(filepath.Join(dir, filepath.FromSlash(k8sDir), "kustomization.yaml")) {
		return deployK8s
	}
	return deployNone
}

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
	for _, v := range readEnvExample(d.ProjectDir) {
		if v.Name == "APP__NAME" && v.Set && v.Value != "" {
			return v.Value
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

// NodeVersion is the Node.js of the CI.
func (d templateData) NodeVersion() string { return nodeVersion }

// RuntimeImage is the image the binary runs in.
func (d templateData) RuntimeImage() string { return runtimeImage }

// RuntimeUser is the numeric user the binary runs as.
func (d templateData) RuntimeUser() string { return runtimeUser }

// HTTPPort and GRPCPortInImage are the ports the server listens on in the
// image, where no .env sets them.
func (d templateData) HTTPPort() int        { return imageHTTPPort }
func (d templateData) GRPCPortInImage() int { return imageGRPCPort }

// PostgresImage, RedisImage and NATSImage are the services of the CI.
func (d templateData) PostgresImage() string { return postgresImage }
func (d templateData) RedisImage() string    { return redisImage }
func (d templateData) NATSImage() string     { return natsImage }

// DockerImage and DockerDindImage build the image on GitLab.
func (d templateData) DockerImage() string     { return dockerImage }
func (d templateData) DockerDindImage() string { return dockerDindImage }

// BufVersion is the buf the CI installs for "gosei gen proto --check".
func (d templateData) BufVersion() string { return bufVersion }

// GitHub and GitLab tell the templates which CI the project has.
func (d templateData) GitHub() bool { return d.CI == ciGitHub }
func (d templateData) GitLab() bool { return d.CI == ciGitLab }

// K8s tells the templates that the project has manifests for Kubernetes.
func (d templateData) K8s() bool { return d.Deploy == deployK8s }

// Replicas is the number of instances the manifests run: two where the
// state is in PostgreSQL, one where the modules keep their data in memory
// — two instances would each have their own.
func (d templateData) Replicas() int {
	if d.DB == dbNone {
		return 1
	}
	return 2
}

// GracePeriod is the terminationGracePeriodSeconds of the manifests: the
// shutdown timeout of the application (APP__SHUTDOWN_TIMEOUT, 15s by
// default; the drain delay is taken from it) and five seconds for the
// process to exit.
func (d templateData) GracePeriod() int { return 20 }

// DrainDelay is the WEB__DRAIN_DELAY of the manifests.
func (d templateData) DrainDelay() string { return "5s" }

// envVar is a variable of .env.example as `gosei env --write` writes it:
// the comment above it, its value, and whether it is set.
type envVar struct {
	Name     string
	Doc      string // the comment above it, without "required" and "secret"
	Value    string // the value, or the default of a variable commented out
	Set      bool   // a value is set, not commented out
	Required bool
	Secret   bool
}

// readEnvExample reads the variables of .env.example in dir; nil when there
// is none.
func readEnvExample(dir string) []envVar {
	data, err := os.ReadFile(filepath.Join(dir, ".env.example"))
	if err != nil {
		return nil
	}
	var vars []envVar
	var comment string
	line := regexp.MustCompile(`^(#\s*)?([A-Z][A-Z0-9_]*__[A-Z0-9_]+)=(.*)$`)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		text := strings.TrimSpace(sc.Text())
		m := line.FindStringSubmatch(text)
		if m == nil {
			comment = ""
			if strings.HasPrefix(text, "#") {
				comment = strings.TrimSpace(strings.TrimPrefix(text, "#"))
			}
			continue
		}
		v := envVar{Name: m[2], Value: unquoteDotenv(m[3]), Set: m[1] == ""}
		var notes []string
		for _, part := range strings.Split(comment, "; ") {
			switch {
			case part == "required":
				v.Required = true
			case strings.HasPrefix(part, "secret"):
				v.Secret = true
			case part != "":
				notes = append(notes, part)
			}
		}
		v.Doc = strings.Join(notes, "; ")
		vars = append(vars, v)
		comment = ""
	}
	return vars
}

func unquoteDotenv(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// productionValues are the values gosei knows for a deployment, for the
// variables of its own sections. The names are those "gosei new" writes;
// a project that renamed a section gets them commented out, with the rest.
var productionValues = map[string]string{
	"APP__ENV":              "production",
	"APP__SHUTDOWN_TIMEOUT": "15s",
	"APP__LOG_LEVEL":        "info",
	"APP__LOG_FORMAT":       "json",
	"WEB__HOST":             "0.0.0.0",
	"WEB__PORT":             fmt.Sprint(imageHTTPPort),
	"WEB__DOCS":             "false",
	"WEB__DRAIN_DELAY":      "5s",
	"WEB__TRUST_PROXY":      "false",
	"GRPC__HOST":            "0.0.0.0",
	"GRPC__PORT":            fmt.Sprint(imageGRPCPort),
	"GRPC__REFLECTION":      "false",
	"AUTH__LOCAL_HTTP":      "false",
	"VIEW__LIVE_RELOAD":     "false",
	"DATABASE__SSLMODE":     "require",
	"DATABASE__MIGRATE":     "true",
}

// neededToServe are the variables of gosei's sections that a deployment
// must set and gosei cannot know: the application refuses to start
// without them. They are keys of the ConfigMap, empty, with what to set.
var neededToServe = map[string]string{
	"GATEWAY__TRUSTED_NETWORKS": "set: the networks the gateway connects from, or GATEWAY__SECRET in the Secret; the service refuses to start without one",
	"BROKER__NATS__URLS":        "set: the servers of NATS",
}

// developmentOnly are the variables of gosei's sections whose value in
// .env.example is that of the development database "gosei new" set up:
// where the database of a deployment is, and who connects to it, is the
// deployment's.
var developmentOnly = map[string]bool{
	"DATABASE__HOST": true,
	"DATABASE__PORT": true,
	"DATABASE__USER": true,
	"DATABASE__NAME": true,
}

// loopback finds an address of the machine itself in a value: a service
// on the developer's machine, which a cluster does not have.
var loopback = regexp.MustCompile(`(?i)(^|[^a-z0-9.-])(localhost|127\.\d+\.\d+\.\d+|\[?::1\]?)($|[^a-z0-9.-])`)

// forDevelopment reports whether the value .env.example sets for v is one
// of development only: of the development database, or naming the
// machine itself.
func forDevelopment(v envVar) bool {
	return developmentOnly[v.Name] || loopback.MatchString(v.Value)
}

// configEntry is a line of the ConfigMap or of the Secret: a key with its
// description, set or commented out.
type configEntry struct {
	Name   string
	Doc    string
	Value  string
	Active bool // a key of the map; otherwise a comment to fill in
	Note   string
}

// The notes of the lines of the ConfigMap taken from .env.example.
const (
	noteFromExample    = "as in .env.example"
	noteForDevelopment = "the value of .env.example, for development: set this deployment's"
)

// ConfigMap is the settings of the ConfigMap of the manifests: every
// variable of .env.example that is not a secret (those go to the Secret).
// .env.example holds the values of local development, written by "gosei
// env --write" from the Config struct, so a line of the ConfigMap is, in
// this order:
//
//   - set to the value gosei knows for a deployment (productionValues),
//     and APP__NAME to the name of the application;
//   - set and empty, with what to set, where the application refuses to
//     start without it and only the deployment knows the value
//     (neededToServe), or where it is required and .env.example gives no
//     value fit for a deployment;
//   - commented out with the value of .env.example shown, where that value
//     is for development only: the development database's (developmentOnly)
//     or one naming the machine itself (localhost, 127.0.0.1, ::1);
//   - set to the value of .env.example, where it sets any other: a choice
//     of the application — the names of a gateway's headers, its role map,
//     a timeout — which holds in production as in development;
//   - commented out with its default, where .env.example leaves the
//     variable commented out, or sets it empty.
//
// The default of a variable .env.example sets is not in the file; the
// ConfigMap is made from the file alone, so that it is the same wherever
// it is rendered, without building the project.
func (d templateData) ConfigMap() []configEntry {
	var entries []configEntry
	for _, v := range readEnvExample(d.ProjectDir) {
		if v.Secret {
			continue
		}
		e := configEntry{Name: v.Name, Doc: v.Doc}
		valued := v.Set && v.Value != ""
		switch value, known := productionValues[v.Name]; {
		case v.Name == "APP__NAME":
			e.Value, e.Active = v.Value, true
		case known:
			e.Value, e.Active = value, true
		case neededToServe[v.Name] != "":
			e.Active, e.Note = true, neededToServe[v.Name]
		case v.Required && (!valued || forDevelopment(v)):
			e.Active, e.Note = true, "required: set it"
			if valued {
				e.Note += "; .env.example has " + d.YAMLString(v.Value) + ", for development"
			}
		case valued && forDevelopment(v):
			e.Value, e.Note = v.Value, noteForDevelopment
		case valued:
			e.Value, e.Active, e.Note = v.Value, true, noteFromExample
			if v.Required {
				e.Note = "required; " + noteFromExample
			}
		case !v.Set:
			e.Value = v.Value // the default
		}
		entries = append(entries, e)
	}
	return entries
}

// SecretKeys is the keys of the Secret of the manifests: the variables of
// .env.example marked secret, without values.
func (d templateData) SecretKeys() []configEntry {
	var entries []configEntry
	for _, v := range readEnvExample(d.ProjectDir) {
		if v.Secret {
			entries = append(entries, configEntry{Name: v.Name, Doc: v.Doc, Active: true})
		}
	}
	return entries
}

// YAMLString quotes a value for YAML: every value of a ConfigMap is a
// string.
func (d templateData) YAMLString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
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
// by data has: the image always where data.Docker, the pipeline of its CI
// and its manifests.
func renderShip(target string, data templateData) error {
	if data.Docker {
		if err := render("templates/ship/docker", target, data); err != nil {
			return err
		}
	}
	switch data.CI {
	case ciGitHub:
		if err := render("templates/ship/github", target, data); err != nil {
			return err
		}
	case ciGitLab:
		if err := render("templates/ship/gitlab", target, data); err != nil {
			return err
		}
	}
	if data.Deploy == deployK8s {
		return render("templates/ship/k8s", target, data)
	}
	return nil
}

// shipSummary names what a new project gets besides the Dockerfile, for the
// summary: ", GitHub Actions, Kubernetes manifests in deploy/k8s".
func shipSummary(o newOptions) string {
	s := ""
	if o.CI != ciNone {
		s += ", " + ciLabel(o.CI) + " in " + ciFile(o.CI)
	}
	if o.Deploy == deployK8s {
		s += ", Kubernetes manifests in " + k8sDir
	}
	return s
}

func ciLabel(ci string) string {
	switch ci {
	case ciGitHub:
		return "GitHub Actions"
	case ciGitLab:
		return "GitLab CI"
	}
	return "None"
}

func ciFile(ci string) string {
	if ci == ciGitLab {
		return gitlabPipeline
	}
	return githubWorkflow
}

func deployLabel(deploy string) string {
	if deploy == deployK8s {
		return "Kubernetes manifests"
	}
	return "None"
}

func validateCI(ci string) error {
	switch ci {
	case ciNone, ciGitHub, ciGitLab:
		return nil
	}
	return fmt.Errorf("unknown CI choice %q: want none, github or gitlab", ci)
}

func validateDeploy(deploy string) error {
	switch deploy {
	case deployNone, deployK8s:
		return nil
	}
	return fmt.Errorf("unknown deployment choice %q: want none or k8s", deploy)
}

// addShipTo is "gosei add docker", "gosei add ci github|gitlab" and
// "gosei add deploy k8s": it writes the generated files of shipping the
// project lacks. The pipeline of a CI and the manifests come without the
// Dockerfile when the project has none; it is added by its own command,
// and refreshes them then.
func addShipTo(e env, u *ui, state projectState, o addOptions) error {
	before := state.data()
	after := before
	var dir, wrote string
	switch o.Kind {
	case addDocker:
		if o.Variant != "" {
			return fmt.Errorf("gosei add docker takes no variant, got %q", o.Variant)
		}
		if state.docker {
			return errors.New("the project has a Dockerfile already; gosei docs keeps it current while it is unchanged")
		}
		after.Docker, dir, wrote = true, "templates/ship/docker", "Wrote the Dockerfile and .dockerignore"
		u.answered("Image", "Dockerfile")
	case addCI:
		if err := chooseVariant(e, &o.Variant, "CI",
			"A pipeline that runs what a change must pass, then builds the image.",
			[]string{ciGitHub, ciGitLab}, ciLabel, "gosei add ci github|gitlab"); err != nil {
			return err
		}
		if state.ci != ciNone {
			return fmt.Errorf("the project has a pipeline already (%s, %s)", ciLabel(state.ci), ciFile(state.ci))
		}
		after.CI, dir, wrote = o.Variant, "templates/ship/"+o.Variant, "Wrote "+ciFile(o.Variant)
		u.answered("CI", ciLabel(o.Variant))
	case addDeploy:
		if err := chooseVariant(e, &o.Variant, "Deployment",
			"Plain manifests for Kubernetes in deploy/k8s, for kubectl apply -k.",
			[]string{deployK8s}, deployLabel, "gosei add deploy k8s"); err != nil {
			return err
		}
		if state.deploy != deployNone {
			return fmt.Errorf("the project has manifests already (%s)", k8sDir)
		}
		after.Deploy, dir, wrote = o.Variant, "templates/ship/k8s", "Wrote the manifests in "+k8sDir
		u.answered("Deployment", deployLabel(o.Variant))
	}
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
	u.done(wrote)
	// The other files of shipping follow: the pipeline builds the image
	// once there is a Dockerfile.
	refreshDocs(e.dir, u, before, after)
	remember(e, e.dir)

	var facts [][2]string
	for _, p := range imageProblems(e.dir) {
		facts = append(facts, [2]string{"Before building", p})
	}
	switch o.Kind {
	case addDocker:
		u.outro("the Dockerfile is added", []string{"gosei build --image  # docker build --tag " + state.app + ":latest ."}, append(facts,
			[2]string{"Runs as", "user " + runtimeUser + ", read-only root filesystem, port " + fmt.Sprint(imageHTTPPort)},
			[2]string{"Guide", "deployment.md of the gosei guide"}))
	case addCI:
		facts = append(facts, [2]string{"Push", "off until the variable PUSH_IMAGE is \"true\" in the " + ciLabel(o.Variant) + " settings"})
		if !state.docker {
			facts = append(facts, [2]string{"Image", "no Dockerfile: gosei add docker, and the pipeline builds the image too"})
		}
		u.outro("the pipeline is added", []string{"git add " + ciFile(o.Variant) + " && git commit"}, facts)
	case addDeploy:
		u.outro("the manifests are added", []string{"kubectl apply -k " + k8sDir + "  # after setting the image in kustomization.yaml and creating the Secret"}, append(facts,
			[2]string{"Settings", k8sDir + "/configmap.yaml, from .env.example"},
			[2]string{"Secrets", k8sDir + "/secret.example.yaml lists the keys"}))
	}
	return nil
}
