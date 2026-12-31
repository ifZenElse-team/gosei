package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// portsEnv is an env with a registry of its own on a machine where only the
// given ports are listened on.
func portsEnv(t *testing.T, busy ...int) env {
	t.Helper()
	e, _ := (&recorder{}).env(t.TempDir())
	e.home = t.TempDir()
	e.listening = func(port int) bool {
		for _, b := range busy {
			if port == b {
				return true
			}
		}
		return false
	}
	return e
}

func newWithPorts(t *testing.T, e env, args ...string) string {
	t.Helper()
	var out strings.Builder
	e.stdout, e.stderr = &out, &out
	if err := run(context.Background(), append([]string{"new", "--yes", "--git=false", "--no-tidy"}, args...), e); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return out.String()
}

// Two projects created with the defaults share no port, and what a project
// gets is in every file that names it.
func TestTwoProjectsShareNoPort(t *testing.T) {
	e := portsEnv(t)
	first := newWithPorts(t, e, "shop", "--db", "pgx")
	if strings.Contains(first, "is used on this machine") || !strings.Contains(first, "127.0.0.1:5432  (PostgreSQL · pgx") {
		t.Errorf("the first project has the usual ports:\n%s", first)
	}
	second := newWithPorts(t, e, "runner", "--db", "gorm")
	for _, want := range []string{
		"HTTP port 8081: 8080 is used on this machine, by another project or a running program (--port to choose).",
		"Database port 5433: 5432 is used on this machine, by another project or a running program (--db-port to choose).",
		"http://127.0.0.1:8081", "127.0.0.1:5433  (PostgreSQL · GORM, in Docker by compose.yaml)",
	} {
		if !strings.Contains(second, want) {
			t.Errorf("the output lacks %q:\n%s", want, second)
		}
	}
	for file, want := range map[string][]string{
		".env": {"WEB__PORT=8081\n", "DATABASE__PORT=5433\n"}, ".env.example": {"WEB__PORT=8081\n", "DATABASE__PORT=5433\n"},
		composeFile: {"${DATABASE__PORT:-5433}:5432"}, "README.md": {"127.0.0.1:8081", "127.0.0.1:5433/runner"},
	} {
		has(t, filepath.Join(e.dir, "runner"), file, want...)
	}

	// The projects say what they use now, not what they were created with;
	// .env.local, which the application reads too, included.
	write(t, filepath.Join(e.dir, "runner", ".env.local"), "DATABASE__PORT=5434\n")
	third := newWithPorts(t, e, "mailer", "--db", "pgx")
	if !strings.Contains(third, "127.0.0.1:5433  (") {
		t.Errorf("5433 is free again:\n%s", third)
	}

	// A flag wins, whoever has the port; the other port keeps clear of it.
	given := newWithPorts(t, e, "given", "--db", "pgx", "--db-port", "5432", "--port", "5435")
	if strings.Contains(given, "is used on this machine") {
		t.Errorf("nothing to explain about ports given as flags:\n%s", given)
	}
	has(t, filepath.Join(e.dir, "given"), ".env", "WEB__PORT=5435\n", "DATABASE__PORT=5432\n")
}

func TestADefaultPortNothingListensOn(t *testing.T) {
	e := portsEnv(t, 5432, 5433, 8080)
	out := newWithPorts(t, e, "shop", "--db", "pgx")
	if !strings.Contains(out, "127.0.0.1:5434  (") || !strings.Contains(out, "http://127.0.0.1:8081") {
		t.Errorf("got:\n%s", out)
	}

	// Without a database its port is nobody's concern.
	if out := newWithPorts(t, e, "api"); strings.Contains(out, "Database port") {
		t.Errorf("got:\n%s", out)
	}

	// The database added later gets a free port as well; the flag wins.
	for _, c := range []struct {
		args []string
		port string
	}{{nil, "5435"}, {[]string{"--db-port", "5432"}, "5432"}} {
		name := "added" + c.port
		newWithPorts(t, e, name)
		in := e
		in.dir = filepath.Join(e.dir, name)
		if err := run(context.Background(), append([]string{"add", "db", "pgx", "--no-tidy"}, c.args...), in); err != nil {
			t.Fatal(err)
		}
		has(t, in.dir, ".env", "DATABASE__PORT="+c.port+"\n")
		has(t, in.dir, composeFile, "${DATABASE__PORT:-"+c.port+"}:5432")
	}
}

// The wizard suggests the free ports, and an empty answer keeps them.
func TestTheWizardSuggestsFreePorts(t *testing.T) {
	e := portsEnv(t, 5432, 8080)
	we, out := wizardEnv(e.dir, "1", "shop", "", "2", "", "", "", "", "", "n", "")
	we.home, we.listening, we.run, we.lookPath = e.home, e.listening, e.run, e.lookPath
	if err := run(context.Background(), []string{"new", "--no-tidy"}, we); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"PostgreSQL port [5433]", "✔ Database port  5433", "HTTP port [8081]", "✔ HTTP port      8081"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the wizard did not show %q:\n%s", want, out)
		}
	}
	has(t, filepath.Join(e.dir, "shop"), ".env", "WEB__PORT=8081\n", "DATABASE__PORT=5433\n")
}

// The listing says how the default is found and stays the same on every
// machine.
func TestTheListingOfThePorts(t *testing.T) {
	e := portsEnv(t, 5432, 8080)
	var out strings.Builder
	e.stdout = &out
	if err := run(context.Background(), []string{"new", "--choices", "--json"}, e); err != nil {
		t.Fatal(err)
	}
	var listing choicesListing
	if err := json.Unmarshal([]byte(out.String()), &listing); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, c := range listing.Choices {
		if usual := map[string]string{"port": "8080", "db-port": "5432"}[c.Name]; usual != "" {
			found++
			if c.Default == nil || *c.Default != usual || c.DefaultText != usual+", or the next port free on this machine" {
				t.Errorf("%s: %+v", c.Name, c)
			}
		}
	}
	if found != 2 {
		t.Errorf("%d ports in the listing", found)
	}
}
