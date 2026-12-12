package archtest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/archtest"
)

// project writes the files of a txtar-like archive in testdata — a comment,
// then "-- name --" lines each followed by the content of the file — into
// a temporary directory and returns it.
func project(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var (
		file    string
		content strings.Builder
	)
	flush := func() {
		if file == "" {
			return
		}
		p := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		trimmed := strings.TrimRight(line, "\n")
		if strings.HasPrefix(trimmed, "-- ") && strings.HasSuffix(trimmed, " --") && len(trimmed) > 6 {
			flush()
			file = strings.TrimSuffix(strings.TrimPrefix(trimmed, "-- "), " --")
			content.Reset()
			continue
		}
		if file != "" {
			content.WriteString(line)
		}
	}
	flush()
	return dir
}

func describe(t *testing.T, name string) *archtest.Project {
	t.Helper()
	p, err := archtest.Describe(project(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// found lists the violations as "rule file:line".
func found(p *archtest.Project) []string {
	out := []string{}
	for _, v := range p.Violations {
		out = append(out, fmt.Sprintf("%s %s:%d", v.Rule, v.File, v.Line))
	}
	return out
}

func TestViolations(t *testing.T) {
	for _, tc := range []struct {
		project string
		want    []string
	}{
		// Unowned: orders (no module of that name: order is not a prefix
		// followed by "_"), audit, and helpers (a package, not a module).
		// order_lines is order's, not orderlines'.
		{"ownership", []string{
			"table-owner migrations/00001_init.sql:6",
			"table-owner migrations/00001_init.sql:7",
			"table-owner migrations/00001_init.sql:8",
		}},
		// CASCADE on a column, SET NULL on a table constraint, ON UPDATE
		// CASCADE, SET DEFAULT and SET NULL (columns) added by ALTER TABLE.
		// RESTRICT, NO ACTION, the default and a key inside orders pass.
		{"foreign_keys", []string{
			"foreign-key-action migrations/00002_orders.sql:6",
			"foreign-key-action migrations/00002_orders.sql:12",
			"foreign-key-action migrations/00002_orders.sql:13",
			"foreign-key-action migrations/00002_orders.sql:15",
			"foreign-key-action migrations/00002_orders.sql:16",
		}},
		// An underscore and an upper-case letter; billing3 passes. The tables
		// of order_lines are its own and not reported again.
		{"module_names", []string{
			"module-name internal/Billing2/module.go:5",
			"module-name internal/order_lines/module.go:5",
		}},
		{"direction", []string{"foreign-key-direction migrations/00001_init.sql:2", "migration-order migrations/00001_init.sql:2"}},
		// A module registered before its dependency, a key to a table a
		// later migration creates; a key to itself and to a table created
		// before, a registration with a directive pass.
		{"order", []string{
			"registration-order main.go:16",
			"migration-order migrations/00001_create_issues.sql:4",
		}},
		// The modules built in order, passed to Use the other way round.
		{"order_variables", []string{"registration-order main.go:12"}},
		// The reference to a user passes, with or without the column and
		// with RESTRICT; CASCADE, another table, another column, another
		// table of the framework and a query of one do not.
		{"framework_tables", []string{
			"framework-table internal/campaigns/internal/core/repository.go:5",
			"framework-table migrations/00001_campaigns.sql:6",
			"framework-table migrations/00001_campaigns.sql:7",
			"framework-table migrations/00001_campaigns.sql:8",
			"framework-table migrations/00001_campaigns.sql:9",
		}},
		{"assertion", []string{}},
		// Only the key renamed and then dropped by its old name is left.
		{"history", []string{"foreign-key-action migrations/00003_rename_constraint.sql:2"}},
		{"queries", []string{
			"foreign-table internal/orders/internal/core/queries/orders.sql:6",
			"foreign-table internal/orders/internal/core/repository.go:13",
			"foreign-table internal/orders/internal/core/repository.go:16",
			"foreign-table internal/orders/internal/core/repository.go:17",
			"foreign-table internal/orders/internal/core/repository.go:18",
			"foreign-table internal/orders/internal/core/repository.go:19",
			"foreign-table internal/orders/internal/core/repository.go:20",
			"foreign-table internal/orders/internal/core/repository.go:21",
			"foreign-table internal/orders/internal/core/repository.go:23",
			"directive internal/orders/internal/core/repository.go:38",
			"foreign-table internal/orders/internal/core/repository.go:38",
			"foreign-table internal/orders/internal/core/row.go:5",
		}},
		{"old_layout", []string{
			"foreign-key-direction internal/orders/migrations/00001_create_orders.sql:2",
			"foreign-table internal/orders/repository.go:3",
		}},
		{"imports", []string{
			"import internal/orders/internal/core/core.go:3",
			"import internal/orders/module.go:7",
		}},
		// What api.go and module.go declare passes, from another module,
		// its tests and main.go; a type of dto.go, a function and a method
		// of service.go, a method promoted through a field of the contract
		// and a method that satisfies an interface do not; the tests of
		// users itself, a directive and a flat module pass.
		{"contracts", []string{
			"contract internal/orders/orders_test.go:10",
			"contract internal/orders/peek.go:16",
			"contract internal/orders/peek.go:17",
			"contract internal/orders/peek.go:18",
			"contract internal/orders/peek.go:19",
			"contract internal/orders/users.go:17",
			"contract main.go:11",
		}},
		// A page of another module's directory, rendered or as a fragment;
		// the module's own, the shell's, the accounts', a constant and a
		// directive pass.
		{"templates", []string{
			"foreign-template internal/invoices/module.go:14",
			"foreign-template internal/invoices/module.go:17",
		}},
		{"cannot_tell", []string{
			"cannot-tell migrations/00001_init.sql:3",
			"cannot-tell migrations/00001_init.sql:9",
			"cannot-tell migrations/00001_init.sql:19",
			"cannot-tell migrations/00001_init.sql:20",
		}},
	} {
		t.Run(tc.project, func(t *testing.T) {
			got := found(describe(t, tc.project))
			if !slices.Equal(got, tc.want) {
				t.Errorf("violations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestDescription(t *testing.T) {
	p := describe(t, "ownership")
	want := []archtest.Module{
		{Name: "order", Path: "example.com/shop/internal/order", Shape: archtest.Flat, DependsOn: []string{}, Tables: []string{"order", "order_lines"},
			Publishes: []string{}, Subscribes: []string{}, External: []string{}, Jobs: []string{}},
		{Name: "orderlines", Path: "example.com/shop/internal/orderlines", Shape: archtest.Flat, DependsOn: []string{}, Tables: []string{"orderlines", "orderlines_notes"},
			Publishes: []string{}, Subscribes: []string{}, External: []string{}, Jobs: []string{}},
	}
	if !reflect.DeepEqual(p.Modules, want) {
		t.Errorf("modules: %+v", p.Modules)
	}
	if p.Module != "example.com/shop" {
		t.Errorf("module path: %q", p.Module)
	}
	var unowned []string
	for _, tb := range p.Tables {
		if tb.Owner == "" {
			unowned = append(unowned, tb.Name)
		}
	}
	if !slices.Equal(unowned, []string{"audit", "helpers", "orders"}) {
		t.Errorf("tables of no module: %v", unowned)
	}

	// Shapes and dependencies; a test importing a module is no dependency.
	p = describe(t, "imports")
	shapes := map[string]archtest.Shape{}
	for _, m := range p.Modules {
		shapes[m.Name] = m.Shape
		if m.Name == "orders" && !slices.Equal(m.DependsOn, []string{"catalog", "users"}) {
			t.Errorf("orders depends on %v", m.DependsOn)
		}
	}
	if shapes["users"] != archtest.Closed || shapes["orders"] != archtest.Closed || shapes["catalog"] != archtest.Flat {
		t.Errorf("shapes: %v", shapes)
	}
	if len(p.Tables) != 0 {
		t.Errorf("a project without migrations has no tables: %v", p.Tables)
	}
	// Imports of a flat module are information, not violations.
	if len(p.Notes) != 2 || !strings.Contains(p.Notes[0].Message, "catalog, a flat module") || !strings.Contains(p.Notes[1].Message, "catalog/price") {
		t.Errorf("notes: %v", p.Notes)
	}
	// An import only for an assertion in module.go is a dependency.
	for _, m := range describe(t, "assertion").Modules {
		if m.Name == "recipients" && !slices.Equal(m.DependsOn, []string{"forms"}) {
			t.Errorf("recipients depends on %v", m.DependsOn)
		}
	}
	for _, m := range describe(t, "direction").Modules {
		if m.Name == "users" && len(m.DependsOn) != 0 {
			t.Errorf("a test import made users depend on %v", m.DependsOn)
		}
	}

	// A module of one package is single with api.go, flat without.
	shapes = map[string]archtest.Shape{}
	for _, m := range describe(t, "contracts").Modules {
		shapes[m.Name] = m.Shape
	}
	if shapes["users"] != archtest.Single || shapes["orders"] != archtest.Single || shapes["catalog"] != archtest.Flat {
		t.Errorf("shapes: %v", shapes)
	}
	// Its events are those of api.go.
	for _, m := range describe(t, "contracts").Modules {
		if m.Name == "users" && !slices.Equal(m.Publishes, []string{"users.renamed"}) {
			t.Errorf("users publishes %v", m.Publishes)
		}
		if m.Name == "orders" && !slices.Equal(m.Subscribes, []string{"users.renamed"}) {
			t.Errorf("orders subscribes to %v", m.Subscribes)
		}
	}

	// The tables a module carries the migrations of are its own, whatever
	// their names.
	for _, m := range describe(t, "old_layout").Modules {
		if m.Name == "users" && !slices.Equal(m.Tables, []string{"accounts", "users"}) {
			t.Errorf("users owns %v", m.Tables)
		}
	}
}

// Who publishes, subscribes to and executes what is read from the
// sources; an event nobody receives is a note, not a violation.
func TestEvents(t *testing.T) {
	p := describe(t, "events")
	if got := found(p); len(got) != 0 {
		t.Errorf("violations: %v", got)
	}
	want := []archtest.Event{
		{Name: "orders.cancelled", Type: "orders.Cancelled", Publisher: "orders", Subscribers: []string{}, File: "internal/orders/api.go", Line: 11},
		{Name: "orders.created", Type: "orders.Created", Publisher: "orders", Subscribers: []string{"notifications"}, File: "internal/orders/api.go", Line: 7},
		{Name: "orders.shipped", Type: "orders.Shipped", Publisher: "orders", Subscribers: []string{}, Public: true, File: "internal/orders/api.go", Line: 15},
	}
	if !reflect.DeepEqual(p.Events, want) {
		t.Errorf("events:\n%+v\nwant:\n%+v", p.Events, want)
	}
	modules := map[string]archtest.Module{}
	for _, m := range p.Modules {
		modules[m.Name] = m
	}
	for name, want := range map[string][4][]string{
		"orders":        {{"orders.cancelled", "orders.created", "orders.shipped"}, {}, {}, {}},
		"notifications": {{}, {"orders.created"}, {"payments.settled"}, {"notifications.notify"}},
		"reports":       {{}, {}, {}, {}},
	} {
		m := modules[name]
		got := [4][]string{m.Publishes, m.Subscribes, m.External, m.Jobs}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: publishes, subscribes, external, jobs = %v, want %v", name, got, want)
		}
	}
	if len(p.Notes) != 1 || p.Notes[0].Line != 11 || !strings.Contains(p.Notes[0].Message, "orders publishes orders.cancelled (orders.Cancelled) and no module subscribes to it") ||
		!strings.Contains(p.Notes[0].Message, "never delivered") {
		t.Errorf("notes: %v", p.Notes)
	}
}

// An event of a closed part named in the contract by an alias is an
// event of the contract, published by its module, under the name other
// modules use.
func TestAliasedEvents(t *testing.T) {
	p := describe(t, "aliased_events")
	if got := found(p); len(got) != 0 {
		t.Errorf("violations: %v", got)
	}
	want := []archtest.Event{
		{Name: "orders.created", Type: "orders.Created", Publisher: "orders", Subscribers: []string{"notifications"}, File: "internal/orders/internal/core/events.go", Line: 5},
		{Name: "orders.shipped", Type: "orders.Shipped", Publisher: "orders", Subscribers: []string{}, Public: true, File: "internal/orders/internal/core/events.go", Line: 9},
	}
	if !reflect.DeepEqual(p.Events, want) {
		t.Errorf("events:\n%+v\nwant:\n%+v", p.Events, want)
	}
	for _, m := range p.Modules {
		if m.Name == "orders" && (!reflect.DeepEqual(m.Publishes, []string{"orders.created", "orders.shipped"}) || !reflect.DeepEqual(m.External, []string{"payments.paid"})) {
			t.Errorf("orders publishes %v, handles %v of other services", m.Publishes, m.External)
		}
	}
	if len(p.Notes) != 0 {
		t.Errorf("notes: %v", p.Notes)
	}
}

// The messages say where, which modules, which rule and what to do.
func TestMessages(t *testing.T) {
	messages := map[archtest.Rule]string{}
	for _, name := range []string{"ownership", "module_names", "foreign_keys", "direction", "queries", "imports", "cannot_tell", "contracts", "templates"} {
		for _, v := range describe(t, name).Violations {
			if _, ok := messages[v.Rule]; !ok {
				messages[v.Rule] = v.String()
			}
		}
	}
	for rule, wants := range map[archtest.Rule][]string{
		archtest.RuleModuleName:          {"internal/Billing2/module.go:5:", `module "Billing2"`, "lower-case letters and digits", "Rename internal/Billing2 (to billing2, say)"},
		archtest.RuleTableOwner:          {"migrations/00001_init.sql:6:", `table "orders" belongs to no module`, "the modules are order, orderlines", "RENAME TO"},
		archtest.RuleForeignKeyAction:    {"migrations/00002_orders.sql:6:", "orders(seller_id) → users has ON DELETE CASCADE", "RESTRICT or NO ACTION", "Write ON DELETE RESTRICT"},
		archtest.RuleForeignKeyDirection: {"migrations/00001_init.sql:2:", "users(last_order_id) → orders: users does not depend on orders", "take the contract of orders", "var _ Orders = (*orders.Module)(nil) in internal/users/module.go", "plain column"},
		archtest.RuleForeignTable:        {"orders names the table \"users\" (after JOIN), which belongs to users", "internal/users/api.go", "archtest:allow"},
		archtest.RuleImport:              {"orders imports example.com/shop/internal/users/internal/core, which is not the root package of users", "api.go"},
		archtest.RuleCannotTell:          {"cannot tell", "DO block", "-- archtest:allow <reason>"},
		archtest.RuleDirective:           {"without a reason"},
		archtest.RuleForeignTemplate:     {"internal/invoices/module.go:14:", `invoices renders "orders/index", a page of orders`, "templates/orders/ belongs to orders", "templates/partials/"},
		archtest.RuleContract: {"internal/orders/orders_test.go:10:", "orders uses users.UserResponse (internal/users/dto.go:3)",
			"not in the contract of users", "only what internal/users/api.go declares", "Declare what is needed in internal/users/api.go", "or stop using it"},
	} {
		for _, want := range wants {
			if !strings.Contains(messages[rule], want) {
				t.Errorf("%s: %q lacks %q", rule, messages[rule], want)
			}
		}
	}
}

// The message of registration-order names what is out of order at the
// line it reports: the arguments of Use, calls of New or variables.
func TestTheRegistrationOrderNamesTheArgumentsOfUse(t *testing.T) {
	for project, wants := range map[string][]string{
		"order": {"main.go:16:", "issues is registered before projects, which it depends on",
			"Register projects first: pass projects.New() (main.go:17) to Use before issues.New() (main.go:16)."},
		"order_variables": {"main.go:12:", "issues is registered before projects, which it depends on",
			"Register projects first: at main.go:12, pass p (projects) to Use before i (issues) — the order of the arguments of Use counts, not where New is called."},
	} {
		var message string
		for _, v := range describe(t, project).Violations {
			if v.Rule == archtest.RuleRegistrationOrder {
				message = v.String()
			}
		}
		for _, want := range wants {
			if !strings.Contains(message, want) {
				t.Errorf("%s: %q lacks %q", project, message, want)
			}
		}
		if strings.Contains(message, "move") {
			t.Errorf("%s: %q tells to move the calls of New", project, message)
		}
	}
}

func TestNotAProject(t *testing.T) {
	if _, err := archtest.Describe(t.TempDir()); err == nil || !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("got %v", err)
	}
}

// recordingTB stands in for a test to catch what Verify reports.
type recordingTB struct {
	testing.TB
	errors, logs []string
}

func (r *recordingTB) Helper()           {}
func (r *recordingTB) Error(args ...any) { r.errors = append(r.errors, fmt.Sprint(args...)) }
func (r *recordingTB) Log(args ...any)   { r.logs = append(r.logs, fmt.Sprint(args...)) }
func (r *recordingTB) Fatalf(f string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(f, args...))
}

func TestVerify(t *testing.T) {
	r := &recordingTB{TB: t}
	archtest.Verify(r, project(t, "direction"))
	if len(r.errors) != 2 || !strings.HasPrefix(r.errors[0], "migrations/00001_init.sql:2: foreign key") || !strings.Contains(r.errors[1], "orders is created further down in this migration") {
		t.Errorf("errors: %q", r.errors)
	}
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], "flat module") {
		t.Errorf("notes are logged: %q", r.logs)
	}

	r = &recordingTB{TB: t}
	archtest.Verify(r, t.TempDir())
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "architecture check:") {
		t.Errorf("errors: %q", r.errors)
	}
}
