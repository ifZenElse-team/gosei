package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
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
//
// errors[] are the errors of single fields: of invalid input (422, see
// Invalid), or the members of the request a refusal of another status is
// about (Conflict with field errors). Each may carry the stable code of
// the rule it breaks (ErrorDetail.Code).
//
// The members before errorCode are those of huma.ErrorModel, with the same
// names and meaning.
type Problem struct {
	Type      string         `json:"type,omitempty" format:"uri" default:"about:blank" example:"https://example.com/errors/example" doc:"A URI reference to human-readable documentation for the error."`
	Title     string         `json:"title,omitempty" example:"Bad Request" doc:"A short, human-readable summary of the problem type. This value should not change between occurrences of the error."`
	Status    int            `json:"status,omitempty" example:"400" doc:"HTTP status code"`
	Detail    string         `json:"detail,omitempty" example:"Property foo is required but is missing." doc:"A human-readable explanation specific to this occurrence of the problem."`
	Instance  string         `json:"instance,omitempty" format:"uri" example:"https://example.com/error-log/abc123" doc:"A URI reference that identifies the specific occurrence of the problem."`
	Errors    []*ErrorDetail `json:"errors,omitempty" doc:"Optional list of individual error details"`
	Code      string         `json:"errorCode,omitempty" doc:"Stable machine-readable error code" example:"not_found"`
	RequestID string         `json:"requestId,omitempty" doc:"Id of the failed request, the same as the X-Request-Id header"`
}

// Error implements error: the detail.
func (p *Problem) Error() string { return p.Detail }

// GetStatus implements huma.StatusError: the HTTP status.
func (p *Problem) GetStatus() int { return p.Status }

// ContentType implements huma.ContentTypeFilter: a problem is sent as
// application/problem+json.
func (p *Problem) ContentType(ct string) string {
	if ct == "application/json" {
		return ProblemContentType
	}
	return ct
}

// ErrorDetail is one entry of errors[]: what is wrong (Message), where
// (Location, the part of the request then the path of the member:
// "body.items[3].key"), the value found there (Value, left out when nil)
// and the stable code of the rule it breaks (Code, lower snake_case, left
// out when empty). Failed tags give no code; a rule of the application
// gives one with WithCode and declares it with FieldCodes.
type ErrorDetail struct {
	Message  string `json:"message,omitempty" doc:"Error message text"`
	Location string `json:"location,omitempty" doc:"Where the error occurred, e.g. 'body.items[3].tags' or 'path.thing-id'"`
	Value    any    `json:"value,omitempty" doc:"The value at the given location"`
	Code     string `json:"code,omitempty" doc:"Stable machine-readable code of the rule the value breaks, when it has one"`
}

// Error implements error.
func (e *ErrorDetail) Error() string {
	if e.Location == "" && e.Value == nil {
		return e.Message
	}
	return e.Location + ": " + e.Message
}

// WithCode sets the stable code of the rule the field breaks — lower
// snake_case, declared for the operation with FieldCodes — and returns the
// field error:
//
//	web.FieldError("body.fields[2].key", "is used twice", key).WithCode("duplicate_key")
//
// A client tells two rules about one member apart by it, never by the
// message.
func (e *ErrorDetail) WithCode(code string) *ErrorDetail {
	e.Code = code
	return e
}

// Error returns an error that is rendered as a Problem with the given HTTP
// status, machine-readable code and human-readable detail. Return it from a
// handler:
//
//	return nil, web.Error(http.StatusConflict, "email_taken", "this email is already registered")
//
// It is problem.New as a *Problem: the error model is the one of the core
// package problem; the constructors here
// return a *Problem, the type an application of the web module expects
// (errors.As, webtest's Problem), and the HTTP server answers the errors of
// package problem exactly like them.
//
// A refusal about particular members of the request names them with field
// errors, in errors[] (invalid input is Invalid, with status 422):
//
//	return nil, web.Conflict("form_unknown", "a subscription names a form that is not live",
//		web.FieldError("body.subscriptions[2].formId", "the form is not live", id))
func Error(status int, code, detail string, fields ...*ErrorDetail) error {
	d, _ := problem.From(problem.New(status, code, detail))
	p := problemOf(d)
	for _, f := range fields {
		if f != nil {
			p.Errors = append(p.Errors, f)
		}
	}
	return p
}

// BadRequest is Error with status 400.
func BadRequest(code, detail string, fields ...*ErrorDetail) error {
	return Error(http.StatusBadRequest, code, detail, fields...)
}

