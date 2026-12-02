package web

import "math"

// Page size limits of PageQuery.
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// PageQuery is the query of a paginated list. Embed it in the input struct
// of an operation:
//
//	type listInput struct {
//		web.PageQuery
//		Status string `query:"status"`
//	}
type PageQuery struct {
	Page     int `query:"page" minimum:"1" default:"1" doc:"Page number, starting at 1"`
	PageSize int `query:"pageSize" minimum:"1" maximum:"100" default:"20" doc:"Number of items per page"`
}

func (q PageQuery) normalized() PageQuery {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		q.PageSize = DefaultPageSize
	}
	if q.PageSize > MaxPageSize {
		q.PageSize = MaxPageSize
	}
	return q
}

// Limit is the number of rows to select.
func (q PageQuery) Limit() int { return q.normalized().PageSize }

// Offset is the number of rows to skip.
func (q PageQuery) Offset() int {
	q = q.normalized()
	if q.Page-1 > math.MaxInt/q.PageSize {
		return math.MaxInt
	}
	return (q.Page - 1) * q.PageSize
}

// Page is the body of a paginated list response.
type Page[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total" doc:"Total number of items across all pages"`
	Page     int   `json:"page"`
	PageSize int   `json:"pageSize"`
}

// NewPage builds the response for one page of items out of total.
func NewPage[T any](items []T, total int64, q PageQuery) Page[T] {
	q = q.normalized()
	if items == nil {
		items = []T{} // "items": [] rather than null
	}
	return Page[T]{Items: items, Total: total, Page: q.Page, PageSize: q.PageSize}
}
