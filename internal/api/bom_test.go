package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/api"
	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func bomPath(org, proj string) string { return "/projects/" + org + "/" + proj + "/bom" }

func lineBody(parent, kind, child string, qty int) m {
	return m{"parentItemId": parent, "childKind": kind, "childId": child, "quantity": qty}
}

// addLine adds a line as the server admin.
func (w *world) addLine(org, proj string, body m, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	return w.do("POST", bomPath(org, proj)+"/lines", w.admin, body, opts...)
}

// mkLine adds a line and returns its body.
func (w *world) mkLine(org, proj, parent, kind, child string, qty int) (m, *apitest.Resp) {
	w.t.Helper()
	r := w.status(w.addLine(org, proj, lineBody(parent, kind, child, qty)), 201)
	return r.JSON(w.t), r
}

// lineCall sends method to a line with the given ETag.
func (w *world) lineCall(token, method, org, proj, id, tag string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	if tag != "" {
		opts = append([]apitest.CallOption{apitest.IfMatch(tag)}, opts...)
	}
	return w.do(method, bomPath(org, proj)+"/lines/"+id, token, body, opts...)
}

func (w *world) mkCustom(org, proj string, body m) (m, *apitest.Resp) {
	w.t.Helper()
	r := w.status(w.do("POST", bomPath(org, proj)+"/custom-parts", w.admin, body), 201)
	return r.JSON(w.t), r
}

// draft reads GET .../bom as the server admin.
func (w *world) draft(org, proj string) (m, string) {
	w.t.Helper()
	r := w.status(w.do("GET", bomPath(org, proj), w.admin, nil), 200)
	return r.JSON(w.t), etag(r)
}

func (w *world) wantDraftVersion(org, proj string, version int) {
	w.t.Helper()
	d, tag := w.draft(org, proj)
	if d["version"] != float64(version) || tag != fmt.Sprintf(`"%d"`, version) {
		w.t.Fatalf("draft version %v / %s, want %d", d["version"], tag, version)
	}
}

func problemCodes(d m) []string {
	var out []string
	for _, p := range d["problems"].([]any) {
		out = append(out, str(p.(m)["code"]))
	}
	return out
}

func newBOMWorld(t *testing.T) (*world, xxyyTree) {
	t.Helper()
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	return w, w.buildTree("6083", "23")
}

