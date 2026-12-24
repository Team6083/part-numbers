package api_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

// asmN creates assemblies under the top assembly until A-0N00 exists and
// returns the ids by assembly number.
func (w *world) assemblies(org, proj string, n int) map[int]string {
	w.t.Helper()
	top := w.topID(org, proj)
	out := map[int]string{}
	for i := 1; i <= n; i++ {
		out[i] = str(w.mkItem(org, proj, "assembly", top, "Asm"+str(i))["id"])
	}
	return out
}

func (w *world) mkWith(org, proj, typ, parent, name string, extra m) *apitest.Resp {
	w.t.Helper()
	body := m{"type": typ, "parentId": parent, "name": name}
	for k, v := range extra {
		body[k] = v
	}
	return w.createItemR(w.admin, org, proj, body)
}

func TestMultibodyNumbering(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	asm := w.assemblies("6083", "23", 4)
	top := w.topID("6083", "23")

	// P, M and P share one sequence under 0400.
	p1 := w.mkItem("6083", "23", "part", asm[4], "Plate")
	mb := w.mkItem("6083", "23", "multibody", asm[4], "Frame sheet")
	p2 := w.mkItem("6083", "23", "part", asm[4], "Bracket")
	if p1["code"] != "P-0401" || mb["code"] != "M-0402" || p2["code"] != "P-0403" {
		t.Fatalf("%v %v %v", p1["code"], mb["code"], p2["code"])
	}
	if mb["type"] != "multibody" || mb["partNumber"] != "6083-23-M-0402" || mb["folderPath"] != "6083-23-A-0400" ||
		str(mb["schemeData"]) != "map[assemblyNo:4 partNo:2]" || mb["sourceId"] != nil || mb["material"] != nil || mb["revision"] != nil {
		t.Fatalf("%v", mb)
	}

	// Directly under the top assembly it works like a part.
	m0 := w.mkItem("6083", "23", "multibody", top, "Raw")
	if m0["code"] != "M-0001" || m0["folderPath"] != "" {
		t.Fatalf("%v", m0)
	}
	if got := w.metricCount("multibody"); got != 2 {
		t.Fatalf("items_created{multibody} = %v", got)
	}

	// Lookup by full number, in either case; the letter must match the type.
	for _, pn := range []string{"6083-23-M-0402", "6083-23-m-0402"} {
		if got := w.status(w.lookup(w.admin, pn), 200).JSON(t); got["id"] != mb["id"] || got["type"] != "multibody" {
			t.Fatalf("%s: %v", pn, got)
		}
	}
	w.code(w.lookup(w.admin, "6083-23-P-0402"), 404, "not_found")
	w.code(w.lookup(w.admin, "6083-23-M-0401"), 404, "not_found")
	w.code(w.lookup(w.admin, "6083-23-M-0499"), 404, "not_found")

	// Like a part, a multibody part cannot change parent in xxyy.
	r := w.code(w.patchItem(str(mb["id"]), m{"parentId": asm[3]}), 400, "invalid_request")
	if r.FieldErrors()["parentId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}

	// An assembly with an active multibody child cannot be obsoleted; once the
	// child is obsolete it can. Obsolete and restore work on the multibody part.
	w.code(w.obsolete(asm[4]), 409, "has_active_children")
	w.status(w.obsolete(str(p1["id"])), 200)
	w.status(w.obsolete(str(p2["id"])), 200)
	w.code(w.obsolete(asm[4]), 409, "has_active_children")
	w.status(w.obsolete(str(mb["id"])), 200)
	w.status(w.obsolete(asm[4]), 200)
	w.code(w.restore(str(mb["id"])), 409, "parent_obsolete")
	w.status(w.restore(asm[4]), 200)
	w.status(w.restore(str(mb["id"])), 200)

	// A multibody part cannot be a parent.
	r = w.code(w.mkWith("6083", "23", "part", str(mb["id"]), "x", nil), 400, "invalid_request")
	if r.FieldErrors()["parentId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
	// Unknown types are still rejected.
	w.code(w.createItemR(w.admin, "6083", "23", m{"type": "bolt", "parentId": top, "name": "x"}, apitest.InvalidRequest()), 400, "invalid_request")
}

// The serial scheme encodes no type: multibody parts allocate from its single
// counter and can change parent.
func TestMultibodyWithSerialScheme(t *testing.T) {
	w := newWorldWith(t, nil, apitest.WithSerialScheme())
	w.createOrg("sr")
	w.createProject("sr", "1", m{"scheme": "serial"})
	top := w.topID("sr", "1")
	a1 := w.mkItem("sr", "1", "assembly", top, "A1")
	a2 := w.mkItem("sr", "1", "assembly", top, "A2")
	mb := w.mkItem("sr", "1", "multibody", str(a1["id"]), "MB")
	if mb["code"] != "000003" || mb["folderPath"] != "sr-1-000001" {
		t.Fatalf("%v", mb)
	}
	moved := w.status(w.patchItem(str(mb["id"]), m{"parentId": str(a2["id"])}), 200).JSON(t)
	if moved["folderPath"] != "sr-1-000002" {
		t.Fatalf("%v", moved)
	}
	if got := w.status(w.lookup(w.admin, "sr-1-000003"), 200).JSON(t); got["id"] != mb["id"] {
		t.Fatalf("%v", got)
	}
}

func TestItemSourceRules(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	asm := w.assemblies("6083", "23", 4)
	mb := str(w.mkItem("6083", "23", "multibody", asm[1], "Sheet")["id"])
	otherMB := str(w.mkItem("6083", "23", "multibody", asm[2], "Other sheet")["id"])
	partP := str(w.mkItem("6083", "23", "part", asm[1], "Cut piece")["id"])
	siblingP := str(w.mkItem("6083", "23", "part", asm[1], "Sibling")["id"])

	fieldCode := func(r *apitest.Resp, field string) string {
		t.Helper()
		return w.code(r, 400, "invalid_request").FieldErrors()[field]
	}

	// On create: a multibody of the same assembly is fine.
	ok := w.status(w.mkWith("6083", "23", "part", asm[1], "From sheet", m{"sourceId": mb}), 201).JSON(t)
	if ok["sourceId"] != mb {
		t.Fatalf("%v", ok)
	}
	// ... others are not.
	if c := fieldCode(w.mkWith("6083", "23", "part", asm[1], "x", m{"sourceId": otherMB}), "sourceId"); c != "invalid" {
		t.Fatalf("other assembly: %q", c)
	}
	if c := fieldCode(w.mkWith("6083", "23", "part", asm[1], "x", m{"sourceId": partP}), "sourceId"); c != "invalid" {
		t.Fatalf("a part: %q", c)
	}
	if c := fieldCode(w.mkWith("6083", "23", "part", asm[1], "x", m{"sourceId": "nope"}), "sourceId"); c != "not_found" {
		t.Fatalf("unknown: %q", c)
	}
	// Only parts have a source.
	if c := fieldCode(w.mkWith("6083", "23", "assembly", asm[1], "x", m{"sourceId": mb}), "sourceId"); c != "invalid" {
		t.Fatalf("on an assembly: %q", c)
	}
	if c := fieldCode(w.mkWith("6083", "23", "multibody", asm[1], "x", m{"sourceId": mb}), "sourceId"); c != "invalid" {
		t.Fatalf("on a multibody: %q", c)
	}
	// Nothing was allocated by the rejected requests.
	if n := w.mkItem("6083", "23", "part", asm[1], "next")["code"]; n != "P-0105" {
		t.Fatalf("next code %v", n)
	}

	// On update.
	set := w.status(w.patchItem(siblingP, m{"sourceId": mb}), 200).JSON(t)
	if set["sourceId"] != mb {
		t.Fatalf("%v", set)
	}
	if c := fieldCode(w.patchItem(siblingP, m{"sourceId": otherMB}), "sourceId"); c != "invalid" {
		t.Fatalf("%q", c)
	}
	if c := fieldCode(w.patchItem(siblingP, m{"sourceId": partP}), "sourceId"); c != "invalid" {
		t.Fatalf("%q", c)
	}
	if c := fieldCode(w.patchItem(mb, m{"sourceId": mb}), "sourceId"); c != "invalid" {
		t.Fatalf("on a multibody: %q", c)
	}
	if c := fieldCode(w.patchItem(asm[1], m{"sourceId": mb}), "sourceId"); c != "invalid" {
		t.Fatalf("on an assembly: %q", c)
	}
	if got := w.getItem(siblingP).JSON(t); got["sourceId"] != mb {
		t.Fatalf("a rejected update changed the item: %v", got)
	}

	// The source may be obsolete; the reference stays.
	w.status(w.obsolete(mb), 200)
	if got := w.status(w.patchItem(partP, m{"sourceId": mb}), 200).JSON(t); got["sourceId"] != mb {
		t.Fatalf("%v", got)
	}
	if got := w.getItem(siblingP).JSON(t); got["sourceId"] != mb {
		t.Fatalf("%v", got)
	}

	// null clears; clearing something not set is accepted and changes nothing.
	r := w.status(w.patchItem(siblingP, m{"sourceId": nil}), 200)
	if r.JSON(t)["sourceId"] != nil {
		t.Fatalf("%s", r.Body)
	}
	again := w.status(w.itemCall(w.admin, "PATCH", siblingP, "", m{"sourceId": nil}), 200)
	if etag(again) != etag(r) {
		t.Fatalf("version changed: %s -> %s", etag(r), etag(again))
	}
	w.status(w.patchItem(asm[1], m{"sourceId": nil}), 200)
}

func TestItemMaterialRules(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	asm := w.assemblies("6083", "23", 1)
	pla := w.mkMaterial("PLA+", nil)
	alu := w.mkMaterial("Aluminium 6061", m{"sortOrder": 1})
	old := w.mkMaterial("Old plate", m{"sortOrder": 2})
	w.status(w.setMaterialStatus(str(old["id"]), "retired"), 200)

	bad := func(r *apitest.Resp) string {
		t.Helper()
		return w.code(r, 400, "invalid_request").FieldErrors()["materialId"]
	}

	// Parts and multibody parts can have a material; the item carries {id, name}.
	p := w.status(w.mkWith("6083", "23", "part", asm[1], "Gear", m{"materialId": pla["id"]}), 201).JSON(t)
	if got := str(p["material"]); got != "map[id:"+str(pla["id"])+" name:PLA+]" {
		t.Fatalf("%v", p["material"])
	}
	mb := w.status(w.mkWith("6083", "23", "multibody", asm[1], "Sheet", m{"materialId": alu["id"]}), 201).JSON(t)
	if mb["material"].(map[string]any)["name"] != "Aluminium 6061" {
		t.Fatalf("%v", mb)
	}

	// Not on assemblies; not a retired or unknown material.
	if c := bad(w.mkWith("6083", "23", "assembly", asm[1], "x", m{"materialId": pla["id"]})); c != "invalid" {
		t.Fatalf("assembly: %q", c)
	}
	if c := bad(w.mkWith("6083", "23", "part", asm[1], "x", m{"materialId": old["id"]})); c != "invalid" {
		t.Fatalf("retired: %q", c)
	}
	if c := bad(w.mkWith("6083", "23", "multibody", asm[1], "x", m{"materialId": old["id"]})); c != "invalid" {
		t.Fatalf("retired: %q", c)
	}
	if c := bad(w.mkWith("6083", "23", "part", asm[1], "x", m{"materialId": "nope"})); c != "not_found" {
		t.Fatalf("unknown: %q", c)
	}
	if c := bad(w.patchItem(asm[1], m{"materialId": pla["id"]})); c != "invalid" {
		t.Fatalf("assembly update: %q", c)
	}
	if c := bad(w.patchItem(str(p["id"]), m{"materialId": old["id"]})); c != "invalid" {
		t.Fatalf("retired update: %q", c)
	}

	// Change and clear.
	if got := w.status(w.patchItem(str(p["id"]), m{"materialId": alu["id"]}), 200).JSON(t); got["material"].(map[string]any)["id"] != alu["id"] {
		t.Fatalf("%v", got)
	}
	if got := w.status(w.patchItem(str(p["id"]), m{"materialId": nil}), 200).JSON(t); got["material"] != nil {
		t.Fatalf("%v", got)
	}
	w.status(w.patchItem(str(p["id"]), m{"materialId": pla["id"]}), 200)

	// Retiring a material leaves the items that have it alone, in the single
	// read and in the list, name included.
	w.status(w.setMaterialStatus(str(pla["id"]), "retired"), 200)
	before := etag(w.getItem(str(p["id"])))
	got := w.getItem(str(p["id"])).JSON(t)
	if got["material"].(map[string]any)["name"] != "PLA+" || got["version"] != float64(4) {
		t.Fatalf("%v", got)
	}
	if li := w.listItems("6083", "23")["P-0101"]; li["material"].(map[string]any)["id"] != pla["id"] {
		t.Fatalf("%v", li)
	}
	// Sending the material the item already has is accepted as unchanged ...
	same := w.status(w.patchItem(str(p["id"]), m{"materialId": pla["id"], "name": "Gear"}), 200)
	if etag(same) != before || same.JSON(t)["material"].(map[string]any)["id"] != pla["id"] {
		t.Fatalf("%s: %s", before, same.Body)
	}
	// ... but another item cannot pick it any more, and a renamed material
	// shows its new name.
	if c := bad(w.mkWith("6083", "23", "part", asm[1], "x", m{"materialId": pla["id"]})); c != "invalid" {
		t.Fatalf("%q", c)
	}
	w.status(w.matCall(w.admin, str(pla["id"]), m{"name": "PLA plus"}), 200)
	if got := w.getItem(str(p["id"])).JSON(t); got["material"].(map[string]any)["name"] != "PLA plus" {
		t.Fatalf("%v", got)
	}
	// Reactivating makes it selectable again.
	w.status(w.setMaterialStatus(str(pla["id"]), "active"), 200)
	w.status(w.mkWith("6083", "23", "part", asm[1], "y", m{"materialId": pla["id"]}), 201)
}

func TestItemRevisionRules(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	asm := w.assemblies("6083", "23", 1)
	invalid := apitest.InvalidRequest()

	rev := func(r *apitest.Resp, code string) {
		t.Helper()
		if got := w.code(r, 400, "invalid_request").FieldErrors()["revision"]; got != code {
			t.Fatalf("revision error %q, want %q: %s", got, code, r.Body)
		}
	}

	// On create.
	p := w.status(w.mkWith("6083", "23", "part", asm[1], "Gear", m{"revision": 3}), 201).JSON(t)
	if p["revision"] != float64(3) {
		t.Fatalf("%v", p)
	}
	rev(w.mkWith("6083", "23", "assembly", asm[1], "x", m{"revision": 1}), "invalid")
	rev(w.mkWith("6083", "23", "multibody", asm[1], "x", m{"revision": 1}), "invalid")
	rev(w.createItemR(w.admin, "6083", "23", m{"type": "part", "parentId": asm[1], "name": "x", "revision": 0}, invalid), "out_of_range")
	rev(w.createItemR(w.admin, "6083", "23", m{"type": "part", "parentId": asm[1], "name": "x", "revision": 100}, invalid), "out_of_range")

	// On update: up, down, the limits, and clearing.
	id := str(p["id"])
	for _, n := range []int{7, 2, 1, 99} {
		if got := w.status(w.patchItem(id, m{"revision": n}), 200).JSON(t); got["revision"] != float64(n) {
			t.Fatalf("%d: %v", n, got)
		}
	}
	rev(w.patchItem(id, m{"revision": 100}, invalid), "out_of_range")
	rev(w.patchItem(id, m{"revision": 0}, invalid), "out_of_range")
	rev(w.patchItem(id, m{"revision": -1}, invalid), "out_of_range")
	if r := w.patchItem(id, m{"revision": 1.5}, invalid); r.Status != 400 || r.FieldErrors()["revision"] != "invalid" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r := w.patchItem(id, m{"revision": "2"}, invalid); r.Status != 400 || r.FieldErrors()["revision"] != "invalid" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if got := w.getItem(id).JSON(t); got["revision"] != float64(99) {
		t.Fatalf("a rejected update changed the item: %v", got)
	}
	if got := w.status(w.patchItem(id, m{"revision": nil}), 200).JSON(t); got["revision"] != nil {
		t.Fatalf("%v", got)
	}
	mb := str(w.mkItem("6083", "23", "multibody", asm[1], "Sheet")["id"])
	rev(w.patchItem(mb, m{"revision": 1}), "invalid")
	rev(w.patchItem(asm[1], m{"revision": 1}), "invalid")
	w.status(w.patchItem(mb, m{"revision": nil}), 200)
}

// The new fields are edits like name and description: they need
// numbering:edit, bump only the item version, and combine with a parentId.
func TestItemRefsPermissionsAndVersions(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	asm := w.assemblies("6083", "23", 2)
	mat := w.mkMaterial("PLA+", nil)
	mb := str(w.mkItem("6083", "23", "multibody", asm[1], "Sheet")["id"])
	p := str(w.mkItem("6083", "23", "part", asm[1], "Gear")["id"])

	viewer, editor := w.signIn("v"), w.signIn("e")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.bind("/projects/6083/23", "user", "e", "editor")
	body := m{"sourceId": mb, "materialId": mat["id"], "revision": 2}
	w.code(w.itemCall(viewer, "PATCH", p, "", body), 403, "forbidden")
	w.code(w.itemCall("", "PATCH", p, "", body), 401, "unauthenticated")
	w.code(w.createItemR(viewer, "6083", "23", m{"type": "part", "parentId": asm[1], "name": "x", "revision": 1}), 403, "forbidden")

	tv := w.projectDoc("6083", "23").TreeVersion
	r := w.status(w.itemCall(editor, "PATCH", p, "", body), 200)
	got := r.JSON(t)
	if got["sourceId"] != mb || got["revision"] != float64(2) || got["material"].(map[string]any)["id"] != mat["id"] || etag(r) != `"2"` {
		t.Fatalf("%v", got)
	}
	// A new source counts as one write of the tree (it must conflict with a
	// concurrent move); materialId and revision do not.
	if got := w.projectDoc("6083", "23").TreeVersion; got != tv+1 {
		t.Fatalf("treeVersion %d after setting a source, want %d", got, tv+1)
	}
	w.status(w.patchItem(p, m{"sourceId": mb, "revision": 3}), 200)
	if w.projectDoc("6083", "23").TreeVersion != tv+1 {
		t.Fatal("editing materialId or revision is not a tree change")
	}
	r = w.status(w.patchItem(p, m{"revision": 2}), 200)
	// A stale ETag still fails.
	w.code(w.do("PATCH", "/items/"+p, editor, m{"revision": 5}, apitest.IfMatch(`"1"`)), 412, "version_conflict")
	w.code(w.do("PATCH", "/items/"+p, editor, m{"revision": 5}, apitest.InvalidRequest()), 428, "if_match_required")

	// With a parentId in the request (the transaction path) the checks apply too.
	asmItem := w.patchItem(asm[2], m{"parentId": w.topID("6083", "23"), "name": "Asm2 renamed"})
	w.status(asmItem, 200)
	r2 := w.status(w.patchItem(p, m{"parentId": asm[1], "revision": 9, "sourceId": nil}), 200)
	if g := r2.JSON(t); g["revision"] != float64(9) || g["sourceId"] != nil {
		t.Fatalf("%v", g)
	}
	w.code(w.patchItem(p, m{"parentId": asm[1], "revision": 100}, apitest.InvalidRequest()), 400, "invalid_request")
	if c := w.code(w.patchItem(p, m{"parentId": asm[1], "sourceId": asm[2]}), 400, "invalid_request").FieldErrors()["sourceId"]; c != "invalid" {
		t.Fatalf("%q", c)
	}
	// The list carries the new fields for every item, with the material
	// resolved.
	li := w.listItems("6083", "23")
	if li["P-0102"]["revision"] != float64(9) || li["P-0102"]["material"].(map[string]any)["name"] != "PLA+" ||
		li["M-0101"]["material"] != nil || li["A-0100"]["material"] != nil {
		t.Fatalf("%v", li)
	}
	if !strings.HasPrefix(str(li["P-0102"]["partNumber"]), "6083-23-") {
		t.Fatal("unexpected part number")
	}
}

func TestReparentKeepsSourcePairs(t *testing.T) {
	w := newWorldWith(t, nil, apitest.WithSerialScheme())
	w.createOrg("sr")
	w.createProject("sr", "1", m{"scheme": "serial"})
	top := w.topID("sr", "1")
	mk := func(typ, parent, name string, extra m) string {
		t.Helper()
		return str(w.status(w.mkWith("sr", "1", typ, parent, name, extra), 201).JSON(t)["id"])
	}
	a1, a2 := mk("assembly", top, "A1", nil), mk("assembly", top, "A2", nil)
	mb := mk("multibody", a1, "MB", nil)
	mb2 := mk("multibody", a2, "MB2", nil)
	p1 := mk("part", a1, "P1", m{"sourceId": mb})
	p2 := mk("part", a1, "P2", m{"sourceId": mb})
	free := mk("part", a1, "Free", nil)

	refused := func(id string, body m, items ...string) {
		t.Helper()
		before := w.getItem(id)
		tv := w.projectDoc("sr", "1").TreeVersion
		r := w.code(w.patchItem(id, body), 409, "invalid_parent")
		got := r.JSON(t)["error"].(map[string]any)["details"].(map[string]any)["items"]
		if str(got) != str(items) {
			t.Fatalf("details.items = %v, want %v", got, items)
		}
		if etag(w.getItem(id)) != etag(before) || w.projectDoc("sr", "1").TreeVersion != tv {
			t.Fatal("a refused move wrote something")
		}
	}
	// A part cannot leave its source, nor the source its parts.
	refused(p1, m{"parentId": a2}, mb)
	refused(p1, m{"parentId": a2, "name": "x"}, mb)
	refused(mb, m{"parentId": a2}, p1, p2)
	// An obsolete part still refers to its source.
	w.status(w.obsolete(p2), 200)
	refused(mb, m{"parentId": a2}, p1, p2)

	// Parts and multibody parts without a reference move freely.
	w.status(w.patchItem(free, m{"parentId": a2}), 200)
	w.status(w.patchItem(mb2, m{"parentId": a1}), 200)
	w.status(w.patchItem(mb2, m{"parentId": a2}), 200)
	// Naming the current parent is not a move.
	w.status(w.patchItem(mb, m{"parentId": a1}), 200)

	// A request that sets sourceId too is judged by the new value.
	if c := w.code(w.patchItem(p1, m{"parentId": a2, "sourceId": mb}), 400, "invalid_request").FieldErrors()["sourceId"]; c != "invalid" {
		t.Fatalf("%q", c)
	}
	moved := w.status(w.patchItem(p1, m{"parentId": a2, "sourceId": mb2}), 200).JSON(t)
	if moved["sourceId"] != mb2 || moved["folderPath"] != "sr-1-000002" {
		t.Fatalf("%v", moved)
	}
	// The source can follow once no part refers to it any more.
	refused(mb, m{"parentId": a2}, p2)
	w.status(w.patchItem(p2, m{"sourceId": nil}), 200)
	w.status(w.patchItem(mb, m{"parentId": a2}), 200)
	// And a part can leave when the request clears the reference.
	if got := w.status(w.patchItem(p1, m{"parentId": a1, "sourceId": nil}), 200).JSON(t); got["sourceId"] != nil {
		t.Fatalf("%v", got)
	}
}

// Setting a source while the source is being moved never separates the two.
func TestReparentRacesSourceChange(t *testing.T) {
	w := newWorldWith(t, nil, apitest.WithSerialScheme())
	w.createOrg("sr")
	w.createProject("sr", "1", m{"scheme": "serial"})
	top := w.topID("sr", "1")
	a1 := str(w.mkItem("sr", "1", "assembly", top, "A1")["id"])
	a2 := str(w.mkItem("sr", "1", "assembly", top, "A2")["id"])
	for i := range 10 {
		mb := str(w.mkItem("sr", "1", "multibody", a1, "MB"+str(i))["id"])
		p := str(w.mkItem("sr", "1", "part", a1, "P"+str(i))["id"])
		mbTag, pTag := etag(w.getItem(mb)), etag(w.getItem(p))
		var wg sync.WaitGroup
		wg.Add(2)
		var move, link *apitest.Resp
		go func() {
			defer wg.Done()
			move = w.do("PATCH", "/items/"+mb, w.admin, m{"parentId": a2}, apitest.IfMatch(mbTag))
		}()
		go func() {
			defer wg.Done()
			link = w.do("PATCH", "/items/"+p, w.admin, m{"sourceId": mb}, apitest.IfMatch(pTag))
		}()
		wg.Wait()
		if (move.Status == 200) == (link.Status == 200) {
			t.Fatalf("move %d %s, link %d %s: want exactly one to succeed", move.Status, move.Body, link.Status, link.Body)
		}
	}
}
