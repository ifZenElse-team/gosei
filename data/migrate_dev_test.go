package data_test

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/goseitest"
)

// The skeleton "gosei gen migration" writes.
const skeleton = "-- +goose Up\n\n-- +goose Down\n"

func with(fsys fstest.MapFS, name, body string) fstest.MapFS {
	out := fstest.MapFS{}
	for n, f := range fsys {
		out[n] = f
	}
	out[name] = sql(body)
	return out
}

func logsOf(app *gosei.App, event string) []string {
	var out []string
	for _, l := range goseitest.Logs(app, "") {
		if strings.Contains(l, event) {
			out = append(out, l)
		}
	}
	return out
}

// migrate runs the migrate command of an application on the database of
// cfg, a development database (DATABASE__DEVELOPMENT).
func migrate(t *testing.T, cfg data.Config, fsys fs.FS, args ...string) (string, error) {
	t.Helper()
	cfg.Development = true
	return migrateIn(t, "local", cfg, fsys, args...)
}

// migrateIn runs the migrate command of an application with the APP__ENV.
func migrateIn(t *testing.T, env string, cfg data.Config, fsys fs.FS, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	cmd := gosei.New(gosei.Config{Name: "test", Env: env}, gosei.WithStdout(&out), gosei.WithLogger(goseitest.New().Logger()))
	cmd.Use(data.New(cfg, data.WithMigrations(fsys)))
	err := cmd.Execute(context.Background(), append([]string{"migrate"}, args...))
	return out.String(), err
}

// A migration without statements — just generated, not filled in yet — is
// never recorded as applied: filled in, it is applied at the next start.
func TestAnEmptyMigrationWaitsForItsStatements(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	start := func(fsys fs.FS) (*gosei.App, *data.DB) {
		t.Helper()
		db := data.New(cfg, data.WithMigrations(fsys))
		app := goseitest.New()
		app.Use(db)
		goseitest.Run(t, app)
		return app, db
	}

	empty := with(project, "00004_create_tokens.sql", "-- +goose Up\n-- +goose StatementBegin\n-- a comment\n-- +goose StatementEnd\n\n-- +goose Down\nDROP TABLE tokens;\n")
	app, db := start(empty)
	if got := scalar[int](t, db.Conn(ctx), "SELECT max(version_id) FROM gosei_migrations"); got != 3 {
		t.Errorf("version = %d, want 3: the migrations before the empty one are applied, the empty one is not", got)
	}
	if logs := logsOf(app, "db.migration.empty"); len(logs) != 1 || !strings.Contains(logs[0], "00004_create_tokens.sql") {
		t.Errorf("the start logged %q", logs)
	}
	if out, err := migrate(t, cfg, empty, "status"); err != nil || !strings.Contains(out, "pending, no statements yet") {
		t.Errorf("status: %v\n%s", err, out)
	}

	filled := with(project, "00004_create_tokens.sql", "-- +goose Up\nCREATE TABLE tokens (id int);\n\n-- +goose Down\nDROP TABLE tokens;\n")
	app, db = start(filled)
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('tokens') IS NOT NULL"); !got {
		t.Error("the migration filled in was not applied")
	}
	if logs := logsOf(app, "db.migration.empty"); len(logs) > 0 {
		t.Errorf("the start logged %q", logs)
	}
	// And it rolls back with its own Down.
	if out, err := migrate(t, cfg, filled, "down"); err != nil || !strings.Contains(out, "rolled back 00004_create_tokens.sql") {
		t.Errorf("down: %v\n%s", err, out)
	}

	// An empty migration with pending ones after it stops the start: they
	// cannot run before it, nor the application without them.
	blocked := with(with(project, "00004_create_tokens.sql", skeleton), "00005_more.sql", "-- +goose Up\nCREATE TABLE more (id int);\n")
	err := goseitest.New().Use(data.New(cfg, data.WithMigrations(blocked))).Run(ctx)
	for _, want := range []string{"00004_create_tokens.sql has no statements", "00005_more.sql", "write its statements, or delete the file"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}

	// The first migration of a fresh database may be the empty one.
	fresh := datatest.Config(t)
	only := fstest.MapFS{"00001_create_x.sql": sql(skeleton)}
	db = data.New(fresh, data.WithMigrations(only))
	a := goseitest.New()
	a.Use(db)
	goseitest.Run(t, a)
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('gosei_migrations') IS NULL OR NOT EXISTS (SELECT 1 FROM gosei_migrations WHERE version_id = 1)"); !got {
		t.Error("the empty first migration was recorded")
	}
}

