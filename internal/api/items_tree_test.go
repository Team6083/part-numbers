package api_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestItemFolderPathsExampleTree(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	w.buildTree("6083", "23")
	want := map[string]string{
		"A-0000": "",
		"P-0001": "",
		"A-0200": "6083-23-A-0200",
		"P-0201": "6083-23-A-0200",
		"A-0400": "6083-23-A-0200/6083-23-A-0400",
		"P-0401": "6083-23-A-0200/6083-23-A-0400",
	}
	items := w.listItems("6083", "23")
	for code, folder := range want {
		it := items[code]
		if it["folderPath"] != folder {
			t.Errorf("list %s: folderPath %q, want %q", code, it["folderPath"], folder)
		}
		single := w.getItem(str(it["id"])).JSON(t)
		if single["folderPath"] != folder || single["partNumber"] != "6083-23-"+code {
			t.Errorf("get %s: %v", code, single)
		}
	}
}

func TestItemReparent(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")

	// Move 0400 from 0200 to 0300: 0400 and 0401 follow.
	r := w.status(w.patchItem(tr.a400, m{"parentId": tr.a300}), 200)
	moved := r.JSON(t)
	if moved["folderPath"] != "6083-23-A-0300/6083-23-A-0400" || moved["parentId"] != tr.a300 ||
		moved["version"] != float64(2) || etag(r) != `"2"` {
		t.Fatalf("%v", moved)
	}
	items := w.listItems("6083", "23")
	if items["P-0401"]["folderPath"] != "6083-23-A-0300/6083-23-A-0400" ||
		items["A-0400"]["folderPath"] != "6083-23-A-0300/6083-23-A-0400" ||
		items["P-0201"]["folderPath"] != "6083-23-A-0200" {
		t.Fatalf("%v", items)
	}
	// Moving does not change numbers: 0401 is still P-0401, and the next
	// part under 0400 continues at 0402.
	if p := w.mkItem("6083", "23", "part", tr.a400, "More"); p["code"] != "P-0402" {
		t.Fatalf("%v", p)
	}
	// Same parent: no-op, no version bump.
	r = w.status(w.patchItem(tr.a400, m{"parentId": tr.a300}), 200)
	if etag(r) != `"2"` {
		t.Fatalf("no-op bumped the version: %s", etag(r))
	}

	// 0200 under 0400 (its own descendant after the move above? 0400 is now
	// under 0300, so build the cycle explicitly): move 0400 back under 0200,
	// then 0200 under 0400.
	w.status(w.patchItem(tr.a400, m{"parentId": tr.a200}), 200)
	before := w.projectDoc("6083", "23").TreeVersion
	w.code(w.patchItem(tr.a200, m{"parentId": tr.a400}), 409, "invalid_parent")
	// Itself.
	w.code(w.patchItem(tr.a200, m{"parentId": tr.a200}), 409, "invalid_parent")
	// Deeper descendant.
	a5 := str(w.mkItem("6083", "23", "assembly", tr.a400, "Deep")["id"])
	w.code(w.patchItem(tr.a200, m{"parentId": a5}), 409, "invalid_parent")
	if w.projectDoc("6083", "23").TreeVersion != before+1 { // only the Deep create bumped it
		t.Fatalf("a rejected change bumped treeVersion")
	}

	// Rule order and failures.
	w.code(w.patchItem(tr.top, m{"parentId": tr.a100}), 409, "top_assembly_immutable")
	w.code(w.patchItem(tr.p201, m{"parentId": tr.a300}), 400, "invalid_request") // xxyy parts cannot move
	w.status(w.patchItem(tr.p201, m{"parentId": tr.a200}), 200)                  // same parent is a no-op, not an error
	w.code(w.patchItem(tr.a300, m{"parentId": "nope"}), 400, "invalid_request")
	w.code(w.patchItem(tr.a300, m{"parentId": tr.p001}), 400, "invalid_request") // not an assembly
	w.code(w.patchItem(tr.a300, m{"parentId": ""}), 400, "invalid_request")
	// Other project.
	w.createProject("6083", "24", nil)
	w.code(w.patchItem(tr.a300, m{"parentId": w.topID("6083", "24")}), 400, "invalid_request")
	// Obsolete assembly cannot move; obsolete target parent is invalid_parent.
	w.status(w.obsolete(tr.a300), 200)
	w.code(w.patchItem(tr.a300, m{"parentId": tr.a100}), 400, "invalid_request")
	w.code(w.patchItem(tr.a100, m{"parentId": tr.a300}), 409, "invalid_parent")
}

