package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

// Every question the wizard asks and every flag of "gosei new" that selects
// a choice is in the listing of --choices, in the order of the wizard: a
// choice added anywhere but in newChoices fails here.
func TestChoicesListEveryStepAndFlag(t *testing.T) {
	var out bytes.Buffer
	e, _ := testEnv(t.TempDir())
	e.stdout = &out
	if err := run(context.Background(), []string{"new", "--choices", "--json"}, e); err != nil {
		t.Fatal(err)
	}
	var listing choicesListing
	if err := json.Unmarshal(out.Bytes(), &listing); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	questions := map[string]bool{}
	flags := map[string]bool{}
	for _, c := range listing.Choices {
		questions[c.Question] = true
		if c.Flag != "" {
			flags[strings.TrimPrefix(c.Flag, "--")] = true
		}
	}
	if listing.Choices[0].Name != "kind" {
		t.Errorf("the first choice is %q, want the kind of project", listing.Choices[0].Name)
	}

	// Every flag of the command is a choice, or one of these, which choose
	// nothing about the project.
	notChoices := []string{"choices", "json", "explicit", "yes", "local", "no-tidy", "no-install", "help"}
	cmd := newNewCommand(e)
	cmd.InitDefaultHelpFlag()
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if !flags[f.Name] && !slices.Contains(notChoices, f.Name) {
			t.Errorf("the flag --%s is not in the listing of the choices", f.Name)
		}
	})

	// Every question the wizard asks, with every choice that can apply, for
	// both kinds.
	title := regexp.MustCompile(`(?m)^(.+?)(?: \[[^\]]*\])?  \((\d+)/(\d+)\)\s*$`)
	for kind, answers := range map[string][]string{
		// kind, dir, module, PostgreSQL, port, own accounts, React,
		// layout, gRPC yes, port, first module, HTTP port, GitHub Actions,
		// Kubernetes, git, create
		kindApp: {"1", "shop", "", "2", "", "3", "2", "", "2", "", "", "", "2", "2", "n", ""},
		// kind, dir, module, PostgreSQL, port, auth, gRPC yes, port,
		// NATS, first module, HTTP port, GitLab CI, Kubernetes, git, create
		kindService: {"2", "orders", "", "2", "", "", "2", "", "2", "", "", "3", "2", "n", ""},
	} {
		we, wout := wizardEnv(t.TempDir(), answers...)
		o := defaultNewOptions()
		if err := wizard(&o, we, newUI(we)); err != nil {
			t.Fatalf("%s: %v\n%s", kind, err, wout)
		}
		asked := title.FindAllStringSubmatch(wout.String(), -1)
		if len(asked) == 0 {
			t.Fatalf("%s: no questions found:\n%s", kind, wout)
		}
		var order []string
		for _, a := range asked {
			text := strings.TrimSpace(a[1])
			if !questions[text] {
				t.Errorf("%s: the wizard asks %q, which is not in the listing", kind, text)
			}
			order = append(order, text)
		}
		// The order of the questions is the order of the listing.
		var listed []string
		for _, c := range listing.Choices {
			if slices.Contains(order, c.Question) {
				listed = append(listed, c.Question)
			}
		}
		if strings.Join(order, "|") != strings.Join(listed, "|") {
			t.Errorf("%s: asked in the order\n  %s\nlisted in the order\n  %s", kind, strings.Join(order, "|"), strings.Join(listed, "|"))
		}
	}
}

