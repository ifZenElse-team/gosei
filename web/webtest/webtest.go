// Package webtest runs a gosei application with an HTTP server for the
// duration of a test and gives the test a client for it.
//
//	func TestCreateUser(t *testing.T) {
//		c := webtest.New(t, users.New())
//		res := c.Post("/v1/users", map[string]any{"email": "a@example.com"})
//		res.RequireStatus(http.StatusCreated)
//	}
//
// The application is run for real: modules go through Init and Start, the
// server listens on a free local port, and everything is shut down when the
// test ends. Its log is kept in memory: a failing test prints it, and a
// request answered with an unexpected 5xx shows its own records in the
// failure (see goseitest).
//
// A test acts as a user without signing in: add Auth() to the modules and
// send the requests with As.
//
//	c := webtest.New(t, []gosei.Module{webtest.Auth(), orders.New()})
//	c.Get("/v1/orders").RequireUnauthenticated()
//	c.As(userID, "admin").Get("/v1/orders").RequireStatus(http.StatusOK)
package webtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
	"github.com/ifzenelse-team/gosei/auth/authtest"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
)

// Client sends requests to the application under test. It keeps the
// cookies the application sets, like a browser, and follows redirects.
type Client struct {
	t       testing.TB
	baseURL string
	header  http.Header
	http    *http.Client
	signer  *web.HMAC

	// Server is the server module of the application under test.
	Server *web.Server
	// App is the application under test.
	App *gosei.App
}

// New runs an application made of the given modules plus an HTTP server and
// returns a client for it. Options configure the server; NewWithConfig
// takes its settings too.
func New(t testing.TB, modules []gosei.Module, opts ...web.Option) *Client {
	t.Helper()
	return run(t, web.Config{Host: "127.0.0.1"}, modules, opts)
}

// NewWithConfig is New with settings of the server that are not their zero
// value: a larger body limit for a test that uploads, say. Host and Port
// are those of New, whatever cfg says.
//
//	c := webtest.NewWithConfig(t, web.Config{BodyLimit: 20 << 20}, []gosei.Module{attachments.New(db)})
func NewWithConfig(t testing.TB, cfg web.Config, modules []gosei.Module, opts ...web.Option) *Client {
	t.Helper()
	cfg.Host, cfg.Port = "127.0.0.1", 0
	return run(t, cfg, modules, opts)
}

// NewBehindProxy is New with the server configured as a deployment behind
// a reverse proxy configures it — WEB__TRUST_PROXY, and the network of the
// proxy in WEB__TRUSTED_PROXIES — where the proxy is the test itself: its
// requests come from the loopback network, which the server trusts. The
// address the test writes as the rightmost entry of X-Forwarded-For is
// then the address of the client, as the proxy would write it, and what
// is to the left of it is what a client could forge:
//
//	c := webtest.NewBehindProxy(t, []gosei.Module{orders.New()})
//	visitor := c.With("X-Forwarded-For", "203.0.113.7")
//
// A request without the header comes from the proxy, 127.0.0.1. Rate
// limits by address (web.ByIP) count per such client.
func NewBehindProxy(t testing.TB, modules []gosei.Module, opts ...web.Option) *Client {
	t.Helper()
	return run(t, web.Config{
		Host:       "127.0.0.1",
		TrustProxy: true,
		TrustedProxies: []netip.Prefix{
			netip.MustParsePrefix("127.0.0.0/8"),
			netip.MustParsePrefix("::1/128"),
		},
	}, modules, opts)
}

func run(t testing.TB, cfg web.Config, modules []gosei.Module, opts []web.Option) *Client {
	t.Helper()
	server := web.New(cfg, opts...)
	app := goseitest.New()
	app.Use(modules...).Use(server)
	return Run(t, app, server)
}

// Run runs an application assembled by the test — with a logger of its
// own, say — whose server is server, listening on a local port (Host
// "127.0.0.1" and Port 0 in its web.Config), and returns a client for it.
// The application is stopped when the test ends.
func Run(t testing.TB, app *gosei.App, server *web.Server) *Client {
	t.Helper()
	goseitest.Run(t, app)
	return Connect(t, app, server)
}