// In buildTree, 0200 has 0400, which has P-0401; 0300 is a sibling of 0200.
func TestBOMSubtreeAndChildRules(t *testing.T) {
	w, tr := newBOMWorld(t)

	// 0000 and 0200 can both use 0401; 0300 cannot.
	w.status(w.addLine("6083", "23", lineBody(tr.top, "item", tr.p401, 1)), 201)
	w.status(w.addLine("6083", "23", lineBody(tr.a200, "item", tr.p401, 2)), 201)
	w.code(w.addLine("6083", "23", lineBody(tr.a300, "item", tr.p401, 1)), 409, "outside_subtree")
	// 0400 cannot use its own ancestor, nor itself; a sibling subtree is out.
	w.code(w.addLine("6083", "23", lineBody(tr.a400, "item", tr.a200, 1)), 409, "outside_subtree")
	w.code(w.addLine("6083", "23", lineBody(tr.a400, "item", tr.a400, 1)), 409, "outside_subtree")
	w.code(w.addLine("6083", "23", lineBody(tr.a300, "item", tr.a400, 1)), 409, "outside_subtree")
	// An assembly deeper in the subtree is a valid child, and so is a part
	// that is only a grandchild.
	w.status(w.addLine("6083", "23", lineBody(tr.top, "item", tr.a400, 1)), 201)

	// A second line for the same parent and child.
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "item", tr.p401, 5)), 409, "line_exists")

	// Multibody parts and obsolete items cannot be used.
	mb := str(w.mkItem("6083", "23", "multibody", tr.a200, "Blank")["id"])
	r := w.code(w.addLine("6083", "23", lineBody(tr.a200, "item", mb, 1)), 400, "invalid_request")
	if r.FieldErrors()["childId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
	w.status(w.obsolete(tr.p201), 200)
	r = w.code(w.addLine("6083", "23", lineBody(tr.a200, "item", tr.p201, 1)), 400, "invalid_request")
	if r.FieldErrors()["childId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}

	// The parent must be an active assembly of this project.
	for name, parent := range map[string]string{"part": tr.p001, "unknown": "nope"} {
		r := w.code(w.addLine("6083", "23", lineBody(parent, "item", tr.p401, 1)), 400, "invalid_request")
		if r.FieldErrors()["parentItemId"] == "" {
			t.Fatalf("%s parent: %s", name, r.Body)
		}
	}
	w.status(w.obsolete(tr.a100), 200)
	r = w.code(w.addLine("6083", "23", lineBody(tr.a100, "item", tr.p401, 1)), 400, "invalid_request")
	if r.FieldErrors()["parentItemId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
	// A child of another project is unknown here.
	w.createProject("6083", "24", nil)
	other := w.topID("6083", "24")
	otherPart := str(w.mkItem("6083", "24", "part", other, "X")["id"])
	r = w.code(w.addLine("6083", "23", lineBody(tr.a200, "item", otherPart, 1)), 400, "invalid_request")
	if r.FieldErrors()["childId"] != "not_found" {
		t.Fatalf("%s", r.Body)
	}
	r = w.code(w.addLine("6083", "24", lineBody(tr.a200, "item", otherPart, 1)), 400, "invalid_request")
	if r.FieldErrors()["parentItemId"] != "not_found" {
		t.Fatalf("%s", r.Body)
	}
}

func TestBOMLineValidation(t *testing.T) {
	w, tr := newBOMWorld(t)
	bad := func(body m, field, code string) {
		t.Helper()
		r := w.code(w.addLine("6083", "23", body, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()[field] != code {
			t.Fatalf("%v: %s", body, r.Body)
		}
	}
	good := func() m { return lineBody(tr.a200, "item", tr.p401, 1) }
	with := func(k string, v any) m {
		b := good()
		b[k] = v
		return b
	}
	bad(with("quantity", 0), "quantity", "out_of_range")
	bad(with("quantity", 10000), "quantity", "out_of_range")
	bad(with("quantity", 1.5), "quantity", "invalid")
	bad(with("childKind", "thing"), "childKind", "invalid")
	bad(with("note", strings.Repeat("n", 501)), "note", "too_long")
	bad(with("unknown", 1), "unknown", "unknown_field")
	bad(m{"childKind": "item"}, "parentItemId", "required")
	bad(m{"childKind": "item"}, "quantity", "required")
	bad(m{"childKind": "item"}, "childId", "required")
	bad(m{}, "childKind", "required")
	// The limits themselves are fine.
	b := with("quantity", 9999)
	b["note"] = strings.Repeat("é", 500)
	w.status(w.addLine("6083", "23", b), 201)
}

func TestBOMLineLifecycleAndViews(t *testing.T) {
	w, tr := newBOMWorld(t)
	cp, _ := w.mkCustom("6083", "23", m{"name": "M3 screw", "brand": "Acme", "model": "S-3"})

	line, r := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 3)
	if etag(r) != `"1"` || r.Header.Get("Location") != "/api/v1/projects/6083/23/bom/lines/"+str(line["id"]) ||
		line["quantity"] != float64(3) || line["note"] != "" || line["version"] != float64(1) ||
		line["childKind"] != "item" || line["childId"] != tr.p401 || line["parentItemId"] != tr.a200 ||
		str(line["problems"]) != "[]" {
		t.Fatalf("%v %v", r.Header, line)
	}
	if str(line["parent"]) != "map[name:Arm partNumber:6083-23-A-0200 status:active]" ||
		str(line["child"]) != "map[name:Plate partNumber:6083-23-P-0401 status:active type:part]" {
		t.Fatalf("display: %v / %v", line["parent"], line["child"])
	}
	cline, _ := w.mkLine("6083", "23", tr.a200, "custom", str(cp["id"]), 4)
	if str(cline["child"]) != "map[brand:Acme linked:false model:S-3 name:M3 screw]" {
		t.Fatalf("custom child: %v", cline["child"])
	}

	// The list carries every line with display data.
	list := w.status(w.do("GET", bomPath("6083", "23")+"/lines", w.admin, nil), 200).JSON(t)["items"].([]any)
	if len(list) != 2 || list[0].(m)["id"] != line["id"] || list[1].(m)["id"] != cline["id"] {
		t.Fatalf("%v", list)
	}

	// PATCH changes quantity and note only.
	id, tag := str(line["id"]), `"1"`
	w.code(w.lineCall(w.admin, "PATCH", "6083", "23", id, "", m{"quantity": 2}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.lineCall(w.admin, "PATCH", "6083", "23", id, `"7"`, m{"quantity": 2}), 412, "version_conflict")
	for _, body := range []m{{"parentItemId": tr.a300}, {"childId": tr.p201}, {"childKind": "custom"}} {
		w.code(w.lineCall(w.admin, "PATCH", "6083", "23", id, tag, body, apitest.InvalidRequest()), 400, "invalid_request")
	}
	w.code(w.lineCall(w.admin, "PATCH", "6083", "23", id, tag, m{"quantity": 0}, apitest.InvalidRequest()), 400, "invalid_request")
	r = w.status(w.lineCall(w.admin, "PATCH", "6083", "23", id, tag, m{"quantity": 7, "note": "check fit"}), 200)
	upd := r.JSON(t)
	if etag(r) != `"2"` || upd["quantity"] != float64(7) || upd["note"] != "check fit" || upd["version"] != float64(2) {
		t.Fatalf("%v %v", r.Header, upd)
	}
	// A note can be cleared with an empty string; a change that changes
	// nothing is not written.
	r = w.status(w.lineCall(w.admin, "PATCH", "6083", "23", id, `"2"`, m{"note": ""}), 200)
	if etag(r) != `"3"` || r.JSON(t)["note"] != "" {
		t.Fatalf("%v", r.Header)
	}
	w.wantDraftVersion("6083", "23", 5) // custom part, two lines, two patches
	r = w.status(w.lineCall(w.admin, "PATCH", "6083", "23", id, `"3"`, m{"quantity": 7}), 200)
	if etag(r) != `"3"` {
		t.Fatalf("no-op bumped the line: %s", etag(r))
	}
	w.wantDraftVersion("6083", "23", 5)

	// DELETE needs the current ETag.
	w.code(w.lineCall(w.admin, "DELETE", "6083", "23", id, "", nil, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.lineCall(w.admin, "DELETE", "6083", "23", id, `"1"`, nil), 412, "version_conflict")
	w.status(w.lineCall(w.admin, "DELETE", "6083", "23", id, `"3"`, nil), 204)
	w.code(w.lineCall(w.admin, "DELETE", "6083", "23", id, `"3"`, nil), 404, "not_found")
	w.code(w.lineCall(w.admin, "PATCH", "6083", "23", id, `"3"`, m{"quantity": 1}), 404, "not_found")
	w.code(w.do("DELETE", bomPath("6083", "23")+"/lines/unknown", w.admin, nil, apitest.IfMatch(`"1"`)), 404, "not_found")
	// A line of another project is not found under this one.
	w.createProject("6083", "24", nil)
	w.code(w.lineCall(w.admin, "DELETE", "6083", "24", str(cline["id"]), `"1"`, nil), 404, "not_found")
}

func TestBOMDraftVersion(t *testing.T) {
	w, tr := newBOMWorld(t)

	// A project that never wrote a BOM: version 0, no lines, empty_bom.
	d, tag := w.draft("6083", "23")
	if d["version"] != float64(0) || d["lineCount"] != float64(0) || tag != `"0"` ||
		str(d["problems"]) != "[map[code:empty_bom itemIds:[] lineIds:[]]]" {
		t.Fatalf("%v %s", d, tag)
	}
	// Reading does not create the draft.
	if n, _ := w.env.Store.BOMDrafts().CountDocuments(t.Context(), bson.M{}); n != 0 {
		t.Fatalf("%d drafts after a read", n)
	}

	// Every write to a line or a custom part adds one.
	cp, r := w.mkCustom("6083", "23", m{"name": "Bolt"})
	if etag(r) != `"1"` || r.Header.Get("Location") != "/api/v1/projects/6083/23/bom/custom-parts/"+str(cp["id"]) {
		t.Fatalf("%v", r.Header)
	}
	w.wantDraftVersion("6083", "23", 1)
	d, _ = w.draft("6083", "23")
	if str(problemCodes(d)) != "[empty_bom]" { // a custom part alone is not a line
		t.Fatalf("%v", d)
	}
	line, _ := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	w.wantDraftVersion("6083", "23", 2)
	d, _ = w.draft("6083", "23")
	if d["lineCount"] != float64(1) || str(d["problems"]) != "[]" {
		t.Fatalf("%v", d)
	}
	w.status(w.do("PATCH", bomPath("6083", "23")+"/custom-parts/"+str(cp["id"]), w.admin, m{"name": "Bolt M4"}, apitest.IfMatch(`"1"`)), 200)
	w.wantDraftVersion("6083", "23", 3)
	w.status(w.lineCall(w.admin, "PATCH", "6083", "23", str(line["id"]), `"1"`, m{"quantity": 2}), 200)
	w.wantDraftVersion("6083", "23", 4)
	// Rejected writes do not count.
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "item", tr.p401, 1)), 409, "line_exists")
	w.code(w.addLine("6083", "23", lineBody(tr.a300, "item", tr.p401, 1)), 409, "outside_subtree")
	w.wantDraftVersion("6083", "23", 4)
	w.status(w.lineCall(w.admin, "DELETE", "6083", "23", str(line["id"]), `"2"`, nil), 204)
	w.wantDraftVersion("6083", "23", 5)
	if d, _ := w.draft("6083", "23"); d["lineCount"] != float64(0) || str(problemCodes(d)) != "[empty_bom]" {
		t.Fatalf("%v", d)
	}
	// One draft per project, created by the first write.
	var doc store.BOMDraft
	pid := w.projectDoc("6083", "23").ID
	if err := w.env.Store.BOMDrafts().FindOne(t.Context(), bson.M{"projectId": pid}).Decode(&doc); err != nil || doc.LastMajor != 0 || doc.LastMinor != 0 || doc.Version != 5 {
		t.Fatalf("%+v %v", doc, err)
	}
	// Another project has its own draft.
	w.createProject("6083", "24", nil)
	w.wantDraftVersion("6083", "24", 0)
}

func TestBOMReparentConflict(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.setRevision(tr.p401, 1)
	line, _ := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	w.mkLine("6083", "23", tr.top, "item", tr.p401, 1) // still legal after the move
	before := w.projectDoc("6083", "23").TreeVersion
	w.wantDraftVersion("6083", "23", 2)

	r := w.code(w.patchItem(tr.a400, m{"parentId": tr.a300}), 409, "bom_conflict")
	var body struct {
		Error struct {
			Details struct {
				Lines []m `json:"lines"`
			} `json:"details"`
		} `json:"error"`
	}
	r.Decode(t, &body)
	if got := body.Error.Details.Lines; len(got) != 1 || got[0]["lineId"] != line["id"] ||
		got[0]["parentItemId"] != tr.a200 || got[0]["childItemId"] != tr.p401 {
		t.Fatalf("%s", r.Body)
	}
	// Nothing moved, nothing was bumped.
	if got := w.getItem(tr.a400).JSON(t)["parentId"]; got != tr.a200 {
		t.Fatalf("parent %v", got)
	}
	if w.projectDoc("6083", "23").TreeVersion != before {
		t.Fatal("a refused move bumped treeVersion")
	}
	// Moving something unrelated, or under the same parent, is fine.
	w.status(w.patchItem(tr.a300, m{"parentId": tr.a100}), 200)
	w.status(w.patchItem(tr.a400, m{"parentId": tr.a200}), 200)

	// After deleting the line the move succeeds.
	w.status(w.lineCall(w.admin, "DELETE", "6083", "23", str(line["id"]), `"1"`, nil), 204)
	w.status(w.patchItem(tr.a400, m{"parentId": tr.a300}), 200)
	// The remaining line (0000 uses 0401) is still legal.
	d, _ := w.draft("6083", "23")
	if str(d["problems"]) != "[]" {
		t.Fatalf("%v", d)
	}
}

func TestBOMObsoleteReference(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.setRevision(tr.p401, 1)
	line, _ := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 3)
	other, _ := w.mkLine("6083", "23", tr.a200, "item", tr.a400, 1)

	// Obsoleting a used part is not blocked.
	w.status(w.obsolete(tr.p401), 200)
	d, _ := w.draft("6083", "23")
	if d["version"] != float64(2) {
		t.Fatalf("obsoleting an item changed the draft version: %v", d)
	}
	probs := d["problems"].([]any)
	if len(probs) != 1 {
		t.Fatalf("%v", d)
	}
	p := probs[0].(m)
	if p["code"] != "obsolete_reference" || str(p["lineIds"]) != "["+str(line["id"])+"]" || str(p["itemIds"]) != "["+tr.p401+"]" {
		t.Fatalf("%v", p)
	}
	// The line is kept with its quantity and shows the problem.
	for _, it := range w.status(w.do("GET", bomPath("6083", "23")+"/lines", w.admin, nil), 200).JSON(t)["items"].([]any) {
		l := it.(m)
		switch l["id"] {
		case line["id"]:
			if l["quantity"] != float64(3) || str(l["problems"]) != "[obsolete_reference]" ||
				l["child"].(m)["status"] != "obsolete" {
				t.Fatalf("%v", l)
			}
		case other["id"]:
			if str(l["problems"]) != "[]" {
				t.Fatalf("%v", l)
			}
		}
	}
	// An obsolete assembly marks its own lines. It has to lose its active
	// children first.
	w.status(w.obsolete(tr.p201), 200)
	w.status(w.lineCall(w.admin, "DELETE", "6083", "23", str(other["id"]), `"1"`, nil), 204)
	w.status(w.obsolete(tr.a400), 200)
	w.status(w.obsolete(tr.a200), 200)
	d, _ = w.draft("6083", "23")
	p = d["problems"].([]any)[0].(m)
	if str(p["lineIds"]) != "["+str(line["id"])+"]" || str(p["itemIds"]) != "["+tr.a200+" "+tr.p401+"]" {
		t.Fatalf("%v", p)
	}
	// Restoring clears the problem.
	w.status(w.restore(tr.a200), 200)
	w.status(w.restore(tr.a400), 200)
	w.status(w.restore(tr.p401), 200)
	if d, _ = w.draft("6083", "23"); str(d["problems"]) != "[]" {
		t.Fatalf("%v", d)
	}
}

func TestBOMOutsideSubtreeProblem(t *testing.T) {
	w, tr := newBOMWorld(t)
	line, _ := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	// Force the tree out from under the line, as a bug or an older version
	// of the service could have; the draft reports it.
	if _, err := w.env.Store.Items().UpdateOne(t.Context(), bson.M{"_id": tr.a400}, bson.M{"$set": bson.M{"parentId": tr.a300}}); err != nil {
		t.Fatal(err)
	}
	d, _ := w.draft("6083", "23")
	p := d["problems"].([]any)[0].(m)
	if p["code"] != "outside_subtree" || str(p["lineIds"]) != "["+str(line["id"])+"]" || str(p["itemIds"]) != "["+tr.p401+"]" {
		t.Fatalf("%v", d)
	}
	l := w.status(w.do("GET", bomPath("6083", "23")+"/lines", w.admin, nil), 200).JSON(t)["items"].([]any)[0].(m)
	if str(l["problems"]) != "[outside_subtree]" {
		t.Fatalf("%v", l)
	}
}

func TestBOMCustomParts(t *testing.T) {
	w, tr := newBOMWorld(t)
	alice := w.signIn("alice")
	w.bind("/projects/6083/23", "user", "alice", "editor")
	cpPath := bomPath("6083", "23") + "/custom-parts"

	r := w.status(w.do("POST", cpPath, alice, m{"name": "Washer", "brand": "B", "model": "W-1", "url": "https://shop.example/w1", "note": "n"}), 201)
	cp := r.JSON(t)
	if cp["linkedPartbookId"] != nil || cp["version"] != float64(1) || cp["brand"] != "B" || cp["url"] != "https://shop.example/w1" ||
		cp["createdBy"].(m)["id"] != "alice" {
		t.Fatalf("%v", cp)
	}
	min, _ := w.mkCustom("6083", "23", m{"name": "Bare"})
	if min["brand"] != "" || min["model"] != "" || min["url"] != "" || min["note"] != "" {
		t.Fatalf("%v", min)
	}

	bad := func(body m, field, code string) {
		t.Helper()
		r := w.code(w.do("POST", cpPath, w.admin, body, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()[field] != code {
			t.Fatalf("%v: %s", body, r.Body)
		}
	}
	bad(m{}, "name", "required")
	bad(m{"name": strings.Repeat("n", 201)}, "name", "too_long")
	bad(m{"name": " x"}, "name", "surrounding_whitespace")
	bad(m{"name": "x", "brand": strings.Repeat("b", 101)}, "brand", "too_long")
	bad(m{"name": "x", "model": strings.Repeat("m", 101)}, "model", "too_long")
	bad(m{"name": "x", "note": strings.Repeat("n", 2001)}, "note", "too_long")
	bad(m{"name": "x", "url": "ftp://x.example/a"}, "url", "invalid")
	bad(m{"name": "x", "url": "shop.example/a"}, "url", "invalid")
	bad(m{"name": "x", "url": "/relative"}, "url", "invalid")
	bad(m{"name": "x", "url": "https://x.example/" + strings.Repeat("a", 2000)}, "url", "too_long")
	bad(m{"name": "x", "linkedPartbookId": "p1"}, "linkedPartbookId", "unknown_field")

	// Listing and the linked filter.
	ids := func(path string) []string {
		var out []string
		for _, it := range w.status(w.do("GET", path, w.admin, nil), 200).JSON(t)["items"].([]any) {
			out = append(out, str(it.(m)["id"]))
		}
		return out
	}
	if got := ids(cpPath); !slices.Equal(got, []string{str(cp["id"]), str(min["id"])}) {
		t.Fatalf("%v", got)
	}
	linkInDB := func(id string) {
		t.Helper()
		if _, err := w.env.Store.CustomParts().UpdateOne(t.Context(), bson.M{"_id": id}, bson.M{"$set": bson.M{"linkedPartbookId": "pb-1"}}); err != nil {
			t.Fatal(err)
		}
	}
	linkInDB(str(cp["id"]))
	if got := ids(cpPath + "?linked=false"); !slices.Equal(got, []string{str(min["id"])}) {
		t.Fatalf("linked=false: %v", got)
	}
	if got := ids(cpPath + "?linked=true"); !slices.Equal(got, []string{str(cp["id"])}) {
		t.Fatalf("linked=true: %v", got)
	}
	r = w.code(w.do("GET", cpPath+"?linked=maybe", w.admin, nil, apitest.InvalidRequest()), 400, "invalid_request")
	if r.FieldErrors()["linked"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}

	// A linked part is read-only and cannot be used by new lines.
	w.code(w.do("PATCH", cpPath+"/"+str(cp["id"]), w.admin, m{"name": "New"}, apitest.IfMatch(`"1"`)), 409, "custom_part_linked")
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "custom", str(cp["id"]), 1)), 409, "custom_part_linked")
	if got := w.status(w.do("GET", cpPath, w.admin, nil), 200).JSON(t)["items"].([]any)[0].(m)["linkedPartbookId"]; got != "pb-1" {
		t.Fatalf("%v", got)
	}
	// An unlinked one can be used; one of another project or an unknown id
	// is a field error.
	w.status(w.addLine("6083", "23", lineBody(tr.a200, "custom", str(min["id"]), 1)), 201)
	w.createProject("6083", "24", nil)
	top24 := w.topID("6083", "24")
	r = w.code(w.addLine("6083", "24", lineBody(top24, "custom", str(min["id"]), 1)), 400, "invalid_request")
	if r.FieldErrors()["childId"] != "not_found" {
		t.Fatalf("%s", r.Body)
	}
	w.code(w.do("PATCH", bomPath("6083", "24")+"/custom-parts/"+str(min["id"]), w.admin, m{"name": "x"}, apitest.IfMatch(`"1"`)), 404, "not_found")

	// PATCH: absent fields stay, "" clears, no-op writes nothing.
	mp := cpPath + "/" + str(min["id"])
	w.code(w.do("PATCH", mp, w.admin, m{"name": "x"}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("PATCH", mp, w.admin, m{"name": "x"}, apitest.IfMatch(`"9"`)), 412, "version_conflict")
	w.code(w.do("PATCH", mp, w.admin, m{"name": ""}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 400, "invalid_request")
	r = w.status(w.do("PATCH", mp, w.admin, m{"brand": "Acme", "url": "http://a.example", "note": "see doc"}, apitest.IfMatch(`"1"`)), 200)
	u := r.JSON(t)
	if etag(r) != `"2"` || u["brand"] != "Acme" || u["name"] != "Bare" || u["url"] != "http://a.example" || u["note"] != "see doc" {
		t.Fatalf("%v", u)
	}
	r = w.status(w.do("PATCH", mp, w.admin, m{"brand": "", "url": ""}, apitest.IfMatch(`"2"`)), 200)
	u = r.JSON(t)
	if etag(r) != `"3"` || u["brand"] != "" || u["url"] != "" || u["note"] != "see doc" {
		t.Fatalf("%v", u)
	}
	before, _ := w.draft("6083", "23")
	r = w.status(w.do("PATCH", mp, w.admin, m{"brand": ""}, apitest.IfMatch(`"3"`)), 200)
	if after, _ := w.draft("6083", "23"); etag(r) != `"3"` || after["version"] != before["version"] {
		t.Fatalf("no-op PATCH wrote something")
	}
	// The line view follows the custom part.
	l := w.status(w.do("GET", bomPath("6083", "23")+"/lines", w.admin, nil), 200).JSON(t)["items"].([]any)[0].(m)
	if l["child"].(m)["name"] != "Bare" || l["child"].(m)["brand"] != "" {
		t.Fatalf("%v", l)
	}
}

func TestBOMPartbookLinesUnavailable(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbA, 1)), 503, "upstream_unavailable")
	w.wantDraftVersion("6083", "23", 0)
	// Syntax errors are still reported first.
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbA, 0), apitest.InvalidRequest()), 400, "invalid_request")
}