// Unauthorized is Error with status 401.
func Unauthorized(code, detail string, fields ...*ErrorDetail) error {
	return Error(http.StatusUnauthorized, code, detail, fields...)
}

// Forbidden is Error with status 403.
func Forbidden(code, detail string, fields ...*ErrorDetail) error {
	return Error(http.StatusForbidden, code, detail, fields...)
}

// NotFound is Error with status 404.
func NotFound(code, detail string, fields ...*ErrorDetail) error {
	return Error(http.StatusNotFound, code, detail, fields...)
}

// Conflict is Error with status 409: a valid request refused because of
// the current state.
func Conflict(code, detail string, fields ...*ErrorDetail) error {
	return Error(http.StatusConflict, code, detail, fields...)
}

// CodeInvalidArgument is the errorCode of invalid input: of a request that
// fails the validation of its tags, and of Invalid. It is
// problem.CodeInvalidArgument.
const CodeInvalidArgument = problem.CodeInvalidArgument

// The errorCodes derived from a status, those of package problem: what an
// error without a code of its own is answered with — web.Forbidden("",
// …), a refusal of the access of an operation, an unknown route.
const (
	CodeBadRequest           = problem.CodeBadRequest           // 400
	CodeUnauthenticated      = problem.CodeUnauthenticated      // 401
	CodeForbidden            = problem.CodeForbidden            // 403
	CodeNotFound             = problem.CodeNotFound             // 404
	CodeMethodNotAllowed     = problem.CodeMethodNotAllowed     // 405
	CodeConflict             = problem.CodeConflict             // 409
	CodeGone                 = problem.CodeGone                 // 410
	CodePayloadTooLarge      = problem.CodePayloadTooLarge      // 413
	CodeUnsupportedMediaType = problem.CodeUnsupportedMediaType // 415
	CodeTooManyRequests      = problem.CodeTooManyRequests      // 429
	CodeClientClosedRequest  = problem.CodeClientClosedRequest  // 499
	CodeInternalError        = problem.CodeInternalError        // 5xx
	CodeUnavailable          = problem.CodeUnavailable          // 503
)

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
// list collected beforehand, use InvalidAll.
func Invalid(first *ErrorDetail, more ...*ErrorDetail) error {
	p := newProblem(http.StatusUnprocessableEntity, CodeInvalidArgument, validationFailed)
	p.Errors = append([]*ErrorDetail{first}, more...)
	return p
}

