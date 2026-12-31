// Package httpclient is the client a module uses to call another service
// over HTTP.
//
// A Client is a standard *http.Client (embedded: Do, Get, Post work as
// usual, and Client.Client goes wherever an *http.Client is expected — a
// third-party SDK included) whose transport:
//
//   - forwards the IDs of the context: the request ID as X-Request-Id and a
//     W3C trace ID as traceparent (logger.HeaderRequestID,
//     logger.HeaderTraceparent), the headers the server of the web module
//     reads; inside an event handler, the IDs of the request that published
//     the event;
//   - names the application in User-Agent;
//   - sends the key of the application at the remote service
//     (Config.Key, servicekey.Header) with the requests to the base URL —
//     never to another host;
//   - resolves a request URL without a host against Config.BaseURL;
//   - logs every attempt through the application logger
//     (http.client.completed, http.client.failed): method, host, path
//     without the query, status, latency, attempt — never headers or
//     bodies;
//   - counts the calls, their outcomes and durations (Client.CallStats),
//     which the web module serves as metrics;
//   - retries what is safe to retry (see Config.MaxAttempts);
//   - follows no redirect: a 3xx is the answer.
//
// DoJSON is the call of an API: it decodes the answer, notices one that lacks
// what the caller reads, and turns any other answer into an error the caller
// can branch on, return from its handler or leave to the retries of a job.
//
// Every call has a total timeout (Config.Timeout), retries and reading the
// body included, on top of the deadline of its context.
//
// A Client is a gosei module. Registered with app.Use, it logs through the
// application logger, names the application in User-Agent and closes its
// idle connections when the application stops. Not registered — in a unit
// test — it works the same and logs nothing.
//
//	notifier := httpclient.New("notifier", cfg.Notifier) // NOTIFIER__BASE_URL, …
//	app.Use(notifier, notifications.New(db, notifier))
package httpclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/config"
)

// Config is the configuration of a Client. Embed it as a section of the
// application config, one per remote service:
//
//	type Config struct {
//		App      gosei.Config
//		Notifier httpclient.Config // NOTIFIER__BASE_URL, NOTIFIER__TIMEOUT, …
//	}
//
// The zero value is usable: every field left at zero takes its default, and
// without a base URL every request carries an absolute URL.
//
// An empty base URL is "not configured": the client starts, and a request
// without a host fails. An application that cannot do without the service
// marks the variable required (`required:"BASE_URL"` on the section); one
// whose integration is optional treats an empty base URL as "off" — main.go
// then registers no client and the module that would use it in its form
// that does nothing (docs/httpclient.md, "An optional service"). The
// application's own words and example for the variable go on the section
// field:
//
//	Tracking httpclient.Config `doc.BASE_URL:"the analytics service; empty: tracking is off" example.BASE_URL:"http://analytics:8080"`
type Config struct {
	BaseURL     string        `doc:"base URL of the remote service: the scheme, the host and at most a path; the path of a request without a host is appended to it"`
	Timeout     time.Duration `default:"10s" doc:"total time of one call: every attempt, the waits between them and reading the answer"`
	MaxAttempts int           `default:"3" doc:"attempts of a call that is safe to retry; 1 turns retries off"`
	Key         string        `secret:"true" doc:"the key of this application at the remote service (SERVICES__KEYS there), sent in X-Service-Key to the base URL only; empty sends none"`
}

// Defaults of Config.
const (
	DefaultTimeout     = 10 * time.Second
	DefaultMaxAttempts = 3
)

// HeaderIdempotencyKey is the header that makes a request of any method
// safe to retry: the remote service promises to apply a request with the
// same key once. The key names one effect: inside an event handler that
// makes one call, the ID of the delivery (events.DeliveryFrom(ctx).ID);
// one that makes several, the ID of the delivery and what tells the calls
// apart (d.ID + ":" + recipient).
const HeaderIdempotencyKey = "Idempotency-Key"

type idempotentKey struct{}

// Idempotent returns a context that makes the requests sent with it safe
// to retry whatever their method, as HeaderIdempotencyKey does: for a
// service that takes its idempotency key elsewhere — a member of the body,
// say — and promises to apply a request with the same key once. It works
// for the requests of code that only takes a context, a third-party SDK on
// Client.Client included.
//
//	ctx = httpclient.Idempotent(ctx)
//	req, _ := httpclient.NewJSONRequest(ctx, http.MethodPost, "/notifications/send",
//		sendRequest{IdempotencyKey: d.ID + ":" + recipient, …})
func Idempotent(ctx context.Context) context.Context {
	return context.WithValue(ctx, idempotentKey{}, true)
}

// Limits of the connections of a Client.
const (
	dialTimeout         = 5 * time.Second
	keepAlive           = 30 * time.Second
	tlsHandshakeTimeout = 5 * time.Second
	idleConnTimeout     = 90 * time.Second
	maxIdleConns        = 100
	maxIdleConnsPerHost = 16
)

