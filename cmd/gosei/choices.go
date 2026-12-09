package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/pflag"
)

// The choices of "gosei new" are data: one choice per question of the
// wizard, in the order it asks them. The same definitions register the
// flags and their help, drive the styled wizard and the plain prompts,
// decide which choices apply to a project, and are listed by
// "gosei new --choices" — so a question added here appears everywhere, and
// TestChoicesListEveryStepAndFlag checks that nothing is asked or accepted
// outside of them.

// Kinds of project. The kind is a preset over the same architecture: it
// decides which later questions are asked and what they suggest; every flag
// stays valid with either kind.
const (
	kindApp     = "app"
	kindService = "service"
)

// Brokers that carry events between services.
const (
	brokerNone = "none"
	brokerNATS = "nats"
)

// answerType is how a choice is answered.
type answerType string

const (
	answerSelect  answerType = "select"  // one of the values
	answerText    answerType = "text"    // free text, validated
	answerNumber  answerType = "number"  // a port
	answerConfirm answerType = "confirm" // yes or no
)

// choiceValue is one allowed value of a choice.
type choiceValue struct {
	Value   string // what the flag takes
	Label   string // the option in the wizard
	Meaning string // one line, for the listing
	// WhenText says when the value is offered, for the listing; when is the
	// same as a test. Both are empty for a value that is always offered.
	WhenText string
	when     func(o *newOptions) bool
}

// choice is one question of the wizard and its flag.
type choice struct {
	Name  string // stable identifier, the key in the JSON listing
	Flag  string // the flag without dashes; "" for the positional directory
	Title string // the question
	// Label is the line the answer collapses into: "Database".
	Label string
	Help  string // one line: what the choice decides
	// Description is shown under the question in the wizard.
	Description func(o *newOptions) string
	Type        answerType
	// Stack choices shape the project; the others are settings of it.
	// Without a terminal a stack choice left to its default is reported,
	// and --explicit refuses it.
	Stack  bool
	Values []choiceValue

	// Kinds are the kinds of project whose wizard asks the choice.
	Kinds []string
	// When is the condition on earlier answers under which it is asked,
	// in words for the listing ("" means always) and as a test.
	When string
	when func(o *newOptions) bool

	// DefaultText is the default for the listing when it is not a value
	// (the module path defaults to the directory name).
	DefaultText string
	// def is the default under the answers given so far; byKind tells that
	// it depends on the kind of project.
	def    func(o *newOptions) string
	byKind bool

	get     func(o *newOptions) string
	set     func(o *newOptions, v string) error
	display func(o *newOptions) string // the answer as its line shows it
	// validate checks a typed answer; nil means any.
	validate func(e env, v string) error
}

// asked reports whether the wizard asks the choice for the project o
// describes: its kind asks it and the earlier answers make it apply.
func (c *choice) asked(o *newOptions) bool {
	return slices.Contains(c.Kinds, o.kind()) && (c.when == nil || c.when(o))
}

// unset reports whether a select has no value yet — the kind and the
// authentication, until they are chosen — so that its default, which may
// depend on the kind, applies. An empty text is an answer: no first module.
func (c *choice) unset(o *newOptions) bool {
	return c.Type == answerSelect && c.get(o) == ""
}

// offered returns the values of a select the answers so far allow.
func (c *choice) offered(o *newOptions) []choiceValue {
	var vs []choiceValue
	for _, v := range c.Values {
		if v.when == nil || v.when(o) {
			vs = append(vs, v)
		}
	}
	return vs
}

func (c *choice) valueNames() []string {
	names := make([]string, len(c.Values))
	for i, v := range c.Values {
		names[i] = v.Value
	}
	return names
}

func bothKinds() []string { return []string{kindApp, kindService} }

func boolString(b bool) string { return strconv.FormatBool(b) }

func parseBool(name, v string) (bool, error) {
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("--%s takes true or false, got %q", name, v)
	}
	return b, nil
}

func parsePort(name, v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("--%s takes a port number, got %q", name, v)
	}
	return n, nil
}

