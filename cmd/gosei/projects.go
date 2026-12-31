package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
)

// composeLabel is the label Docker Compose puts on everything that belongs
// to a project: containers, volumes, networks.
const composeLabel = "com.docker.compose.project"

// newComposeProject makes the Compose project name of a new project: the
// application name and a short random suffix. Compose would otherwise name
// the project after the directory, and a new project in a directory with a
// name used before would silently get the database volume of the old one.
func newComposeProject(app string) string {
	suffix := make([]byte, 3)
	if _, err := rand.Read(suffix); err != nil {
		panic(err) // the system has no randomness; nothing sensible to do
	}
	name := defaultComposeProject(app)
	if name == "" {
		name = "app"
	}
	return name + "-" + hex.EncodeToString(suffix)
}

// hasDatabaseInDocker reports whether Docker still holds the volume or a
// container of a Compose project; false also when Docker cannot be asked.
func hasDatabaseInDocker(ctx context.Context, e env, project string) bool {
	held, _ := databaseInDocker(ctx, e, project)
	return held
}

// databaseInDocker reports whether Docker still holds the volume or a
// container of a Compose project, and whether that is known: Docker that
// is installed but does not answer (not running) tells nothing. Without
// Docker installed, or without a Compose project, nothing is held.
func databaseInDocker(ctx context.Context, e env, project string) (held, known bool) {
	if project == "" || !e.has("docker") {
		return false, true
	}
	for _, args := range [][]string{
		{"volume", "ls", "--quiet", "--filter", "label=" + composeLabel + "=" + project},
		{"ps", "--all", "--quiet", "--filter", "label=" + composeLabel + "=" + project},
	} {
		var out bytes.Buffer
		if err := e.exec(ctx, command{dir: e.dir, name: "docker", args: args, stdout: &out, stderr: io.Discard}); err != nil {
			return false, false // Docker is not running: nothing can be said, nothing is claimed
		}
		if strings.TrimSpace(out.String()) != "" {
			return true, true
		}
	}
	return false, true
}