func TestBOMPermissions(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "23", nil) // private
	w.createProject("6083", "pub", m{"visibility": "public"})
	tr := w.buildTree("6083", "23")
	viewer, editor, admin, stranger := w.signIn("v"), w.signIn("e"), w.signIn("a"), w.signIn("s")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.bind("/projects/6083/23", "user", "e", "editor")
	w.bind("/projects/6083/23", "user", "a", "admin")
	line, _ := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Bolt"})
	lp := bomPath("6083", "23") + "/lines"
	cpPath := bomPath("6083", "23") + "/custom-parts"

	// Every role that can see the project reads the BOM.
	for _, tok := range []string{viewer, editor, admin, w.admin} {
		w.status(w.do("GET", bomPath("6083", "23"), tok, nil), 200)
		w.status(w.do("GET", lp, tok, nil), 200)
		w.status(w.do("GET", cpPath, tok, nil), 200)
	}
	// A viewer cannot write anything.
	w.code(w.do("POST", lp, viewer, lineBody(tr.a200, "item", tr.a400, 1)), 403, "forbidden")
	w.code(w.do("PATCH", lp+"/"+str(line["id"]), viewer, m{"quantity": 2}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("DELETE", lp+"/"+str(line["id"]), viewer, nil, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("POST", cpPath, viewer, m{"name": "x"}), 403, "forbidden")
	w.code(w.do("PATCH", cpPath+"/"+str(cp["id"]), viewer, m{"name": "x"}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.wantDraftVersion("6083", "23", 2)
	// Editors and admins write.
	el := w.status(w.do("POST", lp, editor, lineBody(tr.a200, "item", tr.a400, 1)), 201).JSON(t)
	w.status(w.do("PATCH", lp+"/"+str(el["id"]), editor, m{"quantity": 2}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.do("POST", cpPath, admin, m{"name": "Nut"}), 201)
	w.status(w.do("DELETE", lp+"/"+str(el["id"]), editor, nil, apitest.IfMatch(`"2"`)), 204)

	// A private project's BOM does not exist for non-members, and neither
	// does a missing one; anonymous callers get 401 on a private project.
	for _, c := range [][2]string{{"GET", bomPath("6083", "23")}, {"GET", lp}, {"GET", cpPath}} {
		w.code(w.do(c[0], c[1], stranger, nil), 404, "not_found")
		w.code(w.do(c[0], c[1], "", nil), 401, "unauthenticated")
	}
	w.code(w.do("POST", lp, stranger, lineBody(tr.a200, "item", tr.a400, 1)), 404, "not_found")
	w.code(w.do("GET", bomPath("6083", "missing"), stranger, nil), 404, "not_found")

	// A public project's BOM is readable by anyone, not writable.
	pub := w.topID("6083", "pub")
	pubPart := str(w.mkItem("6083", "pub", "part", pub, "P")["id"])
	w.mkLine("6083", "pub", pub, "item", pubPart, 1)
	w.mkCustom("6083", "pub", m{"name": "Bolt"})
	for _, tok := range []string{"", stranger} {
		w.status(w.do("GET", bomPath("6083", "pub"), tok, nil), 200)
		l := w.status(w.do("GET", bomPath("6083", "pub")+"/lines", tok, nil), 200).JSON(t)["items"].([]any)
		if len(l) != 1 {
			t.Fatalf("%v", l)
		}
		c := w.status(w.do("GET", bomPath("6083", "pub")+"/custom-parts", tok, nil), 200).JSON(t)["items"].([]any)
		_, hasCreatedBy := c[0].(m)["createdBy"]
		if len(c) != 1 || hasCreatedBy != (tok != "") {
			t.Fatalf("createdBy for %q: %v", tok, c)
		}
	}
	w.code(w.do("POST", bomPath("6083", "pub")+"/lines", "", lineBody(pub, "item", pubPart, 1)), 401, "unauthenticated")
	w.code(w.do("POST", bomPath("6083", "pub")+"/lines", stranger, lineBody(pub, "item", pubPart, 1)), 403, "forbidden")
	w.code(w.do("POST", bomPath("6083", "pub")+"/custom-parts", stranger, m{"name": "x"}), 403, "forbidden")
}

func TestBOMPublicDisabled(t *testing.T) {
	w := newWorld(t, nil) // PUBLIC_PROJECTS_ENABLED=false
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	w.code(w.do("GET", bomPath("6083", "23"), "", nil), 401, "unauthenticated")
}

func TestMyScopesIncludeBOM(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "pub", m{"visibility": "public"})
	for _, sub := range []string{"v", "e", "a"} {
		w.signIn(sub)
	}
	w.bind("/projects/6083/pub", "user", "v", "viewer")
	w.bind("/projects/6083/pub", "user", "e", "editor")
	w.bind("/projects/6083/pub", "user", "a", "admin")
	for tok, want := range map[string]string{
		w.user("v"): "[numbering:view bom:view core:view]",
		w.user("e"): "[numbering:view numbering:edit numbering:order bom:view bom:edit core:view]",
		w.user("a"): "[numbering:view numbering:edit numbering:order numbering:admin bom:view bom:edit bom:release core:view core:manage_members core:manage_settings]",
		w.admin:     "[numbering:view numbering:edit numbering:order numbering:admin bom:view bom:edit bom:release core:view core:manage_members core:manage_settings]",
		"":          "[numbering:view bom:view]",
	} {
		if got := str(w.status(w.do("GET", "/projects/6083/pub", tok, nil), 200).JSON(t)["myScopes"]); got != want {
			t.Errorf("myScopes = %s, want %s", got, want)
		}
	}
}

// rawDo sends one request straight to h (no schema validation), so two
// handlers, which stand for two replicas of the service, can be called at
// once.
func rawDo(h http.Handler, method, path, token string, body any, ifMatch string) (int, string) {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "http://example.test/api/v1"+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return rec.Code, e.Error.Code
}

// assertNoIllegalLines checks every item line of the project against the
// item tree as stored.
func (w *world) assertNoIllegalLines(projectID string) (lines int) {
	w.t.Helper()
	cur, err := w.env.Store.BOMLines().Find(w.t.Context(), bson.M{"projectId": projectID})
	if err != nil {
		w.t.Fatal(err)
	}
	var all []store.BOMLine
	if err := cur.All(w.t.Context(), &all); err != nil {
		w.t.Fatal(err)
	}
	items := bom.NewItems(w.items(projectID))
	for _, l := range all {
		if l.ChildKind == store.ChildItem && !bom.IsStrictDescendant(l.ChildID, l.ParentItemID, items.ParentOf()) {
			w.t.Errorf("illegal line %s: %s is not below %s", l.ID, l.ChildID, l.ParentItemID)
		}
	}
	return len(all)
}

// A line is created while the item it uses is moved out from under its
// assembly. Whatever the order, the stored lines must be legal afterwards.
func TestBOMLineCreationRacesReparent(t *testing.T) {
	const rounds = 15
	for _, mode := range []string{"same process", "two replicas"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t, nil)
			w.createOrg("6083")
			other := api.NewRouter(w.env.Deps) // its own locks: contention is settled by the database
			hLine, hMove := w.env.Handler, w.env.Handler
			if mode == "two replicas" {
				hMove = other
			}
			var created, moved int
			for i := range rounds {
				key := fmt.Sprintf("r%d", i)
				w.createProject("6083", key, nil)
				top := w.topID("6083", key)
				a200 := str(w.mkItem("6083", key, "assembly", top, "A")["id"])
				a300 := str(w.mkItem("6083", key, "assembly", top, "B")["id"])
				a400 := str(w.mkItem("6083", key, "assembly", a200, "C")["id"])
				p := str(w.mkItem("6083", key, "part", a400, "P")["id"])
				tag := etag(w.getItem(a400))

				var wg sync.WaitGroup
				var lineStatus, moveStatus int
				var lineCode, moveCode string
				doLine := func() {
					defer wg.Done()
					lineStatus, lineCode = rawDo(hLine, "POST", bomPath("6083", key)+"/lines", w.admin, lineBody(a200, "item", p, 1), "")
				}
				doMove := func() {
					defer wg.Done()
					moveStatus, moveCode = rawDo(hMove, "PATCH", "/items/"+a400, w.admin, m{"parentId": a300}, tag)
				}
				wg.Add(2)
				if i%2 == 0 { // vary which request is sent first
					go doLine()
					go doMove()
				} else {
					go doMove()
					go doLine()
				}
				wg.Wait()

				okLine := lineStatus == 201
				okMove := moveStatus == 200
				switch {
				case okLine && okMove:
					t.Errorf("round %d: both succeeded", i)
				case !okLine && lineCode != "outside_subtree" && lineStatus != 412:
					t.Errorf("round %d: line %d %s", i, lineStatus, lineCode)
				case !okMove && moveCode != "bom_conflict" && moveStatus != 412:
					t.Errorf("round %d: move %d %s", i, moveStatus, moveCode)
				}
				if !okLine && !okMove && lineStatus != 412 && moveStatus != 412 {
					t.Errorf("round %d: neither succeeded (%d %s, %d %s)", i, lineStatus, lineCode, moveStatus, moveCode)
				}
				if okLine {
					created++
				}
				if okMove {
					moved++
				}
				w.assertNoIllegalLines(w.projectDoc("6083", key).ID)
			}
			t.Logf("%d lines created, %d moves done in %d rounds", created, moved, rounds)
		})
	}
}

