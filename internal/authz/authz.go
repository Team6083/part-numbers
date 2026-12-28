// Package authz answers "may this caller do this on this project". It is the
// only place that knows how bindings, visibility and server-admin roles
// combine; handlers go through Authorizer. The integration
// mode will provide another implementation of the same interface.
package authz

import (
	"context"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/store"
)

// Scope names one kind of permission: numbering:* for part numbers and the
// item tree, bom:* for the bill of materials, core:* for organizations,
// projects and their members.
type Scope string

const (
	NumberingView  Scope = "numbering:view"
	NumberingEdit  Scope = "numbering:edit"
	NumberingOrder Scope = "numbering:order"
	NumberingAdmin Scope = "numbering:admin"

	BOMView    Scope = "bom:view"
	BOMEdit    Scope = "bom:edit"
	BOMRelease Scope = "bom:release"

	CoreView           Scope = "core:view"
	CoreManageMembers  Scope = "core:manage_members"
	CoreManageSettings Scope = "core:manage_settings"
	// CoreCreateProject only exists on an org.
	CoreCreateProject Scope = "core:create_project"
)

// allScopes is every scope, in the order in which lists of scopes are given.
var allScopes = []Scope{
	NumberingView, NumberingEdit, NumberingOrder, NumberingAdmin,
	BOMView, BOMEdit, BOMRelease,
	CoreView, CoreManageMembers, CoreManageSettings, CoreCreateProject,
}

// Role is a named set of scopes. Roles are not ranked: a caller holds the
// union of the scopes of every role that applies.
type Role struct {
	Key    string
	Name   string
	Scopes []Scope
}

var viewerScopes = []Scope{NumberingView, BOMView, CoreView}

// roles is the table of the built-in roles.
var roles = []Role{
	{store.RoleViewer, "Viewer", viewerScopes},
	{store.RoleEditor, "Editor", ordered(viewerScopes, NumberingEdit, NumberingOrder, BOMEdit)},
	{store.RoleReviewer, "Reviewer", ordered(viewerScopes, BOMRelease)},
	{store.RoleAdmin, "Admin", allScopes},
}

// ordered returns the scopes of base and more in the order of allScopes.
func ordered(base []Scope, more ...Scope) []Scope {
	var out []Scope
	for _, s := range allScopes {
		if slices.Contains(base, s) || slices.Contains(more, s) {
			out = append(out, s)
		}
	}
	return out
}

// Roles returns the role table.
func Roles() []Role {
	out := slices.Clone(roles)
	for i := range out {
		out[i].Scopes = slices.Clone(out[i].Scopes)
	}
	return out
}

// RoleKeys returns the known roles among keys, each once, in the order of the
// role table.
func RoleKeys(keys []string) []string {
	out := []string{}
	for _, r := range roles {
		if slices.Contains(keys, r.Key) {
			out = append(out, r.Key)
		}
	}
	return out
}

// ScopesOf returns the union of the scopes of the roles named by keys. Unknown
// keys grant nothing.
func ScopesOf(keys ...string) []Scope {
	var union []Scope
	for _, r := range roles {
		if slices.Contains(keys, r.Key) {
			union = append(union, r.Scopes...)
		}
	}
	return ordered(union)
}

// Grant is what a caller holds on an org.
type Grant struct {
	Roles  []string // in the order of the role table
	Scopes []Scope
}

// Has reports whether the grant includes scope.
func (g Grant) Has(scope Scope) bool { return slices.Contains(g.Scopes, scope) }

// ViewScope is the scope a caller needs just to know that something guarded
// by scope exists: without it the answer is 404, with it but without scope
// itself 403.
func ViewScope(scope Scope) Scope {
	switch scope {
	case BOMView, BOMEdit, BOMRelease:
		return BOMView
	case CoreView, CoreManageMembers, CoreManageSettings, CoreCreateProject:
		return CoreView
	}
	return NumberingView
}

// Authorizer is the single authorization seam. A nil principal is the
// anonymous caller.
type Authorizer interface {
	// Permitted reports whether p holds scope on project.
	Permitted(ctx context.Context, p *auth.Principal, project *store.Project, scope Scope) (bool, error)
	// MyScopes lists every scope p holds on project: the numbering scopes
	// first, then the bom scopes, then the core scopes.
	MyScopes(ctx context.Context, p *auth.Principal, project *store.Project) ([]Scope, error)
	// OrgGrant is what p holds on the org itself (server admin, or org
	// bindings; visibility does not apply).
	OrgGrant(ctx context.Context, p *auth.Principal, orgID string) (Grant, error)
	// RolesAnywhere lists the roles of every org and project binding of p, in
	// the order of the role table; a server admin is just "admin". Unlike the
	// other methods it does not require ALLOWED_ROLES.
	RolesAnywhere(ctx context.Context, p *auth.Principal) ([]string, error)
	// HasScopeAnywhere: p is server admin, or holds scope on at least one
	// project (for actions that belong to no project).
	HasScopeAnywhere(ctx context.Context, p *auth.Principal, scope Scope) (bool, error)
	// CanViewOrg: core:view on the org, or at least one project of the org is
	// visible to p.
	CanViewOrg(ctx context.Context, p *auth.Principal, orgID string) (bool, error)
	// CanManageMembersAnywhere: p is server admin or holds core:manage_members
	// on any org or project (gate of GET /users).
	CanManageMembersAnywhere(ctx context.Context, p *auth.Principal) (bool, error)
	// ProjectFilter is a MongoDB filter for the projects collection matching
	// exactly the projects p has numbering:view on. Combine it with a cursor
	// condition on _id using $and.
	ProjectFilter(ctx context.Context, p *auth.Principal) (bson.M, error)
	// OrgFilter is the same for the orgs collection: orgs p may see.
	OrgFilter(ctx context.Context, p *auth.Principal) (bson.M, error)
}
