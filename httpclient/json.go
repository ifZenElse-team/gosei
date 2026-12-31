package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/ifzenelse-team/gosei/problem"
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
//
// The type of out says what the caller needs of the answer: a field that is
// neither a pointer nor tagged omitempty (or omitzero) must be in it, at any
// depth. An answer that lacks one — the other service renamed a member — or
// does not decode is an *AnswerError, never a zero that nobody notices. A
// member that is null is there.
//
// The error of DoJSON is one a handler can return as it is: it carries the
// problem to answer (problem.Carrier). A refusal of the other service is
// passed on, a service that is down is 503, one that does not answer in time
// 504, everything else 502 without a word of what the other service said;
// see StatusError.ProblemDetails. It also says whether trying again can help
// (gosei.IsPermanent), for the jobs and event handlers that return it.
func (c *Client) DoJSON(req *http.Request, out any) error {
	if out != nil && req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	res, err := c.Do(req)
	if err != nil {
		return &callFailure{err: err}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
	}()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return statusError(req, res)
	}
	if out == nil {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return &callFailure{err: fmt.Errorf("httpclient: %s %s answered %d and broke off: %w", req.Method, describe(res.Request.URL), res.StatusCode, err)}
	}
	answer := AnswerError{Service: c.name, Method: req.Method, URL: describe(res.Request.URL), Status: res.StatusCode, Type: reflect.TypeOf(out)}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(out); err == io.EOF {
		return nil
	} else if err != nil {
		answer.Err = err
		return &answer
	}
	if answer.Missing = missing(answer.Type, body[:dec.InputOffset()], ""); len(answer.Missing) > 0 {
		return &answer
	}
	return nil
}

// AnswerError is the error of DoJSON for a 2xx answer that is not what the
// caller reads: it does not decode into the type given, or lacks members
// that type needs. The other service may have applied the request. It is
// permanent (gosei.IsPermanent): the answer stays what it is until one of
// the two services is changed.
type AnswerError struct {
	// Service is the name of the client ("billing").
	Service string
	// Method and URL are those of the request; the URL has neither the
	// query nor credentials.
	Method string
	URL    string
	// Status is the status code of the answer.
	Status int
	// Type is the type the answer was to be decoded into.
	Type reflect.Type
	// Missing are the paths of the members the answer lacks ("total",
	// "lines[0].sku").
	Missing []string
	// Err is why the answer does not decode; nil when it decodes and lacks
	// members.
	Err error
}

// Error names the service, the operation and what is wrong: `httpclient:
// billing: POST http://billing:8080/v1/quotes answered 201 without "total",
// which *orders.quote needs: …`.
func (e *AnswerError) Error() string {
	head := fmt.Sprintf("httpclient: %s: %s %s answered %d ", e.Service, e.Method, e.URL, e.Status)
	if e.Err != nil {
		return head + fmt.Sprintf("with a body that does not decode into %v: %v", e.Type, e.Err)
	}
	names, more := e.Missing, ""
	if len(names) > 5 {
		names, more = names[:5], fmt.Sprintf(" and %d more", len(names)-5)
	}
	return head + fmt.Sprintf(`without "%s"%s, which %v needs: renamed or removed there, or optional — then make the field a pointer or tag it omitempty`,
		strings.Join(names, `", "`), more, e.Type)
}

// Unwrap returns Err.
func (e *AnswerError) Unwrap() error { return e.Err }

// Permanent reports true: see gosei.IsPermanent.
func (e *AnswerError) Permanent() bool { return true }

// ProblemDetails implements problem.Carrier: 502, a fault between the
// services.
func (e *AnswerError) ProblemDetails() problem.Details { return badGateway }

// StatusError is the error of DoJSON for an answer whose status is not
// 2xx.
type StatusError struct {
	// Method and URL are those of the request; the URL has neither the
	// query nor credentials.
	Method string
	URL    string
	// Status is the status code of the answer.
	Status int
	// Body is the start of the body of the answer, at most 512 bytes: for a
	// log, not for a program — read Problem or Code.
	Body string
	// Problem is what the answer says when it is a problem (RFC 9457,
	// application/problem+json), as every error of a gosei service is: its
	// errorCode, its detail and its field errors, named as the other service
	// names them. It is nil for any other answer.
	Problem *problem.Details

	retryAfter bool // the answer asks to try again
}

// maxProblem is the largest problem a StatusError reads.
const maxProblem = 1 << 20

