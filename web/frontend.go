package web

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// WithFrontend serves a built frontend from fsys next to the API: one
// process and one artifact for the whole product. fsys is the output
// directory of the frontend build, usually embedded into the binary:
//
//	//go:embed all:dist
//	var dist embed.FS
//
//	sub, _ := fs.Sub(dist, "dist")
//	web.New(cfg.Web, web.WithFrontend(sub))
//
// It serves both a single-page application (one index.html, routes handled
// in the browser) and a multi-page static site (an index.html per page, as
// Astro builds it). A GET or HEAD request that no route answered is
// resolved in this order:
//
//   - the path names a file in fsys: that file;
//   - <path>/index.html exists: that file, so /about and /about/ both get
//     about/index.html;
//   - a page navigation (the request accepts text/html, the path has no file
//     extension): 404.html with status 404 when the build has one — a
//     multi-page site knows its pages — otherwise index.html with status
//     200, so that client-side routes of a single-page application survive
//     a reload;
//   - everything else — an unknown API path, a missing asset, another
//     method — stays a 404 in the usual error shape.
//
// API routes, the probes and /metrics always win over files. Files under
// assets/ (Vite) and _astro/ (Astro) carry a content hash in their names and
// are cached for a year; every other file must be revalidated.
//
// When fsys has no index.html the frontend is simply not served: that is the
// state of a checkout before the frontend is built, and in development the
// frontend is served by its own dev server anyway.
func WithFrontend(fsys fs.FS) Option {
	return func(s *Server) { s.frontend = fsys }
}

const (
	frontendIndex    = "index.html"
	frontendNotFound = "404.html"
)

// frontendHandler is registered after every route of the application, so it
// sees only the requests nothing else has answered.
func (s *Server) frontendHandler(fsys fs.FS) fiber.Handler {
	return func(c fiber.Ctx) error {
		if c.Method() != fiber.MethodGet && c.Method() != fiber.MethodHead {
			return c.Next()
		}
		name := strings.TrimPrefix(path.Clean("/"+c.Path()), "/")
		if name == "" {
			name = frontendIndex
		}

		status := http.StatusOK
		data, err := readFrontendFile(fsys, name)
		if err != nil {
			// A directory of a multi-page site: its page.
			if page := path.Join(name, frontendIndex); name != frontendIndex {
				if data, err = readFrontendFile(fsys, page); err == nil {
					name = page
				}
			}
		}
		if err != nil {
			// Not a file. A person navigating to a page gets the page that
			// says it does not exist, when the build has one, or else the
			// single-page application, whose routes live in the browser. A
			// program asking for a path that does not exist gets the truth.
			if !acceptsHTML(c) || path.Ext(name) != "" {
				return c.Next()
			}
			name = frontendIndex
			if notFound, err := readFrontendFile(fsys, frontendNotFound); err == nil {
				name, data, status = frontendNotFound, notFound, http.StatusNotFound
			} else if data, err = readFrontendFile(fsys, name); err != nil {
				return c.Next()
			}
		}

		if ctype := mime.TypeByExtension(path.Ext(name)); ctype != "" {
			c.Set(fiber.HeaderContentType, ctype)
		} else {
			c.Set(fiber.HeaderContentType, http.DetectContentType(data))
		}
		c.Set(fiber.HeaderCacheControl, frontendCacheControl(name))
		c.Status(status)
		if c.Method() == fiber.MethodHead {
			c.Set(fiber.HeaderContentLength, strconv.Itoa(len(data)))
			return nil
		}
		return c.Send(data)
	}
}

// frontendNotBuilt answers a person who opens the application in a browser
// before its frontend is built — typically the API port, in development,
// where the pages come from the dev server of the frontend. A bare 404
// there says nothing; this page says where to look. Programs still get the
// usual error.
func frontendNotBuilt(c fiber.Ctx) error {
	if c.Method() != fiber.MethodGet || !acceptsHTML(c) || path.Ext(c.Path()) != "" {
		return c.Next()
	}
	c.Set(fiber.HeaderContentType, "text/html; charset=utf-8")
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(http.StatusNotFound).SendString(frontendNotBuiltPage)
}

const frontendNotBuiltPage = `<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>The frontend is not built</title>
<style>
  body { margin: 0; font: 16px/1.6 system-ui, sans-serif; color: #1f2933; background: #f6f8fa; color-scheme: light dark; }
  @media (prefers-color-scheme: dark) { body { color: #e6edf3; background: #0d1117; } code { background: #1c2733; } }
  main { max-width: 38rem; margin: 12vh auto; padding: 0 1.25rem; }
  h1 { font-size: 1.5rem; margin: 0 0 1rem; }
  code { padding: .1em .35em; border-radius: 4px; background: #e3eef3; font: .9em ui-monospace, Menlo, monospace; }
  a { color: #00add8; }
  li { margin: .4rem 0; }
</style>
<main>
  <h1>This is the API. The frontend is not built yet.</h1>
  <p>The application has a frontend, but there is no build of it to serve from here.</p>
  <ul>
    <li><strong>In development</strong> the frontend has its own dev server: <code>gosei dev</code> starts it and prints its address: usually <a href="http://localhost:5173">http://localhost:5173</a> for a Vite application, <a href="http://localhost:4321">http://localhost:4321</a> for Astro.</li>
    <li><strong>To serve it from this address</strong> build the project with <code>gosei build</code>: the frontend is embedded into the binary.</li>
  </ul>
  <p>The API itself is running: see <a href="/readyz">/readyz</a>, and <a href="/docs">/docs</a> when the documentation page is enabled.</p>
</main>
</html>
`

// frontendCacheControl tells the browser how long to keep a file. Bundlers
// put a content hash into the names of the files they emit — under assets/
// (Vite) or _astro/ (Astro) — so those never change and can be kept
// forever; everything else — the pages first of all — must be revalidated,
// or a deploy would not reach the user.
func frontendCacheControl(name string) string {
	if strings.HasPrefix(name, "assets/") || strings.HasPrefix(name, "_astro/") {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}

func readFrontendFile(fsys fs.FS, name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrNotExist
	}
	info, err := fs.Stat(fsys, name)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("a directory")
	}
	return fs.ReadFile(fsys, name)
}

func acceptsHTML(c fiber.Ctx) bool {
	return strings.Contains(c.Get(fiber.HeaderAccept), "text/html")
}

// hasFrontend reports whether fsys holds a built frontend.
func hasFrontend(fsys fs.FS) bool {
	if fsys == nil {
		return false
	}
	_, err := readFrontendFile(fsys, frontendIndex)
	return err == nil
}
