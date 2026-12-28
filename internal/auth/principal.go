// Package auth verifies bearer tokens (implementation standard, case A),
// builds the caller identity, and keeps the user profile cache used for
// searching and binding individuals.
package auth

import (
	"slices"

	"github.com/team6083/part-numbers/internal/config"
	"github.com/team6083/part-numbers/internal/store"
)

// Principal is an authenticated caller. Anonymous callers are represented by a
// nil *Principal: every method is safe on nil and IsAnonymous reports true.
// Authenticate never returns a non-nil Principal whose Allowed is false (it
// returns an ErrMissingRole error instead).
type Principal struct {
	Sub   string
	Name  string // token "name", else "preferred_username", else the sub
	Email string
	// Profile holds the token's name claims, nil if it has none.
	Profile store.NameProfile
	// Groups is the OIDC_GROUPS_CLAIM value, as sent.
	Groups []string
	// RealmRoles are realm_access.roles.
	RealmRoles []string
	// ClientRoles are resource_access.<client>.roles as "<client>:<role>".
	ClientRoles []string
	// IsAdmin: the token matches ADMIN_ROLES.
	IsAdmin bool
	// Allowed: ALLOWED_ROLES is unset, or the token matches it, or IsAdmin.
	Allowed bool
	// Roles are the token's roles that match ADMIN_ROLES or ALLOWED_ROLES
	// (the "roles" field of GET /me), realm roles bare, client roles as
	// "<client>:<role>".
	Roles []string
}

// IsAnonymous reports whether p is the anonymous caller.
func (p *Principal) IsAnonymous() bool { return p == nil }

// ID returns the sub, or "" for anonymous.
func (p *Principal) ID() string {
	if p == nil {
		return ""
	}
	return p.Sub
}

// NewPrincipal builds a Principal from token facts and applies the role
// configuration. Exported so other implementations and tests build identities
// the same way the verifier does.
func NewPrincipal(cfg *config.Config, sub, name, email string, groups, realmRoles, clientRoles []string) *Principal {
	p := &Principal{Sub: sub, Name: name, Email: email, Groups: groups, RealmRoles: realmRoles, ClientRoles: clientRoles}
	adminMatches := matchRoles(cfg.AdminRoles, realmRoles, clientRoles)
	p.IsAdmin = len(adminMatches) > 0
	var allowedMatches []string
	if cfg.AllowedRoles != nil {
		allowedMatches = matchRoles(*cfg.AllowedRoles, realmRoles, clientRoles)
	}
	p.Allowed = cfg.AllowedRoles == nil || len(allowedMatches) > 0 || p.IsAdmin
	for _, r := range append(adminMatches, allowedMatches...) {
		if !slices.Contains(p.Roles, r) {
			p.Roles = append(p.Roles, r)
		}
	}
	slices.Sort(p.Roles)
	return p
}

// matchRoles returns the token roles (in list notation) that appear in want.
func matchRoles(want config.RoleList, realm, client []string) []string {
	var out []string
	for _, r := range want.Realm {
		if slices.Contains(realm, r) {
			out = append(out, r)
		}
	}
	for _, c := range want.Client {
		s := c.Client + ":" + c.Role
		if slices.Contains(client, s) {
			out = append(out, s)
		}
	}
	return out
}
