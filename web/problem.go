package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/logger"
)

// ProblemContentType is the media type of every error response (RFC 9457).
const ProblemContentType = "application/problem+json"

// Problem is the body of every error response: RFC 9457 problem details
// with two extension members.
//
// errorCode is a stable machine-readable code the client branches on, so
// that nobody has to parse the human-readable detail. When an error has no
// code of its own, one is derived from the status (not_found, conflict, …).
//
// requestId repeats the X-Request-Id header, so a user can quote it to
// support straight from the error message.
type Problem struct {
	huma.ErrorModel
	Code      string `json:"errorCode,omitempty" doc:"Stable machine-readable error code" example:"not_found"`
	RequestID string `json:"requestId,omitempty" doc:"Id of the failed request, the same as the X-Request-Id header"`
}

// Error returns an error that is rendered as a Problem with the given HTTP
// status, machine-readable code and human-readable detail. Return it from a
// handler:
//
//	return nil, web.Error(http.StatusConflict, "email_taken", "this email is already registered")
func Error(status int, code, detail string) error {
	return newProblem(status, code, detail)
}

// BadRequest is Error with status 400.
func BadRequest(code, detail string) error { return Error(http.StatusBadRequest, code, detail) }

// Unauthorized is Error with status 401.
func Unauthorized(code, detail string) error { return Error(http.StatusUnauthorized, code, detail) }

// Forbidden is Error with status 403.
func Forbidden(code, detail string) error { return Error(http.StatusForbidden, code, detail) }

// NotFound is Error with status 404.
func NotFound(code, detail string) error { return Error(http.StatusNotFound, code, detail) }

// Conflict is Error with status 409.
func Conflict(code, detail string) error { return Error(http.StatusConflict, code, detail) }

// ErrorCode returns the machine-readable code err is (or would be) reported
// with: the code of a Problem, otherwise the one derived from its HTTP
// status. An error that carries no status is an internal error.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var p *Problem
	if errors.As(err, &p) && p.Code != "" {
		return p.Code
	}
	var se huma.StatusError
	if errors.As(err, &se) {
		return codeForStatus(se.GetStatus())
	}
	return codeForStatus(http.StatusInternalServerError)
}

func newProblem(status int, code, detail string, errs ...error) *Problem {
	p := &Problem{
		ErrorModel: huma.ErrorModel{
			Title:  http.StatusText(status),
			Status: status,
			Detail: detail,
		},
		Code: code,
	}
	for _, err := range errs {
		if err == nil {
			continue
		}
		if d, ok := err.(huma.ErrorDetailer); ok {
			p.Errors = append(p.Errors, d.ErrorDetail())
		} else {
			p.Errors = append(p.Errors, &huma.ErrorDetail{Message: err.Error()})
		}
	}
	return p
}

// Huma builds its own errors (request validation, unexpected handler
// errors) through this package-level hook, and derives the error schema of
// the OpenAPI document from its result. Pointing it at Problem makes every
// error of the API one shape. The hook is stateless, so it is safe to set
// once for the process.
func init() {
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		return newProblem(status, "", msg, errs...)
	}
}

// finishProblem completes a Problem right before it is written: fills in
// the request id and the default code, and keeps the internals of server
// errors out of the response.
func (s *Server) finishProblem(ctx huma.Context, _ string, v any) (any, error) {
	p, ok := v.(*Problem)
	if !ok {
		return v, nil
	}
	// Work on a copy: the handler may have returned a shared value.
	out := *p
	if out.RequestID == "" {
		out.RequestID = logger.RequestID(ctx.Context())
	}
	if out.Code == "" {
		out.Code = codeForStatus(out.Status)
	}
	if out.Status >= http.StatusInternalServerError && len(out.Errors) > 0 {
		causes := make([]string, len(out.Errors))
		for i, d := range out.Errors {
			causes[i] = d.Message
		}
		s.log.ErrorContext(ctx.Context(), "http.request.failed",
			"method", ctx.Method(), "path", ctx.URL().Path, "status", out.Status, "causes", causes)
		out.Errors = nil
	}
	return &out, nil
}

// errorHandler renders errors that never reach Huma — unknown routes,
// oversized bodies, panics, errors from plain Fiber handlers — in the same
// Problem shape.
func (s *Server) errorHandler(c fiber.Ctx, err error) error {
	p := problemFor(err)
	status := p.Status
	p.RequestID = logger.RequestID(c.Context())

	// A person gets a page; a program gets the problem.
	if s.views != nil && acceptsHTML(c) && c.Method() == fiber.MethodGet {
		if renderErr := c.Status(status).Render(ErrorPage, p); renderErr == nil {
			return nil
		}
		c.Response().ResetBody()
	}
	return c.Status(status).JSON(p, ProblemContentType)
}

// problemFor resolves an error that reached Fiber — returned by a plain
// handler or a middleware, or raised by Fiber itself — to the problem it is
// answered with. It is the one place that decides the status of such an
// error: the error handler writes it, and the access log and the metrics
// record it (responseStatus), so the three cannot disagree.
func problemFor(err error) *Problem {
	status := http.StatusInternalServerError
	detail := "internal error"
	code := ""
	var (
		fe         *fiber.Error
		given      *Problem
		withStatus huma.StatusError
	)
	switch {
	case errors.As(err, &given):
		// A plain handler returned web.NotFound(…) and the like.
		status, code = given.Status, given.Code
		if status < http.StatusInternalServerError {
			detail = given.Detail
		}
	case errors.As(err, &fe):
		status = fe.Code
		if status < http.StatusInternalServerError {
			detail = fe.Message
		}
	case errors.As(err, &withStatus):
		status = withStatus.GetStatus()
		if status < http.StatusInternalServerError {
			detail = withStatus.Error()
		}
	case errors.Is(err, context.Canceled):
		// The client went away before the answer; nobody reads it, but the
		// log and the metrics must not count it as a failure of the server.
		status, detail = statusClientClosedRequest, "client closed request"
	}
	if code == "" {
		code = codeForStatus(status)
	}
	return newProblem(status, code, detail)
}

// ErrorPage is the name of the template an error is shown with to a
// browser, when the server has views: it receives the *Problem.
const ErrorPage = "error"

func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusGone:
		return "gone"
	case http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case http.StatusUnsupportedMediaType:
		return "unsupported_media_type"
	case http.StatusUnprocessableEntity:
		return "invalid_argument"
	case http.StatusTooManyRequests:
		return "too_many_requests"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case statusClientClosedRequest:
		return "client_closed_request"
	}
	if status >= http.StatusInternalServerError {
		return "internal_error"
	}
	return "http_" + strconv.Itoa(status)
}