// newChoices returns the choices of "gosei new", in the order of the wizard.
func newChoices() []*choice {
	hasDB := func(o *newOptions) bool { return o.DB != dbNone }
	return []*choice{
		{
			Name: "kind", Flag: "kind", Title: "Kind of project", Label: "Kind", Stack: true,
			Help: "what is being built: the same architecture either way; the kind decides which questions follow and what they suggest",
			Description: func(*newOptions) string {
				return "The same structure, modules and rules either way: the kind only decides\nwhich questions follow and what they suggest."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: kindApp, Label: "Application — an API with a frontend or pages for its users", Meaning: "a full application: an API with a frontend or server-rendered pages; asks for the frontend"},
				{Value: kindService, Label: "Microservice — an API for other services, behind a gateway", Meaning: "a service among other services: an API (and gRPC) for them, users signed in by a gateway in front; asks for a broker of events"},
			},
			Kinds: bothKinds(),
			def:   func(*newOptions) string { return kindApp },
			get:   func(o *newOptions) string { return o.Kind },
			set:   func(o *newOptions, v string) error { o.Kind = v; return nil },
			display: func(o *newOptions) string {
				return kindLabel(o.Kind)
			},
		},
		{
			Name: "dir", Title: "Project directory", Label: "Directory",
			Help: "where to create the project (the argument of gosei new); it must not exist yet, or be empty",
			Description: func(*newOptions) string {
				return "Where to create the project. It must not exist yet, or be empty."
			},
			Type: answerText, Kinds: bothKinds(), DefaultText: "none: required",
			def:      func(*newOptions) string { return "" },
			get:      func(o *newOptions) string { return o.Dir },
			set:      func(o *newOptions, v string) error { o.Dir = strings.TrimSpace(v); return nil },
			display:  func(o *newOptions) string { return o.Dir },
			validate: validateDir,
		},
		{
			Name: "module", Flag: "module", Title: "Go module path", Label: "Module path",
			Help: "the import path of the project, e.g. github.com/acme/shop",
			Description: func(*newOptions) string {
				return "The import path of the project, e.g. github.com/acme/shop."
			},
			Type: answerText, Kinds: bothKinds(), DefaultText: "the name of the directory",
			def:     func(*newOptions) string { return "" },
			get:     func(o *newOptions) string { return o.Module },
			set:     func(o *newOptions, v string) error { o.Module = strings.TrimSpace(v); return nil },
			display: func(o *newOptions) string { return o.Module },
			validate: func(_ env, p string) error {
				if strings.TrimSpace(p) == "" {
					return errors.New("enter a module path")
				}
				return validateModulePath(p)
			},
		},
		{
			Name: "db", Flag: "db", Title: "Database", Label: "Database", Stack: true,
			Help: "how the modules store their data",
			Description: func(*newOptions) string {
				return "How the modules store their data. PostgreSQL comes with migrations,\ntransactions and a compose.yaml for local development."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: dbNone, Label: databaseLabel(dbNone), Meaning: "no database: the modules keep their data in memory"},
				{Value: dbPgx, Label: databaseLabel(dbPgx), Meaning: "PostgreSQL through pgx: plain SQL, ready for sqlc"},
				{Value: dbGorm, Label: databaseLabel(dbGorm), Meaning: "PostgreSQL through GORM"},
			},
			Kinds:   bothKinds(),
			def:     func(*newOptions) string { return dbNone },
			get:     func(o *newOptions) string { return o.DB },
			set:     func(o *newOptions, v string) error { o.DB = v; return nil },
			display: func(o *newOptions) string { return databaseShort(o.DB) },
		},
		{
			Name: "db-port", Flag: "db-port", Title: "PostgreSQL port", Label: "Database port",
			Help: "the local port of the development database (DATABASE__PORT in .env)",
			Description: func(*newOptions) string {
				return "The local port of the database started by compose.yaml (DATABASE__PORT in .env).\nPick another one if 5432 is taken on this machine."
			},
			Type: answerNumber, Kinds: bothKinds(), When: "only with a database", when: hasDB,
			def: func(*newOptions) string { return "5432" },
			get: func(o *newOptions) string { return strconv.Itoa(o.DBPort) },
			set: func(o *newOptions, v string) (err error) {
				o.DBPort, err = parsePort("db-port", v)
				return err
			},
			display:  func(o *newOptions) string { return strconv.Itoa(o.DBPort) },
			validate: func(_ env, v string) error { return validatePort(v) },
		},
		{
			Name: "auth", Flag: "auth", Title: "Authentication", Label: "Authentication", Stack: true,
			Help: "how users sign in; operations declare web.Public, web.SignedIn or web.Role",
			Description: func(o *newOptions) string {
				d := "Who may call what: operations declare web.Public, web.SignedIn or web.Role.\nGateway headers: for a service behind a gateway that authenticates users."
				if o.DB != dbNone {
					return d + "\nOwn accounts: users of the application itself, kept in PostgreSQL."
				}
				return d + "\nOwn accounts need a database: choose PostgreSQL above to have them."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: authNone, Label: "None — every operation is public", Meaning: "no sign-in: every operation is public"},
				{Value: authGateway, Label: "Gateway headers — a gateway in front signs users in (X-User-ID, X-User-Roles)", Meaning: "a gateway in front signs users in and passes them in X-User-ID and X-User-Roles"},
				{Value: authSession, Label: "Own accounts — e-mail and password, a session cookie", Meaning: "accounts of the application: e-mail and password, a session cookie; kept in PostgreSQL", WhenText: "only with a database", when: hasDB},
			},
			Kinds:  bothKinds(),
			byKind: true,
			def: func(o *newOptions) string {
				if o.kind() == kindService {
					return authGateway
				}
				return authNone
			},
			get:     func(o *newOptions) string { return o.Auth },
			set:     func(o *newOptions, v string) error { o.Auth = v; return nil },
			display: func(o *newOptions) string { return authLabel(o.Auth) },
		},
		{
			Name: "frontend", Flag: "frontend", Title: "Frontend", Label: "Frontend", Stack: true,
			Help: "what people use the application with",
			Description: func(*newOptions) string {
				return "React, Vue, Svelte: a single-page application in frontend/, built with Vite\nand served by the Go binary. Astro: a static site with a page per route, in\nfrontend/, served the same way. Go templates: pages rendered by the\napplication itself, made interactive with htmx; no Node.js at all."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: feNone, Label: "None — the API only", Meaning: "the API only"},
				{Value: feReact, Label: "React", Meaning: "a React single-page application in frontend/, built with Vite, embedded in the binary"},
				{Value: feVue, Label: "Vue", Meaning: "a Vue single-page application in frontend/, built with Vite, embedded in the binary"},
				{Value: feSvelte, Label: "Svelte", Meaning: "a Svelte single-page application in frontend/, built with Vite, embedded in the binary"},
				{Value: feAstro, Label: "Astro", Meaning: "a static site with a page per route in frontend/, built by Astro, embedded in the binary"},
				{Value: feTemplates, Label: "Go templates + htmx", Meaning: "pages rendered by the application with Go templates and htmx; no Node.js"},
			},
			Kinds:   []string{kindApp},
			def:     func(*newOptions) string { return feNone },
			get:     func(o *newOptions) string { return o.Frontend },
			set:     func(o *newOptions, v string) error { o.Frontend = v; return nil },
			display: func(o *newOptions) string { return frontendLabel(o.Frontend) },
		},
		{
			Name: "layout", Flag: "fsd", Title: "Frontend layout", Label: "Layout", Stack: true,
			Help: "lay a single-page frontend out by Feature-Sliced Design (true) or flat, with one App component (false)",
			Description: func(*newOptions) string {
				return "Flat: the start page is one App component, and you organise the rest.\nFeature-Sliced Design: the code is split into layers, each importing only\nfrom the layers below it, checked by the Steiger linter (npm run lint:fsd)."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: "false", Label: "Flat — one App component", Meaning: "flat: the start page is one App component"},
				{Value: "true", Label: "Feature-Sliced Design — layers: app, pages, features, entities, shared", Meaning: "Feature-Sliced Design: layers app, pages, features, entities, shared, checked by Steiger"},
			},
			Kinds: bothKinds(), When: "only with a single-page frontend: react, vue or svelte",
			when: func(o *newOptions) bool { return usesVite(o.Frontend) },
			def:  func(*newOptions) string { return "false" },
			get:  func(o *newOptions) string { return boolString(o.FSD) },
			set: func(o *newOptions, v string) (err error) {
				o.FSD, err = parseBool("fsd", v)
				return err
			},
			display: func(o *newOptions) string { return layoutLabel(o.FSD) },
		},
		{
			Name: "grpc", Flag: "grpc", Title: "gRPC", Label: "gRPC", Stack: true,
			Help: "a gRPC server next to the HTTP API, for calls from other services (needs buf)",
			Description: func(*newOptions) string {
				return "A gRPC server next to the HTTP API, for calls from other services: typed\ncontracts in proto/, code generated with buf, the same errors and IDs as HTTP."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: "false", Label: "No — the HTTP API only", Meaning: "the HTTP API only"},
				{Value: "true", Label: "Yes — gRPC next to the HTTP API", Meaning: "a gRPC server next to the HTTP API, contracts in proto/, the first module serving its operations over it"},
			},
			Kinds: bothKinds(),
			def:   func(*newOptions) string { return "false" },
			get:   func(o *newOptions) string { return boolString(o.GRPC) },
			set: func(o *newOptions, v string) (err error) {
				o.GRPC, err = parseBool("grpc", v)
				return err
			},
			display: func(o *newOptions) string { return yesNo(o.GRPC) },
		},
		{
			Name: "grpc-port", Flag: "grpc-port", Title: "gRPC port", Label: "gRPC port",
			Help: "the local port of the gRPC server (GRPC__PORT in .env)",
			Description: func(*newOptions) string {
				return "The port the gRPC server listens on in local development (GRPC__PORT in .env)."
			},
			Type: answerNumber, Kinds: bothKinds(), When: "only with gRPC",
			when: func(o *newOptions) bool { return o.GRPC },
			def:  func(*newOptions) string { return strconv.Itoa(defaultGRPCPort) },
			get:  func(o *newOptions) string { return strconv.Itoa(o.GRPCPort) },
			set: func(o *newOptions, v string) (err error) {
				o.GRPCPort, err = parsePort("grpc-port", v)
				return err
			},
			display:  func(o *newOptions) string { return strconv.Itoa(o.GRPCPort) },
			validate: func(_ env, v string) error { return validatePort(v) },
		},
		{
			Name: "broker", Flag: "broker", Title: "Broker", Label: "Broker", Stack: true,
			Help: "a message broker for events between services, relayed by the transactional outbox",
			Description: func(*newOptions) string {
				return "Events the service announces to other services, and theirs it reacts to.\nThe outbox stores them in PostgreSQL in the transaction of the change and\nrelays them through the broker."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: brokerNone, Label: "None — events stay inside the service", Meaning: "no broker: events stay inside the application"},
				{Value: brokerNATS, Label: "NATS JetStream — events to and from other services", Meaning: "NATS JetStream, with the transactional outbox; needs a database", WhenText: "only with a database", when: hasDB},
			},
			Kinds: []string{kindService}, When: "only with a database", when: hasDB,
			def:     func(*newOptions) string { return brokerNone },
			get:     func(o *newOptions) string { return o.Broker },
			set:     func(o *newOptions, v string) error { o.Broker = v; return nil },
			display: func(o *newOptions) string { return brokerLabel(o.Broker) },
		},
		{
			Name: "first-module", Flag: "first-module", Title: "First module", Label: "First module",
			Help: "the name of a working example module in internal/<name>; empty for none",
			Description: func(*newOptions) string {
				return "A working example of a module — routes, handlers, a service, tests —\nin internal/<name>. Leave empty to start without one."
			},
			Type: answerText, Kinds: bothKinds(),
			def:     func(*newOptions) string { return "hello" },
			get:     func(o *newOptions) string { return o.FirstModule },
			set:     func(o *newOptions, v string) error { o.FirstModule = strings.TrimSpace(v); return nil },
			display: func(o *newOptions) string { return o.FirstModule },
			validate: func(_ env, name string) error {
				if strings.TrimSpace(name) == "" {
					return nil
				}
				return validateModuleName(strings.TrimSpace(name))
			},
		},
		{
			Name: "port", Flag: "port", Title: "HTTP port", Label: "HTTP port",
			Help: "the port the API listens on in local development (WEB__PORT in .env)",
			Description: func(*newOptions) string {
				return "The port the API listens on in local development (WEB__PORT in .env)."
			},
			Type: answerNumber, Kinds: bothKinds(),
			def: func(*newOptions) string { return "8080" },
			get: func(o *newOptions) string { return strconv.Itoa(o.Port) },
			set: func(o *newOptions, v string) (err error) {
				o.Port, err = parsePort("port", v)
				return err
			},
			display:  func(o *newOptions) string { return strconv.Itoa(o.Port) },
			validate: func(_ env, v string) error { return validatePort(v) },
		},
		{
			Name: "ci", Flag: "ci", Title: "CI", Label: "CI",
			Help: "the pipeline of a CI: the checks AGENTS.md asks of a change, then the image",
			Description: func(*newOptions) string {
				return "A pipeline that runs what a change must pass — formatting, go vet, the tests\nwith PostgreSQL, the generated files up to date, the frontend — and then builds\nthe image. It pushes the image only when you turn that on."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: ciNone, Label: "None", Meaning: "no pipeline; every project has its Dockerfile anyway"},
				{Value: ciGitHub, Label: "GitHub Actions — .github/workflows/ci.yml", Meaning: "GitHub Actions in .github/workflows/ci.yml"},
				{Value: ciGitLab, Label: "GitLab CI — .gitlab-ci.yml", Meaning: "GitLab CI in .gitlab-ci.yml"},
			},
			Kinds:   bothKinds(),
			def:     func(*newOptions) string { return ciNone },
			get:     func(o *newOptions) string { return o.CI },
			set:     func(o *newOptions, v string) error { o.CI = v; return nil },
			display: func(o *newOptions) string { return ciLabel(o.CI) },
		},
		{
			Name: "deploy", Flag: "deploy", Title: "Deployment", Label: "Deployment",
			Help: "manifests of a deployment next to the Dockerfile",
			Description: func(*newOptions) string {
				return "Every project gets a Dockerfile. Kubernetes: plain manifests in deploy/k8s for\nkubectl apply -k — the Deployment with its probes, the Service, the settings in\na ConfigMap, and a template of the Secret."
			},
			Type: answerSelect,
			Values: []choiceValue{
				{Value: deployNone, Label: "None — the Dockerfile only", Meaning: "the Dockerfile only"},
				{Value: deployK8s, Label: "Kubernetes — manifests in deploy/k8s", Meaning: "plain Kubernetes manifests in deploy/k8s (Kustomize): Deployment, Service, ConfigMap, a Secret template"},
			},
			Kinds:   bothKinds(),
			def:     func(*newOptions) string { return deployNone },
			get:     func(o *newOptions) string { return o.Deploy },
			set:     func(o *newOptions, v string) error { o.Deploy = v; return nil },
			display: func(o *newOptions) string { return deployLabel(o.Deploy) },
		},
		{
			Name: "git", Flag: "git", Title: "Initialize a git repository?", Label: "Git",
			Help: "initialize a git repository, with a first commit when git has user.name and user.email",
			Description: func(*newOptions) string {
				return "With a first commit of the generated project, when git knows your user.name and user.email."
			},
			Type: answerConfirm, Kinds: bothKinds(),
			Values: []choiceValue{
				{Value: "true", Meaning: "git init, and a first commit when git knows the user"},
				{Value: "false", Meaning: "no repository"},
			},
			def: func(*newOptions) string { return "true" },
			get: func(o *newOptions) string { return boolString(o.Git) },
			set: func(o *newOptions, v string) (err error) {
				o.Git, err = parseBool("git", v)
				return err
			},
			display: func(o *newOptions) string { return yesNo(o.Git) },
		},
	}
}

