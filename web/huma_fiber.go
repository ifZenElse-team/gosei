package web

// This file is the Fiber v3 adapter of Huma, taken from
// github.com/danielgtaylor/huma/v2/adapters/humafiber (humafiber.go and
// multipart.go, v2.41.0) with the exported constructors removed.
//
// It lives here because that package holds the adapters for Fiber v2 and v3
// together: importing it for v3 makes every application depend on the
// deprecated Fiber v2 as well.
//
// Three changes of behaviour: path parameters are percent-decoded
// (decodedParams), as Huma's adapters for net/http do; upstream hands them
// over encoded. The access of an operation is checked (guard) before
// Huma reads its input. And the media types of uploaded files are checked
// where Huma would accept any (uploads.go).
//
// Copyright 2020 Daniel G. Taylor
//
// Permission is hereby granted, free of charge, to any person obtaining a
// copy of this software and associated documentation files (the "Software"),
// to deal in the Software without restriction, including without limitation
// the rights to use, copy, modify, merge, publish, distribute, sublicense,
// and/or sell copies of the Software, and to permit persons to whom the
// Software is furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING
// FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER
// DEALINGS IN THE SOFTWARE.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

// newHumaAPI creates the Huma API on top of the Fiber application.
// guard returns the check of an operation's access, or nil for none;
// around what runs the handler of an operation, or nil to run it as it is.
func newHumaAPI(app *fiber.App, config huma.Config, guard func(*huma.Operation) func(fiber.Ctx) error,
	around func(*huma.Operation) func(c fiber.Ctx, run func()) error) huma.API {
	return huma.NewAPI(config, &fiberAdapter{tester: app, router: app, guard: guard, around: around})
}

type fiberAdapter struct {
	tester requestTester
	router router
	guard  func(*huma.Operation) func(fiber.Ctx) error
	around func(*huma.Operation) func(c fiber.Ctx, run func()) error
}

type fiberWrapper struct {
	op     *huma.Operation
	status *int // shared by every WithContext copy so ancestors see the final status
	orig   fiber.Ctx
	ctx    context.Context
	params map[string]string // the path parameters, decoded
}

// check that fiberWrapper implements huma.Context
var _ huma.Context = &fiberWrapper{}

func (c *fiberWrapper) Operation() *huma.Operation {
	return c.op
}

func (c *fiberWrapper) Matched() string {
	return c.orig.Route().Path
}

func (c *fiberWrapper) Context() context.Context {
	return c.ctx
}

func (c *fiberWrapper) Method() string {
	return c.orig.Method()
}

func (c *fiberWrapper) Host() string {
	return c.orig.Hostname()
}

func (c *fiberWrapper) RemoteAddr() string {
	return c.orig.RequestCtx().RemoteAddr().String()
}

func (c *fiberWrapper) URL() url.URL {
	u, _ := url.Parse(string(c.orig.Request().RequestURI()))
	return *u
}

func (c *fiberWrapper) Param(name string) string {
	return c.params[name]
}

func (c *fiberWrapper) Query(name string) string {
	return c.orig.Query(name)
}

func (c *fiberWrapper) Header(name string) string {
	return c.orig.Get(name)
}

func (c *fiberWrapper) EachHeader(cb func(name, value string)) {
	c.orig.Request().Header.All()(func(k, v []byte) bool {
		cb(string(k), string(v))
		return true // Keep iterating.
	})
}

func (c *fiberWrapper) BodyReader() io.Reader {
	var orig = c.orig
	if orig.App().Server().StreamRequestBody {
		// Streaming is enabled, so send the reader. Fiber only decodes
		// Content-Encoding in the buffered Body() (#928, #1058), so this is
		// passed through raw, matching the net/http adapters (#1111).
		return orig.Request().BodyStream()
	}
	return bytes.NewReader(orig.Body())
}

func (c *fiberWrapper) GetMultipartForm() (*multipart.Form, error) {
	if c.op == nil || c.op.MaxBodyBytes <= 0 {
		return c.orig.MultipartForm()
	}
	return multipartFormWithLimit(c.orig.Request(), c.orig.App().Server(), c.op.MaxBodyBytes)
}

