package api_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestRolesMatchEnforcement(t *testing.T) {
	w := newWorld(t, map[string]string{"ALLOWED_ROLES": "pn-user"})
	allowed := apitest.WithRealmRoles("pn-user")
	w.createOrg("6083")
	w.createProject("6083", "23", nil)

	r := w.status(w.do("GET", "/roles", w.user("anyone", allowed), nil), 200).JSON(t)
	var keys, names []string
	for _, it := range r["items"].([]any) {
		role := it.(m)
		key := role["key"].(string)
		keys, names = append(keys, key), append(names, role["name"].(string))
		if role["builtIn"] != true {
			t.Errorf("%s: %v", key, role)
		}

		// A holder of just this role on the org has exactly these scopes there,
		// and on its projects all of them but core:create_project.
		tok := w.user("only-"+key, allowed)
		w.status(w.do("GET", "/me", tok, nil), 200)
		w.bind("/orgs/6083", "user", "only-"+key, key)
		org := w.status(w.do("GET", "/orgs/6083", tok, nil), 200).JSON(t)
		if str(org["myScopes"]) != str(role["scopes"]) || str(org["myRoles"]) != "["+key+"]" {
			t.Errorf("%s: org %v %v, want %v", key, org["myRoles"], org["myScopes"], role["scopes"])
		}
		want := strings.Replace(str(role["scopes"]), " core:create_project", "", 1)
		if got := str(w.status(w.do("GET", "/projects/6083/23", tok, nil), 200).JSON(t)["myScopes"]); got != want {
			t.Errorf("%s: project %s, want %s", key, got, want)
		}
	}
	if str(keys) != "[viewer editor reviewer admin]" || str(names) != "[Viewer Editor Reviewer Admin]" {
		t.Fatalf("%v %v", keys, names)
	}
	w.code(w.do("GET", "/roles", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/roles", w.user("outsider"), nil), 403, "missing_role")
}

func TestRolesAreCombined(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	w.signIn("u")
	w.bind("/orgs/6083", "user", "u", "viewer")
	w.bind("/projects/6083/23", "user", "u", "editor")
	w.bind("/projects/6083/23", "group", "/checkers", "reviewer")
	u := w.user("u", apitest.WithGroups("/checkers"))

	p := w.status(w.do("GET", "/projects/6083/23", u, nil), 200).JSON(t)
	want := "[numbering:view numbering:edit numbering:order bom:view bom:edit bom:release core:view]"
	if str(p["myScopes"]) != want {
		t.Fatalf("%v", p["myScopes"])
	}
	if me := w.status(w.do("GET", "/me", u, nil), 200).JSON(t); str(me["roles"]) != "[viewer editor reviewer]" {
		t.Fatalf("%v", me)
	}
	// Only the org binding counts on the org.
	o := w.status(w.do("GET", "/orgs/6083", u, nil), 200).JSON(t)
	if str(o["myRoles"]) != "[viewer]" || str(o["myScopes"]) != "[numbering:view bom:view core:view]" {
		t.Fatalf("%v", o)
	}
	// Neither role manages anything.
	w.code(w.do("GET", "/projects/6083/23/bindings", u, nil), 403, "forbidden")
	w.code(w.do("PATCH", "/projects/6083/23", u, m{"name": "x"}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("POST", "/orgs/6083/projects", u, m{"key": "24", "name": "x"}), 403, "forbidden")
}

func TestReviewerReleasesButDoesNotEdit(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")
	w.status(w.patchItem(tr.p401, m{"revision": 1}), 200)
	w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	rev := w.signIn("rev")
	w.bind("/projects/6083/23", "user", "rev", "reviewer")

	_, tag := w.draft("6083", "23")
	w.status(w.do("POST", bomPath("6083", "23")+"/releases", rev, m{}, apitest.IfMatch(tag)), 201)
	w.code(w.do("POST", bomPath("6083", "23")+"/lines", rev, lineBody(tr.a200, "item", tr.p201, 1)), 403, "forbidden")
	w.code(w.do("POST", bomPath("6083", "23")+"/custom-parts", rev, m{"name": "x"}), 403, "forbidden")
	w.code(w.do("PATCH", "/items/"+tr.p401, rev, m{"name": "x"}, apitest.IfMatch(`"2"`)), 403, "forbidden")
	w.code(w.do("POST", "/projects/6083/23/items", rev, m{"type": "part", "parentId": tr.a200, "name": "x"}), 403, "forbidden")
}

// An org admin manages an org that has no project yet, and may search users.
func TestOrgAdminOfAnEmptyOrg(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	boss := w.signIn("boss")
	w.bind("/orgs/6083", "user", "boss", "admin")

	w.status(w.do("GET", "/users?query="+url.QueryEscape("Test"), boss, nil), 200)
	w.status(w.do("GET", "/orgs/6083/bindings", boss, nil), 200)
	o := w.status(w.do("GET", "/orgs/6083", boss, nil), 200).JSON(t)
	if str(o["myScopes"]) != "[numbering:view numbering:edit numbering:order numbering:admin bom:view bom:edit "+
		"bom:release core:view core:manage_members core:manage_settings core:create_project]" {
		t.Fatalf("%v", o)
	}
	w.status(w.do("POST", "/orgs/6083/projects", boss, m{"key": "23", "name": "x"}), 201)

	// Archived: only the view scopes are shown, the roles stay, and reads that
	// need more keep working.
	w.status(w.do("POST", "/orgs/6083/archive", w.admin, nil, apitest.IfMatch(`"1"`)), 200)
	for _, tok := range []string{boss, w.admin} {
		o = w.status(w.do("GET", "/orgs/6083", tok, nil), 200).JSON(t)
		if str(o["myRoles"]) != "[admin]" || str(o["myScopes"]) != "[numbering:view bom:view core:view]" {
			t.Fatalf("%v", o)
		}
		w.status(w.do("GET", "/orgs/6083/bindings", tok, nil), 200)
		w.status(w.do("GET", "/projects/6083/23/bindings", tok, nil), 200)
	}
	w.code(w.do("POST", "/orgs/6083/projects", boss, m{"key": "24", "name": "x"}), 409, "org_archived")
}

func TestBindingRoleLists(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	const base = "/orgs/6083/bindings"

	bad := func(method, url string, body any, opts ...apitest.CallOption) {
		t.Helper()
		r := w.code(w.do(method, url, w.admin, body, append(opts, apitest.InvalidRequest())...), 400, "invalid_request")
		if r.FieldErrors()["roles"] == "" {
			t.Fatalf("%v: want field roles: %s", body, r.Body)
		}
	}
	lists := []any{nil, []string{}, []string{"viewer", "viewer"}, []string{"viewer", "owner"}, []string{""}}
	for _, roles := range lists {
		bad("POST", base, m{"subjectType": "realm_role", "subject": "x", "roles": roles})
	}

	// Stored and returned in the order of the role table.
	r := w.bind("/orgs/6083", "realm_role", "x", "reviewer", "editor")
	b := r.JSON(t)
	if str(b["roles"]) != "[editor reviewer]" {
		t.Fatalf("%v", b)
	}
	url := base + "/" + b["id"].(string)
	tag := apitest.IfMatch(`"1"`)
	for _, roles := range lists {
		bad("PATCH", url, m{"roles": roles}, tag)
	}
	bad("PATCH", url, m{}, tag)
	w.code(w.do("PATCH", url, w.admin, m{"role": "editor"}, tag, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.do("POST", base, w.admin, m{"subjectType": "realm_role", "subject": "y", "role": "viewer"},
		apitest.InvalidRequest()), 400, "invalid_request")

	// The same set in another order changes nothing.
	same := w.status(w.do("PATCH", url, w.admin, m{"roles": []string{"reviewer", "editor"}}, tag), 200)
	if etag(same) != `"1"` || len(w.auditLines(`"action":"binding_update"`)) != 0 {
		t.Fatalf("%v %s", same.Header, same.Body)
	}
	changed := w.status(w.do("PATCH", url, w.admin, m{"roles": []string{"admin", "viewer"}}, tag), 200)
	if etag(changed) != `"2"` || str(changed.JSON(t)["roles"]) != "[viewer admin]" {
		t.Fatalf("%v %s", changed.Header, changed.Body)
	}
	lines := w.auditLines(`"action":"binding_update"`)
	const change = `{"field":"roles","from":["editor","reviewer"],"to":["viewer","admin"]}`
	if len(lines) != 1 || !strings.Contains(lines[0], change) {
		t.Fatalf("%v", lines)
	}
}

func TestMeProfile(t *testing.T) {
	w := newWorld(t, map[string]string{"ALLOWED_ROLES": "pn-user"})
	named := func(tk *testutil.Token) { tk.Extra = map[string]any{"nickname": "Lin", "given_name": "Yi"} }

	// Told why they cannot use the service, with their own token's names.
	me := w.status(w.do("GET", "/me", w.user("out", named), nil), 200).JSON(t)
	profile, _ := me["profile"].(m)
	if me["allowed"] != false || str(me["roles"]) != "[]" || profile["nickname"] != "Lin" || profile["given_name"] != "Yi" {
		t.Fatalf("%v", me)
	}
	// Bindings do not make them a member.
	w.createOrg("6083")
	w.bind("/orgs/6083", "realm_role", "ex-member", "admin")
	me = w.status(w.do("GET", "/me", w.user("out", apitest.WithRealmRoles("ex-member")), nil), 200).JSON(t)
	if str(me["roles"]) != "[]" {
		t.Fatalf("%v", me)
	}
	me = w.status(w.do("GET", "/me", w.user("in", apitest.WithRealmRoles("pn-user", "ex-member"), named), nil), 200).JSON(t)
	if str(me["roles"]) != "[admin]" || me["isAdmin"] != false || me["profile"] == nil {
		t.Fatalf("%v", me)
	}
	w.code(w.do("GET", "/me", "not-a-token", nil), 401, "unauthenticated")
}