// choiceFlag is the flag of a choice: it reads and writes the field of
// newOptions the choice describes and records that it was given.
type choiceFlag struct {
	c *choice
	o *newOptions
}

func (f choiceFlag) String() string { return f.c.get(f.o) }

func (f choiceFlag) Set(v string) error {
	if err := f.c.set(f.o, v); err != nil {
		return err
	}
	f.o.give(f.c.Name)
	return nil
}

// IsBoolFlag tells pflag that a yes-or-no choice may be given without a
// value: --grpc.
func (f choiceFlag) IsBoolFlag() bool { return f.Type() == "bool" }

func (f choiceFlag) Type() string {
	switch {
	case f.c.Type == answerNumber:
		return "int"
	case f.c.Type == answerConfirm, f.c.Flag == "fsd", f.c.Flag == "grpc":
		return "bool"
	}
	return "string"
}

// registerChoiceFlags adds the flag of every choice that has one.
func registerChoiceFlags(f *pflag.FlagSet, o *newOptions, choices []*choice) {
	for _, c := range choices {
		if c.Flag == "" {
			continue
		}
		value := choiceFlag{c, o}
		usage := c.usage()
		switch {
		case c.DefaultText != "":
			usage += " (default: " + c.DefaultText + ")"
		case !c.byKind && c.get(o) == "" && c.def(o) != "":
			usage += " (default: " + c.def(o) + ")"
		}
		flag := f.VarPF(value, c.Flag, "", usage)
		if value.Type() == "bool" {
			flag.NoOptDefVal = "true"
		}
		if c.byKind || c.get(o) == "" {
			// The default is in the usage; "" keeps pflag from printing
			// one that is not the default of every kind.
			flag.DefValue = ""
		}
	}
}

