package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnvExampleIsWhatTheConfigurationSays generates projects with every
// section of settings and checks that their .env.example is what the
// application writes from its Config — also after gosei add — and that
// the commands that need no setting run without them.
func TestEnvExampleIsWhatTheConfigurationSays(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects; skipped with -short")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	check := func(t *testing.T, root string) {
		t.Helper()
		project, _ := testEnv(root)
		var out bytes.Buffer
		project.stdout, project.stderr = &out, &out
		if err := run(ctx, []string{"env", "--check"}, project); err != nil {
			t.Fatalf("gosei env --check: %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "is up to date") {
			t.Errorf("gosei env --check:\n%s", out.String())
		}
	}

	for name, flags := range map[string][]string{
		"plain":   {},
		"all":     {"--db", dbPgx, "--frontend", feTemplates, "--auth", authSession, "--grpc", "--broker", brokerNATS, "--first-module", ""},
		"gateway": {"--db", dbGorm, "--auth", authGateway, "--port", "9191", "--db-port", "5544"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			args := append([]string{"new", "--first-module", "hello", "--resource", "shop", "--local", repo, "--git=false", "--no-install"}, flags...)
			if err := run(ctx, args, e); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			check(t, filepath.Join(dir, "shop"))
		})
	}

	t.Run("after gosei add", func(t *testing.T) {
		dir := t.TempDir()
		e, out := testEnv(dir)
		if err := run(ctx, []string{"new", "shop", "--local", repo, "--git=false", "--first-module", ""}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		root := filepath.Join(dir, "shop")
		for _, add := range [][]string{{"db", dbPgx}, {"auth", authSession}, {"broker", brokerNATS}} {
			project, out := testEnv(root)
			if err := run(ctx, append(append([]string{"add"}, add...), "--local", repo), project); err != nil {
				t.Fatalf("add %v: %v\n%s", add, err, out)
			}
			check(t, root)
		}
	})

	t.Run("a missing setting", func(t *testing.T) {
		dir := t.TempDir()
		e, out := testEnv(dir)
		if err := run(ctx, []string{"new", "--first-module", "hello", "--resource", "shop", "--local", repo, "--git=false"}, e); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		root := filepath.Join(dir, "shop")
		// The application needs a setting the developer has not set yet.
		config := read(t, filepath.Join(root, "config.go"))
		write(t, filepath.Join(root, "config.go"), strings.Replace(config, "\tWeb web.Config\n",
			"\tWeb web.Config\n\tNotifier struct {\n\t\tBaseURL string `required:\"true\" doc:\"base URL of the notifier\"`\n\t}\n", 1))

		project, _ := testEnv(root)
		var listed bytes.Buffer
		project.stdout, project.stderr = &listed, &listed
		if err := run(ctx, []string{"routes"}, project); err != nil {
			t.Fatalf("routes without the setting: %v\n%s", err, listed.String())
		}
		if !strings.Contains(listed.String(), "/v1/hello") || !strings.Contains(listed.String(), "NOTIFIER__BASE_URL") {
			t.Errorf("routes must run and name the missing setting:\n%s", listed.String())
		}

		listed.Reset()
		if err := run(ctx, []string{"env", "--check"}, project); err == nil || !strings.Contains(listed.String(), "NOTIFIER__BASE_URL") {
			t.Errorf("env --check with a new required setting: %v\n%s", err, listed.String())
		}
		listed.Reset()
		if err := run(ctx, []string{"env", "--write"}, project); err != nil {
			t.Fatalf("env --write: %v\n%s", err, listed.String())
		}
		example := read(t, filepath.Join(root, ".env.example"))
		if !strings.Contains(example, "# base URL of the notifier; required\nNOTIFIER__BASE_URL=\n") || !strings.Contains(example, "APP__NAME=shop\n") {
			t.Errorf(".env.example:\n%s", example)
		}
		if _, err := os.Stat(filepath.Join(root, ".env")); err != nil {
			t.Fatal(err)
		}
	})
}
