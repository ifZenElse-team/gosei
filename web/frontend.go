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