// usage is the help of the flag of a choice.
func (c *choice) usage() string {
	var b strings.Builder
	b.WriteString(c.Help)
	if c.Type == answerSelect && c.Flag != "fsd" && c.Flag != "grpc" {
		b.WriteString(": " + strings.Join(c.valueNames(), ", "))
	}
	if c.byKind {
		b.WriteString(" (default: " + c.defaultsByKind() + ")")
	}
	if c.When != "" {
		b.WriteString("; " + c.When)
	}
	return b.String()
}

// defaultsByKind is the default of a choice per kind, in words:
// "none for an app, gateway for a service".
func (c *choice) defaultsByKind() string {
	var parts []string
	for _, k := range bothKinds() {
		o := newOptions{Kind: k}
		parts = append(parts, c.def(&o)+" for "+kindArticle(k))
	}
	return strings.Join(parts, ", ")
}

func kindArticle(kind string) string {
	if kind == kindApp {
		return "an app"
	}
	return "a service"
}

// The listing of the choices: "gosei new --choices [--json]". The JSON may
// only grow: fields are added, never renamed or removed.

type choicesListing struct {
	Format  int             `json:"format"`
	Command string          `json:"command"`
	Kinds   []string        `json:"kinds"`
	Choices []choiceListing `json:"choices"`
}

