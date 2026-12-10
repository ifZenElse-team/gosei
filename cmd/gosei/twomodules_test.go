package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// guideExample reads the example of "Modules and their boundaries"
// (docs/modules.md): the code blocks that follow a "<!-- file: path -->"
// line are whole files, those that follow "<!-- excerpt: path -->" are
// parts of files. The example grows in two steps: the blocks before the line
// "<!-- example: events -->" make the two modules, those after it add
// events and the third module. The test below builds the example from
// them, so the guide shows code that compiles and passes.
func guideExample(t *testing.T) (steps [2]exampleStep) {
	t.Helper()
	guide := read(t, filepath.Join("..", "..", "docs", "modules.md"))
	first, second, ok := strings.Cut(guide, "<!-- example: events -->")
	if !ok {
		t.Fatal("docs/modules.md has no <!-- example: events --> line")
	}
	block := regexp.MustCompile("(?s)<!-- (file|excerpt): (\\S+) -->\n```[a-z]*\n(.*?)```\n")
	for i, part := range []string{first, second} {
		for _, m := range block.FindAllStringSubmatch(part, -1) {
			if m[1] == "file" {
				steps[i].files = append(steps[i].files, [2]string{m[2], m[3]})
			} else {
				steps[i].excerpts = append(steps[i].excerpts, [2]string{m[2], m[3]})
			}
		}
	}
	if len(steps[0].files) != 4 || len(steps[0].excerpts) != 4 || len(steps[1].files) != 6 || len(steps[1].excerpts) != 10 {
		t.Fatalf("the example of docs/modules.md: %d+%d files, %d+%d excerpts",
			len(steps[0].files), len(steps[1].files), len(steps[0].excerpts), len(steps[1].excerpts))
	}
	return steps
}

// exampleStep is one step of the example: the files it writes and the
// excerpts the project then holds, as path and content.
type exampleStep struct {
	files, excerpts [][2]string
}

// apply writes the files of the step.
func (s exampleStep) apply(t *testing.T, root string) {
	t.Helper()
	for _, f := range s.files {
		write(t, filepath.Join(root, f[0]), f[1])
	}
}

// check fails the test when the project does not hold an excerpt.
func (s exampleStep) check(t *testing.T, root string) {
	t.Helper()
	for _, e := range s.excerpts {
		if content := read(t, filepath.Join(root, e[0])); !strings.Contains(content, e[1]) {
			t.Errorf("%s does not hold what the guide shows:\n%s\n--- the file:\n%s", e[0], e[1], content)
		}
	}
}

// replace changes a generated file of the project, failing when the text
// to change is not there: then the template changed, and so must the guide.
func replace(t *testing.T, root, file string, pairs ...string) {
	t.Helper()
	content := read(t, filepath.Join(root, file))
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(content, pairs[i]) {
			t.Fatalf("%s has no %q:\n%s", file, pairs[i], content)
		}
		content = strings.Replace(content, pairs[i], pairs[i+1], 1)
	}
	write(t, filepath.Join(root, file), content)
}

