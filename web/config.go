package web

import (
	"net/netip"
	"time"

	"github.com/ifzenelse-team/gosei/logger"
)

// Config is the configuration of the HTTP server. Embed it as a section of
// the application config:
//
//	type Config struct {
//		App gosei.Config
//		Web web.Config // WEB__PORT, WEB__READ_TIMEOUT, …
//	}
//
// The zero value is usable: it listens on a free port chosen by the system,
// which is what tests want.
type Config struct {
	Host string `default:"0.0.0.0" doc:"address to listen on"`
	Port int    `default:"8080" doc:"port to listen on; 0 picks a free port"`

	ReadTimeout  time.Duration `default:"10s" doc:"time allowed to read a request"`
	WriteTimeout time.Duration `default:"30s" doc:"time allowed to write a response"`
	IdleTimeout  time.Duration `default:"60s" doc:"keep-alive timeout"`
	BodyLimit    int           `default:"4194304" doc:"maximum request body size in bytes"`

	SlowThreshold time.Duration `default:"2s" doc:"requests slower than this are flagged in the access log"`
	HealthTimeout time.Duration `default:"2s" doc:"time allowed for all readiness checks"`
	// DrainDelay is how long the server keeps serving after it was asked
	// to stop, with /readyz answering 503, before it stops accepting
	// requests: the time a load balancer or an orchestrator needs to see
	// the instance leave and stop sending it new requests. It is taken from
	// the shutdown timeout of the application, and must be shorter.
	DrainDelay time.Duration `default:"0s" example:"5s" doc:"on shutdown, time the server keeps serving with /readyz answering 503 before it stops accepting requests, so that a load balancer stops sending new ones; shorter than the shutdown timeout of the application"`

	// TrustProxy takes the address of the client from the forwarding
	// headers of the proxy in front: X-Forwarded-For, read from the right
	// (each proxy appends the address it received the request from), or
	// X-Real-Ip without it. The client address is what the access log
	// records, what ClientIP returns and what rate limits by IP count.
	TrustProxy bool `default:"false" doc:"take the client address from X-Forwarded-For (read from the right) or X-Real-Ip; enable only behind a trusted proxy"`
	// TrustedProxies are the networks of the proxies, when there are
	// several or the application is reachable around them: forwarding
	// headers from another peer are ignored, and the client is the
	// rightmost entry of X-Forwarded-For outside them. Empty, any peer is
	// trusted and the client is the rightmost entry.
	TrustedProxies []netip.Prefix `doc:"with WEB__TRUST_PROXY, the networks of the proxies, comma-separated: forwarding headers from another peer are ignored, and the client is the rightmost address of X-Forwarded-For outside them; empty trusts any peer" example:"10.0.0.0/8,fd00::/8"`
	// AllowedOrigins are the origins of the pages, besides those of this
	// server, that may call the API from a browser with the cookies of the
	// user: a frontend served from a host of its own. See cors.go.
	AllowedOrigins []string `doc:"origins of a frontend served from another host than the API, comma-separated: their pages may call it with the session cookie; none by default" example:"https://app.example.com"`
	Docs           bool     `default:"false" doc:"serve /openapi.yaml, /openapi.json and the /docs page"`
}

// Paths of the built-in endpoints.
const (
	PathLive    = "/healthz"
	PathReady   = "/readyz"
	PathMetrics = "/metrics"
)

// HeaderRequestID is the header carrying the request id in both directions.
// It is logger.HeaderRequestID, which the client of package httpclient
// sends.
const HeaderRequestID = logger.HeaderRequestID
