package rpc

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"

	"github.com/ifzenelse-team/gosei/problem"
)

// CodeFor returns the gRPC code an error of the given HTTP status is
// answered with. It is the one table between the two transports:
//
//	400 Bad Request             INVALID_ARGUMENT
//	401 Unauthorized            UNAUTHENTICATED
//	403 Forbidden               PERMISSION_DENIED
//	404 Not Found, 410 Gone     NOT_FOUND
//	405 Method Not Allowed      UNIMPLEMENTED
//	409 Conflict                FAILED_PRECONDITION
//	412 Precondition Failed     FAILED_PRECONDITION
//	413 Content Too Large       RESOURCE_EXHAUSTED
//	415 Unsupported Media Type  INVALID_ARGUMENT
//	422 Unprocessable Content   INVALID_ARGUMENT
//	429 Too Many Requests       RESOURCE_EXHAUSTED
//	499 Client Closed Request   CANCELLED
//	501 Not Implemented         UNIMPLEMENTED
//	503 Service Unavailable     UNAVAILABLE
//	504 Gateway Timeout         DEADLINE_EXCEEDED
//	any other 4xx               UNKNOWN
//	any other 5xx               INTERNAL
//
// 409 is a valid request refused because of the current state — what
// FAILED_PRECONDITION means; whether the state is "already exists" or
// "already shipped" is told by the errorCode, which the client branches
// on.
func CodeFor(httpStatus int) codes.Code {
	switch httpStatus {
	case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound, http.StatusGone:
		return codes.NotFound
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return codes.Unimplemented
	case http.StatusConflict, http.StatusPreconditionFailed:
		return codes.FailedPrecondition
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return codes.ResourceExhausted
	case problem.StatusClientClosedRequest:
		return codes.Canceled
	case http.StatusServiceUnavailable:
		return codes.Unavailable
	case http.StatusGatewayTimeout:
		return codes.DeadlineExceeded
	}
	if httpStatus >= http.StatusInternalServerError {
		return codes.Internal
	}
	return codes.Unknown
}

// httpStatusFor is the HTTP status of the class of a gRPC code: the way
// back of CodeFor, for the client of a server that does not carry the
// status. invalidInput tells 422 from 400 for INVALID_ARGUMENT.
func httpStatusFor(c codes.Code, invalidInput bool) int {
	switch c {
	case codes.OK:
		return http.StatusOK
	case codes.InvalidArgument, codes.OutOfRange:
		if invalidInput {
			return http.StatusUnprocessableEntity
		}
		return http.StatusBadRequest
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists, codes.FailedPrecondition, codes.Aborted:
		return http.StatusConflict
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	case codes.Canceled:
		return problem.StatusClientClosedRequest
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	}
	return http.StatusInternalServerError
}

// MetadataHTTPStatus is the key of the metadata of the ErrorInfo of an
// error that carries the HTTP status of its problem ("400"): the gRPC code
// is the class of the status, which several statuses share, and the status
// lets the client read the problem back as it was (Problem).
const MetadataHTTPStatus = "httpStatus"

// internalMessage is the message of a status whose error must not be
// shown: an error without problem details, or a server error.
const internalMessage = "internal error"

