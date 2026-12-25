package api_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func (w *world) lookup(token, pn string) *apitest.Resp {
	w.t.Helper()
	return w.do("GET", "/part-numbers/"+pn, token, nil)
}

func TestPartNumberLookup(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")

	r := w.status(w.lookup(w.admin, "6083-23-P-0401"), 200)
	v := r.JSON(t)
	if v["id"] != tr.p401 || v["matchedAlias"] != false || v["partNumber"] != "6083-23-P-0401" ||
		v["folderPath"] != "6083-23-A-0200/6083-23-A-0400" || etag(r) != `"1"` {
		t.Fatalf("%v", v)
	}
	// The type letter is case-insensitive, and so is the prefix.
	if got := w.status(w.lookup(w.admin, "6083-23-p-0401"), 200).JSON(t); got["id"] != tr.p401 {
		t.Fatalf("%v", got)
	}
	if got := w.status(w.lookup(w.admin, "6083-23-A-0400"), 200).JSON(t); got["id"] != tr.a400 {
		t.Fatalf("%v", got)
	}
	// Obsolete items are found.
	w.status(w.obsolete(tr.p401), 200)
	if got := w.status(w.lookup(w.admin, "6083-23-P-0401"), 200).JSON(t); got["status"] != "obsolete" {
		t.Fatalf("%v", got)
	}

	// 404s: type mismatch, unknown item, unknown prefix, bad format.
	for _, pn := range []string{"6083-23-A-0401", "6083-23-P-0999", "9999-99-P-0401", "6083-23-X-0401", "6083-23", "6083", "-6083-23-P-0401", "6083-23-P-0401-"} {
		w.code(w.lookup(w.admin, pn), 404, "not_found")
	}
	// 400: characters a prefix cannot contain.
	for _, pn := range []string{"6083_23-P-0401", "6083.23-P-0401", "6083-23-P-04%2001"} {
		w.code(w.lookup(w.admin, pn), 400, "invalid_request")
	}
	// Not signed in: 401. Non-member: the same 404 as a part number that
	// does not exist.
	w.code(w.lookup("", "6083-23-P-0401"), 401, "unauthenticated")
	stranger := w.signIn("stranger")
	hidden := w.code(w.lookup(stranger, "6083-23-P-0401"), 404, "not_found")
	missing := w.code(w.lookup(stranger, "6083-23-P-0999"), 404, "not_found")
	unknownPrefix := w.code(w.lookup(stranger, "9999-99-P-0401"), 404, "not_found")
	if string(hidden.Body) != string(missing.Body) || string(hidden.Body) != string(unknownPrefix.Body) {
		t.Fatalf("404 bodies differ:\n%s\n%s\n%s", hidden.Body, missing.Body, unknownPrefix.Body)
	}
}

func TestPartNumberAfterPrefixChange(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")
	proj := w.projectDoc("6083", "23")
	itemsBefore := w.items(proj.ID)

	w.status(w.changePrefix(w.admin, "6083", "23", m{"prefix": "robot-23", "confirmPrefix": "6083-23"}), 200)
	for code, it := range w.listItems("6083", "23") {
		if it["partNumber"] != "robot-23-"+code {
			t.Errorf("%s: %v", code, it["partNumber"])
		}
		if f, _ := it["folderPath"].(string); f != "" && f[:9] != "robot-23-" {
			t.Errorf("%s: folderPath %q", code, f)
		}
	}
	if got := w.getItem(tr.p401).JSON(t); got["partNumber"] != "robot-23-P-0401" || got["folderPath"] != "robot-23-A-0200/robot-23-A-0400" {
		t.Fatalf("%v", got)
	}
	// The old number finds the same item, flagged as an alias; the new one is not.
	old := w.status(w.lookup(w.admin, "6083-23-P-0401"), 200).JSON(t)
	cur := w.status(w.lookup(w.admin, "robot-23-P-0401"), 200).JSON(t)
	if old["id"] != tr.p401 || old["matchedAlias"] != true || old["partNumber"] != "robot-23-P-0401" ||
		cur["id"] != tr.p401 || cur["matchedAlias"] != false {
		t.Fatalf("%v / %v", old, cur)
	}
	// No item document was rewritten.
	if after := w.items(proj.ID); !reflect.DeepEqual(sortedItems(itemsBefore), sortedItems(after)) {
		t.Fatal("item documents changed by a prefix change")
	}
	// New items keep numbering and use the new prefix.
	if p := w.mkItem("6083", "23", "part", tr.a400, "More"); p["partNumber"] != "robot-23-P-0402" {
		t.Fatalf("%v", p)
	}
}