// removeDatabaseInDocker deletes the containers, the volume and the network
// of a Compose project. It needs only the name: the directory may be gone.
func removeDatabaseInDocker(ctx context.Context, e env, project string) error {
	var out bytes.Buffer
	err := e.exec(ctx, command{
		dir: e.dir, name: "docker",
		args:   []string{"compose", "--project-name", project, "down", "--volumes", "--remove-orphans"},
		stdout: &out, stderr: &out,
	})
	if err != nil {
		return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// leftoverDatabases finds development databases that an earlier project
// named app left in Docker: of projects the registry remembers whose
// directory is gone (or is the very directory being created), and of a
// project made before projects had their own Compose names, which Compose
// named after the directory.
func leftoverDatabases(ctx context.Context, e env, r *registry, app, target string) []string {
	if !e.has("docker") {
		return nil
	}
	candidates := map[string]bool{}
	live := map[string]bool{}
	for _, p := range r.Projects {
		if p.Path != target && exists(p.Path) {
			// Somebody's project, alive elsewhere.
			live[p.Compose], live[composeProject(p.Path)] = true, true
			continue
		}
		if p.Name == app && p.Compose != "" {
			candidates[p.Compose] = true
		}
	}
	candidates[defaultComposeProject(app)] = true

	var found []string
	for name := range candidates {
		if !live[name] && hasDatabaseInDocker(ctx, e, name) {
			found = append(found, name)
		}
	}
	return found
}

// offerLeftovers deals with the databases an earlier project of the same
// name left behind: asks whether to delete them when there is somebody to
// ask, and otherwise says that they exist and how to remove them. The new
// project has a Compose name of its own, so it never uses them either way.
func offerLeftovers(ctx context.Context, e env, u *ui, r *registry, app, target string, ask bool) {
	left := leftoverDatabases(ctx, e, r, app, target)
	if len(left) == 0 {
		return
	}
	remove := false
	if ask {
		remove = true
		err := askConfirm(e, &remove,
			"Delete the database left by an earlier project named "+app+"?",
			"Docker still holds it ("+strings.Join(left, ", ")+"). The new project gets a database of its own either way.",
			"Delete", "Keep")
		if err != nil {
			remove = false
		}
	}
	if !remove {
		u.skipped("Earlier database", "an earlier project named "+app+" left one in Docker, and it may still hold the port; delete it with: docker compose -p "+left[0]+" down --volumes")
		return
	}
	for _, name := range left {
		err := u.step("Deleting the database of the earlier project", "Deleted the database of the earlier project · "+name, func() (string, error) {
			return "", removeDatabaseInDocker(ctx, e, name)
		})
		if err != nil {
			u.note(err.Error())
		}
	}
}

func askConfirm(e env, value *bool, title, description, yes, no string) error {
	return ask(e, huh.NewConfirm().Title(title).Description(description).Affirmative(yes).Negative(no).Value(value))
}

// --- gosei list -------------------------------------------------------------

func newListCommand(e env) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the projects created on this machine",
		Long: `List the projects created on this machine: where each one is and what it
has. A project whose directory is gone but whose development database is
still in Docker is shown as such; "gosei remove" cleans it up — or only
forgets the project, when a copy of it that is still there (a git worktree,
a second clone) has the same database. One of which nothing is left is
forgotten.

Projects made by earlier versions appear after "gosei dev" or "gosei add"
has run in them once.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return listProjects(cmd.Context(), e, newUI(e))
		},
	}
}

func listProjects(ctx context.Context, e env, u *ui) error {
	r, err := loadRegistry(e)
	if err != nil {
		return err
	}
	u.intro("projects")

	states := forgetVanished(ctx, e, r)
	var rows [][3]string
	for _, p := range r.Projects {
		what := []string{}
		if p.Kind == kindService {
			what = append(what, kindLabel(p.Kind))
		}
		if p.DB != "" {
			what = append(what, databaseShort(p.DB))
		}
		if p.Frontend != "" {
			what = append(what, frontendLabel(p.Frontend))
		}
		if len(what) == 0 {
			what = append(what, "API only")
		}
		detail := strings.Join(what, ", ")
		switch states[p.Path] {
		case leftInDocker:
			detail = "the directory is gone, its database is still in Docker — gosei remove " + r.nameFor(p)
		case leftShared:
			detail = "the directory is gone; its database is also the one of " + pathsOf(r.sharing(p)) + " — gosei remove " + r.nameFor(p) + " only forgets the project"
		case leftUnknown:
			detail = "the directory is gone; Docker does not answer, so whether its database is left cannot be told"
		}
		rows = append(rows, [3]string{p.Name, shortPath(p.Path), detail})
	}
	if len(rows) == 0 {
		u.note("No projects yet. Create one with \"gosei new\".")
		return nil
	}
	u.places(rows)
	fmt.Fprintln(u.out)
	return nil
}

// What is left of a recorded project.
const (
	leftAll      = iota // its directory is there
	leftInDocker        // its directory is gone, its database is in Docker
	leftUnknown         // its directory is gone, and Docker does not answer
	leftShared          // its directory is gone, its database is one a live project has too
)

// forgetVanished drops from the registry, and saves, the projects of which
// nothing is left: no directory, nothing in Docker. Such a record points
// at nothing, so forgetting it deletes nothing; a project whose database
// is left — or may be, while Docker does not answer — is kept, being the
// one way to find that database. It returns what is left of each project
// it keeps, by path.
func forgetVanished(ctx context.Context, e env, r *registry) map[string]int {
	states := map[string]int{}
	changed := false
	for _, p := range append([]projectRecord(nil), r.Projects...) {
		if exists(p.Path) {
			states[p.Path] = leftAll
			continue
		}
		held, known := databaseInDocker(ctx, e, p.Compose)
		switch {
		case (held || !known) && len(r.sharing(p)) > 0:
			states[p.Path] = leftShared
		case held:
			states[p.Path] = leftInDocker
		case !known:
			states[p.Path] = leftUnknown
		default:
			r.drop(p.Path)
			changed = true
		}
	}
	if changed {
		_ = r.save()
	}
	return states
}

// sharing returns the other recorded projects whose directory is there and
// whose development database is the one of p. A git worktree or a second
// clone has the compose.yaml of the original, its name included, and so
// its containers and its volume: nothing may delete them on behalf of p
// while one of these is there. The name such a project was recorded with
// counts and the one its compose.yaml has now: rather too many than one too
// few.
func (r *registry) sharing(p projectRecord) []projectRecord {
	if p.Compose == "" {
		return nil
	}
	own, _ := os.Stat(p.Path)
	var found []projectRecord
	for _, other := range r.Projects {
		if other.Path == p.Path || other.Compose != p.Compose && composeProject(other.Path) != p.Compose {
			continue
		}
		info, err := os.Stat(other.Path)
		if err != nil || own != nil && os.SameFile(own, info) { // gone, or p by another path
			continue
		}
		found = append(found, other)
	}
	return found
}

func pathsOf(projects []projectRecord) string {
	paths := make([]string, len(projects))
	for i, p := range projects {
		paths[i] = shortPath(p.Path)
	}
	return joinAnd(paths)
}

// sharingWith returns the projects that have the database of the project
// at e.dir too.
func sharingWith(e env) []projectRecord {
	dir, err := filepath.Abs(e.dir)
	if err != nil {
		return nil
	}
	r, err := loadRegistry(e)
	if err != nil {
		return nil
	}
	return r.sharing(projectRecord{Path: dir, Compose: composeProject(dir)})
}

// noteSharedDatabase says that the project at e.dir has its database
// together with another one: migrations of one change it for both.
func noteSharedDatabase(e env, u *ui) {
	others := sharingWith(e)
	if len(others) == 0 {
		return
	}
	u.note("This project shares its database with " + pathsOf(others) + ": their " + composeFile + " has the same name (" + composeProject(e.dir) + ").")
	u.note("For a database of its own, change name: in " + composeFile + " and DATABASE__PORT in .env.")
}

// nameFor is how a command names a recorded project: by its name, or by its
// path when another project has the name too.
func (r *registry) nameFor(p projectRecord) string {
	for _, other := range r.Projects {
		if other.Name == p.Name && other.Path != p.Path {
			return shortPath(p.Path)
		}
	}
	return p.Name
}

// shortPath writes a path the way people do: relative to the home directory.
func shortPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.Join("~", rel)
		}
	}
	return path
}

// --- gosei remove -----------------------------------------------------------

func newRemoveCommand(e env) *cobra.Command {
	var yes, keepFiles bool
	cmd := &cobra.Command{
		Use:     "remove <name|path>",
		Aliases: []string{"rm"},
		Short:   "Delete a project and its development database",
		Long: `Delete a project created on this machine: its development database in
Docker — containers, volume, network — and its directory.

The command says exactly what it is about to delete and asks. Without a
terminal it requires --yes. With --keep-files only the database is deleted.

It deletes a directory only if it still is the project that was recorded:
a Go module with a main.go. Anything else is left alone.

A copy of the project — a git worktree, a second clone — has the same
database. While one that gosei knows is there, the database is kept, and
the command says whose it is.

A name shared by several projects deletes nothing: the command lists them
by path, and one is named by its path.`,
		Example: `  gosei remove shop
  gosei remove shop --keep-files     # only the database
  gosei remove ./old/shop --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return removeProject(cmd.Context(), e, newUI(e), args[0], yes, keepFiles)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	cmd.Flags().BoolVar(&keepFiles, "keep-files", false, "delete only the development database, keep the directory")
	return cmd
}

func removeProject(ctx context.Context, e env, u *ui, nameOrPath string, yes, keepFiles bool) error {
	r, err := loadRegistry(e)
	if err != nil {
		return err
	}
	// A project of which nothing is left is not a candidate: it would only
	// make a name ambiguous.
	states := forgetVanished(ctx, e, r)
	found := r.find(resolve(e, nameOrPath))
	if len(found) == 0 {
		found = r.find(nameOrPath)
	}
	switch len(found) {
	case 0:
		return fmt.Errorf("no project %q is recorded; \"gosei list\" shows the ones that are", nameOrPath)
	case 1:
	default:
		candidates := make([]string, len(found))
		for i, p := range found {
			candidates[i] = "\n  " + shortPath(p.Path)
			switch states[p.Path] {
			case leftInDocker:
				candidates[i] += "  (the directory is gone, its database is in Docker)"
			case leftShared:
				candidates[i] += "  (the directory is gone, its database is also the one of " + pathsOf(r.sharing(p)) + ")"
			case leftUnknown:
				candidates[i] += "  (the directory is gone)"
			}
		}
		return fmt.Errorf("several projects are named %q; name the one to remove by its path:%s", nameOrPath, strings.Join(candidates, ""))
	}
	p := found[0]

	here := exists(p.Path)
	if here && looksLikeProject(p) == nil {
		// What compose.yaml says now, not when the project was recorded.
		if now := composeProject(p.Path); now != "" {
			p.Compose = now
		}
	}
	others := r.sharing(p)
	database, known := databaseInDocker(ctx, e, p.Compose)
	deleteFiles := here && !keepFiles
	if deleteFiles {
		if err := looksLikeProject(p); err != nil {
			return err
		}
		for _, other := range others {
			if within(p.Path, other.Path) {
				return fmt.Errorf("nothing was deleted: %s holds another project, %s, a copy with the same database; remove that one first: gosei remove %s",
					shortPath(p.Path), shortPath(other.Path), shortPath(other.Path))
			}
		}
	}
	shared := len(others) > 0 && (database || !known)
	if shared {
		database = false // not this project's alone: never deleted with it
	}

	u.intro("remove " + p.Name)
	if deleteFiles {
		u.fact("Directory", shortPath(p.Path)+"  — deleted with everything in it")
	} else if here {
		u.fact("Directory", shortPath(p.Path)+"  — kept")
	} else {
		u.fact("Directory", shortPath(p.Path)+"  — already gone")
	}
	switch {
	case shared:
		u.fact("Database", "in Docker ("+p.Compose+")  — kept: it is also the database of "+pathsOf(others))
	case database:
		u.fact("Database", "in Docker ("+p.Compose+")  — deleted with all its data")
	case p.Compose != "" && !e.has("docker"):
		u.fact("Database", "cannot be checked: docker is not installed")
	case !known:
		u.fact("Database", "cannot be checked: Docker does not answer")
	default:
		u.fact("Database", "")
	}
	fmt.Fprintln(u.out)

	if !deleteFiles && !database {
		// Nothing to delete: only the record is dropped, when there is
		// nothing left for it to point at.
		if !here && !known && !shared {
			return errors.New("the directory is gone, and Docker does not answer, so whether the database of the project is left cannot be told; start Docker and run the command again")
		}
		if !here {
			r.drop(p.Path)
			_ = r.save()
			if shared {
				u.done("Forgot the project; the database is left alone")
			} else {
				u.done("Forgot the project: nothing of it is left")
			}
			return nil
		}
		if shared {
			u.note("Nothing was deleted. \"gosei db reset\" in one of the projects empties the database for all of them.")
			return nil
		}
		u.note("There is nothing to delete.")
		return nil
	}

	if !yes {
		if !e.interactive {
			return errors.New("\"gosei remove\" deletes data for good; pass --yes to confirm")
		}
		confirmed := false
		if err := askConfirm(e, &confirmed, "Delete "+p.Name+"?", "This cannot be undone.", "Delete", "Cancel"); err != nil {
			return err
		}
		if !confirmed {
			return errCancelled
		}
	}

	if database {
		err := u.step("Deleting the database", "Deleted the database", func() (string, error) {
			return "", removeDatabaseInDocker(ctx, e, p.Compose)
		})
		if err != nil {
			return err
		}
	}
	if deleteFiles {
		err := u.step("Deleting the directory", "Deleted "+shortPath(p.Path), func() (string, error) {
			return "", os.RemoveAll(p.Path)
		})
		if err != nil {
			return err
		}
	}
	if !exists(p.Path) {
		r.drop(p.Path)
		_ = r.save()
	}
	fmt.Fprintln(u.out)
	return nil
}

// within reports whether path is below dir.
func within(dir, path string) bool {
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// looksLikeProject guards the deletion of a directory: the record says a
// project is there, but records go stale. The directory is deleted only if
// it still is a Go module with a main.go, and is not somewhere a mistake
// would be a disaster.
func looksLikeProject(p projectRecord) error {
	home, _ := os.UserHomeDir()
	clean := filepath.Clean(p.Path)
	if clean == filepath.Dir(clean) || clean == filepath.Clean(home) || !filepath.IsAbs(clean) {
		return fmt.Errorf("refusing to delete %s", p.Path)
	}
	module, err := projectModulePath(p.Path)
	if err != nil || !exists(filepath.Join(p.Path, "main.go")) {
		return fmt.Errorf("%s does not look like the project that was recorded (no go.mod with main.go); delete it by hand if you mean it, or pass --keep-files to delete only the database", shortPath(p.Path))
	}
	if filepath.Base(module) != p.Name {
		return fmt.Errorf("%s holds the module %s, not the project %q that was recorded; delete it by hand if you mean it", shortPath(p.Path), module, p.Name)
	}
	return nil
}
