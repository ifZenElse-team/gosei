package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// docker makes the recorder answer the questions put to Docker: which
// Compose projects still have a volume. Removing a project forgets it.
func docker(r *recorder, projects ...string) {
	alive := map[string]bool{}
	for _, p := range projects {
		alive[p] = true
	}
	label := regexp.MustCompile(`label=` + composeLabel + `=(\S+)`)
	r.onRun = func(c command) error {
		line := c.String()
		switch {
		case strings.HasPrefix(line, "docker volume ls"), strings.HasPrefix(line, "docker ps"):
			if m := label.FindStringSubmatch(line); m != nil && alive[m[1]] && c.stdout != nil {
				fmt.Fprintln(c.stdout, m[1]+"_postgres_data")
			}
		case strings.HasPrefix(line, "docker compose --project-name "):
			delete(alive, strings.Fields(line)[3])
		}
		return nil
	}
}

func withHome(t *testing.T, e env) env {
	t.Helper()
	e.home = t.TempDir()
	return e
}

func TestEveryProjectGetsADatabaseOfItsOwn(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	docker(r)
	e, out := r.env(dir)
	e = withHome(t, e)

	name := regexp.MustCompile(`(?m)^name: (shop-[0-9a-f]{6})$`)
	var names []string
	for range 2 {
		if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--no-tidy", "--git=false"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		m := name.FindStringSubmatch(read(t, filepath.Join(dir, "shop", composeFile)))
		if m == nil {
			t.Fatalf("compose.yaml must name its project:\n%s", read(t, filepath.Join(dir, "shop", composeFile)))
		}
		names = append(names, m[1])
		// The directory is deleted by hand, and the project created again.
		if err := os.RemoveAll(filepath.Join(dir, "shop")); err != nil {
			t.Fatal(err)
		}
	}
	if names[0] == names[1] {
		t.Errorf("a project created again in the same place must not get the database of the old one: both are %s", names[0])
	}
	if got := composeProject(dir); got != "" {
		t.Errorf("no compose.yaml, no Compose project: %q", got)
	}
}

func TestComposeProjectName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "My Shop_2")
	write(t, filepath.Join(dir, composeFile), "services: {}\n")
	// Without a name Compose derives one from the directory.
	if got := composeProject(dir); got != "myshop_2" {
		t.Errorf("derived name = %q", got)
	}
	write(t, filepath.Join(dir, composeFile), "# comment\nname: shop-a1b2c3\n\nservices: {}\n")
	if got := composeProject(dir); got != "shop-a1b2c3" {
		t.Errorf("explicit name = %q", got)
	}
	if a, b := newComposeProject("My-Shop"), newComposeProject("My-Shop"); a == b || !strings.HasPrefix(a, "my-shop-") {
		t.Errorf("names must be unique and start with the application name: %q, %q", a, b)
	}
}

