package authz

import (
	"context"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/store"
)

// Local is the standalone-mode Authorizer: bindings stored in MongoDB.
type Local struct {
	s              *store.Store
	publicProjects bool
}

var _ Authorizer = (*Local)(nil)

// NewLocal builds the local authorizer. publicProjects is
// PUBLIC_PROJECTS_ENABLED: when false, public projects behave as internal.
func NewLocal(s *store.Store, publicProjects bool) *Local {
	return &Local{s: s, publicProjects: publicProjects}
}

// usable reports whether p can be evaluated; a principal that did not pass the
// ALLOWED_ROLES step gets nothing (defence in depth).
func usable(p *auth.Principal) bool { return p != nil && p.Allowed }

// visibilityRole is the role granted by project visibility alone.
func (l *Local) visibilityRole(p *auth.Principal, pr *store.Project) string {
	switch pr.Visibility {
	case store.VisibilityInternal:
		if usable(p) {
			return store.RoleViewer
		}
	case store.VisibilityPublic:
		if usable(p) || (p == nil && l.publicProjects) {
			return store.RoleViewer
		}
	}
	return ""
}

// groupCandidates returns every binding subject that matches one of the
// caller's groups: the group itself and each ancestor path (a binding path B
// covers a group G when G == B or G starts with B+"/"). Groups that are not
// full paths only match by equality.
func groupCandidates(groups []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, g := range groups {
		add(g)
		if !strings.HasPrefix(g, "/") {
			continue
		}
		for i := 1; i < len(g); i++ {
			if g[i] == '/' {
				add(g[:i])
			}
		}
	}
	return out
}

// subjectClauses are the $or clauses selecting bindings that match p.
func subjectClauses(p *auth.Principal) bson.A {
	cl := bson.A{bson.M{"subjectType": store.SubjectUser, "subject": p.Sub}}
	if len(p.RealmRoles) > 0 {
		cl = append(cl, bson.M{"subjectType": store.SubjectRealmRole, "subject": bson.M{"$in": p.RealmRoles}})
	}
	if len(p.ClientRoles) > 0 {
		cl = append(cl, bson.M{"subjectType": store.SubjectClientRole, "subject": bson.M{"$in": p.ClientRoles}})
	}
	if g := groupCandidates(p.Groups); len(g) > 0 {
		cl = append(cl, bson.M{"subjectType": store.SubjectGroup, "subject": bson.M{"$in": g}})
	}
	return cl
}

