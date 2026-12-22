package httpx

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
)

// DefaultLimit is the page size when ?limit is absent.
const DefaultLimit = 50

// Page is the parsed ?cursor=&limit= query.
type Page struct {
	Cursor string // opaque, empty for the first page
	Limit  int
}

// ParsePage reads cursor and limit. A missing limit becomes DefaultLimit, a
// limit above max is clamped to max, and a limit below 1 or not a number is a
// 400 invalid_request with field "limit".
func ParsePage(r *http.Request, max int) (Page, *APIError) {
	q := r.URL.Query()
	p := Page{Cursor: q.Get("cursor"), Limit: DefaultLimit}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return Page{}, InvalidField("limit", FieldInvalid, "limit must be an integer of at least 1.")
		}
		p.Limit = n
	}
	if p.Limit > max {
		p.Limit = max
	}
	return p, nil
}

// Paged is the list envelope {items, nextCursor}. NextCursor is omitted from
// the JSON when there are no more results.
type Paged[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

// NewPaged builds a list response; items is never serialised as null.
func NewPaged[T any](items []T, nextCursor string) Paged[T] {
	if items == nil {
		items = []T{}
	}
	return Paged[T]{Items: items, NextCursor: nextCursor}
}

// EncodeCursor turns v into an opaque cursor string.
func EncodeCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor reverses EncodeCursor. A cursor that does not decode is a 400
// invalid_request with field "cursor". An empty cursor leaves dst untouched
// and reports ok=false so callers can start from the beginning.
func DecodeCursor(cursor string, dst any) (ok bool, err *APIError) {
	if cursor == "" {
		return false, nil
	}
	b, derr := base64.RawURLEncoding.DecodeString(cursor)
	if derr != nil || json.Unmarshal(b, dst) != nil {
		return false, InvalidField("cursor", FieldInvalid, "cursor is not valid.")
	}
	return true, nil
}
