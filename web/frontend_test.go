package web_test

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

func file(body string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(body)} }

var builtFrontend = fstest.MapFS{
	"index.html":            file("<!doctype html><title>app</title>"),
	"favicon.svg":           file("<svg/>"),
	"assets/index-a1b2.js":  file("console.log('app')"),
	"assets/index-c3d4.css": file("body{}"),
	"v1/notes/7":            file("a file that shadows nothing: routes win"),
}

func TestFrontendIsServedNextToTheAPI(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}}, web.WithFrontend(builtFrontend))
	browser := c.With("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")

	// The application itself.
	res := browser.Get("/").RequireStatus(http.StatusOK)
	if !strings.Contains(string(res.Body), "<title>app</title>") || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Errorf("GET /: %s %q", res.Header.Get("Content-Type"), res.Body)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("index.html must be revalidated, Cache-Control = %q", got)
	}

	// Files, with the right types; hashed assets are cached forever.
	for path, ctype := range map[string]string{
		"/assets/index-a1b2.js":  "text/javascript",
		"/assets/index-c3d4.css": "text/css",
		"/favicon.svg":           "image/svg+xml",
	} {
		res := c.Get(path).RequireStatus(http.StatusOK)
		if !strings.HasPrefix(res.Header.Get("Content-Type"), ctype) {
			t.Errorf("%s: Content-Type = %q, want %s", path, res.Header.Get("Content-Type"), ctype)
		}
		wantCache := "no-cache"
		if strings.HasPrefix(path, "/assets/") {
			wantCache = "public, max-age=31536000, immutable"
		}
		if got := res.Header.Get("Cache-Control"); got != wantCache {
			t.Errorf("%s: Cache-Control = %q, want %q", path, got, wantCache)
		}
	}

	// A client-side route survives a reload: the browser gets the application.
	// A build without 404.html is a single-page application, so even a
	// directory of it — /assets — is a route as far as the browser goes.
	for _, route := range []string{"/orders/42/edit", "/orders/", "/assets"} {
		res = browser.Get(route).RequireStatus(http.StatusOK)
		if !strings.Contains(string(res.Body), "<title>app</title>") || res.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: a navigation to a client-side route must get index.html, got %q", route, res.Body)
		}
	}

	// The API is untouched, and wins over a file with the same path.
	var got note
	c.Get("/v1/notes/7").RequireStatus(http.StatusOK).JSON(&got)
	if got.ID != 7 {
		t.Errorf("the API route must win over a file: %+v", got)
	}
	c.Get(web.PathReady).RequireStatus(http.StatusOK)

	// What does not exist is still reported honestly, in the usual shape:
	// to a program asking for an unknown path, and for a missing asset even
	// to a browser.
	for name, res := range map[string]*webtest.Response{
		"unknown API path for a program": c.Get("/v1/nothing"),
		"missing asset for a browser":    browser.Get("/assets/gone-ffff.js"),
		"wrong method":                   browser.Post("/orders/42/edit", nil),
		"path traversal":                 browser.Get("/..%2f..%2fetc/passwd.txt"),
	} {
		if res.Status != http.StatusNotFound && res.Status != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, body %s", name, res.Status, res.Body)
			continue
		}
		if !strings.HasPrefix(res.Header.Get("Content-Type"), web.ProblemContentType) {
			t.Errorf("%s: an error must be a problem, got %q", name, res.Header.Get("Content-Type"))
		}
	}

	// HEAD answers like GET, without a body.
	head := browser.Do(http.MethodHead, "/", nil).RequireStatus(http.StatusOK)
	if len(head.Body) != 0 || head.Header.Get("Content-Length") == "" {
		t.Errorf("HEAD /: body %q, Content-Length %q", head.Body, head.Header.Get("Content-Length"))
	}
}

// builtSite is what Astro builds: a page per directory, a page for what does
// not exist, and hashed files under _astro/.
var builtSite = fstest.MapFS{
	"index.html":              file("<!doctype html><title>home</title>"),
	"about/index.html":        file("<!doctype html><title>about</title>"),
	"guide/start/index.html":  file("<!doctype html><title>start</title>"),
	"404.html":                file("<!doctype html><title>not found</title>"),
	"favicon.svg":             file("<svg/>"),
	"_astro/index.e5f6.css":   file("body{}"),
	"_astro/page.a7b8.js":     file("console.log('page')"),
	"v1/notes/7/index.html":   file("a page that shadows nothing: routes win"),
	".gitkeep":                file(""),
	"assets/logo-0000.svg":    file("<svg/>"),
	"downloads/report.pdf":    file("%PDF-"),
	"downloads/old/index.htm": file("not an index.html"),
}