type choiceListing struct {
	Name     string `json:"name"`
	Flag     string `json:"flag,omitempty"`
	Question string `json:"question"`
	Help     string `json:"help"`
	Type     string `json:"type"`
	Stack    bool   `json:"stack"`
	// Values are the allowed values of a select or a yes-no choice.
	Values []valueListing `json:"values,omitempty"`
	// Default is the default when it does not depend on the kind;
	// DefaultByKind when it does. DefaultText says it in words.
	Default       *string           `json:"default,omitempty"`
	DefaultByKind map[string]string `json:"defaultByKind,omitempty"`
	DefaultText   string            `json:"defaultText"`
	Required      bool              `json:"required,omitempty"`
	// AskedFor are the kinds whose wizard asks the choice; When the
	// condition on earlier answers, in words ("" means always).
	AskedFor []string `json:"askedFor"`
	When     string   `json:"when,omitempty"`
}

type valueListing struct {
	Value   string `json:"value"`
	Meaning string `json:"meaning"`
	When    string `json:"when,omitempty"`
}

func listChoices(choices []*choice) choicesListing {
	l := choicesListing{Format: 1, Command: "gosei new", Kinds: bothKinds()}
	for _, c := range choices {
		cl := choiceListing{
			Name: c.Name, Question: c.Title, Help: c.Help, Type: string(c.Type), Stack: c.Stack,
			AskedFor: c.Kinds, When: c.When, DefaultText: c.DefaultText,
		}
		if c.Flag != "" {
			cl.Flag = "--" + c.Flag
		}
		for _, v := range c.Values {
			cl.Values = append(cl.Values, valueListing{Value: v.Value, Meaning: v.Meaning, When: v.WhenText})
		}
		switch {
		case c.Name == "dir":
			cl.Required = true
		case c.byKind:
			cl.DefaultByKind = map[string]string{}
			for _, k := range bothKinds() {
				o := newOptions{Kind: k}
				cl.DefaultByKind[k] = c.def(&o)
			}
			if cl.DefaultText == "" {
				cl.DefaultText = c.defaultsByKind()
			}
		default:
			d := c.def(&newOptions{})
			if c.DefaultText == "" {
				cl.Default = &d
				cl.DefaultText = d
			} else if d != "" {
				cl.Default = &d
			}
		}
		l.Choices = append(l.Choices, cl)
	}
	return l
}