// An applied migration edited afterwards — in development — is applied
// again with "migrate redo": the rollback runs the Down of the file as it
// was applied, which undoes what the database has, then the file is
// applied as it is now. "migrate down" does the same rollback.
func TestRedoAppliesAnEditedMigrationAgain(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	db := data.New(cfg, data.WithMigrations(project))
	app := goseitest.New()
	app.Use(db)
	goseitest.Run(t, app)

	// The edit adds a table, which the new Down drops: run against the
	// schema of the old file, that Down would fail.
	edited := with(project, "00003_add_status.sql", "-- +goose Up\nALTER TABLE orders ADD COLUMN status text NOT NULL DEFAULT 'new';\nCREATE TABLE orders_lines (id int);\n"+
		"-- +goose Down\nDROP TABLE orders_lines;\nALTER TABLE orders DROP COLUMN status;\n")
	restarted := goseitest.New()
	restarted.Use(data.New(cfg, data.WithMigrations(edited)))
	goseitest.Run(t, restarted)
	if logs := logsOf(restarted, "db.migration.changed"); len(logs) != 1 || !strings.Contains(logs[0], "gosei migrate redo") {
		t.Errorf("the start logged %q", logs)
	}

	out, err := migrate(t, cfg, edited, "redo")
	if err != nil || !strings.Contains(out, "project: rolled back 00003_add_status.sql (as it was applied) and applied it again") {
		t.Fatalf("redo: %v\n%s", err, out)
	}
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('orders_lines') IS NOT NULL"); !got {
		t.Error("the edited migration was not applied")
	}
	if out, _ := migrate(t, cfg, edited, "status"); strings.Contains(out, "changed") {
		t.Errorf("status after redo:\n%s", out)
	}

	// Edited again: down runs the recorded Down too.
	again := with(project, "00003_add_status.sql", "-- +goose Up\nSELECT 1;\n-- +goose Down\nDROP TABLE nothing_here;\n")
	out, err = migrate(t, cfg, again, "down")
	if err != nil || !strings.Contains(out, "rolled back 00003_add_status.sql (as it was applied)") {
		t.Fatalf("down: %v\n%s", err, out)
	}
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('orders_lines') IS NULL"); !got {
		t.Error("down did not run the Down of the file as it was applied")
	}

	if out, err := migrate(t, cfg, project, "up"); err != nil || strings.Contains(out, "pending") {
		t.Fatalf("up: %v\n%s", err, out)
	}

	// Redo of a migration that is empty now rolls it back only.
	if out, err := migrate(t, cfg, with(project, "00003_add_status.sql", skeleton), "redo"); err != nil || !strings.Contains(out, "it has no statements now, so it is not applied again") {
		t.Errorf("redo to empty: %v\n%s", err, out)
	}
}

