package api_test

import (
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestMe(t *testing.T) {
	w := newWorld(t, map[string]string{"ALLOWED_ROLES": "pn-user"})
	r := w.status(w.do("GET", "/me", w.admin, nil), 200).JSON(t)
	if r["sub"] != "root" || r["isAdmin"] != true || r["allowed"] != true || r["email"] != "root@example.com" {
		t.Fatalf("%v", r)
	}
	if str(r["roles"]) != "[admin]" {
		t.Fatalf("roles %v", r["roles"])
	}
	u := w.user("u1", apitest.WithRealmRoles("pn-user", "unrelated"))
	r = w.status(w.do("GET", "/me", u, nil), 200).JSON(t)
	if r["isAdmin"] != false || str(r["roles"]) != "[]" {
		t.Fatalf("%v", r)
	}
	w.code(w.do("GET", "/me", "", nil), 401, "unauthenticated")
	// A valid token without an ALLOWED_ROLES role is told so.
	r = w.status(w.do("GET", "/me", w.user("nobody"), nil), 200).JSON(t)
	if r["allowed"] != false || r["isAdmin"] != false || str(r["roles"]) != "[]" || r["sub"] != "nobody" {
		t.Fatalf("%v", r)
	}
	w.code(w.do("GET", "/orgs", w.user("nobody"), nil), 403, "missing_role")
}

func TestOrgLifecycleAndConditionalRequests(t *testing.T) {
	w := newWorld(t, nil)
	alice := w.signIn("alice")

	// Only server admins create orgs.
	w.code(w.do("POST", "/orgs", alice, m{"key": "6083", "name": "Team"}), 403, "forbidden")
	w.code(w.do("POST", "/orgs", "", m{"key": "6083", "name": "Team"}), 401, "unauthenticated")

	created := w.status(w.do("POST", "/orgs", w.admin, m{"key": "6083", "name": "Team"}), 201)
	if created.Header.Get("Location") != "/api/v1/orgs/6083" || etag(created) != `"1"` {
		t.Fatalf("headers %v", created.Header)
	}
	if o := created.JSON(t); o["version"] != float64(1) || str(o["myRoles"]) != "[admin]" {
		t.Fatalf("%v", o)
	}
	w.code(w.do("POST", "/orgs", w.admin, m{"key": "6083", "name": "Again"}), 409, "key_taken")

	// Key rules.
	for _, key := range []string{"Team", "a-b", "", "x_y", strings.Repeat("a", 17)} {
		r := w.code(w.do("POST", "/orgs", w.admin, m{"key": key, "name": "N"}, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["key"] != "invalid" {
			t.Fatalf("key %q: %s", key, r.Body)
		}
	}
	w.code(w.do("POST", "/orgs", w.admin, m{"key": "ok1", "name": " padded "}, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.do("POST", "/orgs", w.admin, m{"key": "ok1", "name": "N", "extra": 1}, apitest.InvalidRequest()), 400, "invalid_request")

	// Alice cannot see the org yet; a project makes it visible to her.
	w.code(w.do("GET", "/orgs/6083", alice, nil), 404, "not_found")
	w.code(w.do("GET", "/orgs/Bad-Key", alice, nil, apitest.InvalidRequest()), 404, "not_found")
	got := w.status(w.do("GET", "/orgs/6083", w.admin, nil), 200)
	if etag(got) != `"1"` {
		t.Fatal(etag(got))
	}

	// PATCH: If-Match handling.
	patch := func(tok, tag string, body any, opts ...apitest.CallOption) *apitest.Resp {
		if tag != "" {
			opts = append(opts, apitest.IfMatch(tag))
		}
		return w.do("PATCH", "/orgs/6083", tok, body, opts...)
	}
	w.code(patch(w.admin, "", m{"name": "New"}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(patch(w.admin, "*", m{"name": "New"}), 428, "if_match_required")
	w.code(patch(w.admin, `"7"`, m{"name": "New"}), 412, "version_conflict")
	w.code(patch(w.admin, `W/"1"`, m{"name": "New"}), 412, "version_conflict")
	w.code(patch(w.admin, `1`, m{"name": "New"}), 400, "invalid_request")
	w.code(patch(w.admin, `"1", "2"`, m{"name": "New"}), 400, "invalid_request")
	if r := patch(w.admin, `1`, m{"name": "New"}); r.FieldErrors()["If-Match"] == "" {
		t.Fatalf("If-Match field error missing: %s", r.Body)
	}
	w.code(patch(alice, `"1"`, m{"name": "New"}), 404, "not_found") // cannot see the org
	// Rename.
	r := w.status(patch(w.admin, `"1"`, m{"name": "New"}), 200)
	if etag(r) != `"2"` || r.JSON(t)["name"] != "New" || r.JSON(t)["version"] != float64(2) {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	// Same name again: no write, same ETag; empty body is a no-op too.
	r = w.status(patch(w.admin, `"2"`, m{"name": "New"}), 200)
	if etag(r) != `"2"` {
		t.Fatalf("no-op bumped version: %v", r.Header)
	}
	r = w.status(patch(w.admin, `"2"`, m{}), 200)
	if etag(r) != `"2"` {
		t.Fatal("empty patch bumped version")
	}
	// The no-op still checks If-Match.
	w.code(patch(w.admin, `"1"`, m{"name": "New"}), 412, "version_conflict")
	// Unknown field, bad name.
	w.code(patch(w.admin, `"2"`, m{"key": "x"}, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(patch(w.admin, `"2"`, m{"name": ""}, apitest.InvalidRequest()), 400, "invalid_request")
	// A non-admin who can see the org still gets 403.
	w.createProject("6083", "p1", m{"visibility": "internal"})
	w.status(w.do("GET", "/orgs/6083", alice, nil), 200)
	w.code(patch(alice, `"2"`, m{"name": "Mine"}), 403, "forbidden")
	if o := w.do("GET", "/orgs/6083", alice, nil).JSON(t); str(o["myRoles"]) != "[]" || str(o["myScopes"]) != "[]" {
		t.Fatalf("myRoles should be empty when visible only through a project: %v", o)
	}
}

func TestOrgListVisibilityAndPaging(t *testing.T) {
	w := newWorld(t, nil)
	for _, k := range []string{"o1", "o2", "o3", "o4"} {
		w.createOrg(k)
	}
	bob := w.signIn("bob", apitest.WithGroups("/o2/team"))
	if r := w.status(w.do("GET", "/orgs", bob, nil), 200).JSON(t); len(r["items"].([]any)) != 0 {
		t.Fatalf("bob sees orgs: %v", r)
	}
	w.bind("/orgs/o2", "group", "/o2", "viewer")
	w.createProject("o3", "pub", m{"visibility": "internal"})
	r := w.status(w.do("GET", "/orgs", bob, nil), 200).JSON(t)
	var keys []string
	roles := map[string]any{}
	for _, it := range r["items"].([]any) {
		o := it.(m)
		keys = append(keys, o["key"].(string))
		roles[o["key"].(string)] = str(o["myRoles"])
	}
	if str(keys) != "[o2 o3]" || roles["o2"] != "[viewer]" || roles["o3"] != "[]" {
		t.Fatalf("%v %v", keys, roles)
	}

	// Admin sees all four; cursor paging.
	var seen []string
	path := "/orgs?limit=3"
	pages := 0
	for path != "" {
		r := w.status(w.do("GET", path, w.admin, nil), 200).JSON(t)
		pages++
		for _, it := range r["items"].([]any) {
			seen = append(seen, it.(m)["key"].(string))
		}
		path = ""
		if c, ok := r["nextCursor"].(string); ok {
			path = "/orgs?limit=3&cursor=" + c
		}
	}
	if pages != 2 || str(seen) != "[o1 o2 o3 o4]" {
		t.Fatalf("pages=%d seen=%v", pages, seen)
	}
	w.code(w.do("GET", "/orgs?limit=0", w.admin, nil, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.do("GET", "/orgs?cursor=%25%25", w.admin, nil, apitest.InvalidRequest()), 400, "invalid_request")
}
