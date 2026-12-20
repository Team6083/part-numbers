package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxBodyBytes is the default request body limit (1 MiB).
const MaxBodyBytes int64 = 1 << 20

var unknownFieldRe = regexp.MustCompile(`^json: unknown field "(.*)"$`)

// DecodeJSON reads one JSON object from the body into dst, rejecting unknown
// fields (400 invalid_request with an unknown_field field error), bodies over
// MaxBodyBytes (413 payload_too_large), and malformed or trailing content
// (400). It returns nil on success.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) *APIError {
	return DecodeJSONLimit(w, r, dst, MaxBodyBytes)
}

// DecodeJSONLimit is DecodeJSON with a custom body limit.
func DecodeJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) *APIError {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return classifyDecodeError(err, limit)
	}
	// Exactly one JSON value is allowed.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return classifyDecodeError(err, limit)
		}
		return InvalidRequest("Request body must contain a single JSON value.")
	}
	return nil
}

func classifyDecodeError(err error, limit int64) *APIError {
	var mbe *http.MaxBytesError
	var ute *json.UnmarshalTypeError
	var syn *json.SyntaxError
	switch {
	case errors.As(err, &mbe):
		return PayloadTooLarge(limit)
	case errors.Is(err, io.EOF):
		return InvalidRequest("Request body is required.")
	case errors.As(err, &syn), errors.Is(err, io.ErrUnexpectedEOF):
		return InvalidRequest("Request body is not valid JSON.")
	case errors.As(err, &ute):
		field := ute.Field
		return InvalidField(field, FieldInvalid, fmt.Sprintf("Expected %s.", ute.Type))
	}
	if m := unknownFieldRe.FindStringSubmatch(err.Error()); m != nil {
		return InvalidField(m[1], FieldUnknown, "Unknown field.")
	}
	return InvalidRequest("Request body could not be decoded.")
}

// CheckName validates a name-like string field: required (non-empty), at most
// max characters, and no surrounding whitespace (the server never trims).
// min is the minimum number of characters (use 1 for required fields, 0 for
// optional ones). It returns nil when the value is acceptable.
func CheckName(field, value string, min, max int) *FieldError {
	if value == "" && min > 0 {
		return &FieldError{field, FieldRequired, "Field is required."}
	}
	if value != strings.TrimSpace(value) {
		return &FieldError{field, FieldSurroundingWhitespace, "Value must not start or end with whitespace."}
	}
	n := utf8.RuneCountInString(value)
	if n < min {
		return &FieldError{field, FieldTooShort, fmt.Sprintf("Must be at least %d characters.", min)}
	}
	if n > max {
		return &FieldError{field, FieldTooLong, fmt.Sprintf("Must be at most %d characters.", max)}
	}
	return nil
}