// StatusOf returns the status the server answers an error a service
// returned with. It is the one place that decides it: the access log and
// the metrics record what the client gets, and a fake of a service
// (rpctest.Fake) answers the same way. domain is the domain of the
// ErrorInfo — the server gives the name of the application —, requestID
// the ID of its RequestInfo ("" for none).
//
//   - A gRPC status (status.Error) is answered as it is.
//   - An error that carries problem details (*web.Problem, the errors of
//     package problem) is answered with the code of its HTTP status
//     (CodeFor), its detail as the message (none for a server error), an
//     ErrorInfo with the errorCode as the reason, domain as the domain and
//     the HTTP status in its metadata (MetadataHTTPStatus),
//     a BadRequest with one violation per field error (its location as the
//     field, its code as the reason) at any status below 500, and a RequestInfo
//     with the request ID.
//   - context.Canceled and context.DeadlineExceeded are CANCELLED and
//     DEADLINE_EXCEEDED.
//   - Anything else is INTERNAL with the message "internal error": its
//     text stays in the log.
func StatusOf(err error, domain, requestID string) *status.Status {
	if err == nil {
		return status.New(codes.OK, "")
	}
	if s, ok := status.FromError(err); ok {
		// FromError also unwraps a status wrapped with %w.
		return s
	}
	d, ok := problem.From(err)
	switch {
	case ok:
	case errors.Is(err, context.Canceled):
		d = problem.Details{Status: problem.StatusClientClosedRequest, Detail: "the client cancelled the call"}
	case errors.Is(err, context.DeadlineExceeded):
		d = problem.Details{Status: http.StatusGatewayTimeout, Detail: "the deadline of the call was exceeded"}
	default:
		d = problem.Details{Status: http.StatusInternalServerError}
	}
	code := d.Code
	if code == "" {
		code = problem.CodeFor(d.Status)
	}
	message := d.Detail
	if d.Status >= http.StatusInternalServerError && d.Status != http.StatusServiceUnavailable && d.Status != http.StatusGatewayTimeout {
		message = internalMessage
	}
	s := status.New(CodeFor(d.Status), message)

	details := []protoadapt.MessageV1{&errdetails.ErrorInfo{Reason: code, Domain: domain,
		Metadata: map[string]string{MetadataHTTPStatus: strconv.Itoa(d.Status)}}}
	if len(d.Fields) > 0 && d.Status < http.StatusInternalServerError {
		br := &errdetails.BadRequest{}
		for _, f := range d.Fields {
			br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{
				Field:       f.Location,
				Description: f.Message,
				Reason:      f.Code,
			})
		}
		details = append(details, br)
	}
	if requestID != "" {
		details = append(details, &errdetails.RequestInfo{RequestId: requestID})
	}
	if withDetails, err := s.WithDetails(details...); err == nil {
		s = withDetails
	}
	return s
}

// Problem returns the problem details of an error a call of another
// service returned — the way back of what the server of this package
// answers, so that a caller branches on the errorCode exactly as a
// frontend does:
//
//	_, err := orders.Get(ctx, &ordersv1.GetRequest{Id: id})
//	if d, ok := rpc.Problem(err); ok && d.Code == "order_not_found" { … }
//
// Code is the reason of the ErrorInfo, Detail the message and Fields the
// violations of the BadRequest. Status is the HTTP status the ErrorInfo
// carries (MetadataHTTPStatus), when CodeFor gives it the gRPC code of the
// answer — what a gosei server sends —, so that a problem comes back as it
// left: 400 unknown_sku with field errors is 400, 410 is 410. From a server
// that carries none, Status is the class of the code: 404 for NOT_FOUND,
// 409 for FAILED_PRECONDITION, 400 for INVALID_ARGUMENT — 422 when it has
// field violations and no reason other than invalid_argument, since 422 is
// invalid input with that one code —, and Code the code derived from
// Status when there is no reason. It returns false for nil and for an
// error that is not a gRPC status.
func Problem(err error) (problem.Details, bool) {
	if err == nil {
		return problem.Details{}, false
	}
	s, ok := status.FromError(err)
	if !ok {
		return problem.Details{}, false
	}
	var d problem.Details
	carried := 0
	for _, detail := range s.Details() {
		switch v := detail.(type) {
		case *errdetails.ErrorInfo:
			if d.Code == "" {
				d.Code = v.GetReason()
				if n, err := strconv.Atoi(v.GetMetadata()[MetadataHTTPStatus]); err == nil && n >= 400 && n <= 599 && CodeFor(n) == s.Code() {
					carried = n
				}
			}
		case *errdetails.BadRequest:
			for _, f := range v.GetFieldViolations() {
				d.Fields = append(d.Fields, problem.Field{Location: f.GetField(), Message: f.GetDescription(), Code: f.GetReason()})
			}
		}
	}
	d.Status = carried
	if d.Status == 0 {
		invalidInput := len(d.Fields) > 0 && (d.Code == "" || d.Code == problem.CodeFor(http.StatusUnprocessableEntity))
		d.Status = httpStatusFor(s.Code(), invalidInput)
	}
	d.Detail = s.Message()
	if d.Code == "" {
		d.Code = problem.CodeFor(d.Status)
	}
	return d, true
}

// RequestID returns the request ID a gRPC status of the server of this
// package carries (its RequestInfo), or "".
func RequestID(err error) string {
	s, ok := status.FromError(err)
	if !ok {
		return ""
	}
	for _, detail := range s.Details() {
		if v, ok := detail.(*errdetails.RequestInfo); ok {
			return v.GetRequestId()
		}
	}
	return ""
}
