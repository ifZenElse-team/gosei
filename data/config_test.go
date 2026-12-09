package data_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/goseitest"
)

func load(t *testing.T, pairs ...string) (data.Config, error) {
	t.Helper()
	env := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		env[pairs[i]] = pairs[i+1]
	}
	var cfg struct{ Database data.Config }
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}))
	return cfg.Database, err
}

func TestConfig(t *testing.T) {
	cfg, err := load(t, "DATABASE__USER", "app", "DATABASE__PASSWORD", "p@ss/word", "DATABASE__NAME", "shop", "DATABASE__SSLMODE", "require")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.ConnString(), "postgres://app:p%40ss%2Fword@localhost:5432/shop?sslmode=require"; got != want {
		t.Errorf("ConnString = %q, want %q", got, want)
	}
	if !cfg.Migrate || cfg.MaxConns != 10 {
		t.Errorf("defaults: %+v", cfg)
	}

	cfg, err = load(t, "DATABASE__URL", "postgres://u:p@db:6432/x", "DATABASE__HOST", "ignored")
	if err != nil || cfg.ConnString() != "postgres://u:p@db:6432/x" {
		t.Errorf("the URL must win: %q, %v", cfg.ConnString(), err)
	}

	// A database that is not configured is not a problem of the shape: the
	// commands that need none run (routes, openapi); the start refuses it.
	cfg, err = load(t)
	if err != nil {
		t.Fatalf("an unconfigured database refused at load: %v", err)
	}
	app := goseitest.New()
	app.Use(data.New(cfg))
	if err := app.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "DATABASE__URL, or DATABASE__HOST, DATABASE__USER and DATABASE__NAME") {
		t.Errorf("an unconfigured database must be reported clearly at the start, got %v", err)
	}
	if _, err := load(t, "DATABASE__URL", "postgres://u:secret@db:x/%zz"); err == nil || !strings.HasPrefix(err.Error(), "DATABASE__URL is not a valid URL") || strings.Contains(err.Error(), "secret") {
		t.Errorf("an invalid URL: %v", err)
	}
}

func TestStartupErrorsDoNotLeakThePassword(t *testing.T) {
	for name, cfg := range map[string]data.Config{
		"nothing listens": {URL: "postgres://app:s3cr3t-pass@127.0.0.1:1/shop?sslmode=disable&connect_timeout=2"},
		"unparsable":      {URL: "postgres://app:s3cr3t-pass@127.0.0.1:port/shop"},
	} {
		t.Run(name, func(t *testing.T) {
			app := goseitest.New()
			app.Use(data.New(cfg))
			err := app.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "start db") {
				t.Fatalf("got %v", err)
			}
			if strings.Contains(err.Error(), "s3cr3t-pass") {
				t.Fatalf("the error exposes the password: %v", err)
			}
		})
	}
}

func TestUseBeforeStartPanicsWithAHint(t *testing.T) {
	db := data.New(data.Config{})
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "not started") || !strings.Contains(msg, "not from a constructor or Init") {
			t.Fatalf("got %q", msg)
		}
	}()
	db.Conn(context.Background())
}

type upperCase struct{ owner }

func (upperCase) Name() string { return "Orders-V2" }

func TestModuleNameMustFitATableName(t *testing.T) {
	app := goseitest.New()
	app.Use(data.New(data.Config{}), upperCase{accounts})
	err := app.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "becomes part of a table name") {
		t.Fatalf("got %v", err)
	}
}

// connectedCommand is a command that uses the database, as events status
// does.
type connectedCommand struct{ db *data.DB }

func (connectedCommand) Name() string { return "report" }

func (c connectedCommand) Commands() []gosei.Command {
	return []gosei.Command{{Name: "report", Summary: "reads the database", Run: func(ctx context.Context, out io.Writer, _ []string) error {
		return c.db.Connected(ctx, func(ctx context.Context) error {
			_, err := io.WriteString(out, "the report\n")
			return err
		})
	}}}
}

// A command's log shares the terminal with its result: connecting is not
// news there, as it is when the application starts.
func TestACommandDoesNotAnnounceTheConnection(t *testing.T) {
	db := data.New(datatest.Config(t))
	var stdout, stderr strings.Builder
	app := gosei.New(gosei.Config{Name: "shop"}, gosei.WithStdout(&stdout), gosei.WithStderr(&stderr))
	app.Use(db, connectedCommand{db})
	if err := app.Execute(context.Background(), []string{"report"}); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "the report\n" || strings.Contains(stderr.String(), "db.connected") {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}
