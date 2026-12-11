package rpc

import (
	"net/http"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ifzenelse-team/gosei/problem"
)

// callError is the error of a unary call of a Client: the gRPC status of
// the answer, and the problem the HTTP server of the caller answers when a
// handler returns it as it is (see CallProblem).
type callError struct {
	err error
	st  *status.Status
}

// callErr wraps the error of a call; nil stays nil.
func callErr(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	return &callError{err: err, st: st}
}

func (e *callError) Error() string { return e.err.Error() }

func (e *callError) Unwrap() error { return e.err }

// GRPCStatus lets status.FromError, status.Code and Problem read the
// status of the answer.
func (e *callError) GRPCStatus() *status.Status { return e.st }

// ProblemDetails implements problem.Carrier: see CallProblem.
func (e *callError) ProblemDetails() problem.Details { return CallProblem(e.err) }

// CallProblem is the problem the server of the calling application answers
// with when one of its handlers returns the error of a call of a Client as
// it is — the error of a unary call carries it, so that the common case is
// no code at all:
//
//		res, err := m.billing.Quote(ctx, req)
//		if err != nil {
//			return nil, err // 400 unknown_sku, 503 when billing is down, …
//		}
//
//	  - An answer the other service's handlers refused — INVALID_ARGUMENT,
//	    NOT_FOUND, FAILED_PRECONDITION, ALREADY_EXISTS, ABORTED,
//	    RESOURCE_EXHAUSTED, OUT_OF_RANGE, and UNKNOWN carrying a 4xx status
//	    gRPC has no code for (402) — is its problem as Problem reads it: the
//	    status it carries (or the status of its class), its errorCode, its
//	    detail and its field errors (named as the other service names them).
//	    They are the public answers of that service, meant for its clients.
//	  - UNAVAILABLE and DEADLINE_EXCEEDED are 503 and 504, with the errorCode
//	    and the detail of the other service when it is a gosei server that
//	    said so, and otherwise the errorCode of the status (problem.CodeFor)
//	    with a detail of this service: what grpc-go says of a connection (an
//	    address, a port) stays in the log.
//	  - CANCELLED is 499: the caller went away.
//	  - Anything else — INTERNAL, any other UNKNOWN, DATA_LOSS,
//	    UNIMPLEMENTED, and UNAUTHENTICATED or PERMISSION_DENIED, which refuse
//	    this service, not its user — is 502 "internal_error", without the other service's
//	    message: a fault between the services, not of the request.
//
// A handler that answers otherwise reads the call's error with Problem and
// returns its own (web.Error(http.StatusPaymentRequired, …)). It returns the
// zero Details for an error that is not a gRPC status.
func CallProblem(err error) problem.Details {
	st, ok := status.FromError(err)
	if !ok || err == nil {
		return problem.Details{}
	}
	d, _ := Problem(err)
	fromServer := false
	for _, detail := range st.Details() {
		if _, ok := detail.(*errdetails.ErrorInfo); ok {
			fromServer = true
		}
	}
	if st.Code() == codes.Unknown && fromServer && d.Status >= 400 && d.Status < 500 {
		// A refusal of a status gRPC has no code for (402, 418), carried
		// by a gosei server.
		return d
	}
	switch st.Code() {
	case codes.InvalidArgument, codes.NotFound, codes.FailedPrecondition, codes.AlreadyExists,
		codes.Aborted, codes.ResourceExhausted, codes.OutOfRange, codes.Canceled:
		return d
	case codes.Unavailable, codes.DeadlineExceeded:
		if fromServer {
			return d
		}
		d.Fields = nil
		if st.Code() == codes.Unavailable {
			d.Code, d.Detail = problem.CodeFor(http.StatusServiceUnavailable), "a service this request needs is unavailable; try again"
		} else {
			d.Code, d.Detail = problem.CodeFor(http.StatusGatewayTimeout), "a service this request needs did not answer in time; try again"
		}
		return d
	}
	return problem.Details{Status: http.StatusBadGateway, Code: problem.CodeFor(http.StatusBadGateway),
		Detail: "a service this request needs failed"}
}
