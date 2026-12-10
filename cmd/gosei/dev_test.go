package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAnnouncementHoldsTheBannerUntilTheAddress(t *testing.T) {
	var out bytes.Buffer
	a := newAnnouncement(&out)

	// The banner of a dev server, in the pieces and colours it arrives in.
	for _, chunk := range []string{
		"\n> shop-frontend@0.0.0 dev\n> vite\n\n",
		"\n  \x1b[32m\x1b[1mVITE\x1b[22m v8.4.0\x1b[39m  ready in 540 ms\n\n",
		"  \x1b[32m➜\x1b[39m  \x1b[1mLocal\x1b[22m:   \x1b[36mhttp://localhost:\x1b[1m5174\x1b[22m/\x1b[39m\n",
	} {
		select {
		case <-a.found:
			t.Fatalf("the address was found too early, before %q", chunk)
		default:
		}
		if _, err := a.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-a.found:
	default:
		t.Fatal("the address was not found")
	}
	// The port is the one the server chose, not the usual one.
	if a.url != "http://localhost:5174" {
		t.Errorf("url = %q", a.url)
	}

	// The rest of the banner comes right behind and is dropped with it…
	_, _ = a.Write([]byte("  ➜  Network: use --host to expose\n"))
	if out.Len() != 0 {
		t.Errorf("the banner must not be printed: %q", out.String())
	}
	// …and what the server says later is shown.
	a.mu.Lock()
	a.quietTil = time.Now().Add(-time.Second)
	a.mu.Unlock()
	_, _ = a.Write([]byte("11:20:01 [vite] hmr update /src/App.tsx\n"))
	if out.String() != "11:20:01 [vite] hmr update /src/App.tsx\n" {
		t.Errorf("got %q", out.String())
	}

	// Astro's banner, as astro 7 prints it: no colon after "Local", and the
	// lines before it come from Vite inside Astro.
	out.Reset()
	a = newAnnouncement(&out)
	for _, chunk := range []string{
		"\n> shop-frontend@0.0.0 dev\n> astro dev\n\n",
		"\x1b[2m12:11:52\x1b[22m \x1b[34m[vite]\x1b[39m connected.\n\x1b[2m12:11:52\x1b[22m \x1b[34m[types]\x1b[39m Generated \x1b[2m0ms\x1b[22m\n",
		"\x1b[2m12:11:52\x1b[22m \x1b[34m[vite]\x1b[39m Re-optimizing dependencies because lockfile has changed\n",
		"\x1b[42m\x1b[1m astro \x1b[22m\x1b[49m \x1b[32mv7.4.14\x1b[39m \x1b[2mready in\x1b[22m 70 \x1b[2mms\x1b[22m\n",
		"\x1b[2m┃\x1b[22m Local    \x1b[36mhttp://localhost:4322/\x1b[39m\n",
	} {
		select {
		case <-a.found:
			t.Fatalf("the address of Astro was found too early, before %q", chunk)
		default:
		}
		_, _ = a.Write([]byte(chunk))
	}
	select {
	case <-a.found:
	default:
		t.Fatal("the address of Astro was not found")
	}
	if a.url != "http://localhost:4322" {
		t.Errorf("url = %q", a.url)
	}
	_, _ = a.Write([]byte("\x1b[2m┃\x1b[22m Network  \x1b[2muse --host to expose\x1b[22m\n\x1b[2m12:11:52\x1b[22m \x1b[32mwatching for file changes...\x1b[39m\n"))
	if out.Len() != 0 {
		t.Errorf("the banner of Astro must not be printed: %q", out.String())
	}

	// A server that dies without an address: what it printed is the explanation.
	out.Reset()
	a = newAnnouncement(&out)
	_, _ = a.Write([]byte("error when starting dev server:\nError: Port 5173 is already in use\n"))
	a.release()
	_, _ = a.Write([]byte("more\n"))
	if !strings.Contains(out.String(), "Port 5173 is already in use") || !strings.HasSuffix(out.String(), "more\n") {
		t.Errorf("got %q", out.String())
	}
}