func sortedItems(in []store.Item) map[string]store.Item {
	out := map[string]store.Item{}
	for _, it := range in {
		out[it.ID] = it
	}
	return out
}

func TestPartNumberLongestPrefixWins(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("ab")
	w.createOrg("cd")
	w.createProject("ab", "one", nil)
	w.createProject("cd", "two", nil)
	w.status(w.changePrefix(w.admin, "ab", "one", m{"prefix": "ab", "confirmPrefix": "AB-ONE"}), 200)
	w.status(w.changePrefix(w.admin, "cd", "two", m{"prefix": "ab-cd", "confirmPrefix": "CD-TWO"}), 200)
	t1 := w.buildTree("ab", "one")
	t2 := w.buildTree("cd", "two")

	if got := w.status(w.lookup(w.admin, "ab-cd-P-0401"), 200).JSON(t); got["id"] != t2.p401 || got["projectKey"] != "cd/two" {
		t.Fatalf("%v", got)
	}
	if got := w.status(w.lookup(w.admin, "ab-P-0401"), 200).JSON(t); got["id"] != t1.p401 || got["projectKey"] != "ab/one" {
		t.Fatalf("%v", got)
	}
	// Old prefixes resolve too, and still to the right project.
	if got := w.status(w.lookup(w.admin, "cd-two-P-0401"), 200).JSON(t); got["id"] != t2.p401 || got["matchedAlias"] != true {
		t.Fatalf("%v", got)
	}
}

func TestItemPermissions(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	top := w.topID("6083", "23")
	asm := str(w.mkItem("6083", "23", "assembly", top, "Asm")["id"])
	part := str(w.mkItem("6083", "23", "part", asm, "Part")["id"])

	viewer, editor, admin := w.signIn("v"), w.signIn("e"), w.signIn("a")
	stranger := w.signIn("s")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.bind("/projects/6083/23", "user", "e", "editor")
	w.bind("/projects/6083/23", "user", "a", "admin")
	body := m{"type": "part", "parentId": asm, "name": "x"}

	// Create: viewer 403, stranger 404, anonymous 401, editor ok.
	w.code(w.createItemR(viewer, "6083", "23", body), 403, "forbidden")
	w.code(w.createItemR(stranger, "6083", "23", body), 404, "not_found")
	w.code(w.createItemR("", "6083", "23", body), 401, "unauthenticated")
	w.status(w.createItemR(editor, "6083", "23", body), 201)

	// Reads: viewer ok, stranger 404.
	w.status(w.do("GET", itemsPath("6083", "23"), viewer, nil), 200)
	w.status(w.do("GET", "/items/"+part, viewer, nil), 200)
	w.code(w.do("GET", itemsPath("6083", "23"), stranger, nil), 404, "not_found")
	w.code(w.do("GET", "/items/"+part, stranger, nil), 404, "not_found")
	w.code(w.do("GET", "/items/nope", stranger, nil), 404, "not_found")
	w.code(w.do("GET", "/items/"+part, "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/items/nope", "", nil), 401, "unauthenticated")

	// Patch: viewer 403, editor ok; obsolete/restore: editor 403, admin ok.
	w.code(w.itemCall(viewer, "PATCH", part, "", m{"name": "n"}), 403, "forbidden")
	w.code(w.itemCall(stranger, "PATCH", part, "", m{"name": "n"}), 404, "not_found")
	w.code(w.itemCall("", "PATCH", part, "", m{"name": "n"}), 401, "unauthenticated")
	w.status(w.itemCall(editor, "PATCH", part, "", m{"name": "n"}), 200)
	w.code(w.itemCall(editor, "POST", part, "/obsolete", nil), 403, "forbidden")
	w.code(w.itemCall(viewer, "POST", part, "/obsolete", nil), 403, "forbidden")
	w.code(w.itemCall(stranger, "POST", part, "/obsolete", nil), 404, "not_found")
	w.code(w.itemCall("", "POST", part, "/obsolete", nil), 401, "unauthenticated")
	w.status(w.itemCall(admin, "POST", part, "/obsolete", nil), 200)
	w.code(w.itemCall(editor, "POST", part, "/restore", nil), 403, "forbidden")
	w.status(w.itemCall(admin, "POST", part, "/restore", nil), 200)

	// A role that does not satisfy ALLOWED_ROLES is rejected before anything else.
	w2 := newWorld(t, map[string]string{"ALLOWED_ROLES": "pn-user"})
	w2.createOrg("6083")
	w2.createProject("6083", "23", nil)
	nobody := w2.user("nobody")
	w2.code(w2.do("GET", itemsPath("6083", "23"), nobody, nil), 403, "missing_role")
}

