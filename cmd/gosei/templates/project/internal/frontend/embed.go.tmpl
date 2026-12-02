// Package frontend holds the built frontend of the project.
//
// The sources live in the frontend/ directory at the root of the project.
// Building them ("gosei build", or "npm run build" in frontend/) writes
// into dist/ here, and dist/ is embedded into the Go binary — so the binary
// is the whole product, and the HTTP server serves the pages itself.
//
// Before the first build dist/ holds only a placeholder. The server then
// serves the API alone; in development the pages come from the dev server
// of the frontend that "gosei dev" runs.
package frontend

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built frontend: the content of dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return sub
}