func TestDevBannerSaysWhereEverythingIs(t *testing.T) {
	project := func(compose bool) string {
		dir := t.TempDir()
		if compose {
			write(t, filepath.Join(dir, composeFile), "services: {}\n")
		}
		return dir
	}
	banner := func(dir string, state projectState, frontendURL string, l listening) string {
		e, out := testEnv(dir)
		devBanner(newUI(e), dir, state, frontendURL, l)
		return out.String()
	}
	check := func(got string, want, unwanted []string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("the banner lacks %q:\n%s", w, got)
			}
		}
		for _, u := range unwanted {
			if strings.Contains(got, u) {
				t.Errorf("the banner must not have %q:\n%s", u, got)
			}
		}
	}

	// Everything: a frontend, documentation, a database run by compose.
	dir := project(true)
	write(t, filepath.Join(dir, "frontend/src/pages/HomePage.vue"), "<template />\n")
	check(banner(dir, projectState{app: "shop", db: dbPgx, frontend: feVue}, "http://localhost:5174",
		listening{api: "http://127.0.0.1:9000", docs: true, db: "127.0.0.1:5544/shop_db"}),
		[]string{
			"Frontend       http://localhost:5174", "open this one in the browser; the page is frontend/src/pages/HomePage.vue",
			"API            http://127.0.0.1:9000",
			"API docs       http://127.0.0.1:9000/docs",
			"Database       PostgreSQL · 127.0.0.1:5544/shop_db", "gosei db psql opens it",
			"In another terminal",
			"gosei gen module <name>", "gosei routes", "gosei migrate status", "gosei build",
			"Saving a .go or .env file rebuilds and restarts the API. The frontend updates in place.",
			"Ctrl+C stops it all except the database, which keeps running (gosei db down).",
			"── log ──",
		},
		[]string{"gosei add"},
	)

	// A flat frontend generated before the skeleton: its start page is App.
	dir = project(false)
	write(t, filepath.Join(dir, "frontend", "src", "App.vue"), "<template></template>\n")
	check(banner(dir, projectState{app: "shop", db: dbNone, frontend: feVue}, "http://localhost:5173", listening{api: "http://127.0.0.1:9000"}),
		[]string{"the page is frontend/src/App.vue"}, []string{"HomePage"})

	// Astro: the page to edit is the start page of the site.
	dir = project(false)
	write(t, filepath.Join(dir, "frontend/src/pages/index.astro"), "---\n---\n")
	check(banner(dir, projectState{app: "site", db: dbNone, frontend: feAstro}, "http://localhost:4321", listening{api: "http://127.0.0.1:9000"}),
		[]string{"Frontend       http://localhost:4321", "open this one in the browser; the page is frontend/src/pages/index.astro", "one binary with the frontend inside"},
		[]string{"5173", "App."},
	)

	// Feature-Sliced Design: the start page is the page slice home.
	dir = project(false)
	write(t, filepath.Join(dir, "frontend/src/pages/home/ui/HomePage.svelte"), "<p></p>\n")
	check(banner(dir, projectState{app: "shop", db: dbNone, frontend: feSvelte, fsd: true}, "http://localhost:5173", listening{api: "http://127.0.0.1:9000"}),
		[]string{"the page is frontend/src/pages/home/ui/HomePage.svelte"},
		[]string{"App."},
	)

	// A start page the application replaced is not named.
	dir = project(false)
	check(banner(dir, projectState{app: "shop", db: dbNone, frontend: feReact, fsd: true}, "http://localhost:5173", listening{api: "http://127.0.0.1:9000"}),
		[]string{"Frontend       http://localhost:5173", "open this one in the browser"},
		[]string{"the page is", "HomePage"},
	)

	// The bare minimum: an API only, documentation off.
	dir = project(false)
	check(banner(dir, projectState{app: "api", db: dbNone, frontend: feNone}, "", listening{api: "http://127.0.0.1:8080"}),
		[]string{"API            http://127.0.0.1:8080", "gosei add", "add a database or a frontend", "Ctrl+C stops it all."},
		[]string{"Frontend ", "API docs", "Database ", "migrate", "gosei build", "updates in place", "keeps running"},
	)

	// A database nobody starts for us: nothing is promised about it.
	dir = project(false)
	got := banner(dir, projectState{app: "api", db: dbGorm, frontend: feNone}, "", listening{api: "http://127.0.0.1:8080", db: "db.internal:6432/shop"})
	check(got, []string{"Database       PostgreSQL · db.internal:6432/shop", "gosei add", "add a frontend", "Ctrl+C stops it all."}, []string{"gosei db psql", "keeps running"})

	// An application that has not said where it listens: no address is
	// guessed.
	got = banner(project(false), projectState{app: "api", db: dbNone, frontend: feNone}, "", listening{})
	check(got, []string{"has not logged web.listening", "In another terminal"}, []string{"API            ", "127.0.0.1", "8080"})
}

