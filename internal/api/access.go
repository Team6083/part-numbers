package api

import (
	"context"
	"net/http"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/store"
)

// This file implements the access decision order. Every
// handler that touches an org or project goes through it; nothing else may
// load an org/project for a request, so the order cannot drift.
//
//  1. Authenticate. A bad token is 401, a token without ALLOWED_ROLES is 403
//     missing_role, an unreachable IdP is 503.
//  2. No token: allowed only on anonymous-read endpoints and only while PUBLIC_PROJECTS_ENABLED; otherwise 401.
//  3. A key in the path that is not 1-16 lowercase letters or digits is 404.
//  4. Load the org and project by key. Without the view scope of the area
//     (numbering:view, or bom:view for BOM endpoints) the answer is
//     404 not_found (an anonymous caller gets 401 instead, so a missing and a
//     private project look the same). With view but without the needed scope
//     it is 403 forbidden.
//  5. A write to anything in an archived org is 409 org_archived, for server
//     admins too. Reads are not affected, and share links can be revoked.
//
// Typical use in a handler:
//
//	acc, err := a.ProjectAccess(r, authz.NumberingEdit, false)
//	if err != nil { return err }
//	// acc.Principal, acc.Org and acc.Project are now authorized for edit.
//
// For endpoints addressed by item id, load the item first and call
// ProjectAccessByID with item.ProjectID; a missing item must produce the same
// 404 as a project the caller cannot see (use NotFoundFor).

// Principal authenticates r (step 1 and 2). It returns a nil principal only
// for an anonymous caller on an anonymous-read endpoint
// (allowAnonymous=true) while public projects are enabled.
func (a *App) Principal(r *http.Request, allowAnonymous bool) (*auth.Principal, error) {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return nil, err
	}
	if p == nil {
		if !allowAnonymous || a.Config == nil || !a.Config.PublicProjectsEnabled {
			return nil, httpx.Unauthenticated("Authentication is required.")
		}
		return nil, nil
	}
	if !p.Allowed {
		return nil, httpx.MissingRole()
	}
	return p, nil
}

// NotFoundFor is the answer for a resource the caller cannot see: 401 for an
// anonymous caller, 404 not_found otherwise. Use it for "does not exist" too,
// so existence is not revealed.
func NotFoundFor(p *auth.Principal) error {
	if p.IsAnonymous() {
		return httpx.Unauthenticated("Authentication is required.")
	}
	return httpx.NotFound("Not found.")
}

// ProjectAccess is an authorized view of one project.
type ProjectAccess struct {
	Principal *auth.Principal // nil for an anonymous caller
	Org       *store.Org
	Project   *store.Project
}

// ProjectAccess runs the full decision order for the project addressed by the
// {org} and {proj} path values and requires scope (use authz.NumberingView
// for read endpoints). allowAnonymous marks anonymous-read endpoints.
func (a *App) ProjectAccess(r *http.Request, scope authz.Scope, allowAnonymous bool) (*ProjectAccess, error) {
	return a.projectAccess(r, scope, allowAnonymous, isWrite(r))
}

// projectAccess is ProjectAccess with the archived check under the caller's
// control: a handler with a permission check of its own passes write false and
// calls requireActive after that check, so that 403 comes before 409.
func (a *App) projectAccess(r *http.Request, scope authz.Scope, allowAnonymous, write bool) (*ProjectAccess, error) {
	p, err := a.Principal(r, allowAnonymous)
	if err != nil {
		return nil, err
	}
	orgKey, projKey := r.PathValue("org"), r.PathValue("proj")
	if numbering.ValidateKey(orgKey) != nil || numbering.ValidateKey(projKey) != nil {
		return nil, httpx.NotFound("Not found.")
	}
	ctx := r.Context()
	var org store.Org
	if err := a.Store.Orgs().FindOne(ctx, map[string]any{"key": orgKey}).Decode(&org); err != nil {
		if isNoDocs(err) {
			return nil, NotFoundFor(p)
		}
		return nil, err
	}
	var proj store.Project
	if err := a.Store.Projects().FindOne(ctx, map[string]any{"orgId": org.ID, "key": projKey}).Decode(&proj); err != nil {
		if isNoDocs(err) {
			return nil, NotFoundFor(p)
		}
		return nil, err
	}
	return a.authorizeProject(ctx, p, &org, &proj, scope, write)
}

// isWrite reports whether r may change something. Some reads need more than
// the view scope (listing bindings) and some writes only ask for it (changing
// the prefix), so the method decides, not the scope.
func isWrite(r *http.Request) bool { return r.Method != http.MethodGet && r.Method != http.MethodHead }

// requireActive answers 409 org_archived when org is archived.
func requireActive(org *store.Org) error {
	if org.Archived() {
		return errOrgArchived()
	}
	return nil
}

