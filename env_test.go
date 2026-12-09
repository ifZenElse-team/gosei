package gosei_test

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
)

type notifierConfig struct {
	BaseURL string `doc:"base URL of the notifier"`
	Timeout string `default:"10s" doc:"total time of one call"`
}

type appConfig struct {
	App      gosei.Config
	Notifier notifierConfig `required:"BASE_URL"`
	Token    string         `secret:"true" doc:"signs the links"`
}

func load(t *testing.T, vars ...string) (*appConfig, error) {
	t.Helper()
	m := map[string]string{}
	for i := 0; i < len(vars); i += 2 {
		m[vars[i]] = vars[i+1]
	}
	var cfg appConfig
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) { v, ok := m[k]; return v, ok }))
	return &cfg, err
}

// routes stands for a command that reads none of the missing variables.
type routes struct{ ran bool }

func (r *routes) Name() string { return "api" }
func (r *routes) Commands() []gosei.Command {
	return []gosei.Command{{Name: "routes", Summary: "list the routes", Run: func(context.Context, io.Writer, []string) error {
		r.ran = true
		return nil
	}}}
}

func TestMissingVariablesRefuseServingNotCommands(t *testing.T) {
	cfg, err := load(t, "APP__NAME", "shop")
	if config.Missing(err) == nil {
		t.Fatalf("the notifier's base URL must be missing: %v", err)
	}
	var stderr strings.Builder
	r := &routes{}
	app := gosei.New(cfg.App, gosei.WithConfig(cfg, err), gosei.WithStdout(io.Discard), gosei.WithStderr(&stderr)).Use(r)

	if err := app.Execute(context.Background(), []string{"routes"}); err != nil || !r.ran {
		t.Fatalf("a command that needs none of the missing variables: %v, ran %v", err, r.ran)
	}
	if !strings.Contains(stderr.String(), "config.incomplete") || !strings.Contains(stderr.String(), "NOTIFIER__BASE_URL") {
		t.Errorf("the missing variables are not named in a warning:\n%s", stderr.String())
	}

	app = gosei.New(cfg.App, gosei.WithConfig(cfg, err)).Use(&routes{})
	err = app.Run(context.Background())
	var cfgErr *gosei.ConfigError
	if !errors.As(err, &cfgErr) || err.Error() != "configuration:\nNOTIFIER__BASE_URL is required" {
		t.Fatalf("serving: %v", err)
	}

	// Any other problem refuses the commands too.
	cfg, err = load(t, "APP__NAME", "shop", "NOTIFIER__BASE_URL", "http://n", "APP__SHUTDOWN_TIMEOUT", "soon")
	r = &routes{}
	app = gosei.New(cfg.App, gosei.WithConfig(cfg, err), gosei.WithStderr(io.Discard)).Use(r)
	if err := app.Execute(context.Background(), []string{"routes"}); !errors.As(err, &cfgErr) || r.ran {
		t.Fatalf("a value that does not parse: %v, ran %v", err, r.ran)
	}
}

func TestEnvWritesAndChecksTheExample(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(cfg any, args ...string) (string, error) {
		var out strings.Builder
		app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithConfig(cfg, nil), gosei.WithStdout(&out), gosei.WithStderr(io.Discard))
		err := app.Execute(context.Background(), append([]string{gosei.EnvCommand}, args...))
		return out.String(), err
	}
	var cfg appConfig

	out, err := run(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NOTIFIER__BASE_URL", "required", "TOKEN", "secret", "APP__SHUTDOWN_TIMEOUT", "15s"} {
		if !strings.Contains(out, want) {
			t.Errorf("the list does not show %q:\n%s", want, out)
		}
	}

	if _, err := run(&cfg, "--check"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("check without a file: %v", err)
	}

	// The values of the file are kept; the rest is written from the struct.
	if err := os.WriteFile(".env.example", []byte("APP__NAME=shop\nNOTIFIER__BASE_URL=http://127.0.0.1:18091 # local\nLEFTOVER=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(&cfg, "--check"); err == nil || !strings.Contains(err.Error(), "LEFTOVER") {
		t.Errorf("a variable no field reads: %v", err)
	}
	if _, err := run(&cfg, "--write"); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(".env.example")
	for _, want := range []string{
		"# application name, added to every log record; required\nAPP__NAME=shop\n",
		"# environment name, added to every log record\n# APP__ENV=local\n",
		"\n\n# base URL of the notifier; required\nNOTIFIER__BASE_URL=http://127.0.0.1:18091\n",
		"# signs the links; secret: never a real one here\n# TOKEN=\n",
	} {
		if !strings.Contains(string(written), want) {
			t.Errorf("the file lacks %q:\n%s", want, written)
		}
	}
	if strings.Contains(string(written), "LEFTOVER") {
		t.Errorf("a variable no field reads is kept:\n%s", written)
	}
	if out, err := run(&cfg, "--check"); err != nil || !strings.Contains(out, "up to date") {
		t.Errorf("check after write: %v %s", err, out)
	}
	var loaded struct {
		App      gosei.Config
		Notifier notifierConfig
	}
	if err := config.Load(&loaded, config.WithFiles(".env.example"), config.WithLookup(func(string) (string, bool) { return "", false })); err != nil || loaded.Notifier.BaseURL != "http://127.0.0.1:18091" {
		t.Errorf("the written file does not load back: %v %+v", err, loaded)
	}

	// A variable the struct gains makes the file out of date.
	var grown struct {
		appConfig
		Secret string `required:"true" secret:"true"`
	}
	if _, err := run(&grown, "--check"); err == nil || !strings.Contains(err.Error(), "SECRET") {
		t.Errorf("a new required variable: %v", err)
	}
}

func TestEnvWorksWithAConfigurationThatDoesNotLoad(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg, err := load(t, "APP__SHUTDOWN_TIMEOUT", "soon")
	app := gosei.New(cfg.App, gosei.WithConfig(cfg, err), gosei.WithStdout(io.Discard), gosei.WithStderr(io.Discard))
	if err := app.Execute(context.Background(), []string{"env", "--write"}); err != nil {
		t.Fatalf("env --write: %v", err)
	}
}