func TestChoicesListing(t *testing.T) {
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(context.Background(), []string{"new", "shop", "--choices"}, e); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "shop")) {
		t.Error("--choices must create nothing")
	}
	text := out.String()
	for _, want := range []string{
		"1. kind *  --kind", "     app      a full application",
		"default: app", "asked: for every kind",
		"5. db-port  --db-port", "asked: for every kind; only with a database",
		"default: none for an app, gateway for a service",
		"session  accounts of the application: e-mail and password, a session cookie; kept in PostgreSQL (only with a database)",
		"7. frontend *  --frontend", "asked: for app\n",
		"broker *  --broker", "asked: for service; only with a database",
		"default: the name of the directory",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the listing lacks %q:\n%s", want, text)
		}
	}

	out.Reset()
	if err := run(context.Background(), []string{"new", "--choices", "--json"}, e); err != nil {
		t.Fatal(err)
	}
	var listing map[string]any
	if err := json.Unmarshal(out.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	// The field names are a contract with agents: they may only grow.
	choices := listing["choices"].([]any)
	auth := choices[5].(map[string]any)
	for _, field := range []string{"name", "flag", "question", "help", "type", "stack", "values", "defaultByKind", "defaultText", "askedFor"} {
		if _, ok := auth[field]; !ok {
			t.Errorf("the choice auth lacks the field %q: %v", field, auth)
		}
	}
	if auth["name"] != "auth" || auth["defaultByKind"].(map[string]any)["service"] != "gateway" {
		t.Errorf("auth: %v", auth)
	}
	if listing["format"] != float64(1) || listing["command"] != "gosei new" {
		t.Errorf("listing: %v", listing)
	}

	if err := run(context.Background(), []string{"new", "shop", "--json"}, e); err == nil || !strings.Contains(err.Error(), "--json goes with --choices") {
		t.Errorf("--json alone: %v", err)
	}
}