// Connect returns a client for the server of an application the test has
// already started, with goseitest.Run:
//
//	server := web.New(web.Config{Host: "127.0.0.1"})
//	app := goseitest.New()
//	app.Use(db, orders.New(db), server)
//	goseitest.Run(t, app)
//	c := webtest.Connect(t, app, server)
//
// Its server listens on a local port (Host "127.0.0.1", Port 0).
func Connect(t testing.TB, app *gosei.App, server *web.Server) *Client {
	t.Helper()
	return &Client{
		t:       t,
		baseURL: "http://" + server.Addr(),
		header:  http.Header{},
		http:    &http.Client{Jar: newJar()},
		Server:  server,
		App:     app,
	}
}

func newJar() http.CookieJar {
	jar, _ := cookiejar.New(nil) // never fails without options
	return jar
}

// NewBrowser returns a copy of the client with a cookie jar of its own and
// empty: another browser, signed in as nobody. Copies made by With, As and
// WithoutRedirects share the jar of their client.
func (c *Client) NewBrowser() *Client {
	clone := *c
	hc := *c.http
	hc.Jar = newJar()
	clone.http = &hc
	return &clone
}

// WithoutRedirects returns a copy of the client that does not follow
// redirects: a response with status 3xx is returned as it is.
func (c *Client) WithoutRedirects() *Client {
	clone := *c
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	clone.http = &hc
	return &clone
}

// Cookies returns the cookies the client would send to path.
func (c *Client) Cookies(path string) []*http.Cookie {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		c.t.Fatalf("webtest: %v", err)
	}
	return c.http.Jar.Cookies(req.URL)
}

// With returns a copy of the client that sends the header with every
// request. With "Host" it sets the host the request names.
func (c *Client) With(header, value string) *Client {
	clone := *c
	clone.header = c.header.Clone()
	clone.header.Set(header, value)
	return &clone
}

// SignedWith returns a copy of the client that signs every request with h,
// at the time of sending, as a sender of h's scheme does: the signature of
// the body goes into h's header (see web.HMAC.Sign). It is how a test
// calls a web.Signed operation:
//
//	hook := web.HMAC{Secret: secret}
//	c.SignedWith(hook).Post("/v1/billing/webhook", event).RequireStatus(http.StatusAccepted)
//
// A test of a wrong or late signature sends its own header with With and
// h.Sign.
func (c *Client) SignedWith(h web.HMAC) *Client {
	clone := *c
	clone.signer = &h
	return &clone
}

// URL returns the absolute URL of a path of the application.
func (c *Client) URL(path string) string { return c.baseURL + path }

// Header returns a copy of the headers the client sends with every
// request — those of With and the user of As —, for a request the test
// sends itself: its own http.Client, concurrent requests, a streaming
// read, a WebSocket dial. It is how such a request acts as the same user:
//
//	req, _ := http.NewRequest(http.MethodGet, c.URL("/v1/orders/stream"), nil)
//	req.Header = c.As(userID, access.Admin).Header()
//	res, err := http.DefaultClient.Do(req)
//
// A Host given to With is in it as "Host", which net/http does not send
// from the header map: set Request.Host from it. The cookies of the client
// are not in it (see Cookies).
func (c *Client) Header() http.Header { return c.header.Clone() }

// Get sends a GET request.
func (c *Client) Get(path string) *Response { return c.Do(http.MethodGet, path, nil) }

// Delete sends a DELETE request.
func (c *Client) Delete(path string) *Response { return c.Do(http.MethodDelete, path, nil) }

// Post sends a POST request with body encoded as JSON.
func (c *Client) Post(path string, body any) *Response { return c.Do(http.MethodPost, path, body) }

// PostForm sends a POST request with the values as a form, as a browser
// sends a form without files (application/x-www-form-urlencoded).
//
//	c.PostForm("/orders", url.Values{"name": {"Lamp"}})
func (c *Client) PostForm(path string, values url.Values) *Response {
	c.t.Helper()
	return c.send(http.MethodPost, path, strings.NewReader(values.Encode()), "application/x-www-form-urlencoded")
}

// Put sends a PUT request with body encoded as JSON.
func (c *Client) Put(path string, body any) *Response { return c.Do(http.MethodPut, path, body) }

