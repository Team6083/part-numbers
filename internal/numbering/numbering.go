// Package numbering holds pure functions for keys, prefixes, part-number
// splitting, folder paths and cycle checks. No database access.
package numbering

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/team6083/part-numbers/internal/scheme"
)

var (
	keyRe    = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
	prefixRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,38}[A-Za-z0-9])?$`)
	fullRe   = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// ValidateKey checks an org or project key: lowercase alphanumeric, 1-16.
func ValidateKey(key string) error {
	if !keyRe.MatchString(key) {
		return fmt.Errorf("key %q must be 1-16 lowercase letters or digits", key)
	}
	return nil
}

// ValidatePrefix checks a prefix: alphanumeric and "-", 2-40 characters, no
// leading or trailing "-", no "--".
func ValidatePrefix(p string) error {
	if len(p) < 2 || len(p) > 40 || !prefixRe.MatchString(p) || strings.Contains(p, "--") {
		return fmt.Errorf("prefix %q must be 2-40 letters, digits or single '-' (not at the ends)", p)
	}
	return nil
}

// ValidateOrgPrefix checks the prefix of an org: the characters of a project
// prefix, 1-23 of them, so that "<orgPrefix>-<projectKey>" with a 16-character
// key still fits in a project prefix.
func ValidateOrgPrefix(p string) error {
	if len(p) > 23 || !prefixRe.MatchString(p) || strings.Contains(p, "--") {
		return fmt.Errorf("org prefix %q must be 1-23 letters, digits or single '-' (not at the ends)", p)
	}
	return nil
}

// DefaultOrgPrefix is the org key in uppercase.
func DefaultOrgPrefix(orgKey string) string { return strings.ToUpper(orgKey) }

// DefaultPrefix is "<orgPrefix>-<projectKey>" with the project key in
// uppercase. The org prefix keeps the case it was entered with.
func DefaultPrefix(orgPrefix, projectKey string) string {
	return orgPrefix + "-" + strings.ToUpper(projectKey)
}

// Errors returned by Split.
var (
	// ErrInvalidChars: the input has characters outside [A-Za-z0-9-] (HTTP 400).
	ErrInvalidChars = errors.New("numbering: part number has invalid characters")
	// ErrNoMatch: no prefix/scheme combination parses it (HTTP 404).
	ErrNoMatch = errors.New("numbering: no matching prefix")
)

// PrefixHit is what a lookup returns for a prefix that exists.
type PrefixHit struct {
	ProjectID string
	Scheme    string // scheme name of the project
	Alias     bool   // matched a retired prefix instead of the current one
}

// PrefixLookup checks the current prefixes and aliases of all projects. The
// prefix is passed lowercase (compare against prefixLower). It returns
// ok=false when nothing matches. The API backs it with MongoDB.
type PrefixLookup func(ctx context.Context, prefixLower string) (hit PrefixHit, ok bool, err error)

// Split is the result of a successful Split.
type Split struct {
	PrefixHit
	Prefix string // prefix as written in the input
	Parsed scheme.ParseResult
}

// SplitPartNumber resolves a full part number to a project and a parsed code.
// Every "-" is a candidate cut, longest prefix first; the first candidate
// that the lookup knows and whose remainder that project's scheme parses wins.
func SplitPartNumber(ctx context.Context, full string, reg *scheme.Registry, lookup PrefixLookup) (Split, error) {
	if !fullRe.MatchString(full) {
		return Split{}, ErrInvalidChars
	}
	for i := len(full) - 1; i > 0; i-- {
		if full[i] != '-' {
			continue
		}
		prefix, rest := full[:i], full[i+1:]
		if rest == "" || ValidatePrefix(prefix) != nil {
			continue
		}
		hit, ok, err := lookup(ctx, strings.ToLower(prefix))
		if err != nil {
			return Split{}, err
		}
		if !ok {
			continue
		}
		s, found := reg.Get(hit.Scheme)
		if !found {
			return Split{}, fmt.Errorf("numbering: project %s uses unregistered scheme %q", hit.ProjectID, hit.Scheme)
		}
		parsed, ok := s.Parse(rest)
		if !ok {
			continue
		}
		return Split{PrefixHit: hit, Prefix: prefix, Parsed: parsed}, nil
	}
	return Split{}, ErrNoMatch
}
