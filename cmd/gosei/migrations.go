package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/spf13/cobra"
)

// migrationsDir is the directory of the project's migrations, at its root.
const migrationsDir = "migrations"

// migrationsReady tells why a migration cannot be added to the project at
// dir, or returns nil when it can: the migrations of a project are in
// migrations/ at its root, handed to the database in main.go. A project
// without a database yet has nothing to be wrong.
func migrationsReady(dir, module string) error {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		return nil // no main.go: nothing to tell from
	}
	switch wired := importsPackage(main, module+"/"+migrationsDir); {
	case wired && !exists(filepath.Join(dir, migrationsDir)):
		return fmt.Errorf("main.go imports %s/%s, but the project has no %s/ directory: restore it, with the Go file that embeds the migrations", module, migrationsDir, migrationsDir)
	case !wired && projectDB(dir) != dbNone:
		return fmt.Errorf("main.go does not hand the migrations of the project to the database: "+
			"add data.WithMigrations(migrations.Files()) to data.New in main.go, with the package %s/ that embeds them (\"Migrations\" in the data guide, docs/data.md)", migrationsDir)
	}
	return nil
}

// importsPackage reports whether the Go source imports the package.
func importsPackage(src []byte, importPath string) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
	if err != nil {
		return bytes.Contains(src, []byte(`"`+importPath+`"`))
	}
	for _, imp := range file.Imports {
		if imp.Path.Value == `"`+importPath+`"` {
			return true
		}
	}
	return false
}

var migrationVersion = regexp.MustCompile(`^([0-9]+)_`)

// nextMigration is the file name of the next migration in the directory:
// the highest number there plus one, in five digits, then the name.
func nextMigration(dir, name string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	var highest uint64
	for _, entry := range entries {
		m := migrationVersion.FindStringSubmatch(entry.Name())
		if m == nil || entry.IsDir() {
			continue
		}
		if v, err := strconv.ParseUint(m[1], 10, 63); err == nil && v > highest {
			highest = v
		}
	}
	return fmt.Sprintf("%05d_%s.sql", highest+1, name), nil
}

// writeMigrationsPackage writes migrations/migrations.go, the package that
// embeds the migrations of the project, unless it is there already.
func writeMigrationsPackage(dir string, data templateData) error {
	file := filepath.Join(dir, migrationsDir, "migrations.go")
	if exists(file) {
		return nil
	}
	content, err := renderFile("templates/project", migrationsDir+"/migrations.go", data)
	if err != nil {
		return err
	}
	return writeFile(file, content)
}

// writeModuleMigration writes the first migration of a module — the table
// of its entity (template module.sql), or of the items of a pipeline
// (pipeline.sql) — into migrations/ of the project, numbered after the last
// one there, and returns its path relative to the project.
func writeModuleMigration(dir, template string, data templateData) (string, error) {
	content, err := renderFile("templates/migration", template, data)
	if err != nil {
		return "", err
	}
	if err := writeMigrationsPackage(dir, data); err != nil {
		return "", err
	}
	name, err := nextMigration(filepath.Join(dir, migrationsDir), "create_"+data.Name)
	if err != nil {
		return "", err
	}
	return path.Join(migrationsDir, name), writeNew(filepath.Join(dir, migrationsDir, name), content)
}

// writeNew writes a file that must not exist yet.
func writeNew(file string, content []byte) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

var migrationName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

const migrationSkeleton = `-- +goose Up

-- +goose Down
`

func newGenMigrationCommand(e env) *cobra.Command {
	return &cobra.Command{
		Use:   "migration <name>",
		Short: "Add the next numbered SQL migration to migrations/",
		Long: `Add the next numbered SQL migration to migrations/.

The project keeps its migrations in one sequence: the file gets the highest
number in migrations/ plus one, and an empty goose skeleton to fill in. A
migration without statements is never applied: it is applied at the first
start after you fill it in ("gosei dev" restarts on the save).

Never edit a migration that has been applied anywhere but on your machine:
add a new one. On your machine, "gosei migrate redo" applies the last one
again after an edit, and "gosei db reset" empties the database.`,
		Example: `  gosei gen migration add_status_to_orders`,
		Args:    cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			file, err := generateMigration(e.dir, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(e.stdout, file)
			return nil
		},
	}
}

// generateMigration writes the next migration of the project at dir and
// returns its path relative to the project.
func generateMigration(dir, name string) (string, error) {
	if !migrationName.MatchString(name) {
		return "", fmt.Errorf("migration name %q must be snake_case: lower-case letters and digits in words joined by underscores, starting with a letter, e.g. add_status_to_orders", name)
	}
	module, err := projectModulePath(dir)
	if err != nil {
		return "", err
	}
	if projectDB(dir) == dbNone {
		return "", errors.New(`the project has no database: add one with "gosei add db pgx" (or gorm), then add migrations`)
	}
	if err := migrationsReady(dir, module); err != nil {
		return "", err
	}
	file, err := nextMigration(filepath.Join(dir, migrationsDir), name)
	if err != nil {
		return "", err
	}
	rel := path.Join(migrationsDir, file)
	if err := writeNew(filepath.Join(dir, filepath.FromSlash(rel)), []byte(migrationSkeleton)); err != nil {
		return "", err
	}
	return rel, nil
}

// importsPackageFile reports whether the Go file imports the package.
func importsPackageFile(file, importPath string) bool {
	src, err := os.ReadFile(file)
	return err == nil && importsPackage(src, importPath)
}
