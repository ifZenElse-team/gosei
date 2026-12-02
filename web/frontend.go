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

// WithFrontend serves a built single-page application from fsys next to
// the API: one process and one artifact for the whole product. fsys is the
// output directory of the frontend build, usually embedded into the binary:
//
//	//go:embed all:dist
//	var dist embed.FS
//
//	sub, _ := fs.Sub(dist, "dist")
//	web.New(cfg.Web, web.WithFrontend(sub))
//
// A request is answered from fsys when it names a file there. A page
// navigation that names no file gets index.html, so that client-side routes
// survive a reload. Everything else — an unknown API path, a missing asset —
// stays a 404 in the usual error shape.
//
// API routes, the probes and /metrics always win over files.
//
// When fsys has no index.html the frontend is simply not served: that is the
// state of a checkout before the frontend is built, and in development the
// frontend is served by its own dev server anyway.
func WithFrontend(fsys fs.FS) Option {
	return func(s *Server) { s.frontend = fsys }
}

const frontendIndex = "index.html"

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

		data, err := readFrontendFile(fsys, name)
		if err != nil {
			// Not a file. A person navigating to a client-side route gets
			// the application; a program asking for a path that does not
			// exist gets the truth.
			if !acceptsHTML(c) || path.Ext(name) != "" {
				return c.Next()
			}
			name = frontendIndex
			if data, err = readFrontendFile(fsys, name); err != nil {
				return c.Next()
			}
		}

		if ctype := mime.TypeByExtension(path.Ext(name)); ctype != "" {
			c.Set(fiber.HeaderContentType, ctype)
		} else {
			c.Set(fiber.HeaderContentType, http.DetectContentType(data))
		}
		c.Set(fiber.HeaderCacheControl, frontendCacheControl(name))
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
    <li><strong>In development</strong> the frontend has its own dev server: <code>gosei dev</code> starts it and prints its address, usually <a href="http://localhost:5173">http://localhost:5173</a>.</li>
    <li><strong>To serve it from this address</strong> build the project with <code>gosei build</code>: the frontend is embedded into the binary.</li>
  </ul>
  <p>The API itself is running: see <a href="/readyz">/readyz</a>, and <a href="/docs">/docs</a> when the documentation page is enabled.</p>
</main>
</html>
`

// frontendCacheControl tells the browser how long to keep a file. Bundlers
// put a content hash into the names of the files under assets/, so those
// never change and can be kept forever; everything else — index.html first
// of all — must be revalidated, or a deploy would not reach the user.
func frontendCacheControl(name string) string {
	if strings.HasPrefix(name, "assets/") {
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