// "migrate reset" lists what it drops and drops nothing without --yes;
// with it, it empties the database and applies every migration again.
func TestResetEmptiesTheDatabase(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	db := data.New(cfg, data.WithMigrations(project))
	app := goseitest.New()
	app.Use(db)
	goseitest.Run(t, app)
	if _, err := db.Pool().Exec(ctx, "CREATE TABLE made_by_hand (id int); CREATE SCHEMA reports; CREATE TABLE reports.daily (id int); UPDATE orders SET note = 'changed'"); err != nil {
		t.Fatal(err)
	}

	out, err := migrate(t, cfg, project, "reset")
	if err == nil || !strings.Contains(err.Error(), "nothing was dropped; pass --yes") {
		t.Errorf("reset without --yes: %v", err)
	}
	for _, want := range []string{"Database " + cfg.Name, "everything in schema public: gosei_migration_checksums, gosei_migrations, made_by_hand, orders",
		"Left alone", "schema reports: daily", "every migration is applied again"} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing lacks %q:\n%s", want, out)
		}
	}
	if got := scalar[string](t, db.Conn(ctx), "SELECT note FROM orders"); got != "changed" {
		t.Errorf("a reset without --yes changed the data: %q", got)
	}

	out, err = migrate(t, cfg, project, "reset", "--yes")
	if err != nil || !strings.Contains(out, "00003_add_status.sql") || strings.Contains(out, "pending") {
		t.Fatalf("reset: %v\n%s", err, out)
	}
	if got := scalar[string](t, db.Conn(ctx), "SELECT note FROM orders"); got != "first" {
		t.Errorf("after the reset: %q", got)
	}
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('made_by_hand') IS NULL"); !got {
		t.Error("the reset left objects of public behind")
	}
	// A schema the application does not use is not its to drop.
	if got := scalar[bool](t, db.Conn(ctx), "SELECT to_regclass('reports.daily') IS NOT NULL"); !got {
		t.Error("the reset dropped a schema outside the search_path of the application")
	}
}

// reset and redo destroy data: they refuse, before anything, a database
// that is not a development one — DATABASE__DEVELOPMENT not set, or
// APP__ENV other than local — with or without --yes.
func TestResetAndRedoRefuseOutsideDevelopment(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	db := data.New(cfg, data.WithMigrations(project))
	app := goseitest.New()
	app.Use(db)
	goseitest.Run(t, app)

	development := cfg
	development.Development = true
	for _, tc := range []struct {
		env string
		cfg data.Config
	}{{"local", cfg}, {"", cfg}, {"production", cfg}, {"production", development}, {"staging", development}} {
		for _, args := range [][]string{{"reset"}, {"reset", "--yes"}, {"redo"}} {
			out, err := migrateIn(t, tc.env, tc.cfg, project, args...)
			if err == nil || !strings.Contains(err.Error(), "refused: it destroys data") || !strings.Contains(err.Error(), "DATABASE__DEVELOPMENT=true") ||
				!strings.Contains(err.Error(), "Production data is never reset") {
				t.Errorf("APP__ENV=%q development=%t %v: %v", tc.env, tc.cfg.Development, args, err)
			}
			if strings.Contains(out, "Dropped") {
				t.Errorf("a refused %v listed the database:\n%s", args, out)
			}
		}
	}
	// Nothing changed: every migration applied, the rows there.
	if got := scalar[string](t, db.Conn(ctx), "SELECT status FROM orders"); got != "new" {
		t.Errorf("orders: %q", got)
	}
	if got := scalar[int](t, db.Conn(ctx), "SELECT max(version_id) FROM gosei_migrations"); got != 3 {
		t.Errorf("version = %d, want 3", got)
	}
	// down is the operator's rollback of a release: it is not refused.
	if out, err := migrateIn(t, "production", cfg, project, "down"); err != nil || !strings.Contains(out, "rolled back 00003_add_status.sql") {
		t.Errorf("down in production: %v\n%s", err, out)
	}
}