// InvalidAll is Invalid for field errors collected in a slice: the same
// answer, with the non-nil entries of errs in their order. Without any, it
// returns nil — no field error, no invalid input — so a check that
// collects its errors ends with it, like errors.Join:
//
//	var errs []*web.ErrorDetail
//	for i, f := range in.Body.Fields {
//		if seen[f.Key] {
//			errs = append(errs, web.FieldError(fmt.Sprintf("body.fields[%d].key", i), "is used twice", f.Key))
//		}
//		seen[f.Key] = true
//	}
//	if err := web.InvalidAll(errs); err != nil {
//		return nil, err
//	}
//
// The slice is not kept: changing it afterwards changes nothing in the
// error.
func InvalidAll(errs []*ErrorDetail) error {
	var kept []*ErrorDetail
	for _, e := range errs {
		if e != nil {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return Invalid(kept[0], kept[1:]...)
}

// FieldError is one entry of errors[], for Invalid and the refusals of
// Error: what is wrong (message), where (location) and the value found
// there (nil for none). WithCode gives it the code of its rule.
//
// The location is written the way a failed tag reports it: the part of the
// request, then the path of the member — "body.slug",
// "body.fields[3].key", "query.pageSize", "path.id", "header.X-Tenant".
func FieldError(location, message string, value any) *ErrorDetail {
	return &ErrorDetail{Location: location, Message: message, Value: value}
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
		Title:  http.StatusText(status),
		Status: status,
		Detail: detail,
		Code:   code,
	}
	for _, err := range errs {
		if err == nil {
			continue
		}
		if d, ok := err.(huma.ErrorDetailer); ok {
			hd := d.ErrorDetail()
			p.Errors = append(p.Errors, &ErrorDetail{Message: hd.Message, Location: hd.Location, Value: hd.Value})
		} else {
			p.Errors = append(p.Errors, &ErrorDetail{Message: err.Error()})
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
					p := problemOf(d)
					if d.Status >= http.StatusInternalServerError {
						// The cause — which call to which service failed —
						// is for the log: finishProblem writes it there and
						// takes it out of the answer.
						p.Errors = append(p.Errors, &ErrorDetail{Message: err.Error()})
					}
					return p
				}
			}
		}
		p := newProblem(status, "", msg, errs...)
		if status == http.StatusUnprocessableEntity {
			for i, d := range p.Errors {
				// The wording comes last: the place of a missing member is
				// read from Huma's.
				d = locateMissingMember(locateFormPart(d))
				d.Message = humanMessage(d.Message)
				p.Errors[i] = d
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
func locateMissingMember(d *ErrorDetail) *ErrorDetail {
	if d == nil || d.Location == "" {
		return d
	}
	name, ok := missingMember(d.Message)
	if !ok {
		return d
	}
	return &ErrorDetail{Location: d.Location + "." + name, Message: d.Message}
}

// unknownQueryParameter is the message Huma gives a query parameter the
// operation does not declare.
const unknownQueryParameter = "unknown query parameter"

// withUnknownQueryValues gives the error of a query parameter the operation
// does not declare the value the request sent, as every other error of
// invalid input has: Huma reports it with an empty value, which a client
// cannot tell from an empty parameter. A parameter sent without a value
// has none. The errors are copied when one changes.
func withUnknownQueryValues(ctx huma.Context, errs []*ErrorDetail) []*ErrorDetail {
	var out []*ErrorDetail
	for i, d := range errs {
		name, ok := strings.CutPrefix(d.Location, "query.")
		if !ok || d.Message != unknownQueryParameter || d.Value != "" {
			continue
		}
		if out == nil {
			out = slices.Clone(errs)
		}
		fixed := *d
		fixed.Value = nil
		if v := ctx.Query(name); v != "" {
			fixed.Value = v
		}
		out[i] = &fixed
	}
	if out == nil {
		return errs
	}
	return out
}

// locateFormPart reports an error of a part of a multipart form in the
// body, where it is: Huma reports a file at the bare name of its part
// ("file") and a value at "form.<name>", while every other member of a
// body is at "body.<path>". A location with the prefix of another part of
// the request is left as it is.
func locateFormPart(d *ErrorDetail) *ErrorDetail {
	if d == nil || d.Location == "" {
		return d
	}
	if rest, ok := strings.CutPrefix(d.Location, "form."); ok {
		out := *d
		out.Location = "body." + rest
		return &out
	}
	first, _, _ := strings.Cut(d.Location, ".")
	first, _, _ = strings.Cut(first, "[")
	switch first {
	case "body", "path", "query", "header", "cookie":
		return d
	}
	out := *d
	out.Location = "body." + d.Location
	return &out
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
	if out.Status == http.StatusUnprocessableEntity {
		out.Errors = withUnknownQueryValues(ctx, out.Errors)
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
	if errors.Is(err, fiber.ErrRequestEntityTooLarge) {
		// The server refused the body before any handler — the page of a
		// form included — could see it: the person learns the limit.
		limit := s.cfg.BodyLimit
		if limit <= 0 {
			limit = fiber.DefaultBodyLimit
		}
		p.Detail = "the request is larger than this server takes: at most " + byteSize(limit)
	}

	// A person gets a page — after following a link, and after posting a
	// form —; a program gets the problem.
	if s.views != nil && acceptsHTML(c) {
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
	var details []*ErrorDetail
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
		if unreadableRequest(err) {
			detail = errUnreadableRequest.Error()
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
// core, problem.CodeFor.
func codeForStatus(status int) string { return problem.CodeFor(status) }

// byteSize is a number of bytes as a person reads it: 4 MiB, 512 KiB, 100 bytes.
func byteSize(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return strconv.Itoa(n>>20) + " MiB"
	case n >= 1<<10 && n%(1<<10) == 0:
		return strconv.Itoa(n>>10) + " KiB"
	}
	return strconv.Itoa(n) + " bytes"
}

// errUnreadableRequest is what a request the server cannot read as HTTP is
// told, and what the log records of it.
var errUnreadableRequest = errors.New("the request line or the headers are malformed; a space or another character of a path or a query that is not allowed there is sent escaped (%20)")

// unreadableRequest reports whether err is fasthttp's refusal of a request
// it could not read — its text quotes the bytes of the request, the headers
// and their secrets included, which neither the answer nor the log repeats.
func unreadableRequest(err error) bool {
	var fe *fiber.Error
	return errors.As(err, &fe) && fe.Code == http.StatusBadRequest && strings.HasPrefix(fe.Message, "error when reading request")
}
