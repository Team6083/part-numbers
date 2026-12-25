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
	tag     string
}

// Matches reports whether the header matches the current version using strong
// comparison: weak tags and tags that are not a version never match.
func (m IfMatch) Matches(current int64) bool {
	return !m.weak && m.version == current
}

// MatchesTag is Matches for a resource whose tag is not a version number; tag
// is without the quotes.
func (m IfMatch) MatchesTag(tag string) bool {
	return !m.weak && m.tag == tag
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
	return IfMatch{weak: weak, version: n, tag: inner}, nil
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

// Precondition is the precondition of a PUT that creates or replaces: either
// create-only (If-None-Match: *) or a replace of a given version (If-Match).
type Precondition struct {
	// CreateOnly is true when the request carried If-None-Match: *.
	CreateOnly bool
	// Match is the parsed If-Match when CreateOnly is false.
	Match IfMatch
}

// ParsePutPrecondition reads the preconditions of a PUT that creates or
// replaces a resource:
//
//	If-None-Match: *           -> create only
//	If-Match: "3"              -> replace that version
//	neither                    -> 428 if_match_required
//	both, or If-None-Match with any other value, or several If-None-Match
//	headers                    -> 400 invalid_request (field "If-None-Match")
//
// A malformed If-Match is 400 as in ParseIfMatch.
func ParsePutPrecondition(r *http.Request) (Precondition, *APIError) {
	none := r.Header.Values("If-None-Match")
	if len(none) == 0 {
		m, err := ParseIfMatch(r)
		return Precondition{Match: m}, err
	}
	if len(none) > 1 || strings.TrimSpace(none[0]) != "*" {
		return Precondition{}, InvalidField("If-None-Match", FieldInvalid, `Only "*" is supported.`)
	}
	if len(r.Header.Values("If-Match")) > 0 {
		return Precondition{}, InvalidField("If-None-Match", FieldInvalid, "Send either If-None-Match or If-Match, not both.")
	}
	return Precondition{CreateOnly: true}, nil
}

// Check compares the precondition with the stored resource: current is its
// version and exists tells whether it exists. It returns nil when the write
// may go ahead, otherwise 412 version_conflict: the resource exists although
// the request wanted to create it, or it is missing or at another version
// although the request wanted to replace a given version.
func (p Precondition) Check(exists bool, current int64) *APIError {
	if p.CreateOnly {
		if exists {
			return VersionConflict()
		}
		return nil
	}
	if !exists || !p.Match.Matches(current) {
		return VersionConflict()
	}
	return nil
}
