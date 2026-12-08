package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// maxExcerpt is the longest part of an answer a StatusError keeps.
const maxExcerpt = 512

// NewJSONRequest returns a request whose body is body encoded to JSON, with
// Content-Type application/json; a nil body sends none. The body can be
// sent again, so the request is retried when it is safe to (see
// Config.MaxAttempts). target is a path, resolved against the base URL of
// the client, or an absolute URL. Set more headers on the request before
// sending it — an idempotency key, say.
func NewJSONRequest(ctx context.Context, method, target string, body any) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("httpclient: the body of %s %s does not encode to JSON: %w", method, target, err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, r)
	if err != nil {
		return nil, fmt.Errorf("httpclient: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// DoJSON sends req and decodes a 2xx answer into out (a pointer), unless
// out is nil or the answer has no body. Any other status — a 3xx included,
// as the client follows no redirect — is a *StatusError. The body of the
// answer is always closed.
func (c *Client) DoJSON(req *http.Request, out any) error {
	if out != nil && req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
	}()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		excerpt, _ := io.ReadAll(io.LimitReader(res.Body, maxExcerpt))
		return &StatusError{
			Method: req.Method,
			URL:    describe(res.Request.URL),
			Status: res.StatusCode,
			Body:   strings.ToValidUTF8(trimRune(excerpt), "�"),
		}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil && err != io.EOF {
		return fmt.Errorf("httpclient: %s %s answered %d with a body that does not decode into %T: %w",
			req.Method, describe(res.Request.URL), res.StatusCode, out, err)
	}
	return nil
}

// StatusError is the error of DoJSON for an answer whose status is not
// 2xx.
type StatusError struct {
	// Method and URL are those of the request; the URL has neither the
	// query nor credentials.
	Method string
	URL    string
	// Status is the status code of the answer.
	Status int
	// Body is the start of the body of the answer, at most 512 bytes.
	Body string
}

// Error returns "httpclient: POST http://notifier:8080/send: 503 Service
// Unavailable: <the start of the body>".
func (e *StatusError) Error() string {
	msg := fmt.Sprintf("httpclient: %s %s: %d %s", e.Method, e.URL, e.Status, http.StatusText(e.Status))
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// describe is u without the query, the fragment and credentials: what may
// go into an error or a log record.
func describe(u *url.URL) string {
	if u == nil {
		return ""
	}
	v := *u
	v.User, v.RawQuery, v.ForceQuery, v.Fragment, v.RawFragment = nil, "", false, "", ""
	return v.String()
}

// trimRune drops a rune cut in half at the end of b.
func trimRune(b []byte) string {
	for i := 0; i < utf8.UTFMax && len(b) > 0; i++ {
		if r, size := utf8.DecodeLastRune(b); r != utf8.RuneError || size > 1 {
			break
		}
		b = b[:len(b)-1]
	}
	return string(b)
}
