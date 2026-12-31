package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

// refusingPostgres is a PostgreSQL that refuses everybody with the given
// error, as a server does that belongs to another project. It returns its
// port.
func refusingPostgres(t *testing.T, code, message string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				size := make([]byte, 4)
				if _, err := io.ReadFull(conn, size); err != nil {
					return // only looked whether something answers
				}
				if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(size))-4); err != nil {
					return
				}
				body := "SFATAL\x00VFATAL\x00C" + code + "\x00M" + message + "\x00\x00"
				answer := binary.BigEndian.AppendUint32([]byte{'E'}, uint32(len(body)+4))
				_, _ = conn.Write(append(answer, body...))
			}()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// publishing answers "docker ps" for a port with one container.
func publishing(port, line string) func(c command) error {
	return func(c command) error {
		if strings.HasPrefix(c.String(), "docker ps --filter publish="+port+" ") {
			fmt.Fprintln(c.stdout, line)
		}
		return nil
	}
}

const wrongPassword = `password authentication failed for user "shop"`

// Another project's database answers on the port: gosei says so before the
// application is built, whose it is, and the ways out — and never the
// password.
func TestADatabaseOfAnotherProject(t *testing.T) {
	ctx := context.Background()
	port := refusingPostgres(t, "28P01", wrongPassword)
	other := t.TempDir()
	project := func(t *testing.T, r *recorder) env {
		e, _ := r.env(projectWithDatabase(t, port))
		write(t, filepath.Join(e.dir, "main.go"), "package main\n")
		write(t, filepath.Join(e.dir, ".env.local"), "DATABASE__PASSWORD=s3cret\n")
		e.home = t.TempDir()
		e.listening = func(int) bool { return false }
		reg := &registry{file: filepath.Join(e.home, "projects.json")}
		reg.put(projectRecord{Name: "books", Path: other, Compose: "books-3f9a2c"})
		if err := reg.save(); err != nil {
			t.Fatal(err)
		}
		return e
	}
	var n int
	if _, err := fmt.Sscan(port, &n); err != nil {
		t.Fatal(err)
	}
	want := `the PostgreSQL answering at 127.0.0.1:` + port + ` refuses this project: password authentication failed for user "shop"

It is not the database of this project, but the container books-3f9a2c-postgres-1 of the project books (` + shortPath(other) + `).
Either stop it:
  docker stop books-3f9a2c-postgres-1
or give the database of this project another port, in .env, and run the command again:
  DATABASE__PORT=` + fmt.Sprint(n+1) + `
If that server is the one you want, correct DATABASE__USER, DATABASE__PASSWORD and DATABASE__NAME in .env.`
	for _, args := range [][]string{{"dev"}, {"db", "up"}, {"db", "down"}, {"db", "psql"}, {"db", "reset", "--yes"}} {
		r := &recorder{onRun: publishing(port, "books-3f9a2c-postgres-1 books-3f9a2c")}
		err := run(ctx, args, project(t, r))
		if err == nil || err.Error() != want {
			t.Errorf("%v: got\n%v\nwant\n%s", args, err, want)
		}
		for _, call := range r.calls {
			if call != "docker compose ps --all --quiet" && !strings.HasPrefix(call, "docker ps ") {
				t.Errorf("%v ran %q", args, call)
			}
		}
	}

	for name, c := range map[string]struct {
		holder  string
		missing bool
		compose string
		want    []string
		not     string
	}{
		"a container of no project": {holder: "runner-dev-pg", want: []string{"but the container runner-dev-pg.\n", "docker stop runner-dev-pg"}},
		"another Compose project":   {holder: "crm-db-1 crm", want: []string{"the container crm-db-1 of the Compose project crm.\n"}},
		"no container": {want: []string{"No running container is known to publish that port", "a server started some other way",
			"lsof -nP -iTCP:" + port, "DATABASE__PORT="}, not: "docker stop"},
		"no Docker": {missing: true, want: []string{"No running container is known to publish that port"}, not: "docker stop"},
		"its own, created with other settings": {holder: "shop-1-postgres-1 shop-1", compose: "name: shop-1\nservices: {}\n",
			want: []string{"It is the database of this project (the container shop-1-postgres-1), created with other settings", "gosei db reset"}, not: "docker stop"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{missing: map[string]bool{"docker": c.missing}, onRun: publishing(port, c.holder)}
			e := project(t, r)
			if c.compose != "" {
				write(t, filepath.Join(e.dir, composeFile), c.compose)
			}
			err := ensureDatabase(ctx, e, newUI(e))
			if err == nil {
				t.Fatal("want an error")
			}
			for _, w := range append(c.want, wrongPassword) {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the message lacks %q:\n%v", w, err)
				}
			}
			if c.not != "" && strings.Contains(err.Error(), c.not) || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("got:\n%v", err)
			}
		})
	}
}

// What refuses the project and what says nothing about it.
func TestDatabaseRefusal(t *testing.T) {
	for code, refused := range map[string]bool{
		"28P01": true, "28000": true, "3D000": true, // password, role, database
		"57P03": false, "53300": false, // starting up, too many connections: the project may well be let in
	} {
		dir := projectWithDatabase(t, refusingPostgres(t, code, "the reason"))
		if got := databaseRefusal(context.Background(), dir); (got == "the reason") != refused {
			t.Errorf("%s: got %q", code, got)
		}
	}
	open, closed := ports(t)
	for _, port := range []string{open, closed} {
		if got := databaseRefusal(context.Background(), projectWithDatabase(t, port)); got != "" {
			t.Errorf("got %q", got)
		}
	}

	// A URL is followed like the fields, and its password stays inside.
	port := refusingPostgres(t, "3D000", `database "books" does not exist`)
	e, _ := (&recorder{}).env(projectWithDatabase(t, port))
	write(t, filepath.Join(e.dir, ".env"), "DATABASE__URL=postgres://shop:s3cret@127.0.0.1:"+port+"/books?sslmode=disable\n")
	err := ensureDatabase(context.Background(), e, newUI(e))
	if err == nil || !strings.Contains(err.Error(), `database "books" does not exist`) || !strings.Contains(err.Error(), "Correct DATABASE__URL") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v", err)
	}
}

// The values of .env are read as the application reads them: a password
// misread would look refused.
func TestEnvValue(t *testing.T) {
	for raw, want := range map[string]string{
		"": "", "plain": "plain", "a#b": "a#b", "a # note": "a", "a\t# note": "a",
		`"quoted"`: "quoted", `"quoted" # note`: "quoted", `"a \" # b"`: `a " # b`, `"a\\b\n"`: "a\\b\n",
		`'a\b' # note`: `a\b`, `'it # is'`: "it # is",
	} {
		if got := envValue(raw); got != want {
			t.Errorf("%s: got %q, want %q", raw, got, want)
		}
	}
}
