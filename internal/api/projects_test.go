package api_test

import (
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestCreateProject(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	editor := w.signIn("ed")
	w.bind("/orgs/6083", "user", "ed", "editor")

	// Org admin required; an editor can see the org but not create.
	w.code(w.do("POST", "/orgs/6083/projects", editor, m{"key": "23", "name": "P"}), 403, "forbidden")
	w.code(w.do("POST", "/orgs/6083/projects", w.signIn("stranger"), m{"key": "23", "name": "P"}), 404, "not_found")
	w.code(w.do("POST", "/orgs/nope/projects", w.admin, m{"key": "23", "name": "P"}), 404, "not_found")

	// Default scheme is xxyy, default visibility private, prefix from the keys.
	r := w.status(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "23", "name": "Robot 2023"}), 201)
	p := r.JSON(t)
	if p["scheme"] != "xxyy" || p["visibility"] != "private" || p["prefix"] != "6083-23" ||
		p["orgKey"] != "6083" || p["orgName"] != "Org 6083" || p["version"] != float64(1) ||
		str(p["previousPrefixes"]) != "[]" || str(p["myScopes"]) != "[numbering:view numbering:edit numbering:order numbering:admin bom:view bom:edit bom:release core:view core:manage_members core:manage_settings]" {
		t.Fatalf("%v", p)
	}
	if r.Header.Get("Location") != "/api/v1/projects/6083/23" || etag(r) != `"1"` {
		t.Fatalf("%v", r.Header)
	}
	if _, has := p["createdBy"]; has {
		t.Fatal("project must not carry createdBy")
	}

	// The top assembly was created in the same transaction.
	doc := w.projectDoc("6083", "23")
	items := w.items(doc.ID)
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	top := items[0]
	if top.Code != "A-0000" || top.Name != "Robot 2023" || top.ParentID != nil || top.Type != store.ItemTypeAssembly ||
		top.Status != store.StatusActive || top.Version != 1 || top.CreatedBy.ID != "root" ||
		top.SchemeData["assemblyNo"] != int64(0) {
		t.Fatalf("top: %+v", top)
	}
	if doc.SchemeState["nextAssemblyNo"] != int64(1) || doc.Version != 1 || doc.TreeVersion < 1 || doc.PrefixLower != "6083-23" {
		t.Fatalf("project doc: %+v", doc)
	}

	// Explicit xxyy works; other schemes are rejected with a scheme field error.
	w.status(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "24", "name": "P", "scheme": "xxyy", "visibility": "internal"}), 201)
	bad := w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "25", "name": "P", "scheme": "serial"}), 400, "invalid_request")
	if bad.FieldErrors()["scheme"] != "invalid" {
		t.Fatalf("%s", bad.Body)
	}
	// prefix cannot be chosen.
	pr := w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "25", "name": "P", "prefix": "custom"}, apitest.InvalidRequest()), 400, "invalid_request")
	if pr.FieldErrors()["prefix"] != "unknown_field" {
		t.Fatalf("%s", pr.Body)
	}
	if n, _ := w.env.Store.Projects().CountDocuments(t.Context(), map[string]any{"key": "25"}); n != 0 {
		t.Fatal("rejected project was stored")
	}
	// Duplicate key.
	w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "23", "name": "Again"}), 409, "key_taken")
	// Keys with uppercase or '-' are invalid; so are bad names and visibilities.
	for _, key := range []string{"AB", "a-b", "", strings.Repeat("x", 17)} {
		r := w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": key, "name": "P"}, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["key"] != "invalid" {
			t.Fatalf("%q: %s", key, r.Body)
		}
	}
	w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "26", "name": "P", "visibility": "secret"}, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "26", "name": ""}, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "26"}, apitest.InvalidRequest()), 400, "invalid_request")
	// Several field errors are reported together.
	multi := w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "A", "name": "", "scheme": "q"}, apitest.InvalidRequest()), 400, "invalid_request")
	if len(multi.FieldErrors()) != 3 {
		t.Fatalf("%s", multi.Body)
	}
}

func TestMaximumLengthKeysFormValidPrefix(t *testing.T) {
	w := newWorld(t, nil)
	ok, long := strings.Repeat("a", 16), strings.Repeat("b", 16)
	w.createOrg(ok)
	p := w.createProject(ok, long, nil)
	if p["prefix"] != strings.ToUpper(ok+"-"+long) || len(p["prefix"].(string)) != 33 {
		t.Fatalf("%v", p["prefix"])
	}
}

