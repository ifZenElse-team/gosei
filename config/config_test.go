package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func env(pairs ...string) Option {
	m := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return WithLookup(func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	})
}

type httpSection struct {
	Host        string        `default:"0.0.0.0"`
	Port        int           `default:"8080"`
	ReadTimeout time.Duration `default:"10s"`
}

type dbSection struct {
	Host     string `required:"true" doc:"PostgreSQL host"`
	Password string `secret:"true"`
	SSLMode  string `env:"SSLMODE" default:"disable"`
}

type appConfig struct {
	HTTP     httpSection
	Database dbSection
	LogLevel slog.Level `default:"info"`
	Origins  []string
	Ratio    float64
	Debug    bool
	Workers  uint8
	Skipped  string `env:"-"`
	hidden   string
}

func TestLoadNamesDefaultsAndTypes(t *testing.T) {
	var cfg appConfig
	err := Load(&cfg, WithFiles(), env(
		"HTTP__PORT", "9090",
		"HTTP__READ_TIMEOUT", "1m30s",
		"DATABASE__HOST", "db",
		"DATABASE__PASSWORD", "s3cret",
		"DATABASE__SSLMODE", "require",
		"LOG_LEVEL", "warn",
		"ORIGINS", "https://a.example, https://b.example,",
		"RATIO", "0.25",
		"DEBUG", "true",
		"WORKERS", "4",
		"SKIPPED", "must not be read",
	))
	if err != nil {
		t.Fatal(err)
	}

	want := appConfig{
		HTTP:     httpSection{Host: "0.0.0.0", Port: 9090, ReadTimeout: 90 * time.Second},
		Database: dbSection{Host: "db", Password: "s3cret", SSLMode: "require"},
		LogLevel: slog.LevelWarn,
		Origins:  []string{"https://a.example", "https://b.example"},
		Ratio:    0.25,
		Debug:    true,
		Workers:  4,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got  %+v\nwant %+v", cfg, want)
	}
	_ = cfg.hidden
}

func TestLoadReportsAllProblemsAtOnce(t *testing.T) {
	var cfg appConfig
	err := Load(&cfg, WithFiles(), env(
		"HTTP__PORT", "eighty",
		"HTTP__READ_TIMEOUT", "10",
		"DEBUG", "yes please",
		"WORKERS", "300",
	))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{
		`HTTP__PORT: invalid int "eighty"`,
		`HTTP__READ_TIMEOUT: invalid duration "10"`,
		`DATABASE__HOST is required`,
		`DEBUG: invalid bool`,
		`WORKERS: invalid uint8 "300"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
}

func TestEmptyVariableCountsAsUnset(t *testing.T) {
	var cfg appConfig
	err := Load(&cfg, WithFiles(), env("HTTP__PORT", "", "DATABASE__HOST", ""))
	if err == nil || !strings.Contains(err.Error(), "DATABASE__HOST is required") {
		t.Fatalf("empty required variable must fail, got %v", err)
	}
	if cfg.HTTP.Port != 8080 {
		t.Fatalf("empty variable must fall back to the default, got %d", cfg.HTTP.Port)
	}
}

func TestFilesPrecedence(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, ".env")
	local := filepath.Join(dir, ".env.local")
	write(t, shared, "DATABASE__HOST=shared\nHTTP__PORT=1000\nHTTP__HOST=from-shared\n")
	write(t, local, "export DATABASE__HOST='local'\nHTTP__PORT=2000 # dev port\n")

	var cfg appConfig
	err := Load(&cfg,
		WithFiles(shared, local, filepath.Join(dir, "missing.env")),
		env("HTTP__PORT", "3000"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.Port != 3000 {
		t.Errorf("process environment must win, got port %d", cfg.HTTP.Port)
	}
	if cfg.Database.Host != "local" {
		t.Errorf("later file must override the earlier one, got %q", cfg.Database.Host)
	}
	if cfg.HTTP.Host != "from-shared" {
		t.Errorf("value present only in the first file is lost, got %q", cfg.HTTP.Host)
	}
	if _, leaked := os.LookupEnv("DATABASE__HOST"); leaked {
		t.Error("files must not be written into the process environment")
	}
}

func TestDotenvSyntax(t *testing.T) {
	got := map[string]string{}
	err := parseDotenv("\uFEFF# comment\n\n"+
		"PLAIN=value with spaces   \n"+
		"HASH=abc#def\n"+
		"COMMENTED=abc #def\n"+
		`DOUBLE="a # b\n\"c\"" # tail`+"\n"+
		"SINGLE='a\\n$b'\n"+
		"EMPTY=\n"+
		"URL=postgres://u:p@h/db?sslmode=disable\r\n", got)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PLAIN":     "value with spaces",
		"HASH":      "abc#def",
		"COMMENTED": "abc",
		"DOUBLE":    "a # b\n\"c\"",
		"SINGLE":    `a\n$b`,
		"EMPTY":     "",
		"URL":       "postgres://u:p@h/db?sslmode=disable",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	for _, bad := range []string{"NOEQUALS", "=value", `A="open`, "A='open", `A="x" y`, "A B=1"} {
		if err := parseDotenv(bad, map[string]string{}); err == nil {
			t.Errorf("%q must be rejected", bad)
		} else if !strings.HasPrefix(err.Error(), "1:") {
			t.Errorf("%q: error must start with the line number: %v", bad, err)
		}
	}
}

type limits struct {
	Min int `default:"1"`
	Max int `default:"10"`
}

func (l *limits) Validate() error {
	if l.Min > l.Max {
		return errors.New("LIMITS__MIN must not exceed LIMITS__MAX")
	}
	return nil
}

type validated struct {
	Limits limits
	Env    string `default:"local"`
}

