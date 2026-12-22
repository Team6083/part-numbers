package httpx

import (
	"net/http"
	"strconv"
	"strings"
)

// FormatETag returns the strong ETag for a resource version, for example "12"
// (with the quotes).
func FormatETag(version int64) string { return `"` + strconv.FormatInt(version, 10) + `"` }

// SetETag sets the ETag response header for a version.
func SetETag(w http.ResponseWriter, version int64) { w.Header().Set("ETag", FormatETag(version)) }

// IfMatch is a parsed, well-formed If-Match header holding one entity tag.
type IfMatch struct {
	weak    bool
	version int64 // -1 when the tag is not one of our numeric versions
}

// Matches reports whether the header matches the current version using strong
// comparison: weak tags and tags that are not a version never match.
func (m IfMatch) Matches(current int64) bool {
	return !m.weak && m.version == current
}

// ParseIfMatch reads the If-Match request header.
//
//	missing or "*"             -> 428 if_match_required
//	several tags / bad syntax  -> 400 invalid_request (field "If-Match")
//	W/"1" or a tag that is not one of ours -> parsed; Matches is false (412)
func ParseIfMatch(r *http.Request) (IfMatch, *APIError) {
	values := r.Header.Values("If-Match")
	if len(values) == 0 {
		return IfMatch{}, IfMatchRequired()
	}
	bad := func(msg string) (IfMatch, *APIError) {
		return IfMatch{}, InvalidField("If-Match", FieldInvalid, msg)
	}
	if len(values) > 1 {
		return bad("Exactly one entity tag is supported.")
	}
	v := strings.TrimSpace(values[0])
	if v == "*" {
		return IfMatch{}, IfMatchRequired()
	}
	weak := false
	if rest, ok := strings.CutPrefix(v, "W/"); ok {
		weak, v = true, rest
	}
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return bad("Entity tag must be a quoted string such as \"12\".")
	}
	inner := v[1 : len(v)-1]
	if strings.ContainsAny(inner, "\",") {
		return bad("Exactly one entity tag is supported.")
	}
	n, err := strconv.ParseInt(inner, 10, 64)
	if err != nil || n < 0 {
		n = -1
	}
	return IfMatch{weak: weak, version: n}, nil
}

// CheckIfMatch parses If-Match and compares it with the current version. It
// returns nil when the precondition holds, otherwise the 400, 412 or 428 error
// to send. Call it again with a fresh version when a transaction is retried.
func CheckIfMatch(r *http.Request, current int64) *APIError {
	m, err := ParseIfMatch(r)
	if err != nil {
		return err
	}
	if !m.Matches(current) {
		return VersionConflict()
	}
	return nil
}