// Patch sends a PATCH request with body encoded as JSON.
func (c *Client) Patch(path string, body any) *Response { return c.Do(http.MethodPatch, path, body) }

// Do sends a request. A nil body sends none; a []byte or string body is
// sent as is; anything else is encoded as JSON.
func (c *Client) Do(method, path string, body any) *Response {
	c.t.Helper()

	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(b)
	case string:
		reader = bytes.NewReader([]byte(b))
	default:
		data, err := json.Marshal(b)
		if err != nil {
			c.t.Fatalf("webtest: encode request body: %v", err)
		}
		reader, contentType = bytes.NewReader(data), "application/json"
	}

	return c.send(method, path, reader, contentType)
}

// File is a file of the multipart form Upload sends: the part (Field), its
// file name, its media type and its content.
type File struct {
	Field       string
	Name        string
	ContentType string
	Content     []byte
}

// Upload sends a POST request with a multipart/form-data body, as a browser
// sends a form with files: the values, then the files, each a part of its
// own.
//
//	c.Upload("/v1/imports", map[string]string{"list": id},
//		webtest.File{Field: "file", Name: "people.csv", ContentType: "text/csv", Content: data})
func (c *Client) Upload(path string, values map[string]string, files ...File) *Response {
	c.t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if err := w.WriteField(name, values[name]); err != nil {
			c.t.Fatalf("webtest: write the form: %v", err)
		}
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(f.Field), escapeQuotes(f.Name)))
		if f.ContentType != "" {
			h.Set("Content-Type", f.ContentType)
		}
		part, err := w.CreatePart(h)
		if err == nil {
			_, err = part.Write(f.Content)
		}
		if err != nil {
			c.t.Fatalf("webtest: write the form: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		c.t.Fatalf("webtest: write the form: %v", err)
	}
	return c.send(http.MethodPost, path, &body, w.FormDataContentType())
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")

func escapeQuotes(s string) string { return quoteEscaper.Replace(s) }

// send sends a request with the body and its content type.
func (c *Client) send(method, path string, reader io.Reader, contentType string) *Response {
	c.t.Helper()
	var signature string
	if c.signer != nil {
		var body []byte
		if reader != nil {
			var err error
			if body, err = io.ReadAll(reader); err != nil {
				c.t.Fatalf("webtest: read the request body: %v", err)
			}
			reader = bytes.NewReader(body)
		}
		signature = c.signer.Sign(time.Now(), body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, c.baseURL+path, reader)
	if err != nil {
		c.t.Fatalf("webtest: %v", err)
	}
	if strings.ContainsFunc(req.URL.RawQuery, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		// Go sends a query as it is given: the server could not read the
		// request line.
		c.t.Fatalf("webtest: %s %s: the query has a space or a control character, which a client sends escaped; "+
			"build it with url.Values: \"/v1/issues?\" + url.Values{\"q\": {\"first or second\"}}.Encode()", method, path)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, values := range c.header {
		req.Header[key] = values
	}
	if host := c.header.Get("Host"); host != "" {
		req.Host = host
	}
	if c.signer != nil {
		name := c.signer.Header
		if name == "" {
			name = web.DefaultSignatureHeader
		}
		req.Header.Set(name, signature)
	}

	res, err := c.http.Do(req)
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
		c.t.Fatalf("webtest: %s %s: the server closed the connection while the request was sent, as it does with a body over its limit "+
			"(web.Config.BodyLimit, 4 MiB by default; NewWithConfig raises it): %v", method, path, err)
	}
	if err != nil {
		c.t.Fatalf("webtest: %s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatalf("webtest: %s %s: read response: %v", method, path, err)
	}
	return &Response{t: c.t, app: c.App, request: method + " " + path, Status: res.StatusCode, Header: res.Header, Body: data}
}

// Response is a received response with its body read.
type Response struct {
	t       testing.TB
	app     *gosei.App
	request string

	Status int
	Header http.Header
	Body   []byte
}

// RequireStatus fails the test unless the response has the given status.
// It returns the response for chaining.
//
// When the response is an unexpected 5xx, the failure also shows what the
// application logged for the request — the error behind it — as long as
// the application keeps its log for tests (New does; see goseitest.Logs).
func (r *Response) RequireStatus(status int) *Response {
	r.t.Helper()
	if r.Status != status {
		r.fatalf("%s: status %d, want %d; body: %s", r.request, r.Status, status, r.Body)
	}
	return r
}

// fatalf fails the test, adding the log of the request to the message of a
// 5xx.
func (r *Response) fatalf(format string, args ...any) {
	r.t.Helper()
	msg := fmt.Sprintf(format, args...)
	if id := r.Header.Get(web.HeaderRequestID); r.Status >= http.StatusInternalServerError && id != "" && r.app != nil {
		if lines := goseitest.Logs(r.app, id); len(lines) > 0 {
			msg += "\nthe application logged for this request:\n\t" + strings.Join(lines, "\n\t")
		}
	}
	r.t.Fatal(msg)
}

// JSON decodes the body into v and fails the test if it is not valid JSON.
func (r *Response) JSON(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("%s: response is not JSON: %v; body: %s", r.request, err, r.Body)
	}
}

// Problem decodes the body of an error response.
func (r *Response) Problem() web.Problem {
	r.t.Helper()
	var p web.Problem
	r.JSON(&p)
	return p
}

// RequireProblem fails the test unless the response is a problem with the
// status and the errorCode, sent as application/problem+json (RFC 9457).
// It returns the problem.
func (r *Response) RequireProblem(status int, code string) web.Problem {
	r.t.Helper()
	r.RequireStatus(status)
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != problemMediaType {
		r.fatalf("%s: Content-Type %q, want %s; body: %s", r.request, r.Header.Get("Content-Type"), problemMediaType, r.Body)
	}
	p := r.Problem()
	if p.Code != code {
		r.fatalf("%s: errorCode %q, want %q; body: %s", r.request, p.Code, code, r.Body)
	}
	return p
}

// problemMediaType is the media type of an error response.
const problemMediaType = "application/problem+json"

// RequireUnauthenticated fails the test unless the request was refused for
// want of an identity: 401 "unauthenticated".
func (r *Response) RequireUnauthenticated() web.Problem {
	r.t.Helper()
	return r.RequireProblem(http.StatusUnauthorized, auth.CodeUnauthenticated)
}

// RequireForbidden fails the test unless the request was refused for want
// of a role: 403 "forbidden".
func (r *Response) RequireForbidden() web.Problem {
	r.t.Helper()
	return r.RequireProblem(http.StatusForbidden, auth.CodeForbidden)
}

// --- acting as a user ----------------------------------------------------

// TestScheme is the name of the scheme of Auth: the Method of the
// identities it establishes.
const TestScheme = authtest.Scheme

// Authenticator is the authenticator of tests (package authtest).
type Authenticator = authtest.Authenticator

// Auth returns the authenticator of tests. Add it to the modules of the
// application under test to use As:
//
//	c := webtest.New(t, []gosei.Module{webtest.Auth(), orders.New()})
//
// Like any authenticator, it makes the operations that declare no access
// require a signed-in user, as in the application with its real way of
// signing in. Its key is random, so it signs nobody in where it is
// registered by mistake.
func Auth() *Authenticator { return authtest.New() }

// As returns a copy of the client whose requests come from the user with
// the ID and the roles, without signing in. The application must have
// Auth() among its modules; As fails the test otherwise.
func (c *Client) As(userID string, roles ...string) *Client {
	c.t.Helper()
	var a *Authenticator
	for _, m := range c.App.Modules() {
		if v, ok := m.(*Authenticator); ok {
			a = v
		}
	}
	if a == nil {
		c.t.Fatalf("webtest: As needs the authenticator of tests: add webtest.Auth() to the modules of webtest.New")
	}
	value, err := a.Value(userID, roles...)
	if err != nil {
		c.t.Fatalf("webtest: As(%q): %v", userID, err)
	}
	return c.With(authtest.Header, value)
}

// Anonymous returns a copy of the client whose requests carry no user of
// As.
func (c *Client) Anonymous() *Client {
	clone := *c
	clone.header = c.header.Clone()
	clone.header.Del(authtest.Header)
	return &clone
}
