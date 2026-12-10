package web

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ifzenelse-team/gosei/problem"
)

// Errors declares the errors an operation answers with by the errors
// themselves — the values a service returns — so that a status and a code
// are written once, where the error is declared:
//
//	// in the service
//	var ErrNotFound = problem.NotFound("order_not_found", "no such order")
//
//	// where the operation is registered
//	huma.Get(api, "/{id}", m.handler.Get, func(op *huma.Operation) {
//		op.OperationID, op.Summary = "orders-get", "Get one by ID"
//	}, web.Errors(core.ErrNotFound))
//
// Each error declares its status and its errorCode as ErrorCodes does, and
// the codes of its field errors (problem.FieldError(…).WithCode) as
// FieldCodes does. Invalid input (problem.Invalid, web.Invalid) declares the
// codes of its field errors only: its errorCode, "invalid_argument", is the
// framework's. The OpenAPI document is the same as with ErrorCodes and
// FieldCodes; the handler returns the error as it is, and the server
// answers it with its status and code.
//
// Errors panics, when the operation is registered, on an error that
// carries no problem details (one of errors.New) and on what ErrorCodes and
// FieldCodes refuse.
func Errors(errs ...error) func(*huma.Operation) {
	var declare []func(*huma.Operation)
	for _, err := range errs {
		d, ok := problem.From(err)
		if !ok {
			panic(fmt.Sprintf("web.Errors: %q carries no status and code; declare it with problem.NotFound, problem.Conflict, problem.Invalid, … (or web's)", err))
		}
		if d.Status != http.StatusUnprocessableEntity || d.Code != CodeInvalidArgument {
			var codes []string
			if d.Code != "" {
				codes = append(codes, d.Code)
			}
			declare = append(declare, ErrorCodes(d.Status, codes...))
		}
		var fieldCodes []string
		for _, f := range d.Fields {
			if f.Code != "" {
				fieldCodes = append(fieldCodes, f.Code)
			}
		}
		if len(fieldCodes) > 0 {
			declare = append(declare, FieldCodes(d.Status, fieldCodes...))
		}
	}
	return func(op *huma.Operation) {
		for _, d := range declare {
			d(op)
		}
	}
}