func TestMultiPageSiteIsServedPageByPage(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}}, web.WithFrontend(builtSite))
	browser := c.With("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")

	// Every page is its directory's index.html, with or without the slash,
	// for a browser and for a program alike: it is a file that exists.
	for path, title := range map[string]string{
		"/":             "home",
		"/index.html":   "home",
		"/about":        "about",
		"/about/":       "about",
		"/guide/start":  "start",
		"/guide/start/": "start",
	} {
		for who, client := range map[string]*webtest.Client{"browser": browser, "program": c} {
			res := client.Get(path).RequireStatus(http.StatusOK)
			if !strings.Contains(string(res.Body), "<title>"+title+"</title>") || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
				t.Errorf("%s, %s: %s %q, want the %s page", path, who, res.Header.Get("Content-Type"), res.Body, title)
			}
			if got := res.Header.Get("Cache-Control"); got != "no-cache" {
				t.Errorf("%s: a page must be revalidated, Cache-Control = %q", path, got)
			}
		}
	}

	// A page that does not exist is the site's own 404 page, with the
	// status that says so — not the start page with 200.
	for _, path := range []string{"/nothing", "/about/nothing", "/guide", "/guide/"} {
		res := browser.Get(path).RequireStatus(http.StatusNotFound)
		if !strings.Contains(string(res.Body), "<title>not found</title>") || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: %s %q, want the 404 page", path, res.Header.Get("Content-Type"), res.Body)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q", path, got)
		}
	}
	head := browser.Do(http.MethodHead, "/nothing", nil).RequireStatus(http.StatusNotFound)
	if len(head.Body) != 0 || head.Header.Get("Content-Length") == "" {
		t.Errorf("HEAD /nothing: body %q, Content-Length %q", head.Body, head.Header.Get("Content-Length"))
	}

	// Hashed files of either bundler are kept forever, other files not.
	for path, cache := range map[string]string{
		"/_astro/index.e5f6.css": "public, max-age=31536000, immutable",
		"/_astro/page.a7b8.js":   "public, max-age=31536000, immutable",
		"/assets/logo-0000.svg":  "public, max-age=31536000, immutable",
		"/favicon.svg":           "no-cache",
		"/downloads/report.pdf":  "no-cache",
	} {
		if got := c.Get(path).RequireStatus(http.StatusOK).Header.Get("Cache-Control"); got != cache {
			t.Errorf("%s: Cache-Control = %q, want %q", path, got, cache)
		}
	}

	// The API wins over a page with the same path.
	var got note
	c.Get("/v1/notes/7").RequireStatus(http.StatusOK).JSON(&got)
	if got.ID != 7 {
		t.Errorf("the API route must win over a page: %+v", got)
	}
	c.Get(web.PathReady).RequireStatus(http.StatusOK)

	// What is not a page gets the usual error: a program asking for an
	// unknown path, a missing file even for a browser, another method, a
	// directory without index.html, a way out of the build.
	for name, res := range map[string]*webtest.Response{
		"unknown path for a program":  c.Get("/nothing"),
		"unknown API path":            c.Get("/v1/nothing"),
		"missing asset for a browser": browser.Get("/_astro/gone-ffff.js"),
		"missing file for a browser":  browser.Get("/nothing.html"),
		"wrong method":                browser.Post("/about", nil),
		"directory without a page":    c.Get("/downloads/old"),
		"path traversal":              browser.Get("/..%2f..%2fetc/passwd.txt"),
	} {
		if res.Status != http.StatusNotFound && res.Status != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, body %s", name, res.Status, res.Body)
			continue
		}
		if !strings.HasPrefix(res.Header.Get("Content-Type"), web.ProblemContentType) {
			t.Errorf("%s: an error must be a problem, got %q", name, res.Header.Get("Content-Type"))
		}
	}
}

func TestFrontendThatIsNotBuiltIsNotServed(t *testing.T) {
	// A checkout before the first frontend build: the directory is there,
	// index.html is not.
	c := webtest.New(t, []gosei.Module{&notes{}}, web.WithFrontend(fstest.MapFS{".gitkeep": file("")}))

	// A person opening it in a browser is told where the frontend is…
	for _, path := range []string{"/", "/orders/42"} {
		res := c.With("Accept", "text/html,*/*;q=0.8").Get(path).RequireStatus(http.StatusNotFound)
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: Content-Type = %q", path, res.Header.Get("Content-Type"))
		}
		for _, want := range []string{"The frontend is not built yet", "gosei dev", "gosei build", "http://localhost:5173", "http://localhost:4321"} {
			if !strings.Contains(string(res.Body), want) {
				t.Errorf("%s: the page lacks %q", path, want)
			}
		}
	}
	// …while programs, and requests for files, get the usual error.
	for name, res := range map[string]*webtest.Response{
		"a program":       c.Get("/"),
		"a missing asset": c.With("Accept", "text/html").Get("/favicon.ico"),
		"another method":  c.With("Accept", "text/html").Post("/", nil),
	} {
		if res.Status == http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), web.ProblemContentType) {
			t.Errorf("%s: status %d, %q", name, res.Status, res.Header.Get("Content-Type"))
		}
	}
	c.Get("/v1/notes/7").RequireStatus(http.StatusOK)
	c.Get(web.PathReady).RequireStatus(http.StatusOK)
}