// The gRPC server logs its address before the HTTP server does, and the
// banner names it, with how to look at it.
func TestDevBannerNamesTheGRPCServer(t *testing.T) {
	dir := t.TempDir()
	e, out := testEnv(dir)
	u := newUI(e)
	log := newAppLog(func(l listening) {
		devBanner(u, dir, projectState{app: "shop", db: dbNone, frontend: feNone, grpc: true}, "", l)
	})
	stdout := log.writer(out)
	_, _ = stdout.Write([]byte(`{"time":"2026-12-03T10:00:00.000+01:00","level":"INFO","msg":"grpc.listening","address":"0.0.0.0:19090","reflection":true}` + "\n"))
	_, _ = stdout.Write([]byte(`{"time":"2026-12-03T10:00:00.001+01:00","level":"INFO","msg":"web.listening","address":"127.0.0.1:18090","docs":false}` + "\n"))
	for _, want := range []string{"API            http://127.0.0.1:18090", "gRPC           127.0.0.1:19090", "grpcurl -plaintext 127.0.0.1:19090 list", "gosei grpc-methods"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the banner lacks %q:\n%s", want, out)
		}
	}

	// Without reflection, the methods are listed by the application.
	e, out = testEnv(dir)
	log = newAppLog(func(l listening) { devBanner(newUI(e), dir, projectState{app: "shop", grpc: true}, "", l) })
	stdout = log.writer(out)
	_, _ = stdout.Write([]byte("time=2026-12-03T10:00:00.000+01:00 level=INFO msg=grpc.listening service=shop address=127.0.0.1:19091 reflection=false\n"))
	_, _ = stdout.Write([]byte("time=2026-12-03T10:00:00.001+01:00 level=INFO msg=web.listening service=shop address=127.0.0.1:18091 docs=false\n"))
	if !strings.Contains(out.String(), "gRPC           127.0.0.1:19091") || !strings.Contains(out.String(), "gosei grpc-methods lists the methods") {
		t.Errorf("the banner:\n%s", out)
	}
}

// The banner names the addresses the application logged, not those of
// .env: here the environment gave the application other ports.
func TestDevBannerTakesTheAddressesFromTheApplicationLog(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"text", []string{
			"time=2026-12-03T10:00:00.000+01:00 level=INFO msg=db.connected service=shop host=127.0.0.1 port=55433 database=shop max_conns=4\n",
			"time=2026-12-03T10:00:00.001+01:00 level=INFO msg=web.listening service=shop address=[::]:18090 docs=true\n",
		}},
		{"json", []string{
			`{"time":"2026-12-03T10:00:00.000+01:00","level":"INFO","msg":"db.connected","host":"127.0.0.1","port":55433,"database":"shop","max_conns":4}` + "\n",
			`{"time":"2026-12-03T10:00:00.001+01:00","level":"INFO","msg":"web.listening","address":"0.0.0.0:18090","docs":true}` + "\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, ".env"), "WEB__PORT=8080\nDATABASE__PORT=5432\n")
			e, out := testEnv(dir)
			u := newUI(e)
			log := newAppLog(func(l listening) { devBanner(u, dir, projectState{app: "shop", db: dbPgx, frontend: feNone}, "", l) })
			stdout := log.writer(out)

			// The first record arrives in two pieces; nothing is shown yet.
			first := tc.lines[0]
			_, _ = stdout.Write([]byte(first[:20]))
			_, _ = stdout.Write([]byte(first[20:]))
			if out.Len() != 0 {
				t.Fatalf("the log must wait for the banner, got:\n%s", out)
			}
			_, _ = stdout.Write([]byte(tc.lines[1]))
			select {
			case <-log.found:
			default:
				t.Fatal("web.listening was not found")
			}
			got := out.String()
			for _, want := range []string{
				"API            http://127.0.0.1:18090",
				"API docs       http://127.0.0.1:18090/docs",
				"Database       PostgreSQL · 127.0.0.1:55433/shop",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("the banner lacks %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "8080") {
				t.Errorf("no port is guessed:\n%s", got)
			}
			// The banner comes first, then the log, whole and in order.
			rule := strings.Index(got, "── log ──")
			if rule < 0 || strings.Index(got, "db.connected") < rule || !strings.HasSuffix(got, tc.lines[0]+tc.lines[1]) {
				t.Errorf("the log must follow the banner:\n%s", got)
			}
			_, _ = stdout.Write([]byte("later\n"))
			if !strings.HasSuffix(out.String(), "later\n") || strings.Count(out.String(), "── log ──") != 1 {
				t.Errorf("after the banner the log passes through:\n%s", out)
			}
		})
	}

	// An application that fails before it listens: what it printed is shown
	// at once; the banner waits for a start that listens.
	dir := t.TempDir()
	e, out := testEnv(dir)
	u := newUI(e)
	log := newAppLog(func(l listening) { devBanner(u, dir, projectState{app: "shop", db: dbNone, frontend: feNone}, "", l) })
	stdout := log.writer(out)
	_, _ = stdout.Write([]byte("level=ERROR msg=app.failed error=\"config: WEB__PORT: not a number\"\n"))
	log.release()
	if !strings.Contains(out.String(), "WEB__PORT: not a number") || strings.Contains(out.String(), "── log ──") {
		t.Errorf("got:\n%s", out)
	}
	_, _ = stdout.Write([]byte("level=INFO msg=web.listening address=127.0.0.1:18090 docs=false\n"))
	if !strings.Contains(out.String(), "API            http://127.0.0.1:18090") || strings.Contains(out.String(), "API docs") {
		t.Errorf("got:\n%s", out)
	}

	// One that runs without saying where: after the wait, the banner without
	// an address, then the log.
	out.Reset()
	log = newAppLog(func(l listening) { devBanner(u, dir, projectState{app: "shop", db: dbNone, frontend: feNone}, "", l) })
	stdout = log.writer(out)
	_, _ = stdout.Write([]byte("level=WARN msg=something\n"))
	log.giveUp()
	if got := out.String(); !strings.Contains(got, "has not logged web.listening") || !strings.HasSuffix(got, "level=WARN msg=something\n") {
		t.Errorf("got:\n%s", got)
	}
}

