// Package authz answers "may this caller do this on this project". It is the
// only place that knows how bindings, visibility and server-admin roles
// combine; handlers go through Authorizer. The integration
// mode will provide another implementation of the same interface.
package authz

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/store"
)

// Scope names one kind of permission on a project: numbering:* for part
// numbers and the item tree, bom:* for the bill of materials.
type Scope string

const (
	NumberingView  Scope = "numbering:view"
	NumberingEdit  Scope = "numbering:edit"
	NumberingAdmin Scope = "numbering:admin"

	BOMView    Scope = "bom:view"
	BOMEdit    Scope = "bom:edit"
	BOMRelease Scope = "bom:release"
)

// ViewScope is the scope a caller needs just to know that something guarded
// by scope exists: without it the answer is 404, with it but without scope
// itself 403.
func ViewScope(scope Scope) Scope {
	switch scope {
	case BOMView, BOMEdit, BOMRelease:
		return BOMView
	}
	return NumberingView
}

// Authorizer is the single authorization seam. A nil principal is the
// anonymous caller. Roles are store.RoleViewer/RoleEditor/RoleAdmin, or ""
// for no access.
type Authorizer interface {
	// Permitted reports whether p holds scope on project.
	Permitted(ctx context.Context, p *auth.Principal, project *store.Project, scope Scope) (bool, error)
	// ProjectRole is the effective role on project ("" for none).
	ProjectRole(ctx context.Context, p *auth.Principal, project *store.Project) (string, error)
	// OrgRole is the role granted on the org itself (server admin, or org
	// bindings; visibility does not apply). "" for none.
	OrgRole(ctx context.Context, p *auth.Principal, orgID string) (string, error)
	// MyScopes lists every scope p holds on project: the numbering scopes
	// first, then the bom scopes, each group in view, edit, admin (release)
	// order.
	MyScopes(ctx context.Context, p *auth.Principal, project *store.Project) ([]Scope, error)
	// HasScopeAnywhere: p is server admin, or holds scope on at least one
	// project (for actions that belong to no project).
	HasScopeAnywhere(ctx context.Context, p *auth.Principal, scope Scope) (bool, error)
	// CanViewOrg: org viewer (or better), or at least one project of the org
	// is visible to p.
	CanViewOrg(ctx context.Context, p *auth.Principal, orgID string) (bool, error)
	// IsAdminAnywhere: p is server admin or has the admin role on any org or
	// project (gate of GET /users).
	IsAdminAnywhere(ctx context.Context, p *auth.Principal) (bool, error)
	// ProjectFilter is a MongoDB filter for the projects collection matching
	// exactly the projects p has numbering:view on. Combine it with a cursor
	// condition on _id using $and.
	ProjectFilter(ctx context.Context, p *auth.Principal) (bson.M, error)
	// OrgFilter is the same for the orgs collection: orgs p may see.
	OrgFilter(ctx context.Context, p *auth.Principal) (bson.M, error)
}

// RoleRank orders roles; "" (no role) ranks 0.
func RoleRank(role string) int {
	switch role {
	case store.RoleViewer:
		return 1
	case store.RoleEditor:
		return 2
	case store.RoleAdmin:
		return 3
	}
	return 0
}

// MaxRole returns the higher of two roles.
func MaxRole(a, b string) string {
	if RoleRank(b) > RoleRank(a) {
		return b
	}
	return a
}

// ScopesForRole maps a role to its scopes: viewer gets numbering:view and
// bom:view; editor adds numbering:edit and bom:edit; admin adds
// numbering:admin and bom:release. The numbering scopes come first.
func ScopesForRole(role string) []Scope {
	switch role {
	case store.RoleAdmin:
		return []Scope{NumberingView, NumberingEdit, NumberingAdmin, BOMView, BOMEdit, BOMRelease}
	case store.RoleEditor:
		return []Scope{NumberingView, NumberingEdit, BOMView, BOMEdit}
	case store.RoleViewer:
		return []Scope{NumberingView, BOMView}
	}
	return nil
}

// RoleHasScope reports whether role grants scope.
func RoleHasScope(role string, scope Scope) bool {
	for _, s := range ScopesForRole(role) {
		if s == scope {
			return true
		}
	}
	return false
}
