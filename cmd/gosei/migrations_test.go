package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func migrationFiles(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, migrationsDir))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestNewWithADatabaseAndNoModule(t *testing.T) {
	for _, db := range []string{dbPgx, dbGorm} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			if err := run(context.Background(), []string{"new", "shop", "--db", db, "--first-module", "", "--no-tidy", "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			// The directory is there from the start, with the package that
			// embeds it and no migration yet.
			if got := migrationFiles(t, root); !slices.Equal(got, []string{"migrations.go"}) {
				t.Errorf("migrations/: %v", got)
			}
			has(t, root, "main.go", `"shop/migrations"`, "data.New(cfg.Database, data.WithMigrations(migrations.Files()))")
			if exists(filepath.Join(root, "internal")) {
				t.Error("no module was asked for")
			}
		})
	}
}

func TestGenModuleNumbersItsMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(ctx, []string{"new", "shop", "--db", "pgx", "--first-module", "", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")
	project, out := testEnv(root)

	// An empty directory: the first number.
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, project); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "Created migrations/00001_create_orders.sql, the migration of its table.") {
		t.Errorf("the output must name the migration:\n%s", out)
	}
	has(t, root, "migrations/00001_create_orders.sql", "CREATE TABLE orders", "DROP TABLE orders")

	// A gap, a file that is not a migration and a directory: the highest
	// number of a migration file counts.
	write(t, filepath.Join(root, "migrations", "00007_add_status.sql"), "-- +goose Up\n")
	write(t, filepath.Join(root, "migrations", "notes.txt"), "draft")
	write(t, filepath.Join(root, "migrations", "00099_old", "x.sql"), "")
	if err := run(ctx, []string{"gen", "module", "--resource", "people", "--entity", "Person"}, project); err != nil {
		t.Fatal(err)
	}
	has(t, root, "migrations/00008_create_people.sql", "CREATE TABLE people")
	has(t, root, "internal/people/handler_test.go", "datatest.DB(t, migrations.Files())")
	if exists(filepath.Join(root, "internal", "people", "migrations")) {
		t.Error("the module must carry no migrations of its own")
	}
}

func TestGenMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	e, out := testEnv(dir)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "gorm", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root := filepath.Join(dir, "shop")

	project, out := testEnv(root)
	if err := run(ctx, []string{"gen", "migration", "add_note_to_hello"}, project); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "migrations/00002_add_note_to_hello.sql" {
		t.Errorf("the command must print the path of the file: %q", got)
	}
	if got := read(t, filepath.Join(root, "migrations", "00002_add_note_to_hello.sql")); got != "-- +goose Up\n\n-- +goose Down\n" {
		t.Errorf("skeleton:\n%s", got)
	}
	project, out = testEnv(root)
	if err := run(ctx, []string{"gen", "migration", "v2"}, project); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "migrations/00003_v2.sql") {
		t.Errorf("numbering: %s", out)
	}

	for _, name := range []string{"AddNote", "add-note", "2fast", "add__note", "add_note_", "_add", "add note", "add_note.sql"} {
		if err := run(ctx, []string{"gen", "migration", name}, project); err == nil || !strings.Contains(err.Error(), "must be snake_case") {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if err := run(ctx, []string{"gen", "migration"}, project); err == nil {
		t.Error("a missing name must be an error")
	}

	// Without a database there is nothing to migrate.
	plain := filepath.Join(dir, "plain")
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "plain", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatal(err)
	}
	p, _ := testEnv(plain)
	if err := run(ctx, []string{"gen", "migration", "add_x"}, p); err == nil || !strings.Contains(err.Error(), `add one with "gosei add db pgx"`) {
		t.Errorf("without a database: %v", err)
	}
	if exists(filepath.Join(plain, migrationsDir)) {
		t.Error("a refused command must write nothing")
	}
}

// A migration is written only where the database gets it: main.go hands
// migrations/ to it, and the directory is there.
func TestMigrationsTheDatabaseDoesNotGetAreRefused(t *testing.T) {
	ctx := context.Background()

	// main.go does not hand the migrations to the database.
	root, _ := plainProject(t, "--db", "pgx")
	main := filepath.Join(root, "main.go")
	src := strings.Replace(read(t, main), ", data.WithMigrations(migrations.Files())", "", 1)
	write(t, main, strings.Replace(src, "\t\"example.com/acme/shop/migrations\"\n", "", 1))
	before := migrationFiles(t, root)
	e, _ := testEnv(root)
	for _, args := range [][]string{{"gen", "module", "--resource", "customers"}, {"gen", "module", "--pipeline", "customers"}, {"gen", "migration", "add_x"}} {
		err := run(ctx, args, e)
		if err == nil || !strings.Contains(err.Error(), "main.go does not hand the migrations of the project to the database") || !strings.Contains(err.Error(), "data.WithMigrations(migrations.Files())") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if after := migrationFiles(t, root); !slices.Equal(after, before) {
		t.Errorf("refused commands wrote migrations: %v", after)
	}
	if exists(filepath.Join(root, "internal", "customers")) {
		t.Error("a refused gen module must write nothing")
	}

	// main.go hands over a directory that is gone.
	dir := t.TempDir()
	ne, out := testEnv(dir)
	if err := run(ctx, []string{"new", "shop", "--db", "pgx", "--first-module", "", "--no-tidy", "--git=false"}, ne); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	root = filepath.Join(dir, "shop")
	if err := os.RemoveAll(filepath.Join(root, migrationsDir)); err != nil {
		t.Fatal(err)
	}
	e, _ = testEnv(root)
	if err := run(ctx, []string{"gen", "module", "--resource", "orders"}, e); err == nil || !strings.Contains(err.Error(), "has no migrations/ directory") {
		t.Errorf("got %v", err)
	}
}

func TestGenModuleWithADatabaseInAProjectWithoutOne(t *testing.T) {
	root, r := plainProject(t)
	e, out := r.env(root)
	if err := run(context.Background(), []string{"gen", "module", "--resource", "orders", "--db", "pgx"}, e); err != nil {
		t.Fatal(err)
	}
	// The module is written for the layout the project gets with a
	// database, and the user is told what main.go needs.
	has(t, root, "migrations/00001_create_orders.sql", "CREATE TABLE orders")
	has(t, root, "migrations/migrations.go", "func Files() fs.FS")
	for _, want := range []string{"app.Use(orders.New(db))", `import "example.com/acme/shop/migrations"`, "data.WithMigrations(migrations.Files())"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// Adding the database afterwards keeps the directory and wires it.
	e, out = r.env(root)
	if err := run(context.Background(), []string{"add", "db", "pgx", "--no-tidy"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	has(t, root, "main.go", "data.WithMigrations(migrations.Files())")
	has(t, root, "migrations/00001_create_orders.sql", "CREATE TABLE orders")
}

func TestAddDatabaseRefusesAForeignMigrationsDirectory(t *testing.T) {
	root, r := plainProject(t)
	write(t, filepath.Join(root, "migrations", "V1__init.sql"), "CREATE TABLE x ();")
	e, out := r.env(root)
	err := run(context.Background(), []string{"add", "db", "pgx", "--no-tidy"}, e)
	if err == nil || !strings.Contains(err.Error(), "migrations/ already exists") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if exists(filepath.Join(root, "compose.yaml")) || strings.Contains(read(t, filepath.Join(root, "main.go")), "data.New") {
		t.Error("a refused add db must change nothing")
	}
}
