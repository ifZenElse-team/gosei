package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/problem"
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
//
// It is problem.New as a *Problem: the error model is the one of the core
// package problem, which the gRPC server answers too; the constructors here
// return a *Problem, the type an application of the web module expects
// (errors.As, webtest's Problem), and the HTTP server answers the errors of
// package problem exactly like them.
func Error(status int, code, detail string) error {
	d, _ := problem.From(problem.New(status, code, detail))
	return problemOf(d)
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

// CodeInvalidArgument is the errorCode of invalid input: of a request that
// fails the validation of its tags, and of Invalid. It is
// problem.CodeInvalidArgument.
const CodeInvalidArgument = problem.CodeInvalidArgument

// Invalid returns the error of invalid input that the application finds in
// its own code — a rule the tags of the input cannot express. It is
// answered exactly like a request that fails the validation of its tags:
// status 422, errorCode "invalid_argument", detail "validation failed",
// and one entry in errors[] per field error, in the order given. It works
// the same when returned from an operation and from a plain route.
//
//	if !slugPattern.MatchString(in.Body.Slug) {
//		return nil, web.Invalid(web.FieldError("body.slug", "must be lower-case letters, digits and dashes", in.Body.Slug))
//	}
//
// It takes at least one field error, because invalid input without errors[]
// would be a second shape of the same answer. To report the errors of a
// list collected beforehand: web.Invalid(errs[0], errs[1:]...).
func Invalid(first *huma.ErrorDetail, more ...*huma.ErrorDetail) error {
	p := newProblem(http.StatusUnprocessableEntity, CodeInvalidArgument, validationFailed)
	p.Errors = append([]*huma.ErrorDetail{first}, more...)
	return p
}

// FieldError is one entry of errors[] for Invalid: what is wrong
// (message), where (location) and the value found there (nil for none).
//
// The location is written the way a failed tag reports it: the part of the
// request, then the path of the member — "body.slug",
// "body.fields[3].key", "query.pageSize", "path.id", "header.X-Tenant".
func FieldError(location, message string, value any) *huma.ErrorDetail {
	return &huma.ErrorDetail{Location: location, Message: message, Value: value}
}

// validationFailed is the detail Huma gives a request that fails
// validation.
const validationFailed = "validation failed"

// ErrorCode returns the machine-readable code err is (or would be) reported
// with: the code of an error that carries problem details — a Problem, or
// an error of package problem —, otherwise the one derived from its HTTP
// status. An error that carries no status is an internal error.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if d, ok := problem.From(err); ok {
		if d.Code != "" {
			return d.Code
		}
		return codeForStatus(d.Status)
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

// The two package-level settings of Huma that web sets — the one exception
// to the rule of no global state, because Huma offers them nowhere else.
// Both are stateless, so they are safe to set once for the process; both
// apply to every Huma API of the process.
//
// Huma builds its own errors (request validation, unexpected handler
// errors) through the hook huma.NewError, and derives the error schema of
// the OpenAPI document from its result. Pointing it at Problem makes every
// error of the API one shape.
//
// huma.DefaultArrayNullable is whether a slice is "array or null" in the
// schema. Huma's default, true, lets null through where a list is expected
// — past minItems, since a null value skips every other check of its
// schema. A list is an array, never null, unless its member says
// nullable:"true"; a nil slice in a response is sent as [] where the
// schema says array (listFiller).
func init() {
	huma.DefaultArrayNullable = false
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		// An operation that returns an error Huma does not know as one with
		// a status has it wrapped here as a 500. An error of package
		// problem carries its own status, and is answered with it.
		if status >= http.StatusInternalServerError {
			for _, err := range errs {
				if d, ok := problem.From(err); ok {
					return problemOf(d)
				}
			}
		}
		p := newProblem(status, "", msg, errs...)
		if status == http.StatusUnprocessableEntity {
			for i, d := range p.Errors {
				p.Errors[i] = locateMissingMember(d)
			}
		}
		return p
	}
}

// locateMissingMember reports a missing member at its own location.
//
// Huma reports a required member that is missing — and one that
// dependentRequired asks for — at the object that lacks it, with the
// object as the value: {"location": "body", "message": "expected required
// property slug to be present", "value": {…}}. A wrong value of the same
// member is at "body.slug", so a client would have to read the message to
// learn which field it is. The name is recovered from the message, which
// Huma builds from one format (validation.MsgExpectedRequiredProperty, …)
// with huma.ErrorFormatter; the entry then names the member and has no
// value. A message that does not have that form is left as it is.
func locateMissingMember(d *huma.ErrorDetail) *huma.ErrorDetail {
	if d == nil || d.Location == "" {
		return d
	}
	name, ok := missingMember(d.Message)
	if !ok {
		return d
	}
	return &huma.ErrorDetail{Location: d.Location + "." + name, Message: d.Message}
}

// missingMember is the name of the member a message of Huma says is
// missing.
func missingMember(msg string) (string, bool) {
	const mark1, mark2 = "\x00", "\x01"

	// "expected required property %s to be present"
	required := validation.MsgExpectedRequiredProperty
	if prefix, suffix, ok := strings.Cut(huma.ErrorFormatter(required, mark1), mark1); ok {
		if rest, ok := strings.CutPrefix(msg, prefix); ok {
			member, ok := strings.CutSuffix(rest, suffix)
			if ok && member != "" && huma.ErrorFormatter(required, member) == msg {
				return member, true
			}
		}
	}

	// "expected property %s to be present when %s is present"
	dependent := validation.MsgExpectedDependentRequiredProperty
	prefix, tail, ok := strings.Cut(huma.ErrorFormatter(dependent, mark1, mark2), mark1)
	if !ok {
		return "", false
	}
	middle, suffix, ok := strings.Cut(tail, mark2)
	if !ok {
		return "", false
	}
	rest, ok := strings.CutPrefix(msg, prefix)
	if !ok {
		return "", false
	}
	rest, ok = strings.CutSuffix(rest, suffix)
	if !ok {
		return "", false
	}
	member, present, ok := strings.Cut(rest, middle)
	if !ok || member == "" || huma.ErrorFormatter(dependent, member, present) != msg {
		return "", false
	}
	return member, true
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
	var details []*huma.ErrorDetail
	var (
		fe         *fiber.Error
		given      *Problem
		carrier    problem.Carrier
		withStatus huma.StatusError
	)
	switch {
	case errors.As(err, &given):
		// A plain handler returned web.NotFound(…), web.Invalid(…) and the
		// like.
		status, code = given.Status, given.Code
		if status < http.StatusInternalServerError {
			detail, details = given.Detail, given.Errors
		}
	case errors.As(err, &carrier):
		// An error of package problem: problem.NotFound(…) and the like.
		given = problemOf(carrier.ProblemDetails())
		status, code = given.Status, given.Code
		if status < http.StatusInternalServerError {
			detail, details = given.Detail, given.Errors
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
	p := newProblem(status, code, detail)
	p.Errors = details
	return p
}

// ErrorPage is the name of the template an error is shown with to a
// browser, when the server has views: it receives the *Problem.
const ErrorPage = "error"

// codeForStatus is the errorCode derived from a status: the table of the
// core, problem.CodeFor, which the gRPC server uses too.
func codeForStatus(status int) string { return problem.CodeFor(status) }