// Client calls one remote service. It is an *http.Client: use its methods,
// or hand Client.Client to code that wants an *http.Client (or
// Client.Transport where an http.RoundTripper is wanted). It is safe for
// concurrent use and starts no goroutine of its own.
type Client struct {
	*http.Client

	name        string
	base        *url.URL
	baseErr     error
	maxAttempts int
	key         string
	conns       *http.Transport
	env         atomic.Pointer[environment]
	calls       calls
}

// environment is what a Client learns from the application in Init.
type environment struct {
	log       *slog.Logger
	userAgent string
}

// New returns a client of the remote service name ("notifier"): the name
// is in the name of the module ("httpclient.notifier") and in every log
// record (client). It panics when name is empty. An invalid
// Config.BaseURL fails Init — the start of the application — and every
// request.
func New(name string, cfg Config) *Client {
	if name == "" {
		panic(`httpclient: New needs the name of the remote service, e.g. httpclient.New("notifier", cfg.Notifier)`)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}
	c := &Client{
		name:        name,
		maxAttempts: cfg.MaxAttempts,
		key:         cfg.Key,
		conns: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: keepAlive}).DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			IdleConnTimeout:       idleConnTimeout,
			MaxIdleConns:          maxIdleConns,
			MaxIdleConnsPerHost:   maxIdleConnsPerHost,
			ExpectContinueTimeout: time.Second,
		},
	}
	c.base, c.baseErr = parseBase(name, cfg.BaseURL)
	if problem := servicekey.CheckKey(cfg.Key); problem != "" && c.baseErr == nil {
		c.baseErr = fmt.Errorf("httpclient: the KEY of %q %s", name, problem)
	}
	c.env.Store(&environment{log: slog.New(slog.DiscardHandler), userAgent: "gosei"})
	c.Client = &http.Client{
		Transport: &transport{c: c},
		Timeout:   cfg.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return c
}

// Validate implements config.Validator: config.Load reports an invalid
// base URL with the name of its variable (NOTIFIER__BASE_URL), before the
// application starts. An empty one is not a problem here (see Config).
func (c *Config) Validate() error {
	var errs []error
	if _, problem := checkBase(c.BaseURL); problem != "" {
		errs = append(errs, config.Invalid("BaseURL", problem))
	}
	if problem := servicekey.CheckKey(c.Key); problem != "" {
		errs = append(errs, config.Invalid("Key", problem))
	}
	return errors.Join(errs...)
}

func parseBase(name, raw string) (*url.URL, error) {
	u, problem := checkBase(raw)
	if problem != "" {
		return nil, fmt.Errorf("httpclient: the base URL of %q %s; set BASE_URL of its configuration section", name, problem)
	}
	return u, nil
}

// checkBase parses a base URL and says what is wrong with it. The value is
// never quoted: it may hold a password.
func checkBase(raw string) (*url.URL, string) {
	if raw == "" {
		return nil, ""
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, "is not a URL; give an absolute http or https URL: the scheme, the host and at most a path"
	case u.Scheme != "http" && u.Scheme != "https" || u.Host == "":
		return nil, fmt.Sprintf("(%s) is not an absolute http or https URL; give the scheme, the host and at most a path", u.Redacted())
	case u.RawQuery != "" || u.Fragment != "":
		return nil, fmt.Sprintf("(%s) has a query or a fragment; give the scheme, the host and at most a path", u.Redacted())
	}
	return u, ""
}

// Name implements gosei.Module: "httpclient.<name>".
func (c *Client) Name() string { return "httpclient." + c.name }

// Init takes the logger and the name of the application, and fails when
// the base URL of the configuration is invalid.
func (c *Client) Init(app *gosei.App) error {
	if c.baseErr != nil {
		return c.baseErr
	}
	ua := "gosei"
	if name := app.Config().Name; name != "" {
		ua = name + " (gosei)"
	}
	c.env.Store(&environment{log: app.Logger(), userAgent: ua})
	return nil
}

// Stop closes the idle connections. Calls still running are not
// interrupted.
func (c *Client) Stop(context.Context) error {
	c.conns.CloseIdleConnections()
	return nil
}

// resolve returns the URL a request goes to: its own when it has a host,
// otherwise its path and query appended to the base URL.
func (c *Client) resolve(u *url.URL) (*url.URL, error) {
	if u.Host != "" {
		return u, nil
	}
	if c.baseErr != nil {
		return nil, c.baseErr
	}
	if c.base == nil {
		return nil, fmt.Errorf("httpclient: the request to %q of %q has no host and the client has no base URL; set BASE_URL of its configuration section or use an absolute URL", u.Path, c.name)
	}
	base := *c.base
	if base.Path == "" {
		base.Path = "/" // JoinPath would make "x" of "/x"
	}
	out := base.JoinPath(u.EscapedPath())
	out.RawQuery = u.RawQuery
	return out, nil
}
