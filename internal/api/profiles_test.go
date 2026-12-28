package api_test

import (
	"net/url"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func nameClaims(name string, extra m) func(*testutil.Token) {
	return func(tk *testutil.Token) { tk.Name, tk.Extra = name, extra }
}

// wantProfile checks the profile under key of an actor, binding or user; a nil
// want means that there must be none.
func wantProfile(t *testing.T, where string, v any, key string, want m) {
	t.Helper()
	got, ok := v.(m)[key]
	if ok != (want != nil) || (ok && str(got) != str(want)) {
		t.Fatalf("%s: %s = %v, want %v", where, key, got, want)
	}
}

func TestActorProfiles(t *testing.T) {
	env := sharingOn()
	env["PUBLIC_PROJECTS_ENABLED"] = "true"
	w := newShareWorld(t, env)
	w.createProject("6083", "pub", m{"visibility": "public"})
	lin := w.signIn("lin", nameClaims("怡君 林", m{"given_name": "怡君", "family_name": "林"}))
	w.bind("/orgs/6083", "user", "lin", "admin")
	part := w.status(w.createItemR(lin, "6083", "pub", m{"type": "part", "parentId": w.topID("6083", "pub"), "name": "P"}), 201)
	partID, pn := str(part.JSON(t)["id"]), str(part.JSON(t)["partNumber"])
	w.status(w.do("POST", bomPath("6083", "23")+"/custom-parts", lin, m{"name": "Bolt"}), 201)
	_, tag := w.draft("6083", "23")
	w.status(w.release(lin, tag, m{}), 201)
	link := w.status(w.do("POST", shareLinkPath("6083", "23", "2"), lin, nil), 201)
	w.status(w.do("POST", "/orgs/6083/bindings", lin, m{"subjectType": "group", "subject": "/x", "roles": []string{"viewer"}}), 201)

	check := func(name string, profile m) {
		t.Helper()
		actor := func(where string, v any, key string) {
			t.Helper()
			a := v.(m)[key].(m)
			if a["id"] != "lin" || a["name"] != "怡君 林" {
				t.Fatalf("%s: %v", where, a)
			}
			wantProfile(t, where, a, "profile", profile)
		}
		get := func(path string) m {
			t.Helper()
			return w.status(w.do("GET", path, w.admin, nil), 200).JSON(t)
		}
		actor("item", w.getItem(partID).JSON(t), "createdBy")
		actor("item list", w.listItems("6083", "pub")[str(part.JSON(t)["code"])], "createdBy")
		actor("lookup", w.lookup(w.admin, pn).JSON(t), "createdBy")
		actor("custom part", get(bomPath("6083", "23") + "/custom-parts")["items"].([]any)[0], "createdBy")
		actor("release", get(releasesPath("6083", "23")+"/2"), "releasedBy")
		actor("release list", get(releasesPath("6083", "23"))["items"].([]any)[0], "releasedBy")
		actor("share link", get(shareLinkPath("6083", "23", "2")), "createdBy")
		for _, b := range get("/orgs/6083/bindings")["items"].([]any) {
			if b.(m)["subjectType"] == "group" {
				actor("binding", b, "createdBy")
				wantProfile(t, "group binding", b, "subjectProfile", nil)
			} else {
				wantProfile(t, "user binding", b, "subjectProfile", profile)
				if b.(m)["subjectDisplay"] != name {
					t.Fatalf("%v", b)
				}
			}
		}
		wantProfile(t, "users", get("/users?query=lin@")["items"].([]any)[0], "profile", profile)
	}
	check("怡君 林", m{"name": "怡君 林", "given_name": "怡君", "family_name": "林"})

	// A new name shows on old records, next to the name stored with them.
	w.signIn("lin", nameClaims("Jun Lin", m{"nickname": "小君"}))
	check("Jun Lin", m{"name": "Jun Lin", "nickname": "小君"})

	// Anonymous callers see neither actors nor profiles.
	for _, path := range []string{"/items/" + partID, "/part-numbers/" + pn, "/projects/6083/pub/items",
		sharedPath(str(link.JSON(t)["token"]))} {
		r := w.status(w.do("GET", path, "", nil), 200)
		for _, s := range []string{"profile", "createdBy", "releasedBy", "nickname", "小君"} {
			if strings.Contains(string(r.Body), s) {
				t.Fatalf("%s contains %q: %s", path, s, r.Body)
			}
		}
	}

	// Without a profile the stored name is all there is.
	w.signIn("lin", nameClaims("", nil))
	check("lin", nil)
	if _, err := w.env.Store.Users().DeleteOne(t.Context(), bson.M{"_id": "lin"}); err != nil {
		t.Fatal(err)
	}
	wantProfile(t, "unknown user", w.getItem(partID).JSON(t)["createdBy"], "profile", nil)
}

func TestListsReadUsersOnce(t *testing.T) {
	w := newShareWorld(t, nil)
	e := w.signIn("e")
	w.signIn("f")
	w.bind("/orgs/6083", "user", "e", "admin")
	w.bind("/orgs/6083", "user", "f", "viewer")
	for range 3 {
		w.status(w.createItemR(e, "6083", "23", m{"type": "part", "parentId": w.topID("6083", "23"), "name": "P"}), 201)
		w.status(w.do("POST", bomPath("6083", "23")+"/custom-parts", e, m{"name": "Bolt"}), 201)
	}
	_, tag := w.draft("6083", "23")
	w.status(w.release(e, tag, m{}), 201)

	db := w.env.Store.DB()
	if err := db.RunCommand(t.Context(), bson.D{{Key: "profile", Value: 2}}).Err(); err != nil {
		t.Fatal(err)
	}
	reads := func() int64 {
		n, err := db.Collection("system.profile").CountDocuments(t.Context(), bson.M{"op": "query", "ns": db.Name() + ".users"})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, path := range []string{"/projects/6083/23/items", bomPath("6083", "23") + "/custom-parts",
		releasesPath("6083", "23"), "/orgs/6083/bindings"} {
		before := reads()
		w.status(w.do("GET", path, w.admin, nil), 200)
		if n := reads() - before; n != 1 {
			t.Errorf("%s read users %d times", path, n)
		}
	}
}

func TestSearchUsersByAnyName(t *testing.T) {
	w := newWorld(t, nil)
	w.signIn("lin", nameClaims("怡君 林", m{"given_name": "怡君", "family_name": "林", "nickname": "Junie"}))
	w.signIn("other")
	for _, q := range []string{"林怡君", "怡君", "林", "怡君 林", "jun", "JUNIE", "LIN@"} {
		items := w.status(w.do("GET", "/users?query="+url.QueryEscape(q), w.admin, nil), 200).JSON(t)["items"].([]any)
		if len(items) != 1 || items[0].(m)["id"] != "lin" {
			t.Errorf("%q: %v", q, items)
		}
		if len(items) == 1 && items[0].(m)["searchNames"] != nil {
			t.Error("searchNames returned")
		}
	}
}

// A failing read of users must not turn a committed write into an error.
func TestBindingWritesSurviveProfileReadFailure(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	// A profile of the wrong type makes every read of this user fail.
	if _, err := w.env.Store.Users().UpdateOne(t.Context(), bson.M{"_id": "root"}, bson.M{"$set": bson.M{"profile": 5}}); err != nil {
		t.Fatal(err)
	}
	r := w.bind("/orgs/6083", "group", "/6083", "viewer")
	id := str(r.JSON(t)["id"])
	r = w.status(w.do("PATCH", "/orgs/6083/bindings/"+id, w.admin, m{"roles": []string{"editor"}}, apitest.IfMatch(etag(r))), 200)
	b := r.JSON(t)
	if by := b["createdBy"].(m); str(b["roles"]) != "[editor]" || by["id"] != "root" || by["name"] == "" {
		t.Fatalf("%s", r.Body)
	}
	wantProfile(t, "binding", b["createdBy"], "profile", nil)
	for _, action := range []string{"binding_create", "binding_update"} {
		if n := len(w.auditLines(`"`+action+`"`, id)); n != 1 {
			t.Errorf("%d %s audit lines", n, action)
		}
	}
	if !strings.Contains(w.env.Logs.String(), "reading user profiles failed") {
		t.Error("the read did not fail, or the failure was not logged")
	}
}