// TestTwoModules builds the example of the guide for real: orders depends
// on the contract of users and refers to its table; then orders publishes
// orders.Created in the transaction of the order, and a third module,
// notifications, reacts to it by enqueueing a job that records the
// notification. The project builds and passes its tests, the architecture
// test and the tests through the outbox and the queue included; then each way of
// breaking the boundaries fails with a message a person can act on.
func TestTwoModules(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(ctx, []string{"new", "shop", "--db", "pgx", "--first-module", "", "--module", "example.com/shop", "--local", repo, "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	project, out := testEnv(root)
	for _, name := range []string{"users", "orders"} {
		if err := run(ctx, []string{"gen", "module", name}, project); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}

	// The example of the guide, first step: orders uses users.
	steps := guideExample(t)
	steps[0].apply(t, root)
	replace(t, root, "internal/users/module.go",
		"type Module struct {\n\thandler *core.Handler\n}", "type Module struct {\n\tservice *core.Service\n\thandler *core.Handler\n}",
		"\treturn &Module{handler: core.NewHandler(service)}", "\treturn &Module{service: service, handler: core.NewHandler(service)}")
	replace(t, root, "internal/orders/internal/core/service.go",
		"type Service struct {\n\trepo Repository\n}", "type Service struct {\n\trepo  Repository\n\tusers Users\n}",
		"func NewService(repo Repository) *Service {\n\treturn &Service{repo: repo}\n}", "func NewService(repo Repository, users Users) *Service {\n\treturn &Service{repo: repo, users: users}\n}")
	replace(t, root, "internal/orders/module.go",
		"\t\"example.com/shop/internal/orders/internal/core\"\n", "\t\"example.com/shop/internal/orders/internal/core\"\n\t\"example.com/shop/internal/users\"\n",
		"// New creates the module.\nfunc New(db *data.DB) *Module {\n\tservice := core.NewService(core.NewRepository(db))",
		"// The users module is what main.go passes as core.Users.\nvar _ core.Users = (*users.Module)(nil)\n\n// New creates the module.\nfunc New(db *data.DB, users core.Users) *Module {\n\tservice := core.NewService(core.NewRepository(db), users)")
	replace(t, root, "internal/orders/internal/core/handler_test.go",
		"\t\"example.com/shop/internal/orders/internal/core\"\n", "\t\"example.com/shop/internal/orders/internal/core\"\n\t\"example.com/shop/internal/users\"\n",
		"orders.New(db)", "orders.New(db, users.New(db))")
	replace(t, root, "main.go",
		"\tapp.Use(\n\t\tusers.New(db),\n\t\torders.New(db),\n", "\tusersModule := users.New(db)\n\tapp.Use(\n\t\tusersModule,\n\t\torders.New(db, usersModule),\n")
	steps[0].check(t, root)

	// Second step: orders publishes orders.Created, notifications reacts.
	if err := run(ctx, []string{"gen", "module", "notifications"}, project); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	steps[1].apply(t, root)
	replace(t, root, "internal/orders/internal/core/service.go",
		"\t\"github.com/ifzenelse-team/gosei/problem\"\n)", "\t\"github.com/ifzenelse-team/gosei/events\"\n\t\"github.com/ifzenelse-team/gosei/problem\"\n)",
		"type Service struct {\n\trepo  Repository\n\tusers Users\n}", "type Service struct {\n\trepo   Repository\n\tusers  Users\n\ttx     Transactor\n\tevents events.Publisher\n}",
		"func NewService(repo Repository, users Users) *Service {\n\treturn &Service{repo: repo, users: users}\n}",
		"func NewService(repo Repository, users Users, tx Transactor, publisher events.Publisher) *Service {\n\treturn &Service{repo: repo, users: users, tx: tx, events: publisher}\n}",
		"// Create stores a new order. The name is stored without the spaces\n// around it; ErrBlankName when nothing else is left.\nfunc (s *Service) Create(ctx context.Context, name string) (*Order, error) {\n\tname, err := cleanName(name)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\titem := &Order{Name: name}\n\tif err := s.repo.Create(ctx, item); err != nil {\n\t\treturn nil, err\n\t}\n\treturn item, nil\n}",
		"// Create stores a new order and announces it, in one transaction.\nfunc (s *Service) Create(ctx context.Context, name string) (*Order, error) {\n\tname, err := cleanName(name)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\titem := &Order{Name: name}\n\terr = s.tx.Tx(ctx, func(ctx context.Context) error {\n\t\tif err := s.repo.Create(ctx, item); err != nil {\n\t\t\treturn err\n\t\t}\n\t\treturn s.events.Publish(ctx, Created{ID: item.ID, Name: item.Name})\n\t})\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\treturn item, nil\n}")
	replace(t, root, "internal/orders/module.go",
		"\t\"github.com/ifzenelse-team/gosei/data\"\n", "\t\"github.com/ifzenelse-team/gosei/data\"\n\t\"github.com/ifzenelse-team/gosei/events\"\n",
		"func New(db *data.DB, users core.Users) *Module {\n\tservice := core.NewService(core.NewRepository(db), users)",
		"func New(db *data.DB, users core.Users, publisher events.Publisher) *Module {\n\tservice := core.NewService(core.NewRepository(db), users, db, publisher)")
	replace(t, root, "internal/orders/internal/core/users_test.go",
		"core.NewService(nil, stubUsers{})", "core.NewService(nil, stubUsers{}, nil, nil)")
	replace(t, root, "internal/orders/internal/core/handler_test.go",
		"\t\"github.com/ifzenelse-team/gosei/data/datatest\"\n", "\t\"github.com/ifzenelse-team/gosei/data/datatest\"\n\t\"github.com/ifzenelse-team/gosei/events/eventstest\"\n",
		"orders.New(db, users.New(db))", "orders.New(db, users.New(db), &eventstest.Recorder{})")
	replace(t, root, "internal/notifications/internal/core/service.go",
		"\tDelete(ctx context.Context, id uuid.UUID) error\n}",
		"\tDelete(ctx context.Context, id uuid.UUID) error\n\t// CreateOnce stores a notification of an event, once: a second call\n\t// with the same event ID does nothing.\n\tCreateOnce(ctx context.Context, eventID, name string) error\n}",
		"type Service struct {\n\trepo Repository\n}", "type Service struct {\n\trepo  Repository\n\ttx    Transactor\n\tqueue jobs.Enqueuer\n}",
		"func NewService(repo Repository) *Service {\n\treturn &Service{repo: repo}\n}",
		"func NewService(repo Repository, tx Transactor, queue jobs.Enqueuer) *Service {\n\treturn &Service{repo: repo, tx: tx, queue: queue}\n}")
	replace(t, root, "internal/notifications/internal/core/service.go",
		"\t\"github.com/ifzenelse-team/gosei/problem\"\n)", "\t\"github.com/ifzenelse-team/gosei/jobs\"\n\t\"github.com/ifzenelse-team/gosei/problem\"\n)")
	replace(t, root, "internal/notifications/internal/core/handler_test.go",
		"\t\"github.com/ifzenelse-team/gosei/data/datatest\"\n", "\t\"github.com/ifzenelse-team/gosei/data/datatest\"\n\t\"github.com/ifzenelse-team/gosei/jobs/jobstest\"\n",
		"notifications.New(db)", "notifications.New(db, &jobstest.Recorder{})")
	write(t, filepath.Join(root, "internal/notifications/internal/core/repository.go"),
		read(t, filepath.Join(root, "internal/notifications/internal/core/repository.go"))+"\n"+
			"func (r *repository) CreateOnce(ctx context.Context, eventID, name string) error {\n"+
			"\t_, err := r.db.Conn(ctx).Exec(ctx,\n"+
			"\t\t\"INSERT INTO notifications (name, event_id) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING\",\n"+
			"\t\tname, eventID)\n\treturn err\n}\n")
	replace(t, root, "internal/notifications/module.go",
		"\t\"github.com/ifzenelse-team/gosei/data\"\n", "\t\"github.com/ifzenelse-team/gosei/data\"\n\t\"github.com/ifzenelse-team/gosei/events\"\n\t\"github.com/ifzenelse-team/gosei/jobs\"\n",
		"type Module struct {\n\thandler *core.Handler\n}", "type Module struct {\n\tservice *core.Service\n\thandler *core.Handler\n}",
		"func New(db *data.DB) *Module {\n\tservice := core.NewService(core.NewRepository(db))",
		"func New(db *data.DB, queue jobs.Enqueuer) *Module {\n\tservice := core.NewService(core.NewRepository(db), db, queue)",
		"\treturn &Module{handler: core.NewHandler(service)}", "\treturn &Module{service: service, handler: core.NewHandler(service)}")
	write(t, filepath.Join(root, "internal/notifications/module.go"),
		read(t, filepath.Join(root, "internal/notifications/module.go"))+"\n"+
			"// Subscribe implements events.Subscriber: the handlers of the events of\n// other modules.\n"+
			"func (m *Module) Subscribe(s *events.Subscriptions) {\n\tevents.On(s, m.service.OrderCreated)\n}\n\n"+
			"// Jobs implements jobs.Worker: the jobs the module executes.\n"+
			"func (m *Module) Jobs(r *jobs.Registry) {\n\tjobs.On(r, m.service.Notify)\n}\n")
	replace(t, root, "main.go",
		"\t\"github.com/ifzenelse-team/gosei/data\"\n", "\t\"github.com/ifzenelse-team/gosei/data\"\n\t\"github.com/ifzenelse-team/gosei/data/jobqueue\"\n\t\"github.com/ifzenelse-team/gosei/data/outbox\"\n",
		"\tusersModule := users.New(db)\n\tapp.Use(\n\t\tusersModule,\n\t\torders.New(db, usersModule),\n\t\tnotifications.New(db),\n",
		"\tusersModule := users.New(db)\n\tbus := outbox.New(db, cfg.Events)\n\tqueue := jobqueue.New(db, cfg.Jobs)\n\tapp.Use(\n\t\tusersModule,\n\t\torders.New(db, usersModule, bus),\n\t\tnotifications.New(db, queue),\n",
		"\t)\n\n\t// The server goes last",
		"\t)\n\n\t// The relay of events and the workers of jobs go after the modules\n\t// whose handlers they run, so that they stop before them.\n\tapp.Use(bus, queue)\n\n\t// The server goes last")
	replace(t, root, "config.go",
		"\t\"github.com/ifzenelse-team/gosei/data\"\n", "\t\"github.com/ifzenelse-team/gosei/data\"\n\t\"github.com/ifzenelse-team/gosei/data/jobqueue\"\n\t\"github.com/ifzenelse-team/gosei/data/outbox\"\n",
		"\tDatabase data.Config\n", "\tDatabase data.Config\n\tEvents   outbox.Config\n\tJobs     jobqueue.Config\n")
	steps[1].check(t, root)

	goCmd := func(args ...string) (string, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	mustGo := func(args ...string) string {
		t.Helper()
		output, err := goCmd(args...)
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return output
	}
	mustGo("mod", "tidy")
	mustGo("vet", "./...")
	if unformatted := strings.TrimSpace(mustGo("fmt", "./...")); unformatted != "" {
		t.Errorf("not gofmt-ed: %s", unformatted)
	}
	result := mustGo("test", "-count=1", "-v", "./...")
	for _, want := range []string{"--- PASS: TestArchitecture", "--- PASS: TestBuyer", "--- PASS: TestCreateGetAndList",
		"--- PASS: TestAPlacedOrderIsNotified", "--- PASS: TestARolledBackOrderIsNotNotified"} {
		if !strings.Contains(result, want) {
			t.Errorf("the tests lack %q:\n%s", want, result)
		}
	}
	if strings.Contains(result, "SKIP") || strings.Contains(result, "FAIL") {
		t.Errorf("the tests of the example did not all run and pass:\n%s", result)
	}

	// gosei modules, for real: the program of the project's gosei.
	var listing bytes.Buffer
	project.stdout = &listing
	if err := run(ctx, []string{"modules"}, project); err != nil {
		t.Fatal(err)
	}
	want := "notifications  (contract in api.go, the rest closed in internal/)\n  depends on  orders\n  tables      notifications\n" +
		"  subscribes  orders.created (from orders)\n  jobs        notifications.notify\n\n" +
		"orders  (contract in api.go, the rest closed in internal/)\n  depends on  users\n  tables      orders\n" +
		"  publishes   orders.created → notifications\n\n" +
		"users  (contract in api.go, the rest closed in internal/)\n  depends on  —\n  tables      users\n\nNo violations of the module boundaries.\n"
	if listing.String() != want {
		t.Errorf("gosei modules:\n%s", listing.String())
	}
	listing.Reset()
	if err := run(ctx, []string{"modules", "--check"}, project); err != nil {
		t.Errorf("gosei modules --check: %v\n%s", err, listing.String())
	}

	// Each way of breaking the rules, one at a time.
	architecture := func(want ...string) {
		t.Helper()
		output, err := goCmd("test", "-count=1", "-run", "TestArchitecture", ".")
		if err == nil {
			t.Fatalf("the architecture test passed; want %q", want)
		}
		for _, w := range want {
			if !strings.Contains(output, w) {
				t.Errorf("the failure lacks %q:\n%s", w, output)
			}
		}
		t.Logf("architecture test:\n%s", output)
	}
	migration := filepath.Join(root, "migrations", "00003_add_user_to_orders.sql")
	original := read(t, migration)

	// 1. A key that cascades.
	write(t, migration, strings.Replace(original, "REFERENCES users (id);", "REFERENCES users (id) ON DELETE CASCADE;", 1))
	architecture("migrations/00003_add_user_to_orders.sql:2: foreign key orders(user_id) → users has ON DELETE CASCADE",
		"Write ON DELETE RESTRICT or leave the action out")
	listing.Reset()
	if err := run(ctx, []string{"modules", "--check"}, project); err == nil || !strings.Contains(err.Error(), "the module boundaries are broken") ||
		!strings.Contains(listing.String(), "has ON DELETE CASCADE") {
		t.Errorf("gosei modules --check: %v\n%s", err, listing.String())
	}
	write(t, migration, original)

	// 2. A key against the dependency: users does not import orders.
	reverse := filepath.Join(root, "migrations", "00006_add_last_order_to_users.sql")
	write(t, reverse, "-- +goose Up\nALTER TABLE users ADD COLUMN last_order_id uuid REFERENCES orders (id);\n\n-- +goose Down\nALTER TABLE users DROP COLUMN last_order_id;\n")
	architecture("migrations/00006_add_last_order_to_users.sql:2: foreign key users(last_order_id) → orders: users does not depend on orders",
		"drop the key and keep the ID as a plain column")
	if err := os.Remove(reverse); err != nil {
		t.Fatal(err)
	}

	// 3. orders reading the table of users.
	peek := filepath.Join(root, "internal", "orders", "internal", "core", "peek.go")
	write(t, peek, "package core\n\nconst buyerName = \"SELECT name FROM users WHERE id = $1\"\n")
	architecture(`internal/orders/internal/core/peek.go:3: orders names the table "users" (after FROM), which belongs to users`,
		"Get the data through the contract of users (internal/users/api.go)")

	// 4. orders importing the closed part of users: the compiler refuses.
	write(t, peek, "package core\n\nimport _ \"example.com/shop/internal/users/internal/core\"\n")
	output, err := goCmd("build", "./...")
	if err == nil || !strings.Contains(output, "use of internal package example.com/shop/internal/users/internal/core not allowed") {
		t.Errorf("the compiler must refuse the import: %v\n%s", err, output)
	}
	t.Logf("go build:\n%s", output)

	// 5. The publisher importing its subscriber: an import cycle, which the
	// compiler refuses.
	write(t, peek, "package core\n\nimport _ \"example.com/shop/internal/notifications\"\n")
	output, err = goCmd("build", "./...")
	if err == nil || !strings.Contains(output, "import cycle not allowed") {
		t.Errorf("the compiler must refuse the cycle: %v\n%s", err, output)
	}
	t.Logf("go build:\n%s", output)
	if err := os.Remove(peek); err != nil {
		t.Fatal(err)
	}
	mustGo("build", "./...")
	mustGo("test", "-count=1", "-run", "TestArchitecture", ".")
}