func TestItemPublicAnonymousRead(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "23", m{"visibility": "public"})
	w.createProject("6083", "24", m{"visibility": "private"})
	tr := w.buildTree("6083", "23")
	priv := w.topID("6083", "24")

	list := w.status(w.do("GET", itemsPath("6083", "23"), "", nil), 200)
	var body struct{ Items []m }
	list.Decode(t, &body)
	if len(body.Items) != 8 {
		t.Fatalf("%d items", len(body.Items))
	}
	for _, it := range body.Items {
		if _, has := it["createdBy"]; has {
			t.Fatalf("anonymous response carries createdBy: %v", it)
		}
	}
	for _, r := range []*apitest.Resp{
		w.do("GET", "/items/"+tr.p401, "", nil),
		w.lookup("", "6083-23-P-0401"),
	} {
		v := w.status(r, 200).JSON(t)
		if _, has := v["createdBy"]; has || v["id"] != tr.p401 {
			t.Fatalf("%v", v)
		}
	}
	// A signed-in caller does get createdBy.
	if _, has := w.getItem(tr.p401).JSON(t)["createdBy"]; !has {
		t.Fatal("createdBy missing for a signed-in caller")
	}
	// Writes need a login; private projects stay hidden.
	w.code(w.createItemR("", "6083", "23", m{"type": "part", "parentId": tr.top, "name": "x"}), 401, "unauthenticated")
	w.code(w.itemCall("", "PATCH", tr.p401, "", m{"name": "x"}), 401, "unauthenticated")
	w.code(w.do("GET", itemsPath("6083", "24"), "", nil), 401, "unauthenticated")
	w.code(w.do("GET", "/items/"+priv, "", nil), 401, "unauthenticated")
	w.code(w.lookup("", "6083-24-A-0000"), 401, "unauthenticated")

	// With the switch off, a public project reads as internal: anonymous gets 401.
	off := newWorld(t, nil)
	off.createOrg("6083")
	off.createProject("6083", "23", nil)
	off.code(off.do("GET", itemsPath("6083", "23"), "", nil), 401, "unauthenticated")
}