func (v *validated) Validate() error {
	if v.Env != "local" && v.Env != "prod" {
		return errors.New("ENV must be local or prod")
	}
	return nil
}

func TestValidateRunsOnNestedAndRoot(t *testing.T) {
	var cfg validated
	if err := Load(&cfg, WithFiles(), env()); err != nil {
		t.Fatalf("defaults must be valid: %v", err)
	}

	err := Load(&cfg, WithFiles(), env("LIMITS__MIN", "50", "ENV", "moon"))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"LIMITS__MIN must not exceed", "ENV must be local or prod"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

// Limits is exported so that it can be embedded: unexported embedded
// structs are skipped.
type Limits = limits

// databaseSection embeds a section with a Validate of its own, the way an
// application embeds data.Config to add settings next to it.
type databaseSection struct {
	Limits
	Timezone string `default:"UTC"`
}

type ownValidate struct {
	Limits
	Timezone string `default:"UTC"`
}

func (o *ownValidate) Validate() error {
	if o.Timezone == "" {
		return errors.New("TIMEZONE is empty")
	}
	return errors.New("own check failed")
}

func TestValidateOfAnEmbeddedSectionRunsOnce(t *testing.T) {
	// The Validate of limits is promoted to databaseSection: it is the same
	// check, and its problem is reported once.
	var cfg struct{ Database databaseSection }
	err := Load(&cfg, WithFiles(), env("DATABASE__MIN", "50"))
	if err == nil {
		t.Fatal("want an error")
	}
	if n := strings.Count(err.Error(), "LIMITS__MIN must not exceed"); n != 1 {
		t.Errorf("reported %d times: %v", n, err)
	}

	// Embedded at the root, too.
	var root databaseSection
	err = Load(&root, WithFiles(), env("MIN", "50"))
	if err == nil || strings.Count(err.Error(), "LIMITS__MIN must not exceed") != 1 {
		t.Errorf("got %v", err)
	}

	// A struct with a Validate of its own keeps both checks.
	var own struct{ Database ownValidate }
	err = Load(&own, WithFiles(), env("DATABASE__MIN", "50"))
	if err == nil || strings.Count(err.Error(), "LIMITS__MIN must not exceed") != 1 || !strings.Contains(err.Error(), "own check failed") {
		t.Errorf("got %v", err)
	}
}

type base struct {
	Name string `required:"true"`
}

type withEmbedded struct {
	base
	Base  base `env:"-"`
	Named base `env:"SVC"`
}

func TestEmbeddedPrefixAndDescribe(t *testing.T) {
	// An unexported embedded struct is skipped entirely, like in encoding/json
	// for unexported non-struct fields; exported embedding is flattened.
	type Common struct {
		Region string `default:"eu" doc:"deployment region"`
	}
	type cfgT struct {
		Common
		Database dbSection
	}

	vars, err := Describe(&cfgT{}, WithPrefix("SHOP"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Var{
		{Name: "SHOP__REGION", Type: "string", Default: "eu", Doc: "deployment region"},
		{Name: "SHOP__DATABASE__HOST", Type: "string", Required: true, Doc: "PostgreSQL host"},
		{Name: "SHOP__DATABASE__PASSWORD", Type: "string", Secret: true},
		{Name: "SHOP__DATABASE__SSLMODE", Type: "string", Default: "disable"},
	}
	if !reflect.DeepEqual(vars, want) {
		t.Fatalf("got  %+v\nwant %+v", vars, want)
	}

	var cfg cfgT
	if err := Load(&cfg, WithFiles(), WithPrefix("SHOP"), env("SHOP__DATABASE__HOST", "db", "SHOP__REGION", "ru")); err != nil {
		t.Fatal(err)
	}
	if cfg.Region != "ru" || cfg.Database.Host != "db" {
		t.Fatalf("unexpected: %+v", cfg)
	}

	var e withEmbedded
	if err := Load(&e, WithFiles(), env("SVC__NAME", "x")); err != nil {
		t.Fatal(err)
	}
	if e.Named.Name != "x" || e.Base.Name != "" || e.Name != "" {
		t.Fatalf("unexpected: %+v", e)
	}
}

func TestRejectsBadDestinations(t *testing.T) {
	if err := Load(appConfig{}); err == nil {
		t.Error("non-pointer must be rejected")
	}
	if err := Load((*appConfig)(nil)); err == nil {
		t.Error("nil pointer must be rejected")
	}

	type unsupported struct {
		Tags map[string]string
	}
	err := Load(&unsupported{}, WithFiles(), env())
	if err == nil || !strings.Contains(err.Error(), "unsupported type map[string]string") {
		t.Errorf("unsupported field type must be reported, got %v", err)
	}

	type clash struct {
		ReadTimeout string
		Other       string `env:"READ_TIMEOUT"`
	}
	err = Load(&clash{}, WithFiles(), env())
	if err == nil || !strings.Contains(err.Error(), "both read READ_TIMEOUT") {
		t.Errorf("two fields reading one variable must be reported, got %v", err)
	}
}

func TestEnvName(t *testing.T) {
	for name, want := range map[string]string{
		"Port":         "PORT",
		"ReadTimeout":  "READ_TIMEOUT",
		"HTTP":         "HTTP",
		"HTTPPort":     "HTTP_PORT",
		"SSLMode":      "SSL_MODE",
		"MaxOpenConns": "MAX_OPEN_CONNS",
		"S3Bucket":     "S3_BUCKET",
		"UserID":       "USER_ID",
		"APIKeyV2":     "API_KEY_V2",
	} {
		if got := envName(name); got != want {
			t.Errorf("envName(%q) = %q, want %q", name, got, want)
		}
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
