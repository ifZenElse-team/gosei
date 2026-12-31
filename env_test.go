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

// --check names every difference with its variable, in one run: what
// --write would add, drop or rewrite.
func TestEnvCheckListsEveryDifference(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(cfg any, args ...string) (string, error) {
		var out strings.Builder
		app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithConfig(cfg, nil), gosei.WithStdout(&out), gosei.WithStderr(io.Discard))
		err := app.Execute(context.Background(), append([]string{gosei.EnvCommand}, args...))
		return out.String(), err
	}
	var cfg checkedConfig
	if _, err := run(&cfg, "--write"); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(".env.example")
	text := string(written)
	edit := func(old, new string) {
		t.Helper()
		if !strings.Contains(text, old) {
			t.Fatalf("the file lacks %q:\n%s", old, text)
		}
		text = strings.Replace(text, old, new, 1)
	}
	// Two variables removed, one no field reads, a description and a
	// default that changed, a value the configuration refuses, a variable
	// moved.
	edit("# header with the roles\n# GATEWAY__ROLES_HEADER=X-User-Roles\n", "# GATEWAY__ROLES_HEADER=X-Roles\n# header with the role\nGATEWAY__ROLE_HEADER=X-User-Role\n")
	edit("# environment name, added to every log record\n# APP__ENV=local\n", "")
	edit("# debug, info, warn or error\n# APP__LOG_LEVEL=info\n", "")
	edit("# json or text\n", "# json, or text\n")
	edit("# TRACKING__BASE_URL=\n", "TRACKING__BASE_URL=off\n")
	edit("# application name, added to every log record; required\nAPP__NAME=\n", "")
	text += "# application name, added to every log record; required\nAPP__NAME=\n"
	if err := os.WriteFile(".env.example", []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := run(&cfg, "--check")
	for _, want := range []string{
		".env.example is not what gosei env --write writes:",
		"TRACKING__BASE_URL is not an absolute http or https URL",
		"APP__ENV is missing",
		"APP__LOG_LEVEL is missing",
		`APP__LOG_FORMAT: the description changed to "json or text"`,
		`GATEWAY__ROLES_HEADER: the default changed from "X-Roles" to "X-User-Roles"`,
		"GATEWAY__ROLES_HEADER: the description changed",
		"GATEWAY__ROLE_HEADER is read by no field of the configuration",
		"APP__NAME is out of its place",
		"fix the values in .env.example, then run: gosei env --write",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v\ndoes not say %q", err, want)
		}
	}
	// One line per problem, the variable first.
	if err != nil && strings.Count(err.Error(), "\n  ") != 8 {
		t.Errorf("not one line per problem:\n%v", err)
	}

	// A value fixed: the hint is --write.
	text = strings.Replace(text, "TRACKING__BASE_URL=off\n", "# TRACKING__BASE_URL=\n", 1)
	if err := os.WriteFile(".env.example", []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(&cfg, "--check"); err == nil || strings.Contains(err.Error(), "TRACKING__BASE_URL") || !strings.HasSuffix(err.Error(), "update it with: gosei env --write") {
		t.Errorf("without a refused value: %v", err)
	}
	if _, err := run(&cfg, "--write"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(&cfg, "--check"); err != nil || !strings.Contains(out, "up to date") {
		t.Errorf("after --write: %v %s", err, out)
	}
	// Only the header changed.
	written, _ = os.ReadFile(".env.example")
	if err := os.WriteFile(".env.example", []byte("# Mine.\n"+string(written)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(&cfg, "--check"); err == nil || !strings.Contains(err.Error(), "the header, a comment of no variable or the blank lines between the sections differ") {
		t.Errorf("a changed header: %v", err)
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

// checkedConfig has a section whose Validate refuses a value, described by
// the application with doc.KEY and example.KEY.
type checkedConfig struct {
	App      gosei.Config
	Tracking checkedSection `doc.BASE_URL:"the analytics service; empty: tracking is off" example.BASE_URL:"http://analytics:8080"`
	Gateway  struct {
		RolesHeader string `default:"X-User-Roles" doc:"header with the roles"`
	}
}

type checkedSection struct {
	BaseURL string `doc:"base URL of the remote service"`
}

func (c *checkedSection) Validate() error {
	if c.BaseURL != "" && !strings.HasPrefix(c.BaseURL, "http") {
		return config.Invalid("BaseURL", "is not an absolute http or https URL")
	}
	return nil
}

func TestEnvRefusesWhatTheConfigurationRefuses(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		var out strings.Builder
		var cfg checkedConfig
		app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithConfig(&cfg, nil), gosei.WithStdout(&out), gosei.WithStderr(io.Discard))
		err := app.Execute(context.Background(), append([]string{gosei.EnvCommand}, args...))
		return out.String(), err
	}

	// The application's words for a variable of a framework section.
	if out, err := run(); err != nil || !strings.Contains(out, "the analytics service; empty: tracking is off; e.g. http://analytics:8080") {
		t.Errorf("the list: %v\n%s", err, out)
	}
	if _, err := run("--write"); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(".env.example")
	if !strings.Contains(string(written), "# the analytics service; empty: tracking is off; e.g. http://analytics:8080\n# TRACKING__BASE_URL=\n") {
		t.Errorf("the description of the application is not in the file:\n%s", written)
	}

	// A value the configuration refuses is never kept silently.
	invalid := strings.Replace(string(written), "# TRACKING__BASE_URL=\n", "TRACKING__BASE_URL=off\n", 1)
	if err := os.WriteFile(".env.example", []byte(invalid), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--write"}, {"--check"}} {
		_, err := run(args...)
		if err == nil || !strings.Contains(err.Error(), "TRACKING__BASE_URL is not an absolute http or https URL; e.g. http://analytics:8080") {
			t.Errorf("%v with an invalid value: %v", args, err)
		}
	}
	if now, _ := os.ReadFile(".env.example"); string(now) != invalid {
		t.Errorf("--write changed a file it refused:\n%s", now)
	}
}

func TestEnvChecksALocalConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		var out strings.Builder
		var cfg checkedConfig
		app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithConfig(&cfg, nil), gosei.WithStdout(&out), gosei.WithStderr(io.Discard))
		err := app.Execute(context.Background(), append([]string{gosei.EnvCommand}, args...))
		return out.String(), err
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".env.example", "APP__NAME=shop\nGATEWAY__ROLES_HEADER=X-User-Role\n")
	write(".env", "APP__LOG_LEVEL=loud\nTRACKING__BASE_URL=off\nGATEWAY__ROLE_HEADER=X-User-Role\nPOSTGRES_PASSWORD=x\nPATH_OF_SOMETHING=y\nAUTH__LOCAL_HTTP=true\n")
	_, err := run("--check", ".env")
	for _, want := range []string{
		"APP__NAME is required",
		`APP__LOG_LEVEL: invalid value "loud"`,
		"TRACKING__BASE_URL is not an absolute http or https URL",
		"GATEWAY__ROLE_HEADER is read by no field of the configuration",
		"GATEWAY__ROLES_HEADER is set in .env.example (X-User-Role) and not here",
		"AUTH__LOCAL_HTTP is read by no field of the configuration, which has no section AUTH",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v\ndoes not say %q", err, want)
		}
	}
	// Variables of other tools, outside the sections of the configuration,
	// are not its business.
	if err != nil && (strings.Contains(err.Error(), "POSTGRES_PASSWORD") || strings.Contains(err.Error(), "PATH_OF_SOMETHING")) {
		t.Errorf("a variable of another tool is reported: %v", err)
	}

	write(".env", "APP__NAME=shop\nGATEWAY__ROLES_HEADER=X-User-Role\nPOSTGRES_PASSWORD=x\n")
	if out, err := run("--check", ".env"); err != nil || !strings.Contains(out, ".env is a configuration of the application") {
		t.Errorf("a good .env: %v %s", err, out)
	}
	if _, err := run("--check", "missing.env"); err == nil {
		t.Error("a file that does not exist passed")
	}
}
