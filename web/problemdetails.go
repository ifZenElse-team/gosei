package web

import "github.com/ifzenelse-team/gosei/problem"

// ProblemDetails implements problem.Carrier: the transport-neutral part of
// the problem, which the gRPC server of the rpc module answers with. The
// code is the one given; "" stands for the code derived from the status.
func (p *Problem) ProblemDetails() problem.Details {
	d := problem.Details{Status: p.Status, Code: p.Code, Detail: p.Detail}
	for _, e := range p.Errors {
		if e != nil {
			d.Fields = append(d.Fields, problem.Field{Location: e.Location, Message: e.Message, Value: e.Value, Code: e.Code})
		}
	}
	return d
}

// problemOf is the Problem of problem details: how an error of package
// problem is answered over HTTP, exactly like the error of web with the same
// status, code, detail and field errors.
func problemOf(d problem.Details) *Problem {
	p := newProblem(d.Status, d.Code, d.Detail)
	for _, f := range d.Fields {
		p.Errors = append(p.Errors, FieldError(f.Location, f.Message, f.Value).WithCode(f.Code))
	}
	return p
}
