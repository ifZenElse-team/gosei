// Package migrations holds the SQL migrations of shop: one sequence of
// numbered files for the whole project, in the goose format, applied in
// order when the application starts.
//
// Add one with "gosei gen migration <name>". Never edit a migration that
// has been applied anywhere: add a new one.
package migrations

import (
	"embed"
	"io/fs"
)

// The pattern is "*" rather than "*.sql" because a pattern must match a
// file, and a project starts without migrations. A file whose name does
// not start with a number, like this one, is not a migration.
//
//go:embed *
var files embed.FS

// Files returns the migrations, for data.WithMigrations in main.go and
// datatest.DB in the tests.
func Files() fs.FS { return files }
