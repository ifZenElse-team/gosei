package web

import (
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

	TrustProxy bool `default:"false" doc:"take the client address from X-Real-Ip / X-Forwarded-For; enable only behind a trusted proxy"`
	Docs       bool `default:"false" doc:"serve /openapi.yaml, /openapi.json and the /docs page"`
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
