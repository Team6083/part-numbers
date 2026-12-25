package api

import (
	"context"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/store"
)

// Response builders. The JSON shapes are fixed by api/openapi.yaml.

type orgView struct {
	ID         string     `json:"id"`
	Key        string     `json:"key"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Status     string     `json:"status"`
	ArchivedAt *time.Time `json:"archivedAt"`
	MyRole     *string    `json:"myRole"`
	Version    int64      `json:"version"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// orgPrefix is what the default prefix of new projects of o starts with.
func orgPrefix(o *store.Org) string {
	if o.Prefix == "" { // stored before orgs had a prefix
		return numbering.DefaultOrgPrefix(o.Key)
	}
	return o.Prefix
}

func (a *App) orgView(ctx context.Context, p *auth.Principal, o *store.Org) (orgView, error) {
	role, err := a.Authorizer.OrgRole(ctx, p, o.ID)
	if err != nil {
		return orgView{}, err
	}
	return newOrgView(o, role), nil
}

func newOrgView(o *store.Org, role string) orgView {
	v := orgView{ID: o.ID, Key: o.Key, Name: o.Name, Prefix: orgPrefix(o), Status: o.Status(), Version: o.Version,
		CreatedAt: o.CreatedAt.UTC(), UpdatedAt: o.UpdatedAt.UTC()}
	if o.ArchivedAt != nil {
		t := o.ArchivedAt.UTC()
		v.ArchivedAt = &t
	}
	if role != "" {
		v.MyRole = &role
	}
	return v
}

type projectView struct {
	ID               string        `json:"id"`
	OrgKey           string        `json:"orgKey"`
	OrgName          string        `json:"orgName"`
	OrgStatus        string        `json:"orgStatus"`
	Key              string        `json:"key"`
	Name             string        `json:"name"`
	Visibility       string        `json:"visibility"`
	Prefix           string        `json:"prefix"`
	PreviousPrefixes []string      `json:"previousPrefixes"`
	Scheme           string        `json:"scheme"`
	MyScopes         []authz.Scope `json:"myScopes"`
	Version          int64         `json:"version"`
	CreatedAt        time.Time     `json:"createdAt"`
	UpdatedAt        time.Time     `json:"updatedAt"`
}

// projectViews builds the views of projects in one go (orgs and aliases are
// fetched in two queries). p may be nil (anonymous): myScopes is then the
// view scopes, numbering:view and bom:view.
func (a *App) projectViews(ctx context.Context, p *auth.Principal, projects []store.Project, known map[string]*store.Org) ([]projectView, error) {
	orgs := map[string]*store.Org{}
	for id, o := range known {
		orgs[id] = o
	}
	var missing, ids bson.A
	for i := range projects {
		ids = append(ids, projects[i].ID)
		if _, ok := orgs[projects[i].OrgID]; !ok {
			orgs[projects[i].OrgID] = nil
			missing = append(missing, projects[i].OrgID)
		}
	}
	if len(missing) > 0 {
		cur, err := a.Store.Orgs().Find(ctx, bson.M{"_id": bson.M{"$in": missing}})
		if err != nil {
			return nil, err
		}
		var found []store.Org
		if err := cur.All(ctx, &found); err != nil {
			return nil, err
		}
		for i := range found {
			orgs[found[i].ID] = &found[i]
		}
	}
	aliases := map[string][]string{}
	if len(ids) > 0 {
		cur, err := a.Store.PrefixAliases().Find(ctx, bson.M{"projectId": bson.M{"$in": ids}},
			options.Find().SetSort(bson.D{{Key: "retiredAt", Value: 1}, {Key: "prefixLower", Value: 1}}))
		if err != nil {
			return nil, err
		}
		var al []store.PrefixAlias
		if err := cur.All(ctx, &al); err != nil {
			return nil, err
		}
		for _, x := range al {
			aliases[x.ProjectID] = append(aliases[x.ProjectID], x.Prefix)
		}
	}
	out := make([]projectView, 0, len(projects))
	for i := range projects {
		pr := &projects[i]
		var scopes []authz.Scope
		if p == nil {
			scopes = authz.ScopesForRole(store.RoleViewer)
		} else {
			var err error
			if scopes, err = a.Authorizer.MyScopes(ctx, p, pr); err != nil {
				return nil, err
			}
		}
		o := orgs[pr.OrgID]
		if o != nil && o.Archived() {
			// Nothing can be changed, so only the view scopes are left.
			scopes = slices.DeleteFunc(scopes, func(s authz.Scope) bool { return authz.ViewScope(s) != s })
		}
		if scopes == nil {
			scopes = []authz.Scope{}
		}
		prev := aliases[pr.ID]
		if prev == nil {
			prev = []string{}
		}
		v := projectView{
			ID: pr.ID, Key: pr.Key, Name: pr.Name, Visibility: pr.Visibility, Prefix: pr.Prefix,
			PreviousPrefixes: prev, Scheme: pr.Scheme, MyScopes: scopes, Version: pr.Version,
			CreatedAt: pr.CreatedAt.UTC(), UpdatedAt: pr.UpdatedAt.UTC(),
		}
		if o != nil {
			v.OrgKey, v.OrgName, v.OrgStatus = o.Key, o.Name, o.Status()
		}
		out = append(out, v)
	}
	return out, nil
}

func (a *App) projectView(ctx context.Context, p *auth.Principal, org *store.Org, pr *store.Project) (projectView, error) {
	vs, err := a.projectViews(ctx, p, []store.Project{*pr}, map[string]*store.Org{org.ID: org})
	if err != nil {
		return projectView{}, err
	}
	return vs[0], nil
}

type bindingView struct {
	ID             string `json:"id"`
	ScopeType      string `json:"scopeType"`
	ScopeKey       string `json:"scopeKey"`
	SubjectType    string `json:"subjectType"`
	Subject        string `json:"subject"`
	SubjectDisplay string `json:"subjectDisplay"`
	// SubjectProfile is the profile of a user subject.
	SubjectProfile store.NameProfile `json:"subjectProfile,omitempty"`
	Role           string            `json:"role"`
	CreatedBy      actorView         `json:"createdBy"`
	CreatedAt      time.Time         `json:"createdAt"`
	Version        int64             `json:"version"`
}

// bindingViews builds binding views for one scope. scopeKey is "<org>" or
// "<org>/<proj>". Subjects and actors are fetched in one query.
func (a *App) bindingViews(ctx context.Context, scopeKey string, bs []store.Binding) ([]bindingView, error) {
	var ids []string
	for _, b := range bs {
		ids = append(ids, b.CreatedBy.ID)
		if b.SubjectType == store.SubjectUser {
			ids = append(ids, b.Subject)
		}
	}
	users, err := a.usersByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]bindingView, 0, len(bs))
	for _, b := range bs {
		disp := b.Subject
		var profile store.NameProfile
		if b.SubjectType == store.SubjectUser {
			u := users[b.Subject]
			if u.Name != "" {
				disp = u.Name
			}
			profile = u.Profile
		}
		out = append(out, bindingView{
			ID: b.ID, ScopeType: b.ScopeType, ScopeKey: scopeKey, SubjectType: b.SubjectType,
			Subject: b.Subject, SubjectDisplay: disp, Role: b.Role, CreatedBy: users.actor(b.CreatedBy),
			SubjectProfile: profile,
			CreatedAt:      b.CreatedAt.UTC(), Version: b.Version,
		})
	}
	return out, nil
}