func statusError(req *http.Request, res *http.Response) *StatusError {
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxProblem))
	e := &StatusError{
		Method: req.Method,
		URL:    describe(res.Request.URL),
		Status: res.StatusCode,
		Body:   strings.ToValidUTF8(trimRune(body[:min(len(body), maxExcerpt)]), "\uFFFD"),
	}
	_, e.retryAfter = retryAfter(res.Header.Get("Retry-After"))
	if media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type")); err != nil || media != "application/problem+json" {
		return e
	}
	// The members web.Problem writes.
	var p struct {
		Detail string `json:"detail"`
		Code   string `json:"errorCode"`
		Errors []struct {
			Message  string `json:"message"`
			Location string `json:"location"`
			Value    any    `json:"value"`
			Code     string `json:"code"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &p) != nil {
		return e
	}
	e.Problem = &problem.Details{Status: res.StatusCode, Code: p.Code, Detail: p.Detail}
	for _, f := range p.Errors {
		e.Problem.Fields = append(e.Problem.Fields, problem.Field{Location: f.Location, Message: f.Message, Value: f.Value, Code: f.Code})
	}
	return e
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

// Code returns the errorCode of the problem the other service answered
// ("sku_unknown"), or "" when the answer has none:
//
//	var refused *httpclient.StatusError
//	if errors.As(err, &refused) && refused.Code() == "sku_unknown" {
//		return errNotSold
//	}
func (e *StatusError) Code() string {
	if e.Problem == nil {
		return ""
	}
	return e.Problem.Code
}

// The errorCodes of web.Idempotent. The key is of this service, not of its
// client.
const (
	codeKeyInUse  = "idempotency_key_in_use"
	codeKeyReused = "idempotency_key_reused"
)

// Permanent reports whether trying again cannot help (gosei.IsPermanent): a
// 4xx refuses the request for good. Not so 408, 425 and 429, an answer with
// Retry-After and an Idempotency-Key still in use, which ask to try later;
// 401, 403, 405 and the 404 not_found of a gosei service without such a
// route, which are about the two services — a key, a deployment — and are
// put right without a change of the request; and a 3xx or a 5xx.
//
// A handler that knows better says so: gosei.Retryable for the 404 of what
// the other service will know in a moment, gosei.Permanent for the 500 it
// will not try again.
func (e *StatusError) Permanent() bool {
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed,
		http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return false
	case http.StatusNotFound:
		if e.Code() == problem.CodeNotFound {
			return false
		}
	}
	return e.Status >= 400 && e.Status < 500 && !e.retryAfter && e.Code() != codeKeyInUse
}

// ProblemDetails implements problem.Carrier: what the server of this
// application answers when a handler returns the error as it is.
//
//   - A refusal of the other service's handlers — a 4xx that is a problem
//     with an errorCode — is passed on: its status, errorCode, detail and
//     field errors (without the values, which this service sent). It is a
//     public answer of that service, meant for its clients.
//   - 503, and 429 without an errorCode, is 503; 504 and 408 are 504; both
//     with the errorCode of the other service when it gives one.
//   - Anything else is 502 internal_error, without a word of the other
//     service: a 5xx; a 4xx without an errorCode; and what faults this
//     service, not its client — 401 and 403 (its key), 404 not_found, 405,
//     406 and 415 (no such route there), an Idempotency-Key used twice.
//
// A handler that answers otherwise asks for Code and returns its own error.
func (e *StatusError) ProblemDetails() problem.Details {
	code := e.Code()
	switch e.Status {
	case http.StatusServiceUnavailable:
		return unavailable(code)
	case http.StatusGatewayTimeout, http.StatusRequestTimeout:
		return timedOut(code)
	case http.StatusTooManyRequests:
		if code == "" {
			return unavailable("")
		}
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotAcceptable, http.StatusUnsupportedMediaType:
		return badGateway
	}
	switch {
	case code == codeKeyInUse:
		return unavailable("")
	case e.Status < 400 || e.Status > 499, code == "", code == codeKeyReused,
		e.Status == http.StatusNotFound && code == problem.CodeNotFound:
		return badGateway
	}
	d := *e.Problem
	d.Fields = append([]problem.Field(nil), d.Fields...)
	for i := range d.Fields {
		d.Fields[i].Value = nil
	}
	return d
}

var badGateway = problem.Details{Status: http.StatusBadGateway, Code: problem.CodeFor(http.StatusBadGateway),
	Detail: "a service this request needs failed"}

func unavailable(code string) problem.Details {
	if code == "" {
		code = problem.CodeFor(http.StatusServiceUnavailable)
	}
	return problem.Details{Status: http.StatusServiceUnavailable, Code: code, Detail: "a service this request needs is unavailable; try again"}
}

func timedOut(code string) problem.Details {
	if code == "" {
		code = problem.CodeFor(http.StatusGatewayTimeout)
	}
	return problem.Details{Status: http.StatusGatewayTimeout, Code: code, Detail: "a service this request needs did not answer in time; try again"}
}

// callFailure is the error of DoJSON for a call without a whole answer. Its
// text and chain are those of the error of the call.
type callFailure struct{ err error }

func (e *callFailure) Error() string { return e.err.Error() }

func (e *callFailure) Unwrap() error { return e.err }

// Timeout reports whether the call ran out of time.
func (e *callFailure) Timeout() bool {
	var t interface{ Timeout() bool }
	return errors.Is(e.err, context.DeadlineExceeded) || errors.As(e.err, &t) && t.Timeout()
}

// ProblemDetails implements problem.Carrier: 504 for a call that ran out of
// time, 499 for one its caller gave up, 503 for a service that was not
// reached, or went away before it answered.
func (e *callFailure) ProblemDetails() problem.Details {
	switch {
	case e.Timeout():
		return timedOut("")
	case errors.Is(e.err, context.Canceled):
		return problem.Details{Status: problem.StatusClientClosedRequest, Code: problem.CodeClientClosedRequest, Detail: "the caller gave up"}
	}
	return unavailable("")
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