// matching returns the bindings matching p that also satisfy extra.
func (l *Local) matching(ctx context.Context, p *auth.Principal, extra bson.M) ([]store.Binding, error) {
	filter := bson.M{"$or": subjectClauses(p)}
	for k, v := range extra {
		filter[k] = v
	}
	cur, err := l.s.Bindings().Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var out []store.Binding
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (l *Local) ProjectRole(ctx context.Context, p *auth.Principal, pr *store.Project) (string, error) {
	if p != nil && !p.Allowed {
		return "", nil
	}
	if p != nil && p.IsAdmin {
		return store.RoleAdmin, nil
	}
	role := l.visibilityRole(p, pr)
	if p == nil {
		return role, nil
	}
	bs, err := l.matching(ctx, p, bson.M{"$and": bson.A{
		bson.M{"$or": bson.A{
			bson.M{"scopeType": store.ScopeOrg, "scopeId": pr.OrgID},
			bson.M{"scopeType": store.ScopeProject, "scopeId": pr.ID},
		}},
	}})
	if err != nil {
		return "", err
	}
	for _, b := range bs {
		role = MaxRole(role, b.Role)
	}
	return role, nil
}

func (l *Local) OrgRole(ctx context.Context, p *auth.Principal, orgID string) (string, error) {
	if !usable(p) {
		return "", nil
	}
	if p.IsAdmin {
		return store.RoleAdmin, nil
	}
	bs, err := l.matching(ctx, p, bson.M{"scopeType": store.ScopeOrg, "scopeId": orgID})
	if err != nil {
		return "", err
	}
	role := ""
	for _, b := range bs {
		role = MaxRole(role, b.Role)
	}
	return role, nil
}

func (l *Local) Permitted(ctx context.Context, p *auth.Principal, pr *store.Project, scope Scope) (bool, error) {
	role, err := l.ProjectRole(ctx, p, pr)
	if err != nil {
		return false, err
	}
	return RoleHasScope(role, scope), nil
}

func (l *Local) MyScopes(ctx context.Context, p *auth.Principal, pr *store.Project) ([]Scope, error) {
	role, err := l.ProjectRole(ctx, p, pr)
	if err != nil {
		return nil, err
	}
	return ScopesForRole(role), nil
}

func (l *Local) IsAdminAnywhere(ctx context.Context, p *auth.Principal) (bool, error) {
	if !usable(p) {
		return false, nil
	}
	if p.IsAdmin {
		return true, nil
	}
	filter := bson.M{"$or": subjectClauses(p), "role": store.RoleAdmin}
	err := l.s.Bindings().FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if err == nil {
		return true, nil
	}
	if isNoDocs(err) {
		return false, nil
	}
	return false, err
}

// HasScopeAnywhere looks at bindings only: visibility grants no more than
// viewer, so it is not enough for the scopes this is asked about.
func (l *Local) HasScopeAnywhere(ctx context.Context, p *auth.Principal, scope Scope) (bool, error) {
	if !usable(p) {
		return false, nil
	}
	if p.IsAdmin {
		return true, nil
	}
	bs, err := l.matching(ctx, p, nil)
	if err != nil {
		return false, err
	}
	var orgs []string
	for _, b := range bs {
		if !RoleHasScope(b.Role, scope) {
			continue
		}
		if b.ScopeType == store.ScopeProject {
			return true, nil
		}
		orgs = append(orgs, b.ScopeID)
	}
	if len(orgs) == 0 {
		return false, nil
	}
	// An org role counts only if the org has a project.
	n, err := l.s.Projects().CountDocuments(ctx, bson.M{"orgId": bson.M{"$in": orgs}}, options.Count().SetLimit(1))
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// visibilityFilter matches projects whose visibility alone makes them visible.
func (l *Local) visibilityFilter(p *auth.Principal) bson.M {
	switch {
	case usable(p):
		return bson.M{"visibility": bson.M{"$in": bson.A{store.VisibilityInternal, store.VisibilityPublic}}}
	case p == nil && l.publicProjects:
		return bson.M{"visibility": store.VisibilityPublic}
	}
	return nil
}

var matchNothing = bson.M{"_id": bson.M{"$in": bson.A{}}}

func (l *Local) ProjectFilter(ctx context.Context, p *auth.Principal) (bson.M, error) {
	if p != nil && !p.Allowed {
		return matchNothing, nil
	}
	if p != nil && p.IsAdmin {
		return bson.M{}, nil
	}
	var or bson.A
	if vf := l.visibilityFilter(p); vf != nil {
		or = append(or, vf)
	}
	if p != nil {
		bs, err := l.matching(ctx, p, nil)
		if err != nil {
			return nil, err
		}
		orgs, projs := bson.A{}, bson.A{}
		for _, b := range bs {
			if RoleRank(b.Role) == 0 {
				continue
			}
			if b.ScopeType == store.ScopeOrg {
				orgs = append(orgs, b.ScopeID)
			} else {
				projs = append(projs, b.ScopeID)
			}
		}
		if len(orgs) > 0 {
			or = append(or, bson.M{"orgId": bson.M{"$in": orgs}})
		}
		if len(projs) > 0 {
			or = append(or, bson.M{"_id": bson.M{"$in": projs}})
		}
	}
	if len(or) == 0 {
		return matchNothing, nil
	}
	return bson.M{"$or": or}, nil
}

func (l *Local) OrgFilter(ctx context.Context, p *auth.Principal) (bson.M, error) {
	if !usable(p) {
		return matchNothing, nil // anonymous callers never see orgs
	}
	if p.IsAdmin {
		return bson.M{}, nil
	}
	ids := bson.A{}
	bs, err := l.matching(ctx, p, nil)
	if err != nil {
		return nil, err
	}
	var projIDs bson.A
	for _, b := range bs {
		if RoleRank(b.Role) == 0 {
			continue
		}
		if b.ScopeType == store.ScopeOrg {
			ids = append(ids, b.ScopeID)
		} else {
			projIDs = append(projIDs, b.ScopeID)
		}
	}
	// Orgs of projects visible through a project binding or visibility.
	pf := bson.A{l.visibilityFilter(p)}
	if len(projIDs) > 0 {
		pf = append(pf, bson.M{"_id": bson.M{"$in": projIDs}})
	}
	var orgIDs []string
	if err := l.s.Projects().Distinct(ctx, "orgId", bson.M{"$or": pf}).Decode(&orgIDs); err != nil {
		return nil, err
	}
	for _, o := range orgIDs {
		ids = append(ids, o)
	}
	return bson.M{"_id": bson.M{"$in": ids}}, nil
}

func (l *Local) CanViewOrg(ctx context.Context, p *auth.Principal, orgID string) (bool, error) {
	if !usable(p) {
		return false, nil
	}
	f, err := l.OrgFilter(ctx, p)
	if err != nil {
		return false, err
	}
	n, err := l.s.Orgs().CountDocuments(ctx, bson.M{"$and": bson.A{f, bson.M{"_id": orgID}}}, options.Count().SetLimit(1))
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
