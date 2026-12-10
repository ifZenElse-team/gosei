package web

import (
	"encoding/json"
	"math"
)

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

// Page is the body of a paginated list response. Its items are never null:
// a page without items is sent as "items": [], however it was built, and
// the schema in the OpenAPI document says so.
type Page[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total" doc:"Total number of items across all pages"`
	Page     int   `json:"page"`
	PageSize int   `json:"pageSize"`
}

// pageJSON is Page without its MarshalJSON.
type pageJSON[T any] Page[T]

// MarshalJSON writes the page with "items": [] when it has none.
func (p Page[T]) MarshalJSON() ([]byte, error) {
	if p.Items == nil {
		p.Items = []T{}
	}
	return json.Marshal(pageJSON[T](p))
}

// NewPage builds the response for one page of items out of total.
func NewPage[T any](items []T, total int64, q PageQuery) Page[T] {
	q = q.normalized()
	if items == nil {
		items = []T{} // "items": [] rather than null
	}
	return Page[T]{Items: items, Total: total, Page: q.Page, PageSize: q.PageSize}
}

// Pages is the number of pages of the list, at least 1: what a pager of a
// page shows ("page 3 of 12").
func (p Page[T]) Pages() int {
	if p.PageSize < 1 || p.Total <= 0 {
		return 1
	}
	return int((p.Total + int64(p.PageSize) - 1) / int64(p.PageSize))
}

// Prev is the number of the page before this one, 0 on the first.
func (p Page[T]) Prev() int {
	if p.Page <= 1 {
		return 0
	}
	return min(p.Page-1, p.Pages())
}

// Next is the number of the page after this one, 0 on the last.
func (p Page[T]) Next() int {
	if p.Page >= p.Pages() {
		return 0
	}
	return p.Page + 1
}
