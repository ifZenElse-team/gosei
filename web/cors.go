package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/config"
)

// Validate reports an entry of AllowedOrigins that is not an origin.
func (c *Config) Validate() error {
	for _, origin := range c.AllowedOrigins {
		if problem := originProblem(origin); problem != "" {
			return config.Invalid("AllowedOrigins", problem)
		}
	}
	return nil
}

// originProblem tells why the string is not an origin as a browser sends
// it in the Origin header, or returns "".
func originProblem(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || strings.Contains(u.Host, "*") || u.Scheme+"://"+u.Host != origin {
		return fmt.Sprintf("has %q, which is not an origin: scheme and host, with the port when it is not the default one, and nothing after it, like https://app.example.com; a pattern is not taken", origin)
	}
	if port := u.Port(); origin != strings.ToLower(origin) || strings.HasSuffix(u.Host, ":") || u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		return fmt.Sprintf("has %q, which a browser never sends: write the origin in lower case and without the default port", origin)
	}
	return ""
}

// allowOrigins prepares the server for the pages of the allowed origins:
// their unsafe requests pass the check of cross-site requests.
func (s *Server) allowOrigins() error {
	s.crossOrigin = http.NewCrossOriginProtection()
	s.allowedOrigins = make(map[string]bool, len(s.cfg.AllowedOrigins))
	for _, origin := range s.cfg.AllowedOrigins {
		if problem := originProblem(origin); problem != "" {
			return fmt.Errorf("web: AllowedOrigins %s", problem)
		}
		if err := s.crossOrigin.AddTrustedOrigin(origin); err != nil {
			return fmt.Errorf("web: AllowedOrigins: %w", err)
		}
		s.allowedOrigins[origin] = true
	}
	return nil
}

// exposedHeaders are the headers of an answer, beyond the few a browser
// shows by itself, that the code of a page may read.
var exposedHeaders = strings.Join([]string{
	"Content-Disposition", "ETag", "Location", "Retry-After", HeaderRequestID,
}, ", ")

// cors lets the pages of the allowed origins read the answers, refusals
// included, with the cookies of the user, and answers the question a
// browser asks before an unsafe request (the preflight). To any other
// origin nothing is allowed, and the browser keeps the answer from it.
func (s *Server) cors() fiber.Handler {
	return func(c fiber.Ctx) error {
		// A cache must not serve the answer to one origin to another.
		c.Vary(fiber.HeaderOrigin)
		origin := c.Get(fiber.HeaderOrigin)
		if !s.allowedOrigins[origin] {
			return c.Next()
		}
		c.Set(fiber.HeaderAccessControlAllowOrigin, origin)
		c.Set(fiber.HeaderAccessControlAllowCredentials, "true")
		if c.Method() != fiber.MethodOptions || c.Get(fiber.HeaderAccessControlRequestMethod) == "" {
			c.Set(fiber.HeaderAccessControlExposeHeaders, exposedHeaders)
			return c.Next()
		}
		c.Set(fiber.HeaderAccessControlAllowMethods, "GET, HEAD, POST, PUT, PATCH, DELETE")
		// The origin is trusted: it may send the headers it asks for.
		if headers := c.Get(fiber.HeaderAccessControlRequestHeaders); headers != "" {
			c.Set(fiber.HeaderAccessControlAllowHeaders, headers)
		}
		c.Set(fiber.HeaderAccessControlMaxAge, "600")
		return c.SendStatus(http.StatusNoContent)
	}
}