func TestNewWithAKind(t *testing.T) {
	ctx := context.Background()
	newProject := func(t *testing.T, args ...string) (string, string, *recorder, error) {
		t.Helper()
		dir := t.TempDir()
		r := &recorder{}
		e, out := r.env(dir)
		err := run(ctx, append([]string{"new", "svc", "--module", "example.com/acme/svc", "--git=false", "--no-install"}, args...), e)
		return filepath.Join(dir, "svc"), out.String(), r, err
	}

	// A service is not asked for a frontend; gosei add and the banner of
	// gosei dev do not suggest one either.
	t.Run("a service is not offered a frontend", func(t *testing.T) {
		root, out, r, err := newProject(t, "--kind", "service", "--no-tidy")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		e, _ := r.env(root)
		err = run(ctx, []string{"add"}, e)
		if err == nil || !strings.Contains(err.Error(), "gosei add db") || strings.Contains(err.Error(), "frontend") {
			t.Errorf("gosei add in a service: %v", err)
		}
		state, err := inspectProject(root)
		if err != nil {
			t.Fatal(err)
		}
		if parts := strings.Join(missingParts(state), ","); parts != "a database" {
			t.Errorf("the banner suggests %q", parts)
		}
	})

	t.Run("a service signs users in through the gateway by default", func(t *testing.T) {
		root, out, _, err := newProject(t, "--kind", "service", "--db", "pgx", "--no-tidy")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "main.go", "app.Use(gateway.New(cfg.Gateway))")
		has(t, root, "AGENTS.md", "| Kind | service — a microservice: an API for other services |", "| Authentication | gateway headers (`auth/gateway`) |",
			"| Broker | none |", "ask which variant they want", "<!-- gosei:generated format=1 kind=service ")
		has(t, root, "README.md", "A [gosei](https://github.com/ifzenelse-team/gosei) service.", "- **Kind:** service")
		for _, want := range []string{"Kind           Microservice", "Defaulted, not given as flags: --auth gateway, --grpc=false, --broker none.", "gosei new --choices"} {
			if !strings.Contains(out, want) {
				t.Errorf("the output lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "--frontend") {
			t.Errorf("a service is not asked for a frontend, so it is not defaulted either:\n%s", out)
		}
	})

	t.Run("an app with only the flags of before", func(t *testing.T) {
		root, out, _, err := newProject(t, "--db", "pgx", "--no-tidy")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "AGENTS.md", "| Kind | app — a full application |", "| Authentication | none |", "<!-- gosei:generated format=1 kind=app ")
		if !strings.Contains(out, "Defaulted, not given as flags: --kind app, --auth none, --frontend none, --grpc=false.") {
			t.Errorf("the defaulted choices are not listed:\n%s", out)
		}
		if strings.Contains(read(t, filepath.Join(root, "main.go")), "gateway") {
			t.Error("an app signs nobody in by default")
		}
	})

	t.Run("every flag stays valid with either kind", func(t *testing.T) {
		root, out, _, err := newProject(t, "--kind", "service", "--frontend", "react", "--fsd", "--auth", "none", "--no-tidy")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "AGENTS.md", "| Frontend | React, laid out by Feature-Sliced Design |", "| Authentication | none |")
		root, out, _, err = newProject(t, "--kind", "app", "--db", "gorm", "--broker", "nats", "--no-tidy")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		has(t, root, "main.go", "broker := nats.New(cfg.Broker)")
	})

	t.Run("impossible combinations are refused with the reason", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"--kind", "monolith"}, "unknown kind of project \"monolith\": want app"},
			{[]string{"--kind", "service", "--broker", "nats"}, "--broker nats) is fed by the transactional outbox, which keeps the events in PostgreSQL: add --db pgx or --db gorm"},
			{[]string{"--broker", "kafka", "--db", "pgx"}, "unknown broker choice \"kafka\": want none or nats"},
			{[]string{"--kind", "service", "--auth", "session"}, "add --db pgx or --db gorm"},
		} {
			_, out, _, err := newProject(t, append(tc.args, "--no-tidy")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v: %v\n%s", tc.args, err, out)
			}
		}
	})

	t.Run("explicit refuses a default", func(t *testing.T) {
		_, out, _, err := newProject(t, "--explicit", "--kind", "service", "--db", "pgx", "--no-tidy")
		if err == nil || !strings.Contains(err.Error(), "--explicit: these choices were not given and would take their defaults: --auth gateway, --grpc=false, --broker none") {
			t.Errorf("got %v\n%s", err, out)
		}
		root, out, _, err := newProject(t, "--explicit", "--kind", "service", "--db", "pgx", "--auth", "gateway", "--grpc=false", "--broker", "none", "--no-tidy")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if strings.Contains(out, "Defaulted") {
			t.Errorf("nothing was defaulted:\n%s", out)
		}
		has(t, root, "AGENTS.md", "| Broker | none |")
		// The settings (ports, the first module, git) are not stack
		// choices: they keep their defaults.
		_, out, _, err = newProject(t, "--explicit", "--kind", "app", "--db", "none", "--auth", "none", "--frontend", "templates", "--grpc=false", "--no-tidy")
		if err != nil {
			t.Fatalf("an app with server-rendered pages has no layout to choose: %v\n%s", err, out)
		}
	})

	t.Run("a broker: the dependency and the checkout", func(t *testing.T) {
		root, out, r, err := newProject(t, "--kind", "service", "--db", "pgx", "--broker", "nats", "--first-module", "", "--local", "/checkout")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		edit := ""
		for _, call := range r.calls {
			if strings.Contains(call, "go mod edit") {
				edit = call
			}
		}
		if !strings.Contains(edit, "-replace=github.com/ifzenelse-team/gosei/events/nats=/checkout/events/nats") {
			t.Errorf("events/nats is not pointed at the checkout: %q", edit)
		}
		has(t, root, "main.go", `"github.com/ifzenelse-team/gosei/data/outbox"`, `"github.com/ifzenelse-team/gosei/events/nats"`,
			"broker := nats.New(cfg.Broker)\n\tapp.Use(broker)", "box := outbox.New(db, cfg.Events, outbox.WithBroker(broker))",
			"outbox.WithBroker(broker, orders.Created{})", "\t)\n\n\t// The relay of events goes after the modules whose handlers it runs, so\n\t// that it stops before them.\n\tapp.Use(box)")
		has(t, root, "config.go", "Events   outbox.Config", "Broker   nats.Config")
		has(t, root, ".env", "BROKER__PREFIX=events", "BROKER__NATS__URLS=nats://127.0.0.1:4222")
		has(t, root, "AGENTS.md", "| Broker | NATS JetStream (`events/nats`), fed by the outbox |", "**Announce an event to other services**", "In `main.go`, pass B the outbox, `box`.")
		has(t, root, "README.md", "- **Broker:** NATS JetStream", "docker run --rm -p 127.0.0.1:4222:4222 nats:2 -js")
		if !strings.Contains(out, "Broker         NATS JetStream") {
			t.Errorf("the summary does not name the broker:\n%s", out)
		}
	})
}