func TestItemRenameAndDescription(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")
	proj := w.projectDoc("6083", "23")

	r := w.status(w.patchItem(tr.a400, m{"name": "Wrist v2", "description": "new"}), 200)
	v := r.JSON(t)
	if v["name"] != "Wrist v2" || v["description"] != "new" || v["version"] != float64(2) || etag(r) != `"2"` {
		t.Fatalf("%v", v)
	}
	// Not a tree change.
	if w.projectDoc("6083", "23").TreeVersion != proj.TreeVersion {
		t.Fatal("rename bumped treeVersion")
	}
	// Unchanged values and an empty body: 200, same ETag, nothing written.
	for _, b := range []m{{}, {"name": "Wrist v2"}, {"description": "new"}} {
		r := w.status(w.patchItem(tr.a400, b), 200)
		if etag(r) != `"2"` {
			t.Fatalf("%v bumped the version", b)
		}
	}
	// The description can be cleared.
	if d := w.status(w.patchItem(tr.a400, m{"description": ""}), 200).JSON(t)["description"]; d != "" {
		t.Fatalf("%v", d)
	}
	// An obsolete item can be renamed.
	w.status(w.obsolete(tr.p401), 200)
	o := w.status(w.patchItem(tr.p401, m{"name": "Plate (old)"}), 200).JSON(t)
	if o["name"] != "Plate (old)" || o["status"] != "obsolete" {
		t.Fatalf("%v", o)
	}
	// Rename and move in one request.
	both := w.status(w.patchItem(tr.a400, m{"name": "Wrist v3", "parentId": tr.a300}), 200).JSON(t)
	if both["name"] != "Wrist v3" || both["parentId"] != tr.a300 || both["folderPath"] != "6083-23-A-0300/6083-23-A-0400" {
		t.Fatalf("%v", both)
	}
	// A failing move leaves the rename unapplied.
	w.code(w.patchItem(tr.a400, m{"name": "never", "parentId": tr.a400}), 409, "invalid_parent")
	if got := w.getItem(tr.a400).JSON(t)["name"]; got != "Wrist v3" {
		t.Fatalf("name %v", got)
	}
	// The top assembly can be renamed but not moved.
	w.status(w.patchItem(tr.top, m{"name": "Robot"}), 200)
	// Validation.
	for _, b := range []m{{"name": ""}, {"name": " x"}, {"name": strings.Repeat("n", 101)}, {"unknown": 1}, {"description": 5}} {
		w.code(w.patchItem(tr.a400, b, apitest.InvalidRequest()), 400, "invalid_request")
	}
}

func TestItemObsoleteRestore(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")

	// Assembly with active children: 409; the top assembly: 409.
	w.code(w.obsolete(tr.a400), 409, "has_active_children")
	w.code(w.obsolete(tr.a200), 409, "has_active_children") // child assembly 0400 and part 0201
	w.code(w.obsolete(tr.top), 409, "top_assembly_immutable")
	if w.getItem(tr.a400).JSON(t)["status"] != "active" {
		t.Fatal("rejected obsolete changed the item")
	}

	// Bottom-up works; parts any time.
	r := w.status(w.obsolete(tr.p401), 200)
	if r.JSON(t)["status"] != "obsolete" || etag(r) != `"2"` {
		t.Fatalf("%s %v", r.Body, r.Header)
	}
	w.status(w.obsolete(tr.a400), 200)
	// Obsolete items stay in the list, with their path.
	if it := w.listItems("6083", "23")["P-0401"]; it["status"] != "obsolete" || it["folderPath"] != "6083-23-A-0200/6083-23-A-0400" {
		t.Fatalf("%v", it)
	}

	// Idempotent: 200, same ETag, one audit record.
	r = w.status(w.obsolete(tr.a400), 200)
	if etag(r) != `"2"` || r.JSON(t)["status"] != "obsolete" {
		t.Fatalf("%v", r.Header)
	}
	if n := len(w.auditLines(`"action":"item_obsolete"`, tr.a400)); n != 1 {
		t.Fatalf("%d audit lines", n)
	}
	if l := w.auditLines(`"action":"item_obsolete"`, tr.a400); !(strings.Contains(l[0], `"actor":"root"`) && strings.Contains(l[0], `"objectType":"item"`)) {
		t.Fatalf("%v", l)
	}

	// Restore a child of an obsolete parent: 409 parent_obsolete.
	w.status(w.obsolete(tr.p201), 200)
	w.status(w.obsolete(tr.a200), 200)
	w.code(w.restore(tr.p201), 409, "parent_obsolete")
	w.code(w.restore(tr.a400), 409, "parent_obsolete")
	// Parent first, then child.
	w.status(w.restore(tr.a200), 200)
	rr := w.status(w.restore(tr.a400), 200)
	if rr.JSON(t)["status"] != "active" {
		t.Fatalf("%s", rr.Body)
	}
	// Restoring an active item is a no-op.
	before := etag(w.getItem(tr.a400))
	if got := etag(w.status(w.restore(tr.a400), 200)); got != before {
		t.Fatalf("%s != %s", got, before)
	}
	if n := len(w.auditLines(`"action":"item_restore"`)); n != 2 {
		t.Fatalf("%d restore audit lines", n)
	}
	// Restoring does not bring the numbers back into play: the next part
	// under 0400 is 0402.
	if p := w.mkItem("6083", "23", "part", tr.a400, "x"); p["code"] != "P-0402" {
		t.Fatalf("%v", p)
	}
}

