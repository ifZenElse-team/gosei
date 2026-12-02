package main

import (
	"bytes"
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
	project := func(env string, compose bool) string {
		dir := t.TempDir()
		write(t, filepath.Join(dir, ".env"), env)
		if compose {
			write(t, filepath.Join(dir, composeFile), "services: {}\n")
		}
		return dir
	}
	banner := func(dir string, state projectState, frontendURL string) string {
		e, out := testEnv(dir)
		devBanner(newUI(e), dir, state, frontendURL)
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
	dir := project("WEB__HOST=0.0.0.0\nWEB__PORT=9000\nWEB__DOCS=true\nDATABASE__HOST=127.0.0.1\nDATABASE__PORT=5544\nDATABASE__USER=shop\nDATABASE__NAME=shop_db\n", true)
	check(banner(dir, projectState{app: "shop", db: dbPgx, frontend: feVue}, "http://localhost:5174"),
		[]string{
			"Frontend       http://localhost:5174", "open this one in the browser; the page is frontend/src/App.vue",
			"API            http://127.0.0.1:9000", // 0.0.0.0 is not an address to open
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

	// Astro: the page to edit is the start page of the site.
	dir = project("WEB__PORT=9000\n", false)
	check(banner(dir, projectState{app: "site", db: dbNone, frontend: feAstro}, "http://localhost:4321"),
		[]string{"Frontend       http://localhost:4321", "open this one in the browser; the page is frontend/src/pages/index.astro", "one binary with the frontend inside"},
		[]string{"5173", "App."},
	)

	// Feature-Sliced Design: the start page is the page slice home.
	dir = project("WEB__PORT=9000\n", false)
	check(banner(dir, projectState{app: "shop", db: dbNone, frontend: feSvelte, fsd: true}, "http://localhost:5173"),
		[]string{"the page is frontend/src/pages/home/ui/HomePage.svelte"},
		[]string{"App."},
	)

	// The bare minimum: an API only, documentation off.
	dir = project("WEB__PORT=8080\n", false)
	check(banner(dir, projectState{app: "api", db: dbNone, frontend: feNone}, ""),
		[]string{"API            http://127.0.0.1:8080", "gosei add", "add a database or a frontend", "Ctrl+C stops it all."},
		[]string{"Frontend ", "API docs", "Database ", "migrate", "gosei build", "updates in place", "keeps running"},
	)

	// A database nobody starts for us: nothing is promised about it.
	dir = project("WEB__PORT=8080\nDATABASE__URL=postgres://u:p@db.internal:6432/shop\n", false)
	got := banner(dir, projectState{app: "api", db: dbGorm, frontend: feNone}, "")
	check(got, []string{"Database       PostgreSQL · db.internal:6432", "gosei add", "add a frontend", "Ctrl+C stops it all."}, []string{"gosei db psql", "keeps running", "p@db"})
}