func TestWizardOfAService(t *testing.T) {
	dir := t.TempDir()
	e, out := wizardEnv(dir,
		"2",      // kind: a microservice
		"orders", // directory
		"",       // module path
		"2", "",  // PostgreSQL with pgx, its port
		"",      // authentication: the suggestion of a service, the gateway
		"2", "", // gRPC, its port
		"2",    // the broker: NATS, offered with a database
		"", "", // first module, HTTP port
		"", "", // CI, deployment: none
		"n", "", // git, create
	)
	o := defaultNewOptions()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Kind != kindService || o.Auth != authGateway || o.Frontend != feNone || !o.GRPC || o.Broker != brokerNATS || o.DB != dbPgx {
		t.Errorf("got %+v", o)
	}
	for _, shown := range []string{
		// The kind is asked before it is known: the count is that of an
		// application until the answer.
		"Kind of project [Application]  (1/12)", "Project directory  (2/11)", "Database [None]  (4/11)", "PostgreSQL port", "(5/13)",
		"Authentication [Gateway headers]  (6/13)", "gRPC [No]  (7/13)", "gRPC port", "(8/14)", "Broker [None]  (9/14)",
		"1. None — events stay inside the service", "2. NATS JetStream — events to and from other services",
		"(10/14)", "CI [None]  (12/14)", "Deployment [None]  (13/14)", "Initialize a git repository?  (14/14)",
		"✔ Kind           Microservice", "✔ Authentication Gateway headers", "✔ Broker         NATS JetStream",
	} {
		if !strings.Contains(out.String(), shown) {
			t.Errorf("the wizard did not show %q:\n%s", shown, out)
		}
	}
	if strings.Contains(out.String(), "Frontend") {
		t.Errorf("a service is not asked for a frontend:\n%s", out)
	}

	// Without a database there is no broker to offer.
	e, out = wizardEnv(dir, "2", "orders", "", "1", "", "", "", "", "", "", "n", "")
	o = defaultNewOptions()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out.String(), "Broker") || o.Broker != brokerNone || !strings.Contains(out.String(), "(11/11)") {
		t.Errorf("got %+v\n%s", o, out)
	}

	// A service turned into an application in the second round: the
	// frontend is asked, the broker — no longer asked — is dropped, the
	// answers given stay.
	e, out = wizardEnv(dir,
		"2", "svc", "", "2", "", "", "", "2", "", "", "", "", "n", "2", // a service with NATS; change
		"1", "", "", "", "", "", "3", "", "", "", "", "", "", "", "", // an application with Vue, flat; create
	)
	o = defaultNewOptions()
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Kind != kindApp || o.Broker != brokerNone || o.Frontend != feVue || o.Auth != authGateway || o.DB != dbPgx {
		t.Errorf("got %+v\n%s", o, out)
	}

	// A flag the kind does not ask about is kept, not asked.
	e, out = wizardEnv(dir, "", "svc", "", "", "", "", "", "", "", "", "", "n", "")
	o = defaultNewOptions()
	o.Kind, o.Frontend = kindService, feReact
	o.give("frontend")
	if err := wizard(&o, e, newUI(e)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Frontend != feReact || strings.Contains(out.String(), "Frontend [") || !strings.Contains(out.String(), "Frontend layout") {
		t.Errorf("got %+v\n%s", o, out)
	}
}

