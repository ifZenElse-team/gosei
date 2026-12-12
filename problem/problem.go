// Package problem is the error model of a gosei application as a transport
// sees it: an error that carries an HTTP status class, a machine-readable
// errorCode, a human-readable detail and the errors of single fields.
//
// The HTTP server of the web module answers such an error as an RFC 9457
// problem; the gRPC server of the rpc module answers it with the gRPC
// status of the same class, the errorCode in an ErrorInfo and the field
// errors in a BadRequest. The errors of the web module (web.NotFound,
// web.Invalid, …) carry problem details, so a service returns the same
// error to both transports.
//
// This package is the one error model of gosei: its constructors and the
// table of the codes derived from a status (CodeFor) are the ones both
// transports use. The HTTP server answers an error of this package exactly
// like the error of web with the same status — web.NotFound is
// problem.NotFound as a *web.Problem —, and the gRPC server answers both.
// An application of the web module keeps using web's constructors, whose
// *web.Problem it may inspect; a service without the web module (gRPC
// alone) and code that must not import it (a service layer, a library)
// use these.
package problem

import (
	"errors"
	"net/http"
	"strconv"
)

// Details is what a transport reads from an error to answer it.
type Details struct {
	// Status is the HTTP status of the error: its class for every
	// transport.
	Status int
	// Code is the errorCode the client branches on; "" means the code
	// derived from Status (see CodeFor).
	Code string
	// Detail is the human-readable explanation. A transport does not send
	// the detail of a server error (5xx): it may hold internals.
	Detail string
	// Fields are the errors of single fields: of invalid input (422),
	// or the members a refusal of another status is about — the one entry
	// of a list that conflicts, say.
	Fields []Field
}

// Field is one error of a single field: where (Location), what is wrong
// (Message), the value found there (nil for none) and, optionally, the
// stable code of the rule it breaks (Code, lower snake_case), for a client
// to tell apart two rules about one member without reading the message.
type Field struct {
	Location string
	Message  string
	Value    any
	Code     string
}

// WithCode returns the field error with the stable code of the rule it
// breaks.
func (f Field) WithCode(code string) Field {
	f.Code = code
	return f
}

// Carrier is implemented by errors that carry problem details: *web.Problem
// and the errors of this package.
type Carrier interface {
	error
	ProblemDetails() Details
}

// From returns the problem details of err, or of the first error in its
// chain that carries them, and false when none does.
func From(err error) (Details, bool) {
	var c Carrier
	if !errors.As(err, &c) {
		return Details{}, false
	}
	return c.ProblemDetails(), true
}

// The errorCodes derived from a status (CodeFor): what an error without a
// code of its own is reported with, and what a client or a test compares
// a refusal with.
const (
	// CodeInvalidArgument is the errorCode of invalid input (see Invalid):
	// status 422.
	CodeInvalidArgument = "invalid_argument"
	// CodeBadRequest is the errorCode of status 400.
	CodeBadRequest = "bad_request"
	// CodeUnauthenticated is the one errorCode of status 401: the caller has
	// no identity, or one that could not be established.
	CodeUnauthenticated = "unauthenticated"
	// CodeForbidden is the errorCode of status 403.
	CodeForbidden = "forbidden"
	// CodeNotFound is the errorCode of status 404.
	CodeNotFound = "not_found"
	// CodeMethodNotAllowed is the errorCode of status 405.
	CodeMethodNotAllowed = "method_not_allowed"
	// CodeConflict is the errorCode of status 409.
	CodeConflict = "conflict"
	// CodeGone is the errorCode of status 410.
	CodeGone = "gone"
	// CodePayloadTooLarge is the errorCode of status 413.
	CodePayloadTooLarge = "payload_too_large"
	// CodeUnsupportedMediaType is the errorCode of status 415.
	CodeUnsupportedMediaType = "unsupported_media_type"
	// CodeTooManyRequests is the errorCode of status 429.
	CodeTooManyRequests = "too_many_requests"
	// CodeClientClosedRequest is the errorCode of status 499: the client
	// went away before the answer.
	CodeClientClosedRequest = "client_closed_request"
	// CodeInternalError is the errorCode of a status 5xx without a name of
	// its own.
	CodeInternalError = "internal_error"
	// CodeUnavailable is the errorCode of status 503.
	CodeUnavailable = "unavailable"
)

// New returns an error with the given HTTP status, errorCode and detail,
// and the field errors the refusal is about, if any: the members of the
// request it concerns, in the order given.
func New(status int, code, detail string, fields ...Field) error {
	return &problemError{d: Details{Status: status, Code: code, Detail: detail, Fields: fields}}
}

// BadRequest is New with status 400.
func BadRequest(code, detail string, fields ...Field) error {
	return New(http.StatusBadRequest, code, detail, fields...)
}

// Unauthorized is New with status 401.
func Unauthorized(code, detail string, fields ...Field) error {
	return New(http.StatusUnauthorized, code, detail, fields...)
}

// Forbidden is New with status 403.
func Forbidden(code, detail string, fields ...Field) error {
	return New(http.StatusForbidden, code, detail, fields...)
}