func (c *fiberWrapper) SetReadDeadline(deadline time.Time) error {
	// Note: for this to work properly you need to do two things:
	// 1. Set the Fiber app's `StreamRequestBody` to `true`
	// 2. Set the Fiber app's `BodyLimit` to some small value like `1`
	// Fiber will only call the request handler for streaming once the limit is
	// reached. This is annoying but currently how things work.
	return c.orig.RequestCtx().Conn().SetReadDeadline(deadline)
}

func (c *fiberWrapper) SetStatus(code int) {
	var orig = c.orig
	*c.status = code
	orig.Status(code)
}

func (c *fiberWrapper) Status() int {
	return *c.status
}

func (c *fiberWrapper) AppendHeader(name string, value string) {
	if strings.EqualFold(name, "Set-Cookie") {
		// Fiber's Append joins values with a comma, which Set-Cookie doesn't
		// allow, so send each cookie as its own header line.
		c.orig.Response().Header.Add(name, value)
		return
	}
	c.orig.Append(name, value)
}

func (c *fiberWrapper) SetHeader(name string, value string) {
	c.orig.Set(name, value)
}

func (c *fiberWrapper) BodyWriter() io.Writer {
	return c.orig.RequestCtx()
}

// StreamBody streams the response body via Fiber/fasthttp's stream writer. It
// is the optional streaming hook huma's SSE support uses because fasthttp can't
// flush the response writer synchronously from within the handler.
func (c *fiberWrapper) StreamBody(fn func(io.Writer)) {
	conn := c.orig.RequestCtx().Conn()
	// Through the context, so that the access log follows the stream.
	_ = c.orig.SendStreamWriter(func(bw *bufio.Writer) {
		fn(&fiberStreamWriter{bw: bw, conn: conn})
	})
}

func (c *fiberWrapper) TLS() *tls.ConnectionState {
	return c.orig.RequestCtx().TLSConnectionState()
}

func (c *fiberWrapper) Version() huma.ProtoVersion {
	return huma.ProtoVersion{
		Proto: c.orig.Protocol(),
	}
}

// WithContext replaces the underlying context. Fiber stores a single context
// per request, so this mutates it in place (rather than returning an isolated
// copy) so that native Fiber middleware observe values set via huma.WithValue.
func (c *fiberWrapper) WithContext(ctx context.Context) huma.Context {
	c.orig.SetContext(ctx)
	return &fiberWrapper{
		op:     c.op,
		status: c.status,
		orig:   c.orig,
		ctx:    ctx,
		params: c.params,
	}
}

type router interface {
	Add(methods []string, path string, handler any, handlers ...any) fiber.Router
}

type requestTester interface {
	Test(*http.Request, ...fiber.TestConfig) (*http.Response, error)
}

type contextWrapperValue struct {
	Key   any
	Value any
}

type contextWrapper struct {
	values []*contextWrapperValue
	context.Context
}

var (
	_ context.Context = &contextWrapper{}
)

func (c *contextWrapper) Value(key any) any {
	var raw = c.Context.Value(key)
	if raw != nil {
		return raw
	}
	for _, pair := range c.values {
		if pair.Key == key {
			return pair.Value
		}
	}
	return nil
}

func (a *fiberAdapter) Handle(op *huma.Operation, handler func(huma.Context)) {
	// Convert {param} to :param
	path := op.Path
	path = strings.ReplaceAll(path, "{", ":")
	path = strings.ReplaceAll(path, "}", "")
	var check func(fiber.Ctx) error
	if a.guard != nil {
		check = a.guard(op)
	}
	var around func(c fiber.Ctx, run func()) error
	if a.around != nil {
		around = a.around(op)
	}
	var uploads map[string][]string
	if op.RequestBody != nil {
		uploads = uploadChecks(op.RequestBody.Content["multipart/form-data"])
	}
	a.router.Add([]string{op.Method}, path, func(c fiber.Ctx) error {
		if check != nil {
			if err := check(c); err != nil {
				return err
			}
		}
		params, err := decodedParams(c)
		if err != nil {
			return err
		}
		if len(uploads) > 0 {
			// A form that cannot be read is Huma's to refuse.
			if form, err := (&fiberWrapper{op: op, orig: c}).GetMultipartForm(); err == nil {
				if errs := checkUploads(form, uploads); len(errs) > 0 {
					return huma.NewError(http.StatusUnprocessableEntity, validationFailed, errs...)
				}
			}
		}
		serve := func() {
			var values []*contextWrapperValue
			c.RequestCtx().VisitUserValuesAll(func(key, value any) {
				values = append(values, &contextWrapperValue{
					Key:   key,
					Value: value,
				})
			})
			handler(&fiberWrapper{
				op:     op,
				orig:   c,
				status: new(int),
				params: params,
				ctx: &contextWrapper{
					values:  values,
					Context: c.Context(),
				},
			})
		}
		if around != nil {
			return around(c, serve)
		}
		serve()
		return nil
	})
}

