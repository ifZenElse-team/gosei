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
	// Fields are the errors of single fields of invalid input.
	Fields []Field
}

// Field is one error of invalid input: where (Location), what is wrong
// (Message) and the value found there (nil for none).
type Field struct {
	Location string
	Message  string
	Value    any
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

// CodeInvalidArgument is the errorCode of invalid input (see Invalid).
const CodeInvalidArgument = "invalid_argument"

// New returns an error with the given HTTP status, errorCode and detail.
func New(status int, code, detail string) error {
	return &problemError{d: Details{Status: status, Code: code, Detail: detail}}
}

// BadRequest is New with status 400.
func BadRequest(code, detail string) error { return New(http.StatusBadRequest, code, detail) }

// Unauthorized is New with status 401.
func Unauthorized(code, detail string) error { return New(http.StatusUnauthorized, code, detail) }

// Forbidden is New with status 403.
func Forbidden(code, detail string) error { return New(http.StatusForbidden, code, detail) }

// NotFound is New with status 404.
func NotFound(code, detail string) error { return New(http.StatusNotFound, code, detail) }

// Conflict is New with status 409: a valid request refused because of the
// current state.
func Conflict(code, detail string) error { return New(http.StatusConflict, code, detail) }

// Invalid returns the error of invalid input: status 422, errorCode
// "invalid_argument", detail "validation failed" and the field errors in
// the order given. It takes at least one, as web.Invalid does.
func Invalid(first Field, more ...Field) error {
	return &problemError{d: Details{
		Status: http.StatusUnprocessableEntity,
		Code:   CodeInvalidArgument,
		Detail: "validation failed",
		Fields: append([]Field{first}, more...),
	}}
}

// FieldError is one field error for Invalid.
func FieldError(location, message string, value any) Field {
	return Field{Location: location, Message: message, Value: value}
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
		return "bad_request"
	case http.StatusUnauthorized:
		// The one code of 401: the caller has no identity, or one that
		// could not be established (package auth answers with it too).
		return "unauthenticated"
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
		return CodeInvalidArgument
	case http.StatusTooManyRequests:
		return "too_many_requests"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case StatusClientClosedRequest:
		return "client_closed_request"
	}
	if status >= http.StatusInternalServerError {
		return "internal_error"
	}
	return "http_" + strconv.Itoa(status)
}