// A reviewed change of an applied migration is accepted: the difference is
// shown, and only with --yes the file is recorded as it is now — in any
// environment, for it touches the bookkeeping only. Without --yes nothing
// changes.
func TestAcceptAChangedMigration(t *testing.T) {
	cfg := datatest.Config(t)
	ctx := context.Background()
	start := func(fsys fs.FS) (*gosei.App, *data.DB) {
		t.Helper()
		db := data.New(cfg, data.WithMigrations(fsys))
		app := goseitest.New()
		app.Use(db)
		goseitest.Run(t, app)
		return app, db
	}
	run := func(fsys fs.FS, args ...string) (string, error) {
		t.Helper()
		return migrateIn(t, "production", cfg, fsys, args...)
	}
	const before = "-- +goose Up\nCREATE TABLE notes (\n    id int,\n    author uuid REFERENCES accounts (id),\n    body text\n);\n\n-- +goose Down\nDROP TABLE notes;\n"
	old := with(with(project, "00004_create_accounts.sql", "-- +goose Up\nCREATE TABLE accounts (id uuid PRIMARY KEY);\n"), "00005_create_notes.sql", before)
	edited := with(old, "00005_create_notes.sql", strings.Replace(before, " REFERENCES accounts (id)", "", 1))
	start(old)
	if out, err := run(old, "accept", "5", "--yes"); err != nil || !strings.Contains(out, "00005_create_notes.sql is the file that was applied: nothing to accept") {
		t.Errorf("an unchanged file: %v\n%s", err, out)
	}

	app, db := start(edited)
	if logs := logsOf(app, "db.migration.changed"); len(logs) != 1 || !strings.Contains(logs[0], "gosei migrate accept 5") {
		t.Errorf("the start logged %q", logs)
	}
	record := func() string {
		t.Helper()
		return scalar[string](t, db.Conn(ctx), "SELECT string_agg(version || sha256 || content || recorded_at, '|' ORDER BY version) FROM gosei_migration_checksums")
	}
	schema := func() string {
		t.Helper()
		return scalar[string](t, db.Conn(ctx), "SELECT string_agg(conname, ',' ORDER BY conname) FROM pg_constraint WHERE contype = 'f'")
	}
	recorded, keys := record(), schema()
	out, err := run(edited, "accept", "5")
	if err == nil || !strings.Contains(err.Error(), "nothing was recorded; pass --yes") {
		t.Errorf("without --yes: %v", err)
	}
	if want := "  …\n  CREATE TABLE notes (\n      id int,\n-     author uuid REFERENCES accounts (id),\n+     author uuid,\n      body text\n  );\n"; !strings.Contains(out, want) {
		t.Errorf("the difference:\n%s\nlacks:\n%s", out, want)
	}
	if record() != recorded {
		t.Error("without --yes the record changed")
	}
	for _, tc := range [][2]string{
		{"accept", "say which migration"}, {"accept notes", "say which migration"}, {"accept 9 --yes", "no file has the version 9"},
		{"accept 5 billing --yes", `no module "billing"`},
	} {
		if _, err := run(edited, strings.Fields(tc[0])...); err == nil || !strings.Contains(err.Error(), tc[1]) {
			t.Errorf("%s: %v", tc[0], err)
		}
	}
	pending := with(edited, "00006_more.sql", "-- +goose Up\nCREATE TABLE more (id int);\n")
	if _, err := run(pending, "accept", "6", "--yes"); err == nil || !strings.Contains(err.Error(), "not recorded as applied") {
		t.Errorf("a pending migration: %v", err)
	}
	if record() != recorded {
		t.Error("a refused accept changed the record")
	}

	if out, err := run(edited, "accept", "00005", "--yes"); err != nil || !strings.Contains(out, "accepted 00005_create_notes.sql") {
		t.Fatalf("with --yes: %v\n%s", err, out)
	}
	if schema() != keys {
		t.Error("accept changed the schema")
	}
	if out, err := run(edited, "status"); err != nil || strings.Contains(out, "changed") {
		t.Errorf("status: %v\n%s", err, out)
	}
	if app, _ := start(edited); len(logsOf(app, "db.migration.changed")) != 0 {
		t.Error("the change is still reported at the start")
	}
}