func TestCreateProjectPrefixTaken(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	// A server admin renames the project to a value another org/project pair
	// would get by default.
	p := w.status(w.do("GET", "/projects/6083/23", w.admin, nil), 200)
	w.status(w.do("POST", "/projects/6083/23/prefix", w.admin, m{"prefix": "ab-cd", "confirmPrefix": "6083-23"}, apitest.IfMatch(etag(p))), 200)
	w.createOrg("ab")
	w.code(w.do("POST", "/orgs/ab/projects", w.admin, m{"key": "cd", "name": "X"}), 409, "prefix_taken")
	if n, _ := w.env.Store.Projects().CountDocuments(t.Context(), map[string]any{"prefixLower": "ab-cd", "key": "cd"}); n != 0 {
		t.Fatal("project was stored despite prefix_taken")
	}
	// The failed transaction left no stray items either.
	if n, _ := w.env.Store.Items().CountDocuments(t.Context(), map[string]any{}); n != 1 {
		t.Fatalf("items = %d", n)
	}
}

func TestUpdateProject(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", m{"name": "Original"})
	doc := w.projectDoc("6083", "23")
	get := func() *apitest.Resp { return w.status(w.do("GET", "/projects/6083/23", w.admin, nil), 200) }
	patch := func(tag string, body any, opts ...apitest.CallOption) *apitest.Resp {
		if tag != "" {
			opts = append(opts, apitest.IfMatch(tag))
		}
		return w.do("PATCH", "/projects/6083/23", w.admin, body, opts...)
	}
	w.code(patch("", m{"name": "x"}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(patch(`"9"`, m{"name": "x"}), 412, "version_conflict")
	w.code(patch(`W/"1"`, m{"name": "x"}), 412, "version_conflict")

	// scheme can never change.
	for _, body := range []m{{"scheme": "xxyy"}, {"scheme": "serial"}, {"prefix": "zz"}, {"key": "99"}} {
		w.code(patch(`"1"`, body, apitest.InvalidRequest()), 400, "invalid_request")
	}
	if get().JSON(t)["version"] != float64(1) {
		t.Fatal("rejected patch changed the project")
	}

	r := w.status(patch(`"1"`, m{"name": "Renamed", "visibility": "internal"}), 200)
	if etag(r) != `"2"` || r.JSON(t)["name"] != "Renamed" || r.JSON(t)["visibility"] != "internal" {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	// No-op.
	r = w.status(patch(`"2"`, m{"name": "Renamed", "visibility": "internal"}), 200)
	if etag(r) != `"2"` {
		t.Fatal("no-op bumped the version")
	}
	if n := len(w.auditLines(`"action":"visibility_change"`)); n != 1 {
		t.Fatalf("visibility_change audit lines = %d", n)
	}
	if l := w.auditLines(`"action":"visibility_change"`)[0]; !strings.Contains(l, `"from":"private"`) || !strings.Contains(l, `"to":"internal"`) || !strings.Contains(l, doc.ID) {
		t.Fatal(l)
	}
	// Name-only change is not audited as visibility_change.
	w.status(patch(`"2"`, m{"name": "Again"}), 200)
	if n := len(w.auditLines(`"action":"visibility_change"`)); n != 1 {
		t.Fatalf("name change audited as visibility change (%d)", n)
	}

	// Renaming the project never renames the top assembly.
	items := w.items(doc.ID)
	if len(items) != 1 || items[0].Name != "Original" {
		t.Fatalf("top assembly renamed: %+v", items)
	}
	if got := w.projectDoc("6083", "23"); got.Name != "Again" || got.Version != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestPublicProjectsFlagOff(t *testing.T) {
	w := newWorld(t, nil) // PUBLIC_PROJECTS_ENABLED defaults to false
	w.createOrg("6083")
	r := w.code(w.do("POST", "/orgs/6083/projects", w.admin, m{"key": "23", "name": "P", "visibility": "public"}), 400, "invalid_request")
	if r.FieldErrors()["visibility"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
	p := w.createProject("6083", "24", m{"visibility": "internal"})
	w.code(w.do("PATCH", "/projects/6083/24", w.admin, m{"visibility": "public"}, apitest.IfMatch(`"1"`)), 400, "invalid_request")
	_ = p
	// An existing public project (flag turned off later) acts as internal and
	// anonymous callers get 401.
	doc := w.projectDoc("6083", "24")
	if _, err := w.env.Store.Projects().UpdateOne(t.Context(), map[string]any{"_id": doc.ID}, map[string]any{"$set": map[string]any{"visibility": "public"}}); err != nil {
		t.Fatal(err)
	}
	w.code(w.do("GET", "/projects/6083/24", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/projects/6083/24", w.user("rando"), nil, apitest.InvalidRequest()), 200, "")
}

func TestPublicProjectsFlagOn(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "pub", m{"visibility": "public"})
	w.createProject("6083", "priv", nil)
	w.createProject("6083", "int", m{"visibility": "internal"})

	r := w.status(w.do("GET", "/projects/6083/pub", "", nil), 200)
	p := r.JSON(t)
	if str(p["myScopes"]) != "[numbering:view bom:view]" || etag(r) != `"1"` {
		t.Fatalf("%v", p)
	}
	if _, has := p["createdBy"]; has {
		t.Fatal("anonymous response has createdBy")
	}
	// Everything else is 401 for anonymous callers, existing or not.
	w.code(w.do("GET", "/projects/6083/priv", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/projects/6083/int", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/projects/6083/missing", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/projects/6083/Bad", "", nil, apitest.InvalidRequest()), 404, "not_found")
	w.code(w.do("GET", "/projects", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/orgs/6083", "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/me", "", nil), 401, "unauthenticated")
	// Anonymous callers cannot write.
	w.code(w.do("PATCH", "/projects/6083/pub", "", m{"name": "x"}, apitest.IfMatch(`"1"`)), 401, "unauthenticated")
	// A logged-in stranger reads the public project but cannot write it.
	u := w.user("rando")
	if s := w.status(w.do("GET", "/projects/6083/pub", u, nil), 200).JSON(t)["myScopes"]; str(s) != "[numbering:view bom:view core:view]" {
		t.Fatalf("%v", s)
	}
	w.code(w.do("PATCH", "/projects/6083/pub", u, m{"name": "x"}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	// Setting public is allowed with the flag on.
	w.status(w.do("PATCH", "/projects/6083/priv", w.admin, m{"visibility": "public"}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.do("GET", "/projects/6083/priv", "", nil), 200)
}

func TestProjectVisibilityAndRoles(t *testing.T) {
	w := newWorld(t, map[string]string{"ALLOWED_ROLES": "pn-user"})
	w.createOrg("6083")
	w.createProject("6083", "priv", nil)
	w.createProject("6083", "int", m{"visibility": "internal"})
	user := w.user("u", apitest.WithRealmRoles("pn-user"))

	// private: invisible (404) to a non-member.
	w.code(w.do("GET", "/projects/6083/priv", user, nil), 404, "not_found")
	w.code(w.do("PATCH", "/projects/6083/priv", user, m{"name": "x"}, apitest.IfMatch(`"1"`)), 404, "not_found")
	// internal: readable by every signed-in user, not writable.
	r := w.status(w.do("GET", "/projects/6083/int", user, nil), 200).JSON(t)
	if str(r["myScopes"]) != "[numbering:view bom:view core:view]" {
		t.Fatalf("%v", r)
	}
	w.code(w.do("PATCH", "/projects/6083/int", user, m{"name": "x"}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	// A valid token without ALLOWED_ROLES is stopped before anything else.
	w.code(w.do("GET", "/projects/6083/int", w.user("outsider"), nil), 403, "missing_role")
	w.code(w.do("GET", "/projects/6083/priv", w.user("outsider"), nil), 403, "missing_role")
	// Listing shows only what the caller may view.
	list := w.status(w.do("GET", "/projects", user, nil), 200).JSON(t)["items"].([]any)
	if len(list) != 1 || list[0].(m)["key"] != "int" {
		t.Fatalf("%v", list)
	}
	if all := w.status(w.do("GET", "/projects", w.admin, nil), 200).JSON(t)["items"].([]any); len(all) != 2 {
		t.Fatalf("%v", all)
	}
	// A server admin passes ALLOWED_ROLES without having it.
	w.status(w.do("GET", "/projects/6083/priv", w.admin, nil), 200)
}

func TestProjectListPaging(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("o")
	for _, k := range []string{"a", "b", "c"} {
		w.createProject("o", k, nil)
	}
	r := w.status(w.do("GET", "/projects?limit=2", w.admin, nil), 200).JSON(t)
	if len(r["items"].([]any)) != 2 || r["nextCursor"] == nil {
		t.Fatalf("%v", r)
	}
	r2 := w.status(w.do("GET", "/projects?limit=2&cursor="+r["nextCursor"].(string), w.admin, nil), 200).JSON(t)
	if len(r2["items"].([]any)) != 1 || r2["nextCursor"] != nil {
		t.Fatalf("%v", r2)
	}
}