func TestSerialSchemeEndToEnd(t *testing.T) {
	w := newWorldWith(t, nil, apitest.WithSerialScheme())
	w.createOrg("sr")
	w.createOrg("6083")
	pr := w.createProject("sr", "1", m{"scheme": "serial"})
	if pr["scheme"] != "serial" || pr["prefix"] != "SR-1" {
		t.Fatalf("%v", pr)
	}
	w.createProject("6083", "23", nil) // an xxyy project next to it
	xx := w.buildTree("6083", "23")

	items := w.listItems("sr", "1")
	if len(items) != 1 || items["000000"]["parentId"] != nil || items["000000"]["folderPath"] != "" ||
		items["000000"]["scheme"] != "serial" || str(items["000000"]["schemeData"]) != "map[serial:0]" {
		t.Fatalf("%v", items)
	}
	top := str(items["000000"]["id"])

	// Serial numbers are shared by assemblies and parts.
	a1 := w.mkItem("sr", "1", "assembly", top, "A1")
	p2 := w.mkItem("sr", "1", "part", str(a1["id"]), "P2")
	p3 := w.mkItem("sr", "1", "part", top, "P3")
	a4 := w.mkItem("sr", "1", "assembly", str(a1["id"]), "A4")
	if a1["code"] != "000001" || p2["code"] != "000002" || p3["code"] != "000003" || a4["code"] != "000004" ||
		a1["partNumber"] != "SR-1-000001" || p3["folderPath"] != "" ||
		p2["folderPath"] != "SR-1-000001" || a4["folderPath"] != "SR-1-000001/SR-1-000004" {
		t.Fatalf("%v %v %v %v", a1, p2, p3, a4)
	}

	// Parts can change parent in this scheme.
	moved := w.status(w.patchItem(str(p2["id"]), m{"parentId": str(a4["id"])}), 200).JSON(t)
	if moved["parentId"] != a4["id"] || moved["folderPath"] != "SR-1-000001/SR-1-000004" || moved["code"] != "000002" {
		t.Fatalf("%v", moved)
	}
	// The common rules still apply: not under a part, not into a cycle, not the top.
	w.code(w.patchItem(str(p3["id"]), m{"parentId": str(p2["id"])}), 400, "invalid_request")
	w.code(w.patchItem(str(a1["id"]), m{"parentId": str(a4["id"])}), 409, "invalid_parent")
	w.code(w.patchItem(top, m{"parentId": str(a1["id"])}), 409, "top_assembly_immutable")

	// Obsolete and restore.
	w.code(w.obsolete(str(a4["id"])), 409, "has_active_children")
	w.status(w.obsolete(str(p2["id"])), 200)
	w.status(w.obsolete(str(a4["id"])), 200)
	w.code(w.restore(str(p2["id"])), 409, "parent_obsolete")
	w.status(w.restore(str(a4["id"])), 200)
	w.status(w.restore(str(p2["id"])), 200)
	if n := w.mkItem("sr", "1", "part", top, "P5"); n["code"] != "000005" {
		t.Fatalf("%v", n)
	}

	// Lookup by full number, including after a prefix change; no type is
	// encoded, so there is no type mismatch.
	if got := w.status(w.lookup(w.admin, "SR-1-000002"), 200).JSON(t); got["id"] != p2["id"] || got["matchedAlias"] != false {
		t.Fatalf("%v", got)
	}
	w.status(w.changePrefix(w.admin, "sr", "1", m{"prefix": "serial-one", "confirmPrefix": "SR-1"}), 200)
	got := w.status(w.lookup(w.admin, "SR-1-000002"), 200).JSON(t)
	if got["id"] != p2["id"] || got["matchedAlias"] != true || got["partNumber"] != "serial-one-000002" ||
		got["folderPath"] != "serial-one-000001/serial-one-000004" {
		t.Fatalf("%v", got)
	}
	if got := w.status(w.lookup(w.admin, "serial-one-000004"), 200).JSON(t); got["id"] != a4["id"] {
		t.Fatalf("%v", got)
	}

	// Both schemes resolve on their own; formats do not leak across.
	if got := w.status(w.lookup(w.admin, "6083-23-P-0401"), 200).JSON(t); got["id"] != xx.p401 || got["scheme"] != "xxyy" {
		t.Fatalf("%v", got)
	}
	w.code(w.lookup(w.admin, "6083-23-000002"), 404, "not_found")
	w.code(w.lookup(w.admin, "serial-one-P-0401"), 404, "not_found")
	w.code(w.lookup(w.admin, "serial-one-000999"), 404, "not_found")
}

// The serial scheme is also what exercises a project whose scheme the server
// does not know: such a project cannot be created.
func TestSchemeNotRegisteredByDefault(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("sr")
	r := w.code(w.do("POST", "/orgs/sr/projects", w.admin, m{"key": "1", "name": "n", "scheme": "serial"}), 400, "invalid_request")
	if r.FieldErrors()["scheme"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
}

func TestLongKeyProjectEndToEnd(t *testing.T) {
	w := newWorld(t, nil)
	org, proj := "abcdefghij123456", "0123456789abcdef"
	w.createOrg(org)
	p := w.createProject(org, proj, nil)
	if len(str(p["prefix"])) != 33 {
		t.Fatalf("%v", p["prefix"])
	}
	tr := w.buildTree(org, proj)
	pn := strings.ToUpper(org+"-"+proj) + "-P-0401"
	if got := w.status(w.lookup(w.admin, pn), 200).JSON(t); got["id"] != tr.p401 || got["partNumber"] != pn {
		t.Fatalf("%v", got)
	}
}
