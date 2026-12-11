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

// movingGuide is where the data guide tells how to move a project whose
// modules carry their own migrations to one migrations directory.
const movingGuide = `"Moving to one migrations directory" in the data guide (docs/data.md)`

// projectMigrations tells where the migrations of the project at dir live:
// true for migrations/ at the root, handed to the database in main.go;
// false for the layout in which every module with a database ships its own
// (projects generated before the migrations directory existed). A project
// without a database yet gets the directory. A project that has one half
// of the layout and not the other is an error: the CLI never mixes them.
func projectMigrations(dir, module string) (bool, error) {
	main, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		// No main.go: nothing to tell from; the layout of new projects.
		return true, nil
	}
	wired := importsPackage(main, module+"/"+migrationsDir)
	hasDir := exists(filepath.Join(dir, migrationsDir))
	switch {
	case wired && hasDir:
		return true, nil
	case wired:
		return false, fmt.Errorf("main.go imports %s/%s, but the project has no %s/ directory: restore it, with the Go file that embeds the migrations", module, migrationsDir, migrationsDir)
	case hasDir && projectDB(dir) != dbNone:
		return false, fmt.Errorf("the project has a %s/ directory, but main.go does not hand it to the database; "+
			"add data.WithMigrations(migrations.Files()) to data.New in main.go, as described in %s", migrationsDir, movingGuide)
	case projectDB(dir) != dbNone:
		return false, nil
	}
	return true, nil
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
// of its entity, or of the items of a pipeline, from the module templates
// in templateDir — into migrations/ of the project, numbered after the last
// one there, and returns its path relative to the project.
func writeModuleMigration(dir, templateDir string, data templateData) (string, error) {
	own := data
	own.ProjectMigrations = false
	own.IntoProjectMigrations = true
	content, err := renderFile(templateDir, "migrations/00001_create_"+data.Name+".sql", own)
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
	project, err := projectMigrations(dir, module)
	if err != nil {
		return "", err
	}
	if !project {
		return "", fmt.Errorf("the modules of this project carry their own migrations (internal/<name>/migrations/), "+
			"so there is no one sequence to add to: add the file to the module that owns the table, numbered after its last one, "+
			"or move the project to one migrations directory, as described in %s", movingGuide)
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
