package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The registry is what the CLI remembers about the projects created on this
// machine: where each one is and which Compose project holds its
// development database. It is how "gosei list" shows them, how
// "gosei remove" cleans up after one, and how a new project learns that a
// database was left behind by an earlier one with its name.
//
// It lives in the configuration directory of the user ($GOSEI_HOME
// overrides the location). Losing it loses no data: it is rebuilt as
// projects are used.

type projectRecord struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	DB       string    `json:"db,omitempty"`
	Frontend string    `json:"frontend,omitempty"`
	Kind     string    `json:"kind,omitempty"`    // service; empty for an app
	Compose  string    `json:"compose,omitempty"` // Compose project of the development database
	Created  time.Time `json:"created"`
}

type registry struct {
	file     string
	Projects []projectRecord `json:"projects"`
}

// registryFile returns where the registry of e is kept.
func registryFile(e env) (string, error) {
	if e.home != "" {
		return filepath.Join(e.home, "projects.json"), nil
	}
	if home := os.Getenv("GOSEI_HOME"); home != "" {
		return filepath.Join(home, "projects.json"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "gosei", "projects.json"), nil
}

// loadRegistry reads the registry; one that does not exist yet is empty.
func loadRegistry(e env) (*registry, error) {
	file, err := registryFile(e)
	if err != nil {
		return nil, err
	}
	r := &registry{file: file}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, r); err != nil {
		// A registry that cannot be read is not worth failing a command
		// over: it only caches what the projects themselves say.
		return &registry{file: file}, nil
	}
	return r, nil
}

func (r *registry) save() error {
	sort.SliceStable(r.Projects, func(i, j int) bool { return r.Projects[i].Name < r.Projects[j].Name })
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.file, append(data, '\n'), 0o644)
}

// put records a project, replacing what was known about its path.
func (r *registry) put(p projectRecord) {
	for i, existing := range r.Projects {
		if existing.Path == p.Path {
			if p.Created.IsZero() {
				p.Created = existing.Created
			}
			r.Projects[i] = p
			return
		}
	}
	if p.Created.IsZero() {
		p.Created = time.Now().UTC().Truncate(time.Second)
	}
	r.Projects = append(r.Projects, p)
}

func (r *registry) drop(path string) {
	kept := r.Projects[:0]
	for _, p := range r.Projects {
		if p.Path != path {
			kept = append(kept, p)
		}
	}
	r.Projects = kept
}

// find returns the projects a name or a path refers to: a path names one
// project, a name may be shared by several.
func (r *registry) find(nameOrPath string) []projectRecord {
	abs, _ := filepath.Abs(nameOrPath)
	var found []projectRecord
	for _, p := range r.Projects {
		if p.Path == abs || p.Path == nameOrPath {
			return []projectRecord{p}
		}
		if p.Name == nameOrPath {
			found = append(found, p)
		}
	}
	return found
}

// remember records the project at dir, as it is now. Errors are ignored:
// the registry is a convenience and must never fail the command that feeds
// it.
func remember(e env, dir string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	state, err := inspectProject(abs)
	if err != nil {
		return
	}
	r, err := loadRegistry(e)
	if err != nil {
		return
	}
	record := projectRecord{Name: state.app, Path: abs, Compose: composeProject(abs)}
	if state.db != dbNone {
		record.DB = state.db
	}
	if state.frontend != feNone {
		record.Frontend = state.frontend
	}
	if state.kind == kindService {
		record.Kind = state.kind
	}
	r.put(record)
	_ = r.save()
}

var composeName = regexp.MustCompile(`(?m)^name:\s*["']?([A-Za-z0-9][A-Za-z0-9_-]*)["']?\s*$`)

// composeProject returns the name of the Compose project of the project at
// dir — what Docker labels its containers and volume with — or "" when it
// has no compose.yaml. Compose takes the name from the "name:" key and
// otherwise derives it from the directory.
func composeProject(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, composeFile))
	if err != nil {
		return ""
	}
	if m := composeName.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return defaultComposeProject(filepath.Base(dir))
}

// defaultComposeProject is the name Compose derives from a directory name:
// lower case, with everything but letters, digits, dashes and underscores
// removed, starting with a letter or a digit.
func defaultComposeProject(dir string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(dir) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return strings.TrimLeft(b.String(), "-_")
}