func TestAddBroker(t *testing.T) {
	ctx := context.Background()

	// A broker needs the outbox, which needs a database.
	root, r := plainProject(t, "--kind", "service")
	e, out := r.env(root)
	if err := run(ctx, []string{"add", "broker", "nats"}, e); err == nil || !strings.Contains(err.Error(), `run "gosei add db pgx" (or gorm) first`) {
		t.Errorf("without a database: %v\n%s", err, out)
	}
	// Without a terminal the variant is said, not chosen.
	root, r = plainProject(t, "--kind", "service", "--db", "gorm")
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "broker"}, e); err == nil || !strings.Contains(err.Error(), "say which one: gosei add broker nats") {
		t.Errorf("without a variant: %v\n%s", err, out)
	}
	// "gosei add" offers it to a service with a database.
	e, out = r.env(root)
	if err := run(ctx, []string{"add"}, e); err == nil || !strings.Contains(err.Error(), `"gosei add broker nats"`) {
		t.Errorf("what a service lacks: %v\n%s", err, out)
	}

	e, out = r.env(root)
	if err := run(ctx, []string{"add", "broker", "nats", "--local", "/checkout"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"✔ Wrote the settings in .env", "✔ Wired it into main.go and config.go", "✔ Resolved dependencies", "✔ Updated README.md and AGENTS.md", "✔ The broker is added"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// What gosei new writes for a service created with the broker.
	has(t, root, "main.go", "\torm := gormdb.New(db)\n\tapp.Use(orm)\n\n\t// Events between services.", "broker := nats.New(cfg.Broker)",
		"box := outbox.New(db, cfg.Events, outbox.WithBroker(broker))", "\t)\n\n\t// The relay of events goes after the modules")
	has(t, root, "config.go", "Events   outbox.Config", "Broker   nats.Config")
	has(t, root, ".env.example", "BROKER__NATS__URLS=nats://127.0.0.1:4222")
	has(t, root, ".env", "BROKER__NATS__URLS=nats://127.0.0.1:4222")
	if !slices.ContainsFunc(r.calls, func(c string) bool {
		return strings.Contains(c, "-replace=github.com/ifzenelse-team/gosei/events/nats=/checkout/events/nats")
	}) {
		t.Errorf("events/nats is not pointed at the checkout:\n%s", strings.Join(r.calls, "\n"))
	}
	e, _ = r.env(root)
	if err := run(ctx, []string{"add", "broker", "nats"}, e); err == nil || !strings.Contains(err.Error(), "already has a broker (NATS JetStream)") {
		t.Errorf("a second broker: %v", err)
	}

	// A project with an outbox of its own: the lines to add are printed,
	// and nothing is changed.
	root, r = plainProject(t, "--kind", "service", "--db", "pgx")
	mainFile := filepath.Join(root, "main.go")
	withOutbox := strings.Replace(read(t, mainFile), "\tapp.Use(db)\n", "\tapp.Use(db)\n\tbus := outbox.New(db, cfg.Events)\n\tapp.Use(bus)\n", 1)
	withOutbox = strings.Replace(withOutbox, "\t\"github.com/ifzenelse-team/gosei/data\"\n", "\t\"github.com/ifzenelse-team/gosei/data\"\n\t\"github.com/ifzenelse-team/gosei/data/outbox\"\n", 1)
	write(t, mainFile, withOutbox)
	config := read(t, filepath.Join(root, "config.go"))
	e, out = r.env(root)
	if err := run(ctx, []string{"add", "broker", "nats", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "main.go creates an outbox already; give it the broker: outbox.WithBroker(broker)") ||
		!strings.Contains(out.String(), "broker := nats.New(cfg.Broker)") {
		t.Errorf("the lines to add by hand are not printed:\n%s", out)
	}
	if read(t, mainFile) != withOutbox || read(t, filepath.Join(root, "config.go")) != config {
		t.Error("main.go and config.go must be changed together or not at all")
	}
}

// serviceWiringTest is written into a generated service. It proves that a
// public event reaches the broker through the outbox — with
// events.NewMemoryBroker in place of NATS — and that the application of
// main.go, with the real NATS, starts, gets ready and stops cleanly.
const serviceWiringTest = `package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/outbox"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/goseitest"

	"example.com/acme/orders/migrations"
)

type pinged struct {
	N int ` + "`json:\"n\"`" + `
}

func (pinged) EventName() string { return "orders.pinged" }

func TestMain(m *testing.M) {
	if os.Getenv("RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestAPublicEventReachesTheBroker(t *testing.T) {
	broker := events.NewMemoryBroker(events.BrokerConfig{})
	db := datatest.DB(t, migrations.Files())
	box := outbox.New(db, outbox.Config{}, outbox.WithBroker(broker, pinged{}))
	app := goseitest.New()
	app.Use(db, box)
	goseitest.Run(t, app)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := box.Publish(ctx, pinged{N: 1}); err != nil {
		t.Fatal(err)
	}
	if err := box.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	msgs := broker.Published()
	if len(msgs) != 1 || msgs[0].Subject != "events.orders.pinged" {
		t.Fatalf("published: %+v", msgs)
	}
	env, err := events.DecodeEnvelope(msgs[0].Data)
	if err != nil || env.Type != "orders.pinged" || !strings.Contains(string(env.Data), ` + "`\"n\":1`" + `) {
		t.Fatalf("envelope: %+v, %v", env, err)
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestTheServiceStartsAndStops(t *testing.T) {
	natsURL := os.Getenv("GOSEI_TEST_NATS_URL")
	if natsURL == "" {
		t.Skip("GOSEI_TEST_NATS_URL is not set")
	}
	db := datatest.Config(t)
	web, grpc := freePort(t), freePort(t)
	var logs strings.Builder
	cmd := exec.Command(os.Args[0])
	cmd.Stdout, cmd.Stderr = &logs, &logs
	cmd.Env = append(os.Environ(), "RUN_MAIN=1", "APP__LOG_FORMAT=json",
		fmt.Sprintf("WEB__PORT=%d", web), fmt.Sprintf("GRPC__PORT=%d", grpc),
		"DATABASE__URL="+db.URL, "DATABASE__HOST="+db.Host, fmt.Sprintf("DATABASE__PORT=%d", db.Port),
		"DATABASE__USER="+db.User, "DATABASE__PASSWORD="+db.Password, "DATABASE__NAME="+db.Name,
				// A stream of its own on the shared server of the tests, created
		// once and used by every run.
		"BROKER__NATS__URLS="+natsURL, "BROKER__PREFIX=gosei-cli-e2e", "BROKER__NATS__STREAM=GOSEI_CLI_E2E")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := false
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/readyz", web))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
	}
	if !ready {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("the service did not get ready:\n%s", logs.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the service did not stop cleanly: %v\n%s", err, logs.String())
	}
	for _, want := range []string{"broker.connected", "db.connected", "web.listening"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, logs.String())
		}
	}
}
`

// A microservice with every part a service asks for — PostgreSQL through
// pgx, gateway headers, gRPC and NATS — builds, and its tests pass.
func TestNewServicePassesItsTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	if os.Getenv("GOSEI_TEST_NATS_URL") == "" {
		t.Skip("GOSEI_TEST_NATS_URL is not set; skipping a test that needs NATS")
	}
	if _, err := exec.LookPath("buf"); err != nil {
		t.Skip("buf is not installed; skipping the end-to-end test of a service with gRPC (go install github.com/bufbuild/buf/cmd/buf@" + bufVersion + ")")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Parallel()
	dir := t.TempDir()
	e, out := testEnv(dir)
	ctx := context.Background()
	args := []string{"new", "orders", "--explicit", "--kind", "service", "--db", "pgx", "--auth", "gateway", "--grpc", "--broker", "nats",
		"--module", "example.com/acme/orders", "--local", repo, "--git=false"}
	if err := run(ctx, args, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "orders")
	source, err := format.Source([]byte(serviceWiringTest))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "wiring_test.go"), string(source))

	tool := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
		}
		return string(output)
	}
	tool("go", "mod", "tidy")
	tool("go", "vet", "./...")
	if unformatted := strings.TrimSpace(tool("gofmt", "-l", ".")); unformatted != "" {
		t.Errorf("generated files are not gofmt-ed: %s", unformatted)
	}
	result := tool("go", "test", "-count=1", "-v", "./...")
	for _, want := range []string{"--- PASS: TestArchitecture", "--- PASS: TestAPublicEventReachesTheBroker", "--- PASS: TestTheServiceStartsAndStops", "--- PASS: TestGRPC"} {
		if !strings.Contains(result, want) {
			t.Errorf("the tests of the service lack %q", want)
		}
	}
	if strings.Contains(result, "SKIP") || strings.Contains(result, "--- FAIL") {
		t.Errorf("the tests of the service did not all run and pass:\n%s", result)
	}
	if gomod := read(t, filepath.Join(root, "go.mod")); !strings.Contains(gomod, "github.com/ifzenelse-team/gosei/events/nats") {
		t.Errorf("go.mod lacks events/nats:\n%s", gomod)
	}
}