func TestItemIfMatch(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")
	id := tr.a300
	calls := map[string]func(opts ...apitest.CallOption) *apitest.Resp{
		"PATCH": func(opts ...apitest.CallOption) *apitest.Resp {
			return w.do("PATCH", "/items/"+id, w.admin, m{"name": "N"}, opts...)
		},
		"obsolete": func(opts ...apitest.CallOption) *apitest.Resp {
			return w.do("POST", "/items/"+id+"/obsolete", w.admin, nil, opts...)
		},
		"restore": func(opts ...apitest.CallOption) *apitest.Resp {
			return w.do("POST", "/items/"+id+"/restore", w.admin, nil, opts...)
		},
	}
	for name, call := range calls {
		w.code(call(apitest.InvalidRequest()), 428, "if_match_required")
		w.code(call(apitest.IfMatch("*"), apitest.InvalidRequest()), 428, "if_match_required")
		w.code(call(apitest.IfMatch(`"99"`)), 412, "version_conflict")
		w.code(call(apitest.IfMatch(`W/"1"`)), 412, "version_conflict")
		w.code(call(apitest.IfMatch("1"), apitest.InvalidRequest()), 400, "invalid_request")
		r := w.code(call(apitest.IfMatch(`"abc"`)), 412, "version_conflict")
		_ = r
		if got := w.getItem(id).JSON(t); got["status"] != "active" || got["name"] != "Intake" {
			t.Fatalf("%s: item changed by a rejected request: %v", name, got)
		}
	}
	// A stale ETag after a real change.
	old := etag(w.getItem(id))
	w.status(w.patchItem(id, m{"name": "Intake 2"}), 200)
	w.code(w.do("PATCH", "/items/"+id, w.admin, m{"name": "Intake 3"}, apitest.IfMatch(old)), 412, "version_conflict")
	// Parent changes check the ETag too.
	w.code(w.do("PATCH", "/items/"+id, w.admin, m{"parentId": tr.a100}, apitest.IfMatch(old)), 412, "version_conflict")
	if w.getItem(id).JSON(t)["name"] != "Intake 2" {
		t.Fatal("stale write applied")
	}
}

func TestItemConcurrentReparent(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	top := w.topID("6083", "23")
	a := str(w.mkItem("6083", "23", "assembly", top, "A")["id"])
	b := str(w.mkItem("6083", "23", "assembly", top, "B")["id"])
	ea, eb := etag(w.getItem(a)), etag(w.getItem(b))

	var wg sync.WaitGroup
	var ra, rb *apitest.Resp
	wg.Add(2)
	go func() {
		defer wg.Done()
		ra = w.do("PATCH", "/items/"+a, w.admin, m{"parentId": b}, apitest.IfMatch(ea))
	}()
	go func() {
		defer wg.Done()
		rb = w.do("PATCH", "/items/"+b, w.admin, m{"parentId": a}, apitest.IfMatch(eb))
	}()
	wg.Wait()
	oks := 0
	for _, r := range []*apitest.Resp{ra, rb} {
		switch {
		case r.Status == 200:
			oks++
		case r.Status == 409 && r.ErrorCode() == "invalid_parent", r.Status == 412:
		default:
			t.Fatalf("unexpected %d %s", r.Status, r.Body)
		}
	}
	if oks != 1 {
		t.Fatalf("%d reparents succeeded (%d, %d), want exactly 1", oks, ra.Status, rb.Status)
	}
	// The tree is still a tree: the list endpoint computes every path.
	items := w.listItems("6083", "23")
	pa, pb := items["A-0100"]["parentId"], items["A-0200"]["parentId"]
	if pa == b && pb == a {
		t.Fatal("cycle")
	}
}