// ProjectAccessByID is ProjectAccess for a project addressed by id (item
// endpoints). The principal must come from Principal; write says whether the
// request changes something.
func (a *App) ProjectAccessByID(ctx context.Context, p *auth.Principal, projectID string, scope authz.Scope, write bool) (*ProjectAccess, error) {
	var proj store.Project
	if err := a.Store.Projects().FindOne(ctx, map[string]any{"_id": projectID}).Decode(&proj); err != nil {
		if isNoDocs(err) {
			return nil, NotFoundFor(p)
		}
		return nil, err
	}
	var org store.Org
	if err := a.Store.Orgs().FindOne(ctx, map[string]any{"_id": proj.OrgID}).Decode(&org); err != nil {
		if isNoDocs(err) {
			return nil, NotFoundFor(p)
		}
		return nil, err
	}
	return a.authorizeProject(ctx, p, &org, &proj, scope, write)
}

// authorizeProject applies steps 4 and 5: view first (404/401), then the scope
// (403), then the archived check for writes (409).
func (a *App) authorizeProject(ctx context.Context, p *auth.Principal, org *store.Org, proj *store.Project, scope authz.Scope, write bool) (*ProjectAccess, error) {
	viewScope := authz.ViewScope(scope)
	view, err := a.Authorizer.Permitted(ctx, p, proj, viewScope)
	if err != nil {
		return nil, err
	}
	if !view {
		return nil, NotFoundFor(p)
	}
	if scope != viewScope {
		ok, err := a.Authorizer.Permitted(ctx, p, proj, scope)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, httpx.Forbidden("You do not have permission to do this.")
		}
	}
	if write {
		if err := requireActive(org); err != nil {
			return nil, err
		}
	}
	return &ProjectAccess{Principal: p, Org: org, Project: proj}, nil
}

// RequireServerAdmin answers 403 forbidden unless p is a server admin.
// Call it after the caller is known to be able to see the resource.
func RequireServerAdmin(p *auth.Principal) error {
	if p == nil || !p.IsAdmin {
		return httpx.Forbidden("Server admin is required.")
	}
	return nil
}

// RequireMemberManagerAnywhere answers 403 forbidden unless p is server admin
// or holds core:manage_members on any org or project.
func (a *App) RequireMemberManagerAnywhere(ctx context.Context, p *auth.Principal) error {
	ok, err := a.Authorizer.CanManageMembersAnywhere(ctx, p)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Forbidden("Admin permission is required.")
	}
	return nil
}

// OrgNeed is what an org endpoint requires of the caller.
type OrgNeed int

const (
	// OrgView: core:view on the org, or able to see at least one project of it.
	OrgView OrgNeed = iota
	// OrgManageMembers: core:manage_members on the org.
	OrgManageMembers
	// OrgCreateProject: core:create_project on the org.
	OrgCreateProject
	// OrgServerAdmin: server admin only (the org must still be visible).
	OrgServerAdmin
)

// OrgAccess is an authorized view of one org.
type OrgAccess struct {
	Principal *auth.Principal // never nil: org endpoints are not anonymous-readable
	Org       *store.Org
	Grant     authz.Grant // through org bindings or server admin; empty if only visible via a project
}

// OrgAccess authorizes the org addressed by the {org} path value. A caller who
// cannot see the org gets 404; one who can see it but lacks need gets 403. It
// does not look at the archived state, since unarchiving is a write as well:
// other org writes call requireActive.
func (a *App) OrgAccess(r *http.Request, need OrgNeed) (*OrgAccess, error) {
	p, err := a.Principal(r, false)
	if err != nil {
		return nil, err
	}
	key := r.PathValue("org")
	if numbering.ValidateKey(key) != nil {
		return nil, httpx.NotFound("Not found.")
	}
	ctx := r.Context()
	var org store.Org
	if err := a.Store.Orgs().FindOne(ctx, map[string]any{"key": key}).Decode(&org); err != nil {
		if isNoDocs(err) {
			return nil, NotFoundFor(p)
		}
		return nil, err
	}
	grant, err := a.Authorizer.OrgGrant(ctx, p, org.ID)
	if err != nil {
		return nil, err
	}
	if !grant.Has(authz.CoreView) {
		ok, err := a.Authorizer.CanViewOrg(ctx, p, org.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, NotFoundFor(p)
		}
	}
	switch need {
	case OrgManageMembers:
		if !grant.Has(authz.CoreManageMembers) {
			return nil, httpx.Forbidden("You do not have permission to do this.")
		}
	case OrgCreateProject:
		if !grant.Has(authz.CoreCreateProject) {
			return nil, httpx.Forbidden("You do not have permission to do this.")
		}
	case OrgServerAdmin:
		if err := RequireServerAdmin(p); err != nil {
			return nil, err
		}
	}
	return &OrgAccess{Principal: p, Org: &org, Grant: grant}, nil
}
