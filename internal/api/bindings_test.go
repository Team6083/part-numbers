package api_test

import (
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestBindingLifecycle(t *testing.T) {
	for _, scope := range []struct{ name, path, scopeType, scopeKey string }{
		{"org", "/orgs/6083", "org", "6083"},
		{"project", "/projects/6083/23", "project", "6083/23"},
	} {
		t.Run(scope.name, func(t *testing.T) {
			w := newWorld(t, nil)
			w.createOrg("6083")
			w.createProject("6083", "23", nil)
			w.signIn("carol")
			base := scope.path + "/bindings"

			// Create each subject type.
			u := w.status(w.do("POST", base, w.admin, m{"subjectType": "user", "subject": "carol", "roles": []string{"viewer"}}), 201)
			b := u.JSON(t)
			if b["subjectDisplay"] != "Test carol" || b["subject"] != "carol" || b["scopeType"] != scope.scopeType ||
				b["scopeKey"] != scope.scopeKey || str(b["roles"]) != "[viewer]" || b["version"] != float64(1) ||
				b["createdBy"].(m)["id"] != "root" || etag(u) != `"1"` {
				t.Fatalf("%v %v", b, u.Header)
			}
			id := b["id"].(string)
			if u.Header.Get("Location") != "/api/v1"+base+"/"+id {
				t.Fatalf("Location %q", u.Header.Get("Location"))
			}
			g := w.status(w.do("POST", base, w.admin, m{"subjectType": "group", "subject": "/6083/mech", "roles": []string{"editor"}}), 201).JSON(t)
			if g["subjectDisplay"] != "/6083/mech" {
				t.Fatalf("%v", g)
			}
			w.status(w.do("POST", base, w.admin, m{"subjectType": "realm_role", "subject": "mechanics", "roles": []string{"editor"}}), 201)
			w.status(w.do("POST", base, w.admin, m{"subjectType": "client_role", "subject": "tools:lead", "roles": []string{"admin"}}), 201)

			// Duplicates (same scope, type and subject) conflict, whatever the role.
			w.code(w.do("POST", base, w.admin, m{"subjectType": "user", "subject": "carol", "roles": []string{"admin"}}), 409, "binding_exists")
			// The same subject on the other scope is a different binding.
			other := "/orgs/6083/bindings"
			if scope.name == "org" {
				other = "/projects/6083/23/bindings"
			}
			w.status(w.do("POST", other, w.admin, m{"subjectType": "user", "subject": "carol", "roles": []string{"viewer"}}), 201)

			// Validation.
			bad := func(body m, field string) {
				t.Helper()
				r := w.code(w.do("POST", base, w.admin, body, apitest.InvalidRequest()), 400, "invalid_request")
				if r.FieldErrors()[field] == "" {
					t.Fatalf("%v: want field %s: %s", body, field, r.Body)
				}
			}
			bad(m{"subjectType": "user", "subject": "ghost", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "group", "subject": "6083/mech", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "client_role", "subject": "nocolon", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "client_role", "subject": ":role", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "client_role", "subject": "client:", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "team", "subject": "x", "roles": []string{"viewer"}}, "subjectType")
			bad(m{"subject": "x", "roles": []string{"viewer"}}, "subjectType")
			bad(m{"subjectType": "realm_role", "subject": "x", "roles": []string{"owner"}}, "roles")
			bad(m{"subjectType": "realm_role", "subject": "x"}, "roles")
			bad(m{"subjectType": "realm_role", "subject": "", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "realm_role", "subject": " x", "roles": []string{"viewer"}}, "subject")
			bad(m{"subjectType": "realm_role", "subject": "x", "roles": []string{"viewer"}, "extra": true}, "extra")

			// List with paging; the user binding shows the user's name.
			var ids []string
			path := base + "?limit=3"
			for path != "" {
				r := w.status(w.do("GET", path, w.admin, nil), 200).JSON(t)
				for _, it := range r["items"].([]any) {
					ids = append(ids, it.(m)["id"].(string))
				}
				path = ""
				if c, ok := r["nextCursor"].(string); ok {
					path = base + "?limit=3&cursor=" + c
				}
			}
			if len(ids) != 4 || ids[0] != id {
				t.Fatalf("ids %v", ids)
			}

			// PATCH roles.
			url := base + "/" + id
			w.code(w.do("PATCH", url, w.admin, m{"roles": []string{"editor"}}, apitest.InvalidRequest()), 428, "if_match_required")
			w.code(w.do("PATCH", url, w.admin, m{"roles": []string{"editor"}}, apitest.IfMatch(`"3"`)), 412, "version_conflict")
			w.code(w.do("PATCH", url, w.admin, m{"roles": []string{"owner"}}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 400, "invalid_request")
			w.code(w.do("PATCH", url, w.admin, m{"subject": "x"}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 400, "invalid_request")
			r := w.status(w.do("PATCH", url, w.admin, m{"roles": []string{"editor"}}, apitest.IfMatch(`"1"`)), 200)
			if str(r.JSON(t)["roles"]) != "[editor]" || etag(r) != `"2"` {
				t.Fatalf("%s %v", r.Body, r.Header)
			}
			r = w.status(w.do("PATCH", url, w.admin, m{"roles": []string{"editor"}}, apitest.IfMatch(`"2"`)), 200)
			if etag(r) != `"2"` {
				t.Fatal("no-op bumped the version")
			}
			if n := len(w.auditLines(`"action":"binding_update"`)); n != 1 {
				t.Fatalf("binding_update audit lines: %d", n)
			}
			// A binding id of the other scope is not found here.
			w.code(w.do("PATCH", scope.path+"/bindings/nope", w.admin, m{"roles": []string{"editor"}}, apitest.IfMatch(`"1"`)), 404, "not_found")

			// DELETE.
			w.code(w.do("DELETE", url, w.admin, nil, apitest.InvalidRequest()), 428, "if_match_required")
			w.code(w.do("DELETE", url, w.admin, nil, apitest.IfMatch(`"1"`)), 412, "version_conflict")
			d := w.status(w.do("DELETE", url, w.admin, nil, apitest.IfMatch(`"2"`)), 204)
			if len(d.Body) != 0 {
				t.Fatal("204 with a body")
			}
			w.code(w.do("DELETE", url, w.admin, nil, apitest.IfMatch(`"2"`)), 404, "not_found")

			if n := len(w.auditLines(`"action":"binding_create"`)); n != 5 {
				t.Fatalf("binding_create audit lines: %d", n)
			}
			dl := w.auditLines(`"action":"binding_delete"`)
			if len(dl) != 1 || !strings.Contains(dl[0], id) || !strings.Contains(dl[0], `"actor":"root"`) {
				t.Fatalf("%v", dl)
			}
		})
	}
}

func TestBindingManagementPermissions(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	body := m{"subjectType": "realm_role", "subject": "x", "roles": []string{"viewer"}}

	oEditor := w.signIn("oeditor")
	w.bind("/orgs/6083", "user", "oeditor", "editor")
	pAdmin := w.signIn("padmin")
	w.bind("/projects/6083/23", "user", "padmin", "admin")
	oAdmin := w.signIn("oadmin")
	w.bind("/orgs/6083", "user", "oadmin", "admin")
	stranger := w.signIn("stranger")

	// Org bindings need org admin: a project admin sees the org through the
	// project but gets 403, a stranger 404.
	w.code(w.do("GET", "/orgs/6083/bindings", oEditor, nil), 403, "forbidden")
	w.code(w.do("GET", "/orgs/6083/bindings", pAdmin, nil), 403, "forbidden")
	w.code(w.do("POST", "/orgs/6083/bindings", pAdmin, body), 403, "forbidden")
	w.code(w.do("GET", "/orgs/6083/bindings", stranger, nil), 404, "not_found")
	w.code(w.do("GET", "/orgs/6083/bindings", "", nil), 401, "unauthenticated")
	w.status(w.do("GET", "/orgs/6083/bindings", oAdmin, nil), 200)

	// Project bindings need project admin; an org admin is one, an org editor is not.
	w.code(w.do("GET", "/projects/6083/23/bindings", oEditor, nil), 403, "forbidden")
	w.code(w.do("GET", "/projects/6083/23/bindings", stranger, nil), 404, "not_found")
	w.status(w.do("GET", "/projects/6083/23/bindings", pAdmin, nil), 200)
	w.status(w.do("GET", "/projects/6083/23/bindings", oAdmin, nil), 200)
	w.status(w.do("POST", "/projects/6083/23/bindings", pAdmin, body), 201)
}

func TestBindingsGrantAccess(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createOrg("other")
	w.createProject("6083", "23", nil) // private
	w.createProject("other", "x", nil)

	mech := w.user("mech", apitest.WithGroups("/6083/mech"))
	lookalike := w.user("look", apitest.WithGroups("/60831"))
	parentOnly := w.user("parent", apitest.WithGroups("/6083"))
	nobody := w.user("nobody")

	// Nothing is visible before any binding.
	for _, tok := range []string{mech, lookalike, nobody} {
		w.code(w.do("GET", "/projects/6083/23", tok, nil), 404, "not_found")
	}
	// A group binding on /6083 covers its sub-groups, not /60831 nor a parent group.
	w.bind("/orgs/6083", "group", "/6083", "viewer")
	r := w.status(w.do("GET", "/projects/6083/23", mech, nil), 200).JSON(t)
	if str(r["myScopes"]) != "[numbering:view bom:view core:view]" {
		t.Fatalf("%v", r)
	}
	w.code(w.do("GET", "/projects/6083/23", lookalike, nil), 404, "not_found")
	w.status(w.do("GET", "/projects/6083/23", parentOnly, nil), 200) // equal to the binding path
	w.code(w.do("GET", "/projects/6083/23", nobody, nil), 404, "not_found")
	w.code(w.do("GET", "/projects/other/x", mech, nil), 404, "not_found")
	if o := w.status(w.do("GET", "/orgs/6083", mech, nil), 200).JSON(t); str(o["myRoles"]) != "[viewer]" {
		t.Fatalf("%v", o)
	}
	// Viewer cannot write; the listing contains only the visible project.
	w.code(w.do("PATCH", "/projects/6083/23", mech, m{"name": "x"}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	if l := w.status(w.do("GET", "/projects", mech, nil), 200).JSON(t)["items"].([]any); len(l) != 1 {
		t.Fatalf("%v", l)
	}

	// org editor + project viewer binding: the lower level does not downgrade.
	w.bind("/orgs/6083", "realm_role", "mechanics", "editor")
	w.bind("/projects/6083/23", "realm_role", "mechanics", "viewer")
	editor := w.user("ed", apitest.WithRealmRoles("mechanics"))
	r = w.status(w.do("GET", "/projects/6083/23", editor, nil), 200).JSON(t)
	if str(r["myScopes"]) != "[numbering:view numbering:edit numbering:order bom:view bom:edit core:view]" {
		t.Fatalf("%v", r)
	}

	// Client roles and individual users bind at project level.
	w.bind("/projects/6083/23", "client_role", "tools:lead", "admin")
	lead := w.user("lead", func(tk *testutil.Token) { tk.ResourceAccess = map[string][]string{"tools": {"lead"}} })
	r = w.status(w.do("GET", "/projects/6083/23", lead, nil), 200).JSON(t)
	if str(r["myScopes"]) != "[numbering:view numbering:edit numbering:order numbering:admin bom:view bom:edit bom:release core:view core:manage_members core:manage_settings]" {
		t.Fatalf("%v", r)
	}
	// ... and the admin may now change the name, but not the prefix.
	w.status(w.do("PATCH", "/projects/6083/23", lead, m{"name": "By lead"}, apitest.IfMatch(`"1"`)), 200)
	w.code(w.do("POST", "/projects/6083/23/prefix", lead, m{"prefix": "zz", "confirmPrefix": "6083-23"}, apitest.IfMatch(`"2"`)), 403, "forbidden")

	solo := w.signIn("solo")
	w.code(w.do("GET", "/projects/6083/23", solo, nil), 404, "not_found")
	w.bind("/projects/6083/23", "user", "solo", "viewer")
	w.status(w.do("GET", "/projects/6083/23", solo, nil), 200)
	// Deleting the binding removes the access again.
	list := w.status(w.do("GET", "/projects/6083/23/bindings", w.admin, nil), 200).JSON(t)["items"].([]any)
	for _, it := range list {
		b := it.(m)
		if b["subject"] == "solo" {
			w.status(w.do("DELETE", "/projects/6083/23/bindings/"+b["id"].(string), w.admin, nil, apitest.IfMatch(`"1"`)), 204)
		}
	}
	w.code(w.do("GET", "/projects/6083/23", solo, nil), 404, "not_found")
}

func TestSearchUsers(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	for _, sub := range []string{"alice", "alina", "bob"} {
		w.signIn(sub)
	}
	padmin := w.signIn("padmin")
	w.bind("/projects/6083/23", "user", "padmin", "admin")
	viewer := w.signIn("viewer")
	w.bind("/projects/6083/23", "user", "viewer", "viewer")

	names := func(r *apitest.Resp) string {
		var ns []string
		for _, it := range r.JSON(t)["items"].([]any) {
			ns = append(ns, it.(m)["id"].(string))
		}
		return strings.Join(ns, ",")
	}
	// Server admins and admins of any org or project may search.
	if got := names(w.status(w.do("GET", "/users?query=ali", w.admin, nil), 200)); got != "alice,alina" {
		t.Fatalf("%q", got)
	}
	r := w.status(w.do("GET", "/users?query=Test%20b", padmin, nil), 200)
	if names(r) != "bob" || r.JSON(t)["items"].([]any)[0].(m)["email"] != "bob@example.com" {
		t.Fatalf("%s", r.Body)
	}
	if got := names(w.status(w.do("GET", "/users?query=ALICE@", padmin, nil), 200)); got != "alice" {
		t.Fatalf("email prefix, case-insensitive: %q", got)
	}
	if got := names(w.status(w.do("GET", "/users?query=ali&limit=1", padmin, nil), 200)); got != "alice" {
		t.Fatalf("limit: %q", got)
	}
	// A regular expression in the query is matched literally.
	if got := names(w.status(w.do("GET", "/users?query=.*", padmin, nil), 200)); got != "" {
		t.Fatalf("regexp leaked: %q", got)
	}
	w.code(w.do("GET", "/users?query=ali", viewer, nil), 403, "forbidden")
	w.code(w.do("GET", "/users?query=ali", w.signIn("noone"), nil), 403, "forbidden")
	w.code(w.do("GET", "/users", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/users?limit=0", w.admin, nil, apitest.InvalidRequest()), 400, "invalid_request")
	// No query lists everyone, capped at 20.
	for i := 0; i < 25; i++ {
		w.signIn("zz" + string(rune('a'+i)))
	}
	if n := len(w.status(w.do("GET", "/users?limit=100", w.admin, nil, apitest.InvalidRequest()), 200).JSON(t)["items"].([]any)); n != 20 {
		t.Fatalf("n=%d", n)
	}
}
