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
// test ends.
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
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth"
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

	// Server is the server module of the application under test.
	Server *web.Server
	// App is the application under test.
	App *gosei.App
}

// New runs an application made of the given modules plus an HTTP server and
// returns a client for it. Options configure the server.
func New(t testing.TB, modules []gosei.Module, opts ...web.Option) *Client {
	t.Helper()

	server := web.New(web.Config{Host: "127.0.0.1"}, opts...)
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

// URL returns the absolute URL of a path of the application.
func (c *Client) URL(path string) string { return c.baseURL + path }

// Get sends a GET request.
func (c *Client) Get(path string) *Response { return c.Do(http.MethodGet, path, nil) }

// Delete sends a DELETE request.
func (c *Client) Delete(path string) *Response { return c.Do(http.MethodDelete, path, nil) }

// Post sends a POST request with body encoded as JSON.
func (c *Client) Post(path string, body any) *Response { return c.Do(http.MethodPost, path, body) }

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

	req, err := http.NewRequestWithContext(context.Background(), method, c.baseURL+path, reader)
	if err != nil {
		c.t.Fatalf("webtest: %v", err)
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

	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("webtest: %s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatalf("webtest: %s %s: read response: %v", method, path, err)
	}
	return &Response{t: c.t, request: method + " " + path, Status: res.StatusCode, Header: res.Header, Body: data}
}

// Response is a received response with its body read.
type Response struct {
	t       testing.TB
	request string

	Status int
	Header http.Header
	Body   []byte
}

// RequireStatus fails the test unless the response has the given status.
// It returns the response for chaining.
func (r *Response) RequireStatus(status int) *Response {
	r.t.Helper()
	if r.Status != status {
		r.t.Fatalf("%s: status %d, want %d; body: %s", r.request, r.Status, status, r.Body)
	}
	return r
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
// status and the errorCode. It returns the problem.
func (r *Response) RequireProblem(status int, code string) web.Problem {
	r.t.Helper()
	r.RequireStatus(status)
	p := r.Problem()
	if p.Code != code {
		r.t.Fatalf("%s: errorCode %q, want %q; body: %s", r.request, p.Code, code, r.Body)
	}
	return p
}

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
const TestScheme = "test"

// headerTestUser carries the user a test acts as.
const headerTestUser = "X-Gosei-Test-User"

// Authenticator is the authenticator of tests: it lets a test send
// requests as a user without signing in (Client.As). Every instance has a
// random key, which only the clients of the test know, so that it cannot
// be used to sign in even where it is registered by mistake.
type Authenticator struct {
	key string
}

var _ auth.Authenticator = (*Authenticator)(nil)

// Auth returns the authenticator of tests. Add it to the modules of the
// application under test to use As:
//
//	c := webtest.New(t, []gosei.Module{webtest.Auth(), orders.New()})
//
// Like any authenticator, it makes the operations that declare no access
// require a signed-in user, as in the application with its real way of
// signing in.
func Auth() *Authenticator {
	key := make([]byte, 16)
	_, _ = rand.Read(key) // never fails
	return &Authenticator{key: hex.EncodeToString(key)}
}

// Name implements gosei.Module.
func (a *Authenticator) Name() string { return "webtest-auth" }

// Scheme implements auth.Authenticator.
func (a *Authenticator) Scheme() auth.Scheme {
	return auth.Scheme{Name: TestScheme, In: auth.InHeader, Param: headerTestUser, Description: "Tests only: the user of webtest's Client.As."}
}

// Authenticate implements auth.Authenticator.
func (a *Authenticator) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	v := r.Header(headerTestUser)
	if v == "" {
		return nil, nil
	}
	parts := strings.SplitN(v, ";", 3)
	if len(parts) != 3 || subtle.ConstantTimeCompare([]byte(parts[0]), []byte(a.key)) != 1 {
		return nil, auth.Refuse("the test user header does not come from this test")
	}
	var roles []string
	if parts[2] != "" {
		roles = strings.Split(parts[2], ",")
	}
	return &auth.Identity{UserID: parts[1], Roles: roles}, nil
}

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
	if userID == "" || strings.Contains(userID, ";") {
		c.t.Fatalf("webtest: As(%q): give a user ID without semicolons", userID)
	}
	if err := auth.CheckRoles(roles); err != nil {
		c.t.Fatalf("webtest: As: %v", err)
	}
	return c.With(headerTestUser, a.key+";"+userID+";"+strings.Join(roles, ","))
}

// Anonymous returns a copy of the client whose requests carry no user of
// As.
func (c *Client) Anonymous() *Client {
	clone := *c
	clone.header = c.header.Clone()
	clone.header.Del(headerTestUser)
	return &clone
}