// decodedParams returns the path parameters of the request, percent-decoded.
// Fiber matches routes on the path as it was sent and hands out the matched
// segments as they are; decoding them only after the match keeps an encoded
// slash ("%2F") inside its segment, so it cannot reach another route. A
// segment that is not valid percent-encoding is answered with 400.
func decodedParams(c fiber.Ctx) (map[string]string, error) {
	names := c.Route().Params
	if len(names) == 0 {
		return nil, nil
	}
	params := make(map[string]string, len(names))
	for _, name := range names {
		value, err := url.PathUnescape(c.Params(name))
		if err != nil {
			return nil, fiber.NewError(http.StatusBadRequest, "path parameter "+name+" is not valid percent-encoding")
		}
		params[name] = value
	}
	return params, nil
}

func (a *fiberAdapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Test gives up after 1s by default, so wait as long as the handler needs.
	resp, err := a.tester.Test(r, fiber.TestConfig{Timeout: 0})
	if resp != nil && resp.Body != nil {
		defer func() {
			_ = resp.Body.Close()
		}()
	}
	if err != nil {
		// Don't panic (Fiber doesn't recover by default) or echo err (it can quote the raw request).
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	for k, v := range resp.Header {
		for item := range v {
			h.Add(k, v[item])
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// fiberStreamWriter adapts fasthttp's buffered stream writer to the io.Writer,
// http.Flusher, and write-deadline interfaces the streaming code expects.
type fiberStreamWriter struct {
	bw   *bufio.Writer
	conn net.Conn
}

func (w *fiberStreamWriter) Write(p []byte) (int, error) {
	return w.bw.Write(p)
}

func (w *fiberStreamWriter) Flush() {
	_ = w.bw.Flush()
}

func (w *fiberStreamWriter) SetWriteDeadline(t time.Time) error {
	if w.conn == nil {
		return nil
	}
	return w.conn.SetWriteDeadline(t)
}

// multipartFormWithLimit parses the multipart form of req, enforcing maxBytes.
// Exceeding it returns *http.MaxBytesError, as the net/http adapters do, so
// Huma responds with a 413.
func multipartFormWithLimit(req *fasthttp.Request, srv *fasthttp.Server, maxBytes int64) (*multipart.Form, error) {
	limit := maxBytes
	if !srv.StreamRequestBody && srv.MaxRequestBodySize > 0 {
		// Never raise the app-wide BodyLimit. When streaming, it is only the
		// buffering threshold (often set tiny), so it doesn't cap the body.
		limit = min(limit, int64(srv.MaxRequestBodySize))
	}
	// fasthttp computes limit+1, so keep that from overflowing.
	limit = min(limit, math.MaxInt-1)
	tooLarge := &http.MaxBytesError{Limit: limit}

	// fasthttp may already have parsed a form of known length while reading
	// the request, and MultipartFormWithLimit returns that one unchecked.
	if int64(req.Header.ContentLength()) > limit {
		return nil, tooLarge
	}

	// fasthttp matches the media type and "boundary" case-sensitively, so fold
	// them like Fiber v3's MultipartForm does.
	if mt, params, err := mime.ParseMediaType(string(req.Header.ContentType())); err == nil {
		if ct := mime.FormatMediaType(mt, params); ct != "" {
			req.Header.SetContentType(ct)
		}
	}

	form, err := req.MultipartFormWithLimit(int(limit))
	if errors.Is(err, fasthttp.ErrBodyTooLarge) {
		return nil, tooLarge
	}
	return form, err
}