// NotFound is New with status 404.
func NotFound(code, detail string, fields ...Field) error {
	return New(http.StatusNotFound, code, detail, fields...)
}

// Conflict is New with status 409: a valid request refused because of the
// current state. The field errors say which members of the request it is
// about:
//
//	problem.Conflict("form_unknown", "a form is not live",
//		problem.FieldError("body.subscriptions[2].formId", "the form is not live", id))
func Conflict(code, detail string, fields ...Field) error {
	return New(http.StatusConflict, code, detail, fields...)
}

// Invalid returns the error of invalid input: status 422, errorCode
// "invalid_argument", detail "validation failed" and the field errors in
// the order given. It takes at least one, as web.Invalid does; for a slice,
// use InvalidAll.
func Invalid(first Field, more ...Field) error {
	return &problemError{d: Details{
		Status: http.StatusUnprocessableEntity,
		Code:   CodeInvalidArgument,
		Detail: "validation failed",
		Fields: append([]Field{first}, more...),
	}}
}

// InvalidAll is Invalid for field errors collected in a slice, as
// web.InvalidAll: the same error with fields in their order, and nil when
// fields is empty — no field error, no invalid input. The slice is not
// kept.
func InvalidAll(fields []Field) error {
	if len(fields) == 0 {
		return nil
	}
	return Invalid(fields[0], fields[1:]...)
}

// FieldError is one field error, for Invalid and the refusals above; give
// it the code of its rule with WithCode.
func FieldError(location, message string, value any) Field {
	return Field{Location: location, Message: message, Value: value}
}

// At returns the error declared as rule — a sentinel of a rule about a
// member whose place is known only at run time, such as the key of the
// third field of a body — at that place: its field errors moved to
// location with value, everything else as declared. errors.Is(err, rule)
// holds and the codes are the declared ones, so the operation declares
// rule once with web.Errors and returns it located:
//
//	var ErrDuplicateKey = problem.Invalid(
//		problem.FieldError("body.fields[].key", "duplicate key", nil).WithCode("duplicate_key"))
//
//	return problem.At(ErrDuplicateKey, fmt.Sprintf("body.fields[%d].key", i), f.Key)
//
// A rule declared without field errors gets one at location, its detail
// as the message. A rule that carries no problem details is returned as it
// is.
func At(rule error, location string, value any) error {
	d, ok := From(rule)
	if !ok {
		return rule
	}
	if len(d.Fields) == 0 {
		d.Fields = []Field{{Message: d.Detail}}
	}
	for i := range d.Fields {
		d.Fields[i].Location, d.Fields[i].Value = location, value
	}
	return &located{rule: rule, d: d}
}

// located is a rule at a place: what At returns.
type located struct {
	rule error
	d    Details
}

func (e *located) Error() string { return e.d.Fields[0].Location + ": " + e.d.Fields[0].Message }

// Is reports whether target is the rule (or in its chain). The rule is not
// unwrapped: errors.As finds this error's details, never the rule's
// unlocated ones — of a rule declared with web.Invalid, say.
func (e *located) Is(target error) bool { return errors.Is(e.rule, target) }

// ProblemDetails implements Carrier.
func (e *located) ProblemDetails() Details {
	d := e.d
	d.Fields = append([]Field(nil), d.Fields...)
	return d
}

type problemError struct{ d Details }

func (e *problemError) Error() string {
	if e.d.Detail == "" {
		return CodeFor(e.d.Status)
	}
	return e.d.Detail
}

// ProblemDetails implements Carrier.
func (e *problemError) ProblemDetails() Details {
	d := e.d
	d.Fields = append([]Field(nil), d.Fields...)
	return d
}

// StatusClientClosedRequest is the status of a request whose client went
// away before the answer (the nginx convention).
const StatusClientClosedRequest = 499

// CodeFor returns the errorCode derived from an HTTP status, the one an
// error without a code of its own is reported with: not_found for 404,
// internal_error for any 5xx without a name of its own. It is the table of
// the web module.
func CodeFor(status int) string {
	switch status {
	case http.StatusBadRequest:
		return CodeBadRequest
	case http.StatusUnauthorized:
		// The one code of 401: the caller has no identity, or one that
		// could not be established (package auth answers with it too).
		return CodeUnauthenticated
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusMethodNotAllowed:
		return CodeMethodNotAllowed
	case http.StatusConflict:
		return CodeConflict
	case http.StatusGone:
		return CodeGone
	case http.StatusRequestEntityTooLarge:
		return CodePayloadTooLarge
	case http.StatusUnsupportedMediaType:
		return CodeUnsupportedMediaType
	case http.StatusUnprocessableEntity:
		return CodeInvalidArgument
	case http.StatusTooManyRequests:
		return CodeTooManyRequests
	case http.StatusServiceUnavailable:
		return CodeUnavailable
	case StatusClientClosedRequest:
		return CodeClientClosedRequest
	}
	if status >= http.StatusInternalServerError {
		return CodeInternalError
	}
	return "http_" + strconv.Itoa(status)
}
