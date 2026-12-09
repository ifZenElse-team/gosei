package web

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
)

// errorCodesKey is the key of Operation.Metadata under which ErrorCodes
// records what it declares, until the operation is added to the document.
const errorCodesKey = "gosei.errorCodes"

// codePattern is the form of an errorCode: lower snake_case.
var codePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// ErrorCodes declares the problems an operation answers with at one
// status: their errorCodes. Pass it where the operation is registered,
// once per status:
//
//	huma.Get(api, "/{id}", m.handler.Get, func(op *huma.Operation) {
//		op.OperationID, op.Summary = "orders-get", "Get one by ID"
//	}, web.ErrorCodes(http.StatusNotFound, "order_not_found"))
//
// The OpenAPI document then has a response for the status whose body is a
// Problem with errorCode restricted to the declared codes — an enum, which
// a generated client turns into a union of string literals. Without codes,
// the status declares the code derived from it (404 is "not_found").
//
// What the framework itself answers is in the document of every operation
// without being declared: 422 "invalid_argument" for an operation with
// parameters or a body, 500 "internal_error", and the refusals of its
// access (see Access): 401 "unauthenticated", 403 "forbidden" and
// "cross_site_request". The response "default"
// stays, a Problem with any code: what an operation does not declare, a
// middleware may still answer.
//
// 422 is invalid input and has one code, "invalid_argument" (see Invalid);
// a refusal of a valid request has a code of its own under another status.
// ErrorCodes panics, when the operation is registered, on a status that is
// not 4xx or 5xx, on 422 with another code, and on a code that is not
// lower snake_case.
func ErrorCodes(status int, codes ...string) func(*huma.Operation) {
	if status < 400 || status > 599 {
		panic(fmt.Sprintf("web.ErrorCodes: status %d is not an error status (4xx or 5xx)", status))
	}
	if len(codes) == 0 {
		codes = []string{codeForStatus(status)}
	}
	for _, code := range codes {
		if !codePattern.MatchString(code) {
			panic(fmt.Sprintf("web.ErrorCodes: error code %q must be lower snake_case, like order_not_found", code))
		}
		if status == http.StatusUnprocessableEntity && code != CodeInvalidArgument {
			panic(fmt.Sprintf("web.ErrorCodes: 422 is invalid input, whose code is %s (web.Invalid); give the refusal %q another status, such as 409", CodeInvalidArgument, code))
		}
	}
	return func(op *huma.Operation) {
		declared, _ := op.Metadata[errorCodesKey].(map[int][]string)
		next := maps.Clone(declared)
		if next == nil {
			next = map[int][]string{}
		}
		next[status] = append(slices.Clone(next[status]), codes...)
		if op.Metadata == nil {
			op.Metadata = map[string]any{}
		}
		op.Metadata[errorCodesKey] = next
	}
}

// documentErrors gives an operation, as it is added to the document, a
// response per status it can answer with a known errorCode: the statuses
// declared with ErrorCodes and those of the framework — the refusals of its
// access among them, with its security requirement (documentAccess). It
// runs for every operation of the API (OpenAPI.OnAddOperation), however it
// is registered.
func (s *Server) documentErrors(doc *huma.OpenAPI, op *huma.Operation) {
	declared, _ := op.Metadata[errorCodesKey].(map[int][]string)
	codes := map[int][]string{}
	for status, cs := range declared {
		codes[status] = slices.Clone(cs)
	}
	s.documentAccess(op, codes)
	if len(op.Parameters) > 0 || op.RequestBody != nil {
		codes[http.StatusUnprocessableEntity] = append(codes[http.StatusUnprocessableEntity], CodeInvalidArgument)
	}
	codes[http.StatusInternalServerError] = append(codes[http.StatusInternalServerError], codeForStatus(http.StatusInternalServerError))

	problem := doc.Components.Schemas.Schema(reflect.TypeFor[Problem](), true, "Problem")
	if op.Responses == nil {
		op.Responses = map[string]*huma.Response{}
	}
	for status, cs := range codes {
		slices.Sort(cs)
		enum := make([]any, 0, len(cs))
		for _, c := range slices.Compact(cs) {
			enum = append(enum, c)
		}
		key := strconv.Itoa(status)
		description := http.StatusText(status)
		if r := op.Responses[key]; r != nil && r.Description != "" {
			description = r.Description
		}
		op.Responses[key] = &huma.Response{
			Description: description,
			Content: map[string]*huma.MediaType{
				ProblemContentType: {Schema: &huma.Schema{AllOf: []*huma.Schema{
					problem,
					{
						Type:     huma.TypeObject,
						Required: []string{"errorCode"},
						Properties: map[string]*huma.Schema{
							"errorCode": {Type: huma.TypeString, Enum: enum},
						},
					},
				}}},
			},
		}
	}
	if op.Responses["default"] == nil {
		op.Responses["default"] = &huma.Response{
			Description: "Error",
			Content:     map[string]*huma.MediaType{ProblemContentType: {Schema: problem}},
		}
	}
}