// Ctrl+C while gosei dev starts the database stops it with exit status 0:
// the interrupt is what the person asked for, not a failure — although
// the docker command it interrupted fails.
func TestDevInterruptedWhileStartingIsNotAFailure(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module example.com/shop\n")
	write(t, filepath.Join(dir, "main.go"), mainGo)
	write(t, filepath.Join(dir, "compose.yaml"), "services: {}\n")
	// A port nothing listens on: the database does not answer.
	write(t, filepath.Join(dir, ".env"), "DATABASE__NAME=shop\nDATABASE__HOST=127.0.0.1\nDATABASE__PORT=1\n")

	e, out := testEnv(dir)
	e.home = t.TempDir()
	e.lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	ctx, interrupt := context.WithCancel(context.Background())
	e.run = func(ctx context.Context, c command) error {
		if c.name != "docker" {
			t.Errorf("unexpected command %s", c)
			return nil
		}
		interrupt() // Ctrl+C while docker starts the database
		<-ctx.Done()
		return fmt.Errorf("%s: signal: interrupt", c)
	}
	if err := run(ctx, []string{"dev"}, e); err != nil {
		t.Errorf("an interrupted gosei dev must succeed, got %v\n%s", err, out)
	}
}

// An application that ends on its own — it exits, or is killed — after it
// listened is reported with how it ended and what gosei dev does next; one
// replaced by a new build, or stopped with gosei dev, is not.
func TestDevReportsAnApplicationThatEndsOnItsOwn(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for _, tc := range []struct {
		name, script, want string
		stop               bool
	}{
		{"exits", "exit 3", "exited on its own (exit status 3)", false},
		{"killed", "kill -9 $$", "exited on its own (signal: killed)", false},
		{"stopped", "exec sleep 30", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			e, out := testEnv(dir)
			u := newUI(e)
			log := newAppLog(func(listening) {})
			app := e
			var appOut bytes.Buffer
			app.stdout, app.stderr = log.writer(&appOut), log.writer(&appOut)
			p, err := start("sh", []string{"-c", "echo 'level=INFO msg=web.listening address=127.0.0.1:18090 docs=false'; " + tc.script}, app)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { awaitListening(context.Background(), u, log, p); close(done) }()
			if tc.stop {
				<-log.found
				p.stop()
			}
			<-done
			if p.running() {
				t.Error("the process still runs")
			}
			got := out.String()
			if tc.want == "" {
				if got != "" {
					t.Errorf("a stop asked for is not reported, got:\n%s", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) || !strings.Contains(got, "starts again at the next save") {
				t.Errorf("got:\n%s", got)
			}
		})
	}
}