// Many writers to one draft: every successful write counts exactly once. On
// one replica all of them succeed (they queue); on several replicas the
// database settles the contention and, as for tree changes, a writer that
// keeps losing gets 412 after its retries; it must not have written.
func TestBOMConcurrentDraftWrites(t *testing.T) {
	for _, replicas := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d replicas", replicas), func(t *testing.T) {
			w, tr := newBOMWorld(t)
			handlers := []http.Handler{w.env.Handler}
			if replicas > 1 {
				handlers = append(handlers, api.NewRouter(w.env.Deps))
			}
			itemKids := []string{tr.p001, tr.p201, tr.p401, tr.a100, tr.a300}
			var customKids []string
			for i := range 5 {
				cp, _ := w.mkCustom("6083", "23", m{"name": fmt.Sprintf("C%d", i)})
				customKids = append(customKids, str(cp["id"]))
			}
			treeBefore := w.projectDoc("6083", "23").TreeVersion
			const n = 20
			var wg sync.WaitGroup
			var mu sync.Mutex
			ok, itemOK := 0, 0
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					h := handlers[i%len(handlers)]
					var status int
					var code string
					switch {
					case i < 5:
						status, code = rawDo(h, "POST", bomPath("6083", "23")+"/lines", w.admin, lineBody(tr.top, "item", itemKids[i], 1), "")
					case i < 10:
						status, code = rawDo(h, "POST", bomPath("6083", "23")+"/lines", w.admin, lineBody(tr.top, "custom", customKids[i-5], 1), "")
					default:
						status, code = rawDo(h, "POST", bomPath("6083", "23")+"/custom-parts", w.admin, m{"name": fmt.Sprintf("P%d", i)}, "")
					}
					mu.Lock()
					defer mu.Unlock()
					switch {
					case status == 201:
						ok++
						if i < 5 {
							itemOK++
						}
					case status == 412 && replicas > 1:
					default:
						t.Errorf("write %d: %d %s", i, status, code)
					}
				}()
			}
			wg.Wait()
			if replicas == 1 && ok != n {
				t.Fatalf("%d of %d writes succeeded", ok, n)
			}
			w.wantDraftVersion("6083", "23", 5+ok)
			if got := w.projectDoc("6083", "23").TreeVersion; got != treeBefore+int64(itemOK) {
				t.Fatalf("treeVersion %d, want %d (only item lines bump it)", got, treeBefore+int64(itemOK))
			}
			t.Logf("%d of %d writes succeeded", ok, n)
		})
	}
}
