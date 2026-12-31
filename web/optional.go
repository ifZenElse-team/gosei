package web

import (
	"encoding/json"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Optional is a member of a partial update that may be cleared: it tells
// "leave it as it is" from "set it to none", which a pointer cannot — absent
// and null are both nil there. Tag it omitzero:
//
//	type UpdateIssueRequest struct {
//		Status     *string                 `json:"status,omitempty" enum:"open,done"`
//		AssigneeID web.Optional[uuid.UUID] `json:"assigneeId,omitzero"`
//	}
//
//	{"status": "done"}                    AssigneeID.Set is false: not touched
//	{"assigneeId": null}                  Set, Value is nil: nobody
//	{"assigneeId": "7c1f0e7e-…"}          Set, Value is the ID
//
// In a form (Bind) the same: a field left out is not touched, a field sent
// empty is null — but of an Optional[string] without a format, whose empty
// field is the empty string.
//
// In the document it is an optional member of the type T or null, and the
// tags of the member (minimum, format, …) are the rules of T. T is a
// scalar, a time.Time, a uuid.UUID or a list; an object may be null when
// its struct says so (docs/http.md, "An object that may be null").
type Optional[T any] struct {
	// Set is whether the request has the member, null included.
	Set bool
	// Value is what it is set to, nil for null and for a member not set.
	Value *T
}

// Schema implements huma.SchemaProvider: the schema of T, or null.
func (Optional[T]) Schema(r huma.Registry) *huma.Schema {
	s := *r.Schema(reflect.TypeFor[T](), true, "")
	if s.Ref == "" {
		s.Nullable = true
	}
	return &s
}

// UnmarshalJSON implements json.Unmarshaler. It is called for a member that
// is there, null included.
func (o *Optional[T]) UnmarshalJSON(data []byte) error {
	o.Set, o.Value = true, nil
	return json.Unmarshal(data, &o.Value)
}

// MarshalJSON implements json.Marshaler: the value, or null.
func (o Optional[T]) MarshalJSON() ([]byte, error) { return json.Marshal(o.Value) }

// IsZero reports whether the member is not set, for omitzero.
func (o Optional[T]) IsZero() bool { return !o.Set }
