package httpclient

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/ifzenelse-team/gosei/auth/servicekey"
	"github.com/ifzenelse-team/gosei/logger"
)

// Backoff between attempts: the wait before attempt n+1 is drawn from
// [d/2, d) with d = minBackoff·2^(n-1), at most maxBackoff.
const (
	minBackoff = 100 * time.Millisecond
	maxBackoff = 2 * time.Second
)

// transport is the http.RoundTripper of a Client.
type transport struct {
	c *Client
}

// CloseIdleConnections lets http.Client.CloseIdleConnections reach the
// connections.
func (t *transport) CloseIdleConnections() { t.c.conns.CloseIdleConnections() }

// RoundTrip sends req, retrying what is safe to retry, and logs every
// attempt.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	c := t.c
	target, err := c.resolve(req.URL)
	if err != nil {
		closeBody(req)
		return nil, err
	}
	ctx := req.Context()
	out := req.Clone(ctx)
	out.URL = target
	env := c.env.Load()
	setDefault(out.Header, logger.HeaderRequestID, logger.RequestID(ctx))
	if tp, ok := logger.Traceparent(logger.TraceID(ctx)); ok {
		setDefault(out.Header, logger.HeaderTraceparent, tp)
	}
	setDefault(out.Header, "User-Agent", env.userAgent)
	if c.key != "" && c.base != nil && target.Scheme == c.base.Scheme && target.Host == c.base.Host {
		// The key goes to the service it belongs to, never to another host
		// a request names.
		out.Header.Set(servicekey.Header, c.key)
	}

	started := time.Now()
	res, attempts, err := t.send(req, out, env.log)
	c.calls.add(res, err, attempts, time.Since(started))
	return res, err
}

// send sends out — req as it goes over the wire — until an attempt is not
// retried, and returns what that one ended with and how many there were.
func (t *transport) send(req, out *http.Request, log *slog.Logger) (res *http.Response, attempts int, err error) {
	c, ctx := t.c, req.Context()
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	for attempt := 1; ; attempt++ {
		sent := out
		if attempt > 1 {
			// A request of its own: the transport may still hold the
			// previous one while it finishes writing its body.
			sent = out.Clone(ctx)
			if req.GetBody != nil {
				if sent.Body, err = req.GetBody(); err != nil {
					return nil, attempt, err
				}
			}
		}
		started := time.Now()
		res, err := c.conns.RoundTrip(sent)
		latency := time.Since(started)

		wait, retry := time.Duration(0), false
		if attempt < c.maxAttempts && replayable {
			wait, retry = c.retry(sent, res, err, attempt)
		}
		c.log(log, sent, res, err, attempt, latency, wait, retry)
		if !retry {
			if err != nil && req.URL.Host == "" {
				// http.Client names the URL of the request, which has no
				// host: name where it went, without the query, as the
				// log does.
				to := *sent.URL
				to.RawQuery = ""
				err = &callError{to: to.Redacted(), err: err}
			}
			return res, attempt, err
		}
		if res != nil {
			// Read what is left, so that the connection can be reused.
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
			_ = res.Body.Close()
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done(): // the context of the caller, or the Timeout of the Client
			timer.Stop()
			return nil, attempt, ctx.Err()
		}
	}
}

// retry decides whether the attempt that ended with res or err is tried
// again, and after what wait. It never decides to wait past the deadline
// of the request.
func (c *Client) retry(req *http.Request, res *http.Response, err error, attempt int) (time.Duration, bool) {
	ctx := req.Context()
	if ctx.Err() != nil {
		return 0, false
	}
	wait := backoff(attempt)
	switch {
	case err != nil:
		// A request that could not be sent can be sent again whatever its
		// method; one that broke on the way may have been applied.
		sendAgain := dialFailed(err) || idempotent(req) && brokenConnection(err)
		if !sendAgain {
			return 0, false
		}
	case res.StatusCode == http.StatusTooManyRequests, res.StatusCode == http.StatusBadGateway,
		res.StatusCode == http.StatusServiceUnavailable, res.StatusCode == http.StatusGatewayTimeout:
		if !idempotent(req) {
			return 0, false
		}
		if after, ok := retryAfter(res.Header.Get("Retry-After")); ok {
			wait = after
		}
	default:
		return 0, false
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
		return 0, false
	}
	return wait, true
}

// idempotent reports whether applying req twice is the same as applying it
// once: by its method (RFC 9110, section 9.2.2), by an idempotency key or
// by the context of Idempotent.
func idempotent(req *http.Request) bool {
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}
	marked, _ := req.Context().Value(idempotentKey{}).(bool)
	return marked || req.Header.Get(HeaderIdempotencyKey) != ""
}

// dialFailed reports whether err happened before anything was sent: no
// connection could be opened.
func dialFailed(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// brokenConnection reports whether err is a connection that broke while
// the request was sent or the answer awaited.
func brokenConnection(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// retryAfter parses a Retry-After header: seconds or an HTTP date.
func retryAfter(v string) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return time.Duration(s) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0), true
	}
	return 0, false
}

func backoff(attempt int) time.Duration {
	d := minBackoff << (attempt - 1)
	if d > maxBackoff || d <= 0 {
		d = maxBackoff
	}
	return d/2 + rand.N(d/2)
}

// log writes the record of one attempt. A failure that is retried is a
// warning; a final one is an error, except a call its caller cancelled. A
// 4xx is an answer like a 2xx: what it means is for the caller to decide.
func (c *Client) log(log *slog.Logger, req *http.Request, res *http.Response, err error, attempt int, latency, wait time.Duration, retry bool) {
	attrs := []slog.Attr{
		slog.String("client", c.name),
		slog.String("method", req.Method),
		slog.String("host", req.URL.Host),
		slog.String("path", req.URL.Path),
	}
	msg, level := "http.client.completed", slog.LevelInfo
	if err != nil {
		msg, level = "http.client.failed", slog.LevelError
		if errors.Is(err, context.Canceled) {
			level = slog.LevelWarn
		}
	} else {
		attrs = append(attrs, slog.Int("status", res.StatusCode))
		if res.StatusCode >= http.StatusInternalServerError {
			level = slog.LevelError
		}
	}
	attrs = append(attrs, slog.Int64("latency_ms", latency.Milliseconds()), slog.Int("attempt", attempt))
	if retry {
		level = slog.LevelWarn
		attrs = append(attrs, slog.Int64("retry_in_ms", wait.Milliseconds()))
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	log.LogAttrs(req.Context(), level, msg, attrs...)
}

func setDefault(h http.Header, key, value string) {
	if value != "" && h.Get(key) == "" {
		h.Set(key, value)
	}
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// callError names where a call went. It stays a timeout when the error it
// wraps is one: url.Error, which http.Client puts around it, asks its Err
// directly and does not unwrap.
type callError struct {
	to  string
	err error
}

func (e *callError) Error() string { return "calling " + e.to + ": " + e.err.Error() }

func (e *callError) Unwrap() error { return e.err }

// Timeout reports whether the wrapped error is a timeout.
func (e *callError) Timeout() bool {
	var t interface{ Timeout() bool }
	return errors.As(e.err, &t) && t.Timeout()
}
