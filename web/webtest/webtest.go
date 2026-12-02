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
package webtest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
)

// Client sends requests to the application under test.
type Client struct {
	t       testing.TB
	baseURL string
	header  http.Header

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
	app := gosei.New(
		gosei.Config{Name: "test", Env: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.Discard()),
	)
	app.Use(modules...).Use(server)

	started := make(chan struct{})
	app.OnStart("webtest.started", func(context.Context) error {
		close(started)
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- app.Run(ctx) }()

	select {
	case <-started:
	case err := <-stopped:
		cancel()
		t.Fatalf("webtest: application did not start: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("webtest: application did not start within 30s")
	}

	t.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("webtest: application shutdown: %v", err)
		}
	})

	return &Client{
		t:       t,
		baseURL: "http://" + server.Addr(),
		header:  http.Header{},
		Server:  server,
		App:     app,
	}
}

// With returns a copy of the client that sends the header with every
// request.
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

	res, err := http.DefaultClient.Do(req)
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
