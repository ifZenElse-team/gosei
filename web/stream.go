package web

import (
	"bufio"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

// A streamed response — c.SendStream, c.SendStreamWriter, an SSE of Huma —
// is written after the handler returns: its body is read by the server
// while it sends it. What the access log and the metrics say of such a
// request is therefore said when the stream ends, not when the handler
// returns: its duration, the bytes of the body sent, and the error that
// ended it (the client went away).
//
// The server's context of a request (serverCtx) puts every stream set
// through Fiber's context into a trackedStream, which the server reads
// from and closes when it has sent it — the one moment the server tells.
// A stream set on fasthttp's response directly (c.Response().SetBodyStream)
// is not seen: its record is written when the handler returns, with the
// size -1, and the whole of it must be sent within WEB__WRITE_TIMEOUT.

// serverCtx is Fiber's context with streamed responses tracked.
type serverCtx struct {
	*fiber.DefaultCtx
	s      *Server
	stream *trackedStream // the stream set by the handler, if any
}

// newServerCtx returns the constructor of the contexts of the server s.
func (s *Server) newServerCtx(app *fiber.App) fiber.CustomCtx {
	return &serverCtx{DefaultCtx: fiber.NewDefaultCtx(app), s: s}
}

// serverOf is the server a request is served by, nil for a context of
// another Fiber application.
func serverOf(c fiber.Ctx) *Server {
	if sc, ok := c.(*serverCtx); ok {
		return sc.s
	}
	return nil
}

// Reset implements fiber.CustomCtx.
func (c *serverCtx) Reset(fctx *fasthttp.RequestCtx) {
	c.stream = nil
	c.DefaultCtx.Reset(fctx)
}

// SendStream sets the body to stream, tracked.
func (c *serverCtx) SendStream(stream io.Reader, size ...int) error {
	c.stream = &trackedStream{r: stream, conn: c.RequestCtx().Conn(), timeout: c.App().Config().WriteTimeout}
	return c.DefaultCtx.SendStream(c.stream, size...)
}

// SendStreamWriter sets the body to what w writes, tracked. The writer
// runs once the handler has returned, as with Fiber's own.
func (c *serverCtx) SendStreamWriter(w func(*bufio.Writer)) error {
	return c.SendStream(fasthttp.NewStreamReader(fasthttp.StreamWriter(w)), -1)
}

// streamOf returns the tracked stream the response of c is, or nil when
// its body is not one (any more): not streamed, or replaced since.
func streamOf(c fiber.Ctx) *trackedStream {
	sc, ok := c.(*serverCtx)
	if !ok || sc.stream == nil || c.Response().BodyStream() != io.Reader(sc.stream) {
		return nil
	}
	return sc.stream
}

// trackedStream is the body of a streamed response: it counts what the
// server reads of it and calls the functions waiting for its end when the
// server closes it — after sending it, or giving up on it.
type trackedStream struct {
	r       io.Reader
	conn    net.Conn      // the connection it is sent on
	timeout time.Duration // WEB__WRITE_TIMEOUT: the longest a write may stall

	mu      sync.Mutex
	n       int64
	done    bool
	err     error
	waiting []func(n int64, err error)
}

// Read reads the next part of the body for the server. Every part read
// moves the deadline of the writes on: WEB__WRITE_TIMEOUT bounds how long
// a write of a stream may stall, not the whole of a download that keeps
// going.
func (s *trackedStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 && s.conn != nil && s.timeout > 0 {
		_ = s.conn.SetWriteDeadline(time.Now().Add(s.timeout))
	}
	s.mu.Lock()
	s.n += int64(n)
	s.mu.Unlock()
	return n, err
}

// Close implements io.Closer; the server calls CloseWithError as well.
func (s *trackedStream) Close() error {
	if c, ok := s.r.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// CloseWithError implements fasthttp.ReadCloserWithError: err is why the
// server stopped sending, nil when it sent the whole body.
func (s *trackedStream) CloseWithError(err error) error {
	var cerr error
	if c, ok := s.r.(fasthttp.ReadCloserWithError); ok {
		cerr = c.CloseWithError(err)
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return cerr
	}
	s.done, s.err = true, err
	waiting, n := s.waiting, s.n
	s.waiting = nil
	s.mu.Unlock()
	for _, fn := range waiting {
		fn(n, err)
	}
	return cerr
}

// whenDone calls fn when the stream ends — at once, from this goroutine,
// when it has ended already.
func (s *trackedStream) whenDone(fn func(n int64, err error)) {
	s.mu.Lock()
	if !s.done {
		s.waiting = append(s.waiting, fn)
		s.mu.Unlock()
		return
	}
	n, err := s.n, s.err
	s.mu.Unlock()
	fn(n, err)
}

// Attachment makes the response a download of a file named filename:
// Content-Disposition attachment (the name reduced to its base, sanitized
// and encoded for every browser), the Content-Type of its extension — set
// another after it when the application knows better —, and the headers
// that keep a browser from running what it downloads:
// X-Content-Type-Options nosniff and Content-Security-Policy sandbox. It
// sets headers only; send the body after it, with c.SendStream or
// c.SendStreamWriter for a large one.
//
//	web.Attachment(c, "issues.csv")
//	return c.SendStreamWriter(func(w *bufio.Writer) { … })
func Attachment(c fiber.Ctx, filename string) {
	c.Attachment(filename)
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	c.Set(fiber.HeaderContentSecurityPolicy, "sandbox")
}
