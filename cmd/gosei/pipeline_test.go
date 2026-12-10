package main

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pipelineFiles lists the files of internal/<name> of the project at root.
func pipelineFiles(t *testing.T, root, name string) []string {
	t.Helper()
	var files []string
	_ = filepath.WalkDir(filepath.Join(root, "internal", name), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files
}

// A project has no queue of jobs until the application adds one: the
// pipeline module is written, main.go is left alone, and the command says
// exactly what to add — for the storage of the project.
func TestGenPipelineModuleWithoutAQueue(t *testing.T) {
	for _, db := range []string{dbNone, dbPgx} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			if err := run(ctx, []string{"new", "--first-module", "hello", "shop", "--module", "example.com/acme/shop", "--db", db, "--frontend", "none", "--no-tidy", "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			main := read(t, filepath.Join(root, "main.go"))
			project, out := testEnv(root)
			if err := run(ctx, []string{"gen", "module", "delivery", "--pipeline"}, project); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			files := "internal/delivery/api.go internal/delivery/internal/core/repository.go internal/delivery/internal/core/service.go internal/delivery/internal/core/service_test.go internal/delivery/module.go"
			if got := strings.Join(pipelineFiles(t, root, "delivery"), " "); got != files {
				t.Errorf("files: %s", got)
			}
			if read(t, filepath.Join(root, "main.go")) != main {
				t.Error("main.go must not change without a queue to pass")
			}
			want := []string{
				`main.go was not changed (main.go declares no "queue" variable to pass to the module)`,
				`import "example.com/acme/shop/internal/delivery"`,
				"app.Use(queue)",
			}
			if db == dbNone {
				want = append(want, `import "github.com/ifzenelse-team/gosei/jobs"`, "queue := jobs.NewRunner(cfg.Jobs)", "delivery.New(queue),", "Jobs jobs.RunnerConfig")
				if exists(filepath.Join(root, "migrations")) {
					t.Error("a pipeline in memory has no migration")
				}
			} else {
				want = append(want, `import "github.com/ifzenelse-team/gosei/data/jobqueue"`, "queue := jobqueue.New(db, cfg.Jobs)", "delivery.New(db, queue),", "Jobs jobqueue.Config",
					"✔ Created migrations/00002_create_delivery.sql, the migration of its table")
				has(t, root, "migrations/00002_create_delivery.sql", "CREATE TABLE delivery (", "state      text        NOT NULL CHECK (state IN ('pending', 'done'))")
			}
			for _, w := range want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("the output lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

func TestGenPipelineModuleRefusesOtherShapes(t *testing.T) {
	dir := t.TempDir()
	e, out := testEnv(dir)
	ctx := context.Background()
	if err := run(ctx, []string{"new", "--first-module", "hello", "shop", "--frontend", "none", "--no-tidy", "--git=false"}, e); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	project, _ := testEnv(filepath.Join(dir, "shop"))
	for _, args := range [][]string{{"--bare"}, {"--grpc"}, {"--entity", "Note"}, {"--no-page"}} {
		err := run(ctx, append([]string{"gen", "module", "other", "--pipeline"}, args...), project)
		if err == nil || !strings.Contains(err.Error(), "--pipeline makes a module of jobs and a table") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if exists(filepath.Join(dir, "shop", "internal", "other")) {
		t.Error("a refused module must not be written")
	}
}

// wireQueue adds the queue of jobs to main.go and config.go of a generated
// project, as the command tells a person to.
func wireQueue(t *testing.T, root, db string) {
	t.Helper()
	queuePath, create, section := jobsPath, "queue := jobs.NewRunner(cfg.Jobs)", "Jobs jobs.RunnerConfig"
	if db != dbNone {
		queuePath, create, section = jobqueuePath, "queue := jobqueue.New(db, cfg.Jobs)", "Jobs jobqueue.Config"
	}
	edit := func(file string, replacements ...string) {
		t.Helper()
		src := read(t, filepath.Join(root, file))
		for i := 0; i < len(replacements); i += 2 {
			if !strings.Contains(src, replacements[i]) {
				t.Fatalf("%s has no %q", file, replacements[i])
			}
			src = strings.Replace(src, replacements[i], replacements[i+1], 1)
		}
		write(t, filepath.Join(root, file), src)
	}
	edit("main.go",
		"import (\n", "import (\n\t\""+queuePath+"\"\n",
		"\t// Modules are registered in dependency order", "\t"+create+"\n\n\t// Modules are registered in dependency order",
		"adds new modules above this line\n\t)\n", "adds new modules above this line\n\t)\n\n\tapp.Use(queue)\n",
	)
	edit("config.go",
		"import (\n", "import (\n\t\""+queuePath+"\"\n",
		"type Config struct {\n", "type Config struct {\n\t"+section+"\n",
	)
	if output, err := exec.Command("gofmt", "-w", filepath.Join(root, "main.go"), filepath.Join(root, "config.go")).CombinedOutput(); err != nil {
		t.Fatalf("gofmt: %v\n%s", err, output)
	}
}

// TestPipelineModulePassesItsTests is the end-to-end check of the pipeline
// module with every storage: in a project with a queue of jobs it is
// registered, and the project builds, is gofmt-clean, passes go vet and
// runs the tests of the module — through the queue and jobstest — and the
// architecture test.
func TestPipelineModulePassesItsTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	if os.Getenv("GOSEI_TEST_DATABASE_URL") == "" {
		t.Skip("GOSEI_TEST_DATABASE_URL is not set; skipping a test that needs PostgreSQL")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{dbNone, dbPgx, dbGorm} {
		t.Run(db, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			ctx := context.Background()
			if err := run(ctx, []string{"new", "--first-module", "hello", "shop", "--module", "example.com/acme/shop", "--db", db, "--frontend", "none", "--local", repo, "--git=false"}, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			root := filepath.Join(dir, "shop")
			wireQueue(t, root, db)
			project, out := testEnv(root)
			if err := run(ctx, []string{"gen", "module", "delivery", "--pipeline"}, project); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			registered := "delivery.New(queue),"
			if db != dbNone {
				registered = "delivery.New(" + constructorArg(db) + ", queue),"
			}
			has(t, root, "main.go", `"example.com/acme/shop/internal/delivery"`, registered)
			if db != dbNone {
				if got := migrationFiles(t, root); !slices.Equal(got, []string{"00001_create_hello.sql", "00002_create_delivery.sql", "migrations.go"}) {
					t.Errorf("migrations/: %v", got)
				}
			}

			goCmd := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("go", args...)
				cmd.Dir = root
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
				}
				return string(output)
			}
			goCmd("mod", "tidy")
			goCmd("vet", "./...")
			if unformatted := strings.TrimSpace(goCmd("fmt", "./...")); unformatted != "" {
				t.Errorf("generated files are not gofmt-ed: %s", unformatted)
			}
			result := goCmd("test", "-count=1", "-v", "./internal/delivery/...", ".")
			for _, want := range []string{"--- PASS: TestSubmittedItemsAreProcessed", "--- PASS: TestAnItemIsProcessedOnce", "--- PASS: TestAnUnknownItem", "--- PASS: TestArchitecture"} {
				if !strings.Contains(result, want) {
					t.Errorf("the output lacks %q", want)
				}
			}
			if strings.Contains(result, "SKIP") {
				t.Errorf("the tests of the pipeline did not all run:\n%s", result)
			}
		})
	}
}