func TestNewOffersToDeleteTheDatabaseOfAnEarlierProject(t *testing.T) {
	ctx := context.Background()

	// An earlier project named "shop", made before projects had their own
	// Compose names, left its database in Docker: Compose called it "shop".
	t.Run("without a terminal it is reported and kept", func(t *testing.T) {
		r := &recorder{}
		docker(r, "shop")
		e, out := r.env(t.TempDir())
		e = withHome(t, e)
		if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--no-tidy", "--git=false"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		r.ran(t)
		for _, want := range []string{"– Earlier database · an earlier project named shop left one in Docker", "docker compose -p shop down --volumes"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the output lacks %q:\n%s", want, out)
			}
		}
	})

	t.Run("in a terminal it asks, and deletes on yes", func(t *testing.T) {
		r := &recorder{}
		docker(r, "shop")
		e, out := r.env(t.TempDir())
		e = withHome(t, e)
		e.interactive, e.accessible = true, true
		// The wizard: kind, directory, module, database (pgx), its port,
		// authentication, frontend, gRPC, first module, HTTP port, git,
		// create; then the question about the earlier database.
		e.stdin = &lines{rest: []string{"", "shop", "", "2", "", "", "", "", "", "", "n", "", "y"}}
		if err := run(ctx, []string{"new", "--no-tidy"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		r.ran(t, "docker compose --project-name shop down --volumes --remove-orphans")
		for _, want := range []string{"Delete the database left by an earlier project named shop?", "✔ Deleted the database of the earlier project · shop"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the output lacks %q:\n%s", want, out)
			}
		}
	})

	t.Run("and keeps it on no", func(t *testing.T) {
		r := &recorder{}
		docker(r, "shop")
		e, out := r.env(t.TempDir())
		e = withHome(t, e)
		e.interactive, e.accessible = true, true
		e.stdin = &lines{rest: []string{"", "shop", "", "2", "", "", "", "", "", "", "n", "", "n"}}
		if err := run(ctx, []string{"new", "--no-tidy"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		r.ran(t)
		if !strings.Contains(out.String(), "– Earlier database") {
			t.Errorf("got:\n%s", out)
		}
	})

	t.Run("a project of that name alive elsewhere is not touched", func(t *testing.T) {
		// Somebody's project "shop" in another directory, with a database
		// the registry knows about, and a new "shop" created next to it.
		root := t.TempDir()
		r := &recorder{}
		docker(r)
		e, out := r.env(filepath.Join(root, "work"))
		e = withHome(t, e)
		if err := os.MkdirAll(e.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--no-tidy", "--git=false"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		first := composeProject(filepath.Join(e.dir, "shop"))
		docker(r, first) // …and its database is running

		other := e
		other.dir = filepath.Join(root, "other")
		if err := os.MkdirAll(other.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--no-tidy", "--git=false"}, other); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if strings.Contains(out.String(), "Earlier database") {
			t.Errorf("the database of a live project is not a leftover:\n%s", out)
		}
	})

	t.Run("nothing in Docker, nothing said", func(t *testing.T) {
		r := &recorder{}
		docker(r)
		e, out := r.env(t.TempDir())
		e = withHome(t, e)
		if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy", "--git=false"}, e); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "Earlier database") {
			t.Errorf("got:\n%s", out)
		}
	})
}

func TestListAndRemove(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	docker(r)
	e, out := r.env(dir)
	e = withHome(t, e)

	list := func() string {
		t.Helper()
		out.Reset()
		if err := run(ctx, []string{"list"}, e); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := list(); !strings.Contains(got, "No projects yet") {
		t.Errorf("got:\n%s", got)
	}

	for _, args := range [][]string{
		{"new", "shop", "--db", "gorm", "--frontend", "vue", "--no-tidy", "--no-install", "--git=false"},
		{"new", "api", "--no-tidy", "--git=false"},
	} {
		if err := run(ctx, args, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	got := list()
	for _, want := range []string{"api ", "API only", "shop ", "PostgreSQL · GORM, Vue", filepath.Join(dir, "shop")} {
		if !strings.Contains(got, want) && !strings.Contains(got, shortPath(filepath.Join(dir, "shop"))) {
			t.Errorf("the list lacks %q:\n%s", want, got)
		}
	}

	// A project is recorded with what it gains later.
	project := e
	project.dir = filepath.Join(dir, "api")
	if err := run(ctx, []string{"add", "db", "pgx", "--no-tidy"}, project); err != nil {
		t.Fatal(err)
	}
	if got := list(); !strings.Contains(got, "PostgreSQL · pgx") {
		t.Errorf("the list must follow the project:\n%s", got)
	}

	// The directory of "shop" is deleted by hand while its database runs.
	shopDB := composeProject(filepath.Join(dir, "shop"))
	docker(r, shopDB)
	if err := os.RemoveAll(filepath.Join(dir, "shop")); err != nil {
		t.Fatal(err)
	}
	if got := list(); !strings.Contains(got, "the directory is gone, its database is still in Docker — gosei remove shop") {
		t.Errorf("got:\n%s", got)
	}

	// Removing deletes data: it must be confirmed.
	r.calls = nil
	if err := run(ctx, []string{"remove", "shop"}, e); err == nil || !strings.Contains(err.Error(), "pass --yes to confirm") {
		t.Errorf("got %v", err)
	}
	r.ran(t)
	out.Reset()
	if err := run(ctx, []string{"remove", "shop", "--yes"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r.ran(t, "docker compose --project-name "+shopDB+" down --volumes --remove-orphans")
	for _, want := range []string{"already gone", "in Docker (" + shopDB + ")  — deleted with all its data", "✔ Deleted the database"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if got := list(); strings.Contains(got, "shop") {
		t.Errorf("a removed project must be forgotten:\n%s", got)
	}

	// A live project: its directory goes too — unless asked to keep it.
	r.calls = nil
	apiDB := composeProject(filepath.Join(dir, "api"))
	docker(r, apiDB)
	if err := run(ctx, []string{"remove", "api", "--keep-files", "--yes"}, e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "api", "main.go")); err != nil {
		t.Errorf("--keep-files must keep the directory: %v", err)
	}
	r.ran(t, "docker compose --project-name "+apiDB+" down --volumes --remove-orphans")

	// In a terminal the question names the project; "no" changes nothing.
	asked := e
	asked.interactive, asked.accessible = true, true
	asked.stdin = &lines{rest: []string{"n"}}
	out.Reset()
	if err := run(ctx, []string{"remove", filepath.Join(dir, "api")}, asked); err == nil || err.Error() != "cancelled" {
		t.Errorf("got %v", err)
	}
	if !strings.Contains(out.String(), "Delete api?") || !strings.Contains(out.String(), "deleted with everything in it") {
		t.Errorf("got:\n%s", out)
	}
	asked.stdin = &lines{rest: []string{"y"}}
	if err := run(ctx, []string{"remove", "api"}, asked); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "api")); err == nil {
		t.Error("the directory must be deleted")
	}
	if got := list(); !strings.Contains(got, "No projects yet") {
		t.Errorf("got:\n%s", got)
	}

	if err := run(ctx, []string{"remove", "nothing"}, e); err == nil || !strings.Contains(err.Error(), `no project "nothing" is recorded`) {
		t.Errorf("got %v", err)
	}
}

func TestRemoveDeletesOnlyWhatItRecorded(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	docker(r)
	e, out := r.env(dir)
	e = withHome(t, e)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	// The project was replaced by something else at the same path.
	root := filepath.Join(dir, "shop")
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "thesis.txt"), "three years of work")
	err := run(ctx, []string{"remove", "shop", "--yes"}, e)
	if err == nil || !strings.Contains(err.Error(), "does not look like the project that was recorded") {
		t.Fatalf("got %v", err)
	}
	if read(t, filepath.Join(root, "thesis.txt")) != "three years of work" {
		t.Fatal("somebody's files were deleted")
	}

	// A different Go project moved in.
	write(t, filepath.Join(root, "go.mod"), "module example.com/other\n")
	write(t, filepath.Join(root, "main.go"), "package main\n")
	err = run(ctx, []string{"remove", "shop", "--yes"}, e)
	if err == nil || !strings.Contains(err.Error(), "not the project") {
		t.Fatalf("got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "main.go")); statErr != nil {
		t.Fatal("somebody's project was deleted")
	}

	// Two projects with one name are told apart by path.
	e2 := e
	e2.dir = filepath.Join(dir, "second")
	if err := os.MkdirAll(e2.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--no-tidy", "--git=false"}, e2); err != nil {
		t.Fatal(err)
	}
	// From a directory where "shop" is not a path, the name is ambiguous.
	elsewhere := e
	elsewhere.dir = t.TempDir()
	if err := run(ctx, []string{"remove", "shop", "--yes"}, elsewhere); err == nil || !strings.Contains(err.Error(), "several projects are named") {
		t.Fatalf("got %v", err)
	}
	if err := run(ctx, []string{"remove", filepath.Join(dir, "second", "shop"), "--yes"}, e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "second", "shop")); err == nil {
		t.Error("the project named by its path must be deleted")
	}
}

func TestRegistrySurvivesGarbage(t *testing.T) {
	e, _ := testEnv(t.TempDir())
	e = withHome(t, e)
	write(t, filepath.Join(e.home, "projects.json"), "{ not json")
	if err := run(context.Background(), []string{"list"}, e); err != nil {
		t.Fatalf("an unreadable registry must not fail a command: %v", err)
	}
}

// Two projects named alike, one of them deleted by hand. What is left of
// the deleted one decides: nothing — it is forgotten, and the name means
// the other; its database in Docker — the name is ambiguous, the list and
// the refusal name each project by its path and say what is left of it,
// and nothing is deleted until one path is given.
func TestTwoProjectsWithOneName(t *testing.T) {
	ctx := context.Background()
	for _, left := range []string{"nothing", "a database"} {
		t.Run(left, func(t *testing.T) {
			dir := t.TempDir()
			r := &recorder{}
			docker(r)
			e, out := r.env(dir)
			e = withHome(t, e)
			for _, sub := range []string{"a", "b"} {
				project := e
				project.dir = filepath.Join(dir, sub)
				if err := os.MkdirAll(project.dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--no-tidy", "--git=false"}, project); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			deleted, kept := filepath.Join(dir, "a", "shop"), filepath.Join(dir, "b", "shop")
			deletedDB := composeProject(deleted)
			if left == "a database" {
				docker(r, deletedDB)
			}
			if err := os.RemoveAll(deleted); err != nil {
				t.Fatal(err)
			}
			elsewhere := e
			elsewhere.dir = t.TempDir()

			if left == "nothing" {
				// No "gosei list" in between: remove forgets it itself.
				out.Reset()
				if err := run(ctx, []string{"remove", "shop", "--yes"}, elsewhere); err != nil {
					t.Fatalf("the name means the one project left: %v\n%s", err, out)
				}
				if exists(kept) {
					t.Error("the project named must be deleted")
				}
				if reg, _ := loadRegistry(e); len(reg.Projects) != 0 {
					t.Errorf("the registry keeps %+v", reg.Projects)
				}
				return
			}

			out.Reset()
			if err := run(ctx, []string{"list"}, elsewhere); err != nil {
				t.Fatal(err)
			}
			if want := "its database is still in Docker — gosei remove " + shortPath(deleted); !strings.Contains(out.String(), want) {
				t.Errorf("the list must name the project by its path, %q:\n%s", want, out)
			}

			r.calls = nil
			err := run(ctx, []string{"remove", "shop", "--yes"}, elsewhere)
			if err == nil || !strings.Contains(err.Error(), `several projects are named "shop"; name the one to remove by its path:`) ||
				!strings.Contains(err.Error(), shortPath(deleted)+"  (the directory is gone, its database is in Docker)") ||
				!strings.Contains(err.Error(), "\n  "+shortPath(kept)) {
				t.Fatalf("got %v", err)
			}
			r.ran(t)
			if !exists(filepath.Join(kept, "main.go")) {
				t.Fatal("an ambiguous name must delete nothing")
			}

			r.calls = nil
			if err := run(ctx, []string{"remove", deleted, "--yes"}, elsewhere); err != nil {
				t.Fatal(err)
			}
			var removed []string
			for _, call := range r.calls {
				if strings.Contains(call, "docker compose") {
					removed = append(removed, call[strings.Index(call, "docker compose"):])
				}
			}
			if want := "docker compose --project-name " + deletedDB + " down --volumes --remove-orphans"; strings.Join(removed, "\n") != want {
				t.Errorf("removed %v, want %q", removed, want)
			}
			if !exists(filepath.Join(kept, "main.go")) {
				t.Fatal("the other project must survive")
			}
			out.Reset()
			if err := run(ctx, []string{"list"}, elsewhere); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), shortPath(deleted)) || !strings.Contains(out.String(), shortPath(kept)) {
				t.Errorf("got:\n%s", out)
			}
		})
	}
}

// Docker that does not answer tells nothing about the database of a
// deleted project: the project is kept in the list, said to be
// undecided, and is not forgotten by remove either.
func TestAProjectIsNotForgottenWhileDockerDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	r := &recorder{}
	docker(r)
	e, out := r.env(dir)
	e = withHome(t, e)
	if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--db", "pgx", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.RemoveAll(filepath.Join(dir, "shop")); err != nil {
		t.Fatal(err)
	}
	r.fail = map[string]string{"docker volume ls": "Cannot connect to the Docker daemon", "docker ps": "Cannot connect to the Docker daemon"}

	out.Reset()
	if err := run(ctx, []string{"list"}, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "the directory is gone; Docker does not answer, so whether its database is left cannot be told") {
		t.Errorf("got:\n%s", out)
	}
	err := run(ctx, []string{"remove", "shop", "--yes"}, e)
	if err == nil || !strings.Contains(err.Error(), "Docker does not answer") {
		t.Fatalf("got %v", err)
	}
	if reg, _ := loadRegistry(e); len(reg.Projects) != 1 {
		t.Fatalf("the project must be kept: %+v", reg.Projects)
	}

	// Docker answers again: nothing is left, and the project is forgotten.
	r.fail = nil
	out.Reset()
	if err := run(ctx, []string{"list"}, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No projects yet") {
		t.Errorf("got:\n%s", out)
	}
}
