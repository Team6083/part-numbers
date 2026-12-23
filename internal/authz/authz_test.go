package authz_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/config"
	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

var ctx = context.Background()

type env struct {
	t   *testing.T
	s   *store.Store
	cfg *config.Config
	n   int
}

func newEnv(t *testing.T) *env {
	return &env{t: t, s: testutil.NewStore(t), cfg: testutil.Config(t, "https://idp.example.com", nil)}
}

func (e *env) authorizer(public bool) *authz.Local { return authz.NewLocal(e.s, public) }

func (e *env) org(id string) {
	e.t.Helper()
	if _, err := e.s.Orgs().InsertOne(ctx, store.Org{ID: id, Key: id, Name: id, Version: 1, CreatedAt: time.Now()}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) project(id, org, vis string) *store.Project {
	e.t.Helper()
	e.n++
	p := &store.Project{ID: id, OrgID: org, Key: id, Name: id, Visibility: vis, Prefix: id, PrefixLower: id, Scheme: "xxyy", Version: 1}
	if _, err := e.s.Projects().InsertOne(ctx, p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) bind(scopeType, scopeID, subjType, subject, role string) {
	e.t.Helper()
	e.n++
	b := store.Binding{ID: store.NewID(), ScopeType: scopeType, ScopeID: scopeID, SubjectType: subjType, Subject: subject, Role: role, Version: 1}
	if _, err := e.s.Bindings().InsertOne(ctx, b); err != nil {
		e.t.Fatal(err)
	}
}

type who struct {
	sub                string
	groups, realm, cli []string
}

func (e *env) who(w who) *auth.Principal {
	return auth.NewPrincipal(e.cfg, w.sub, w.sub, "", w.groups, w.realm, w.cli)
}

func (e *env) role(a authz.Authorizer, p *auth.Principal, pr *store.Project) string {
	e.t.Helper()
	r, err := a.ProjectRole(ctx, p, pr)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) can(a authz.Authorizer, p *auth.Principal, pr *store.Project, s authz.Scope) bool {
	e.t.Helper()
	ok, err := a.Permitted(ctx, p, pr, s)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func TestGroupBindingMatching(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	pr := e.project("p", "o", store.VisibilityPrivate)
	e.bind(store.ScopeProject, "p", store.SubjectGroup, "/6083", store.RoleViewer)
	a := e.authorizer(false)

	for group, want := range map[string]bool{
		"/6083/mech":      true,
		"/6083":           true,
		"/6083/mech/deep": true,
		"/60831":          false,
		"/60831/mech":     false,
		"/608":            false,
		"6083":            false, // not a path: equality only
		"6083/mech":       false,
		"/other/6083":     false,
	} {
		p := e.who(who{sub: "u", groups: []string{group}})
		if got := e.can(a, p, pr, authz.NumberingView); got != want {
			t.Errorf("group %q: view = %v, want %v", group, got, want)
		}
	}
	// Non-path group matches a binding written identically (equality).
	e.bind(store.ScopeProject, "p", store.SubjectGroup, "legacy", store.RoleEditor)
	if r := e.role(a, e.who(who{sub: "u", groups: []string{"legacy"}}), pr); r != store.RoleEditor {
		t.Errorf("exact non-path group role = %q", r)
	}
	if r := e.role(a, e.who(who{sub: "u", groups: []string{"legacy/child"}}), pr); r != "" {
		t.Errorf("non-path group matched a child: %q", r)
	}
}

func TestOtherSubjectTypes(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	pr := e.project("p", "o", store.VisibilityPrivate)
	e.bind(store.ScopeProject, "p", store.SubjectRealmRole, "mech", store.RoleEditor)
	e.bind(store.ScopeProject, "p", store.SubjectClientRole, "portal:lead", store.RoleAdmin)
	e.bind(store.ScopeProject, "p", store.SubjectUser, "sub-1", store.RoleViewer)
	a := e.authorizer(false)

	check := func(name string, w who, want string) {
		t.Helper()
		if got := e.role(a, e.who(w), pr); got != want {
			t.Errorf("%s: role = %q, want %q", name, got, want)
		}
	}
	check("realm role", who{sub: "x", realm: []string{"mech"}}, store.RoleEditor)
	check("client role", who{sub: "x", cli: []string{"portal:lead"}}, store.RoleAdmin)
	check("client role of another client", who{sub: "x", cli: []string{"other:lead"}}, "")
	check("realm role named like a client role", who{sub: "x", realm: []string{"portal:lead"}}, "")
	check("client role with same name as realm binding", who{sub: "x", cli: []string{"portal:mech"}}, "")
	check("user", who{sub: "sub-1"}, store.RoleViewer)
	check("other user", who{sub: "sub-2"}, "")
	check("max across bindings", who{sub: "sub-1", realm: []string{"mech"}}, store.RoleEditor)
}

func TestOrgBindingNotDowngradedByProject(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	e.org("other")
	p1 := e.project("p1", "o", store.VisibilityPrivate)
	p2 := e.project("p2", "o", store.VisibilityPrivate)
	p3 := e.project("p3", "other", store.VisibilityPrivate)
	e.bind(store.ScopeOrg, "o", store.SubjectUser, "ed", store.RoleEditor)
	e.bind(store.ScopeProject, "p1", store.SubjectUser, "ed", store.RoleViewer)
	a := e.authorizer(false)
	p := e.who(who{sub: "ed"})
	for _, pr := range []*store.Project{p1, p2} {
		if r := e.role(a, p, pr); r != store.RoleEditor {
			t.Errorf("%s: role = %q, want editor", pr.ID, r)
		}
		if !e.can(a, p, pr, authz.NumberingEdit) || e.can(a, p, pr, authz.NumberingAdmin) {
			t.Errorf("%s: edit/admin scopes wrong", pr.ID)
		}
	}
	if r := e.role(a, p, p3); r != "" {
		t.Errorf("binding leaked to another org: %q", r)
	}
	// The project binding can raise a role above the org's.
	e.bind(store.ScopeProject, "p2", store.SubjectUser, "ed", store.RoleAdmin)
	if r := e.role(a, p, p2); r != store.RoleAdmin {
		t.Errorf("project admin binding ignored: %q", r)
	}
	if r, _ := a.OrgRole(ctx, p, "o"); r != store.RoleEditor {
		t.Errorf("org role = %q", r)
	}
	if r, _ := a.OrgRole(ctx, p, "other"); r != "" {
		t.Errorf("org role elsewhere = %q", r)
	}
}

func TestVisibility(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	priv := e.project("priv", "o", store.VisibilityPrivate)
	internal := e.project("int", "o", store.VisibilityInternal)
	public := e.project("pub", "o", store.VisibilityPublic)
	member := e.who(who{sub: "m"})
	e.bind(store.ScopeProject, "priv", store.SubjectUser, "m", store.RoleViewer)
	stranger := e.who(who{sub: "s"})

	on, off := e.authorizer(true), e.authorizer(false)

	if e.can(on, stranger, priv, authz.NumberingView) {
		t.Error("private visible to a non-member")
	}
	if !e.can(on, member, priv, authz.NumberingView) {
		t.Error("private invisible to a member")
	}
	for _, a := range []authz.Authorizer{on, off} {
		if !e.can(a, stranger, internal, authz.NumberingView) {
			t.Error("internal not readable by a logged-in caller")
		}
		if e.can(a, stranger, internal, authz.NumberingEdit) || e.can(a, stranger, internal, authz.NumberingAdmin) {
			t.Error("internal writable by a logged-in caller")
		}
		// Public behaves as internal for logged-in callers, flag on or off.
		if !e.can(a, stranger, public, authz.NumberingView) || e.can(a, stranger, public, authz.NumberingEdit) {
			t.Error("public wrong for logged-in caller")
		}
		// Anonymous never gets private or internal.
		if e.can(a, nil, priv, authz.NumberingView) || e.can(a, nil, internal, authz.NumberingView) {
			t.Error("anonymous sees non-public project")
		}
	}
	if !e.can(on, nil, public, authz.NumberingView) {
		t.Error("anonymous cannot read public with the flag on")
	}
	if e.can(on, nil, public, authz.NumberingEdit) {
		t.Error("anonymous can edit")
	}
	if e.can(off, nil, public, authz.NumberingView) {
		t.Error("anonymous reads public with the flag off")
	}
	sc, _ := on.MyScopes(ctx, nil, public)
	if !slices.Equal(sc, []authz.Scope{authz.NumberingView, authz.BOMView}) {
		t.Errorf("anonymous scopes = %v", sc)
	}
	// Visibility never lowers a binding.
	e.bind(store.ScopeProject, "int", store.SubjectUser, "m", store.RoleEditor)
	if r := e.role(on, member, internal); r != store.RoleEditor {
		t.Errorf("role = %q", r)
	}
}

func TestServerAdminAndScopes(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	priv := e.project("priv", "o", store.VisibilityPrivate)
	a := e.authorizer(false)
	admin := e.who(who{sub: "root", realm: []string{testutil.AdminRole}})
	if r := e.role(a, admin, priv); r != store.RoleAdmin {
		t.Fatalf("admin role = %q", r)
	}
	sc, _ := a.MyScopes(ctx, admin, priv)
	if !slices.Equal(sc, []authz.Scope{authz.NumberingView, authz.NumberingEdit, authz.NumberingAdmin, authz.BOMView, authz.BOMEdit, authz.BOMRelease}) {
		t.Fatalf("scopes = %v", sc)
	}
	if r, _ := a.OrgRole(ctx, admin, "o"); r != store.RoleAdmin {
		t.Fatalf("org role = %q", r)
	}
	for role, want := range map[string][]authz.Scope{
		store.RoleViewer: {authz.NumberingView, authz.BOMView},
		store.RoleEditor: {authz.NumberingView, authz.NumberingEdit, authz.BOMView, authz.BOMEdit},
		store.RoleAdmin:  {authz.NumberingView, authz.NumberingEdit, authz.NumberingAdmin, authz.BOMView, authz.BOMEdit, authz.BOMRelease},
		"":               nil,
	} {
		if got := authz.ScopesForRole(role); !slices.Equal(got, want) {
			t.Errorf("%q: %v", role, got)
		}
	}
}

func TestPrincipalWithoutAllowedRoleGetsNothing(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	pr := e.project("p", "o", store.VisibilityInternal)
	a := e.authorizer(true)
	p := &auth.Principal{Sub: "x", Allowed: false}
	if e.can(a, p, pr, authz.NumberingView) {
		t.Fatal("not-allowed principal can view")
	}
	f, _ := a.ProjectFilter(ctx, p)
	if ids := e.findProjects(f); len(ids) != 0 {
		t.Fatalf("filter returned %v", ids)
	}
}

func (e *env) findProjects(filter bson.M) []string {
	e.t.Helper()
	cur, err := e.s.Projects().Find(ctx, filter)
	if err != nil {
		e.t.Fatal(err)
	}
	var ps []store.Project
	if err := cur.All(ctx, &ps); err != nil {
		e.t.Fatal(err)
	}
	var ids []string
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestProjectFilter(t *testing.T) {
	e := newEnv(t)
	e.org("o1")
	e.org("o2")
	e.project("o1priv", "o1", store.VisibilityPrivate)
	e.project("o1int", "o1", store.VisibilityInternal)
	e.project("o2priv", "o2", store.VisibilityPrivate)
	e.project("o2priv2", "o2", store.VisibilityPrivate)
	e.project("o2pub", "o2", store.VisibilityPublic)
	e.bind(store.ScopeOrg, "o1", store.SubjectGroup, "/team", store.RoleViewer)
	e.bind(store.ScopeProject, "o2priv", store.SubjectUser, "u", store.RoleEditor)
	on, off := e.authorizer(true), e.authorizer(false)

	filter := func(a authz.Authorizer, p *auth.Principal) []string {
		f, err := a.ProjectFilter(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return e.findProjects(f)
	}
	// Filter and Permitted(view) must agree for every project and caller.
	callers := map[string]*auth.Principal{
		"anon":     nil,
		"stranger": e.who(who{sub: "s"}),
		"team":     e.who(who{sub: "t", groups: []string{"/team/sub"}}),
		"user":     e.who(who{sub: "u"}),
		"admin":    e.who(who{sub: "r", realm: []string{testutil.AdminRole}}),
		"notallow": {Sub: "x"},
	}
	var all []store.Project
	cur, _ := e.s.Projects().Find(ctx, bson.M{})
	_ = cur.All(ctx, &all)
	for _, a := range []*authz.Local{on, off} {
		for name, p := range callers {
			var want []string
			for i := range all {
				if e.can(a, p, &all[i], authz.NumberingView) {
					want = append(want, all[i].ID)
				}
			}
			slices.Sort(want)
			if got := filter(a, p); !slices.Equal(got, want) {
				t.Errorf("%s: filter = %v, Permitted = %v", name, got, want)
			}
		}
	}
	if got := filter(on, nil); !slices.Equal(got, []string{"o2pub"}) {
		t.Errorf("anonymous with flag: %v", got)
	}
	if got := filter(off, nil); len(got) != 0 {
		t.Errorf("anonymous without flag: %v", got)
	}
	if got := filter(off, callers["team"]); !slices.Equal(got, []string{"o1int", "o1priv", "o2pub"}) {
		t.Errorf("team: %v", got)
	}
	if got := filter(off, callers["user"]); !slices.Equal(got, []string{"o1int", "o2priv", "o2pub"}) {
		t.Errorf("user: %v", got)
	}
}

func TestOrgVisibility(t *testing.T) {
	e := newEnv(t)
	for _, o := range []string{"bound", "viaproj", "viaint", "hidden"} {
		e.org(o)
	}
	e.project("p1", "bound", store.VisibilityPrivate)
	e.project("p2", "viaproj", store.VisibilityPrivate)
	e.project("p3", "viaint", store.VisibilityInternal)
	e.project("p4", "hidden", store.VisibilityPrivate)
	e.bind(store.ScopeOrg, "bound", store.SubjectUser, "u", store.RoleViewer)
	e.bind(store.ScopeProject, "p2", store.SubjectUser, "u", store.RoleViewer)
	a := e.authorizer(true)
	u := e.who(who{sub: "u"})

	for org, want := range map[string]bool{"bound": true, "viaproj": true, "viaint": true, "hidden": false} {
		got, err := a.CanViewOrg(ctx, u, org)
		if err != nil || got != want {
			t.Errorf("CanViewOrg(%s) = %v, %v; want %v", org, got, err, want)
		}
	}
	if ok, _ := a.CanViewOrg(ctx, nil, "viaint"); ok {
		t.Error("anonymous sees an org")
	}
	list := func(p *auth.Principal) []string {
		f, err := a.OrgFilter(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		cur, err := e.s.Orgs().Find(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var os []store.Org
		_ = cur.All(ctx, &os)
		var ids []string
		for _, o := range os {
			ids = append(ids, o.ID)
		}
		slices.Sort(ids)
		return ids
	}
	if got := list(u); !slices.Equal(got, []string{"bound", "viaint", "viaproj"}) {
		t.Errorf("orgs = %v", got)
	}
	if got := list(e.who(who{sub: "stranger"})); !slices.Equal(got, []string{"viaint"}) {
		t.Errorf("orgs = %v", got)
	}
	if got := list(e.who(who{sub: "r", realm: []string{testutil.AdminRole}})); len(got) != 4 {
		t.Errorf("admin orgs = %v", got)
	}
	if got := list(nil); len(got) != 0 {
		t.Errorf("anonymous orgs = %v", got)
	}
	if r, _ := a.OrgRole(ctx, nil, "bound"); r != "" {
		t.Errorf("anonymous org role = %q", r)
	}
}

func TestIsAdminAnywhere(t *testing.T) {
	e := newEnv(t)
	e.org("o")
	e.project("p", "o", store.VisibilityInternal)
	e.bind(store.ScopeProject, "p", store.SubjectUser, "pa", store.RoleAdmin)
	e.bind(store.ScopeOrg, "o", store.SubjectGroup, "/leads", store.RoleAdmin)
	e.bind(store.ScopeOrg, "o", store.SubjectUser, "ed", store.RoleEditor)
	a := e.authorizer(false)
	for name, c := range map[string]struct {
		p    *auth.Principal
		want bool
	}{
		"project admin":       {e.who(who{sub: "pa"}), true},
		"org admin via group": {e.who(who{sub: "x", groups: []string{"/leads/a"}}), true},
		"editor":              {e.who(who{sub: "ed"}), false},
		"stranger":            {e.who(who{sub: "s"}), false},
		"server admin":        {e.who(who{sub: "r", realm: []string{testutil.AdminRole}}), true},
		"anonymous":           {nil, false},
	} {
		got, err := a.IsAdminAnywhere(ctx, c.p)
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestViewScope(t *testing.T) {
	for scope, want := range map[authz.Scope]authz.Scope{
		authz.NumberingView: authz.NumberingView, authz.NumberingAdmin: authz.NumberingView,
		authz.BOMView: authz.BOMView, authz.BOMEdit: authz.BOMView, authz.BOMRelease: authz.BOMView,
	} {
		if got := authz.ViewScope(scope); got != want {
			t.Errorf("ViewScope(%s) = %s, want %s", scope, got, want)
		}
	}
}