// printChoices writes the listing as text or as JSON.
func printChoices(w io.Writer, choices []*choice, asJSON bool) error {
	l := listChoices(choices)
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(l)
	}
	fmt.Fprint(w, `The choices of "gosei new", in the order the wizard asks them.
Stack choices (marked *) shape the project: settle every one that applies
with the person, starting with the kind, then pass each as a flag:
gosei new <dir> --explicit --kind … --db … (gosei new --choices --json
gives this listing as JSON).
`)
	for i, c := range l.Choices {
		flag := c.Flag
		if flag == "" {
			flag = "<dir>, the argument"
		}
		star := ""
		if c.Stack {
			star = " *"
		}
		fmt.Fprintf(w, "\n%d. %s%s  %s\n", i+1, c.Name, star, flag)
		fmt.Fprintf(w, "   %s — %s\n", c.Question, c.Help)
		width := 0
		for _, v := range c.Values {
			width = max(width, len(v.Value))
		}
		for _, v := range c.Values {
			line := fmt.Sprintf("     %-*s  %s", width, v.Value, v.Meaning)
			if v.When != "" {
				line += " (" + v.When + ")"
			}
			fmt.Fprintln(w, line)
		}
		fmt.Fprintf(w, "   default: %s\n", c.DefaultText)
		asked := "asked: for " + strings.Join(c.AskedFor, " and ")
		if len(c.AskedFor) == len(l.Kinds) {
			asked = "asked: for every kind"
		}
		if c.When != "" {
			asked += "; " + c.When
		}
		fmt.Fprintf(w, "   %s\n", asked)
	}
	return nil
}

func kindLabel(kind string) string {
	if kind == kindService {
		return "Microservice"
	}
	return "Application"
}

func brokerLabel(broker string) string {
	if broker == brokerNATS {
		return "NATS JetStream"
	}
	return "None"
}

func validateKind(kind string) error {
	switch kind {
	case kindApp, kindService:
		return nil
	}
	return fmt.Errorf("unknown kind of project %q: want app (a full application) or service (a microservice)", kind)
}

// validateBroker tells why the broker cannot be chosen with the storage, or
// returns nil when it can.
func validateBroker(broker, db string) error {
	switch broker {
	case brokerNone:
		return nil
	case brokerNATS:
		if db == dbNone {
			return errors.New("a broker (--broker nats) is fed by the transactional outbox, which keeps the events in PostgreSQL: add --db pgx or --db gorm")
		}
		return nil
	}
	return fmt.Errorf("unknown broker choice %q: want none or nats", broker)
}
