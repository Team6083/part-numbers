package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

const (
	pbA = "0123456789abcdef01234567"
	pbB = "89abcdef0123456789abcdef"
)

func (w *world) totalsPath(org, proj string) string { return bomPath(org, proj) + "/totals" }

// totals reads GET .../totals as the server admin: the items by code, the
// purchased entries in order, and the response.
func (w *world) totals(org, proj string) (map[string]m, []m, m) {
	w.t.Helper()
	body := w.status(w.do("GET", w.totalsPath(org, proj), w.admin, nil), 200).JSON(w.t)
	items := map[string]m{}
	for _, it := range body["items"].([]any) {
		items[str(it.(m)["code"])] = it.(m)
	}
	var purchased []m
	for _, p := range body["purchased"].([]any) {
		purchased = append(purchased, p.(m))
	}
	return items, purchased, body
}

// wantRow checks total, spares, required and spareSource of a totals entry.
func wantRow(t *testing.T, row m, total, spares int, source string) {
	t.Helper()
	if row == nil || row["total"] != float64(total) || row["spares"] != float64(spares) ||
		row["required"] != float64(total+spares) || row["spareSource"] != source {
		t.Fatalf("row %v, want total %d spares %d source %s", row, total, spares, source)
	}
}

// insertLine adds a line straight to the store: it needs no partbook and is
// fast enough for large drafts.
func (w *world) insertLine(projectID, parent, kind, child string, qty int) {
	w.t.Helper()
	t := time.Now().UTC()
	l := store.BOMLine{ID: store.NewID(), ProjectID: projectID, ParentItemID: parent, ChildKind: kind, ChildID: child,
		Quantity: qty, Version: 1, CreatedAt: t, UpdatedAt: t}
	if _, err := w.env.Store.BOMLines().InsertOne(w.t.Context(), &l); err != nil {
		w.t.Fatal(err)
	}
}

func overridePath(org, proj, kind, id string) string {
	return bomPath(org, proj) + "/overrides/" + kind + "/" + id
}

func (w *world) putOverride(org, proj, kind, id string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	return w.do("PUT", overridePath(org, proj, kind, id), w.admin, body, opts...)
}

func (w *world) mkRule(org, proj string, body m) (m, *apitest.Resp) {
	w.t.Helper()
	r := w.status(w.do("POST", bomPath(org, proj)+"/spare-rules", w.admin, body), 201)
	return r.JSON(w.t), r
}

func ruleBody(kind, target string, ratio float64, add, min int) m {
	return m{"targetKind": kind, "targetId": target, "ratio": ratio, "add": add, "min": min}
}

func TestBOMTotals(t *testing.T) {
	w, tr := newBOMWorld(t)
	pid := w.projectDoc("6083", "23").ID
	pla := str(w.mkMaterial("PLA+", nil)["id"])
	alu := str(w.mkMaterial("6061", nil)["id"])
	w.status(w.patchItem(tr.p401, m{"materialId": pla}), 200)
	cp, _ := w.mkCustom("6083", "23", m{"name": "M3 screw", "brand": "Acme", "model": "S-3"})
	cid := str(cp["id"])

	// 0000 x2 -> 0200 (total 2), x3 -> 0400 (6), x2 -> 0401 (12).
	w.mkLine("6083", "23", tr.top, "item", tr.a200, 2)
	w.mkLine("6083", "23", tr.a200, "item", tr.a400, 3)
	w.mkLine("6083", "23", tr.a400, "item", tr.p401, 2)
	w.mkLine("6083", "23", tr.a200, "custom", cid, 3)
	// A partbook part used by 0400 (6) and directly by 0000 (1).
	w.insertLine(pid, tr.a400, "partbook", pbA, 1)
	w.insertLine(pid, tr.top, "partbook", pbA, 1)
	// 0300 is not used by 0000, so what it uses is needed 0 times.
	q := str(w.mkItem("6083", "23", "part", tr.a300, "Spacer")["id"])
	w.mkLine("6083", "23", tr.a300, "item", q, 4)

	items, purchased, body := w.totals("6083", "23")
	if len(items) != 5 {
		t.Fatalf("items: %v", items)
	}
	for _, code := range []string{"A-0100", "P-0001", "P-0201"} { // not top, not used
		if items[code] != nil {
			t.Errorf("%s is listed although nothing uses it", code)
		}
	}
	if items["A-0300"] != nil {
		t.Error("an assembly nothing uses is listed")
	}
	wantRow(t, items["A-0000"], 1, 0, "none")
	wantRow(t, items["A-0200"], 2, 0, "none")
	wantRow(t, items["A-0400"], 6, 0, "none")
	wantRow(t, items["P-0401"], 12, 0, "none")
	wantRow(t, items["P-0301"], 0, 0, "none")
	// Display data and the order of the list.
	if b := body["items"].([]any); b[0].(m)["code"] != "A-0000" || b[4].(m)["code"] != "P-0401" {
		t.Fatalf("order: %v", b)
	}
	p := items["P-0401"]
	if p["itemId"] != tr.p401 || p["name"] != "Plate" || p["type"] != "part" || p["partNumber"] != "6083-23-P-0401" ||
		p["revision"] != nil || str(p["material"]) != fmt.Sprintf("map[id:%s name:PLA+]", pla) {
		t.Fatalf("%v", p)
	}
	if items["A-0000"]["material"] != nil {
		t.Fatalf("assembly material: %v", items["A-0000"])
	}
	if len(purchased) != 2 || purchased[0]["kind"] != "partbook" || purchased[1]["kind"] != "custom" {
		t.Fatalf("purchased: %v", purchased)
	}
	wantRow(t, purchased[0], 7, 0, "none")
	if purchased[0]["id"] != pbA || purchased[0]["name"] != "" {
		t.Fatalf("%v", purchased[0])
	}
	wantRow(t, purchased[1], 6, 0, "none")
	if purchased[1]["id"] != cid || purchased[1]["name"] != "M3 screw" || purchased[1]["brand"] != "Acme" || purchased[1]["model"] != "S-3" {
		t.Fatalf("%v", purchased[1])
	}

	// The ETag and version are the draft version.
	r := w.status(w.do("GET", w.totalsPath("6083", "23"), w.admin, nil), 200)
	d, tag := w.draft("6083", "23")
	if etag(r) != tag || r.JSON(t)["version"] != d["version"] {
		t.Fatalf("totals %s, draft %s", etag(r), tag)
	}

	// A rule by material: 12 * 0.5 = 6.
	w.mkRule("6083", "23", ruleBody("material", pla, 0.5, 0, 1))
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 12, 6, "rule")
	// The override's spares beat the rule, even 0.
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 0}, apitest.Header("If-None-Match", "*")), 201)
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 12, 0, "override")
	// Without spares, a material override switches the rule: ceil(12*0.1)+1 = 3.
	w.mkRule("6083", "23", ruleBody("material", alu, 0.1, 1, 0))
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": alu}, apitest.IfMatch(`"1"`)), 200)
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 12, 3, "rule")
	if str(items["P-0401"]["material"]) != fmt.Sprintf("map[id:%s name:6061]", alu) {
		t.Fatalf("effective material: %v", items["P-0401"]["material"])
	}
	// The item itself still has its own material.
	if got := w.getItem(tr.p401).JSON(t)["material"].(m)["id"]; got != pla {
		t.Fatalf("item material changed to %v", got)
	}
	// An assembly has no override and no spares.
	w.code(w.putOverride("6083", "23", "item", tr.a200, m{"spares": 5}, apitest.Header("If-None-Match", "*")), 400, "invalid_request")
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["A-0200"], 2, 0, "none")
	// Custom parts: override only, 6 + 2.
	w.status(w.putOverride("6083", "23", "custom", cid, m{"spares": 2}, apitest.Header("If-None-Match", "*")), 201)
	_, purchased, _ = w.totals("6083", "23")
	wantRow(t, purchased[1], 6, 2, "override")
	// A partbook part without a category has no rule; an override works.
	w.status(w.putOverride("6083", "23", "partbook", pbA, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	_, purchased, _ = w.totals("6083", "23")
	wantRow(t, purchased[0], 7, 1, "override")

	// Deleting the rule of the effective material leaves 0 spares; the
	// override material stays.
	for _, ru := range w.status(w.do("GET", bomPath("6083", "23")+"/spare-rules", w.admin, nil), 200).JSON(t)["items"].([]any) {
		if ru.(m)["targetId"] == alu {
			w.status(w.do("DELETE", bomPath("6083", "23")+"/spare-rules/"+str(ru.(m)["id"]), w.admin, nil, apitest.IfMatch(`"1"`)), 204)
		}
	}
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 12, 0, "none")

	// Obsolete items still count.
	w.status(w.obsolete(tr.p401), 200)
	w.status(w.obsolete(tr.a400), 200)
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 12, 0, "none")
	wantRow(t, items["A-0400"], 6, 0, "none")

	// A project without a BOM: the top assembly alone, version 0.
	w.createProject("6083", "24", nil)
	items, purchased, body = w.totals("6083", "24")
	if len(items) != 1 || len(purchased) != 0 || body["version"] != float64(0) {
		t.Fatalf("%v %v %v", items, purchased, body)
	}
	wantRow(t, items["A-0000"], 1, 0, "none")
}

func TestBOMOverrides(t *testing.T) {
	w, tr := newBOMWorld(t)
	create := apitest.Header("If-None-Match", "*")
	pla := str(w.mkMaterial("PLA+", nil)["id"])
	alu := str(w.mkMaterial("6061", nil)["id"])
	old := str(w.mkMaterial("Old", nil)["id"])
	w.status(w.setMaterialStatus(old, "retired"), 200)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Bolt"})
	mb := str(w.mkItem("6083", "23", "multibody", tr.a200, "Blank")["id"])
	at := func(kind, id string) string { return overridePath("6083", "23", kind, id) }

	// Addressing and preconditions.
	w.code(w.putOverride("6083", "23", "thing", "x", m{"spares": 1}, create, apitest.InvalidRequest()), 404, "not_found")
	w.code(w.do("DELETE", at("thing", "x"), w.admin, nil, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 404, "not_found")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, apitest.IfMatch("*"), apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, apitest.Header("If-None-Match", `"1"`), apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, create, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, apitest.IfMatch(`"1"`)), 412, "version_conflict") // nothing to replace
	// A create with neither field is refused; so are unknown fields.
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{}, create), 400, "invalid_request")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": nil, "materialId": nil}, create), 400, "invalid_request")
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1, "note": "x"}, create, apitest.InvalidRequest()), 400, "invalid_request")
	w.wantDraftVersion("6083", "23", 1) // only the custom part so far

	// Targets.
	bad := func(r *apitest.Resp, field, code string) {
		t.Helper()
		w.code(r, 400, "invalid_request")
		if r.FieldErrors()[field] != code {
			t.Fatalf("want %s %s: %s", field, code, r.Body)
		}
	}
	bad(w.putOverride("6083", "23", "item", "nope", m{"spares": 1}, create), "targetId", "not_found")
	bad(w.putOverride("6083", "23", "item", mb, m{"spares": 1}, create), "targetId", "invalid")
	bad(w.putOverride("6083", "23", "custom", "nope", m{"spares": 1}, create), "targetId", "not_found")
	bad(w.putOverride("6083", "23", "partbook", "PB-1", m{"spares": 1}, create), "targetId", "invalid")
	bad(w.putOverride("6083", "23", "partbook", strings.ToUpper(pbA), m{"spares": 1}, create), "targetId", "invalid")
	bad(w.putOverride("6083", "23", "partbook", pbA[:23], m{"spares": 1}, create), "targetId", "invalid")
	// An item of another project is not found here.
	w.createProject("6083", "24", nil)
	other := str(w.mkItem("6083", "24", "part", w.topID("6083", "24"), "X")["id"])
	bad(w.putOverride("6083", "23", "item", other, m{"spares": 1}, create), "targetId", "not_found")
	// Assemblies have no override.
	bad(w.putOverride("6083", "23", "item", tr.a200, m{"spares": 1}, create), "targetId", "invalid")
	bad(w.putOverride("6083", "23", "item", tr.a200, m{"materialId": pla}, create), "targetId", "invalid")
	// materialId is for parts, and must be an active material.
	bad(w.putOverride("6083", "23", "custom", str(cp["id"]), m{"materialId": pla}, create), "materialId", "invalid")
	bad(w.putOverride("6083", "23", "partbook", pbA, m{"materialId": pla}, create), "materialId", "invalid")
	bad(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": "nope"}, create), "materialId", "not_found")
	bad(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": old}, create), "materialId", "invalid")
	bad(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": ""}, create), "materialId", "invalid")
	// spares: 0 to 9999, whole numbers.
	for _, v := range []any{-1, 10000, 1.5, "3"} {
		w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": v}, create, apitest.InvalidRequest()), 400, "invalid_request")
	}
	w.wantDraftVersion("6083", "23", 1)

	// Create.
	r := w.status(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": pla, "spares": 9999}, create), 201)
	ov := r.JSON(t)
	if etag(r) != `"1"` || r.Header.Get("Location") != "/api/v1/projects/6083/23/bom/overrides/item/"+tr.p401 ||
		ov["targetKind"] != "item" || ov["targetId"] != tr.p401 || ov["materialId"] != pla || ov["spares"] != float64(9999) || ov["version"] != float64(1) {
		t.Fatalf("%v %v", r.Header, ov)
	}
	w.wantDraftVersion("6083", "23", 2)
	// The same again is create-only: 412, and nothing is written.
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, create), 412, "version_conflict")
	w.wantDraftVersion("6083", "23", 2)
	second := str(w.mkItem("6083", "23", "part", tr.a200, "Second")["id"])
	w.status(w.putOverride("6083", "23", "item", second, m{"spares": 0}, create), 201)
	w.status(w.putOverride("6083", "23", "custom", str(cp["id"]), m{"spares": 1}, create), 201)
	w.status(w.putOverride("6083", "23", "partbook", pbA, m{"spares": 1}, create), 201)
	list := w.status(w.do("GET", bomPath("6083", "23")+"/overrides", w.admin, nil), 200).JSON(t)["items"].([]any)
	if len(list) != 4 || list[0].(m)["targetId"] != tr.p401 || list[3].(m)["targetKind"] != "partbook" {
		t.Fatalf("%v", list)
	}
	// Another project has none.
	if l := w.status(w.do("GET", bomPath("6083", "24")+"/overrides", w.admin, nil), 200).JSON(t)["items"].([]any); len(l) != 0 {
		t.Fatalf("%v", l)
	}

	// Replace: the body is the whole override.
	w.code(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 2}, apitest.IfMatch(`"7"`)), 412, "version_conflict")
	r = w.status(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": alu}, apitest.IfMatch(`"1"`)), 200)
	ov = r.JSON(t)
	if etag(r) != `"2"` || ov["materialId"] != alu || ov["spares"] != nil || ov["version"] != float64(2) {
		t.Fatalf("%v %v", r.Header, ov)
	}
	v := draftVersion(t, w)
	// Nothing changes: same ETag, no bump.
	r = w.status(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": alu}, apitest.IfMatch(`"2"`)), 200)
	if etag(r) != `"2"` || draftVersion(t, w) != v {
		t.Fatalf("no-op write: %s", etag(r))
	}
	// Retiring the current material does not break the override: sending it
	// again is accepted, a different retired one is not.
	w.status(w.setMaterialStatus(alu, "retired"), 200)
	r = w.status(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": alu, "spares": 3}, apitest.IfMatch(`"2"`)), 200)
	if etag(r) != `"3"` || r.JSON(t)["spares"] != float64(3) {
		t.Fatalf("%v", r.Header)
	}
	bad(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": old}, apitest.IfMatch(`"3"`)), "materialId", "invalid")

	// Replacing with neither field deletes the override.
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{}, apitest.IfMatch(`"3"`)), 204)
	w.code(w.do("DELETE", at("item", tr.p401), w.admin, nil, apitest.IfMatch(`"3"`)), 404, "not_found")
	list = w.status(w.do("GET", bomPath("6083", "23")+"/overrides", w.admin, nil), 200).JSON(t)["items"].([]any)
	if len(list) == 3 {
		for _, o := range list {
			if o.(m)["targetId"] == tr.p401 {
				t.Fatalf("still there: %v", list)
			}
		}
	} else {
		t.Fatalf("%v", list)
	}
	// It can be created again, from version 1.
	r = w.status(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 4}, create), 201)
	if etag(r) != `"1"` {
		t.Fatalf("%s", etag(r))
	}
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{"spares": nil, "materialId": nil}, apitest.IfMatch(`"1"`)), 204)

	// DELETE.
	w.code(w.do("DELETE", at("item", second), w.admin, nil, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("DELETE", at("item", second), w.admin, nil, apitest.IfMatch(`"9"`)), 412, "version_conflict")
	before := draftVersion(t, w)
	w.status(w.do("DELETE", at("item", second), w.admin, nil, apitest.IfMatch(`"1"`)), 204)
	if draftVersion(t, w) != before+1 {
		t.Fatal("delete did not bump the draft")
	}
	w.code(w.do("DELETE", at("item", second), w.admin, nil, apitest.IfMatch(`"1"`)), 404, "not_found")
}

func draftVersion(t *testing.T, w *world) float64 {
	t.Helper()
	d, _ := w.draft("6083", "23")
	return d["version"].(float64)
}

func TestBOMSpareRules(t *testing.T) {
	w, tr := newBOMWorld(t)
	pla := str(w.mkMaterial("PLA+", nil)["id"])
	alu := str(w.mkMaterial("6061", nil)["id"])
	old := str(w.mkMaterial("Old", nil)["id"])
	w.status(w.setMaterialStatus(old, "retired"), 200)
	rp := bomPath("6083", "23") + "/spare-rules"
	bad := func(body m, field, code string) {
		t.Helper()
		r := w.code(w.do("POST", rp, w.admin, body, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()[field] != code {
			t.Fatalf("%v: want %s %s: %s", body, field, code, r.Body)
		}
	}
	good := func() m { return ruleBody("material", pla, 0.5, 0, 1) }
	with := func(k string, v any) m {
		b := good()
		b[k] = v
		return b
	}

	// Validation.
	bad(with("ratio", "0.5"), "ratio", "invalid")
	bad(with("ratio", nil), "ratio", "required")
	bad(with("ratio", -0.01), "ratio", "out_of_range")
	bad(with("ratio", 10.01), "ratio", "out_of_range")
	bad(with("ratio", 11), "ratio", "out_of_range")
	bad(with("ratio", true), "ratio", "invalid")
	bad(with("add", -1), "add", "out_of_range")
	bad(with("add", 10000), "add", "out_of_range")
	bad(with("min", 10000), "min", "out_of_range")
	bad(with("min", 1.5), "min", "invalid")
	bad(with("targetKind", "category"), "targetKind", "invalid")
	bad(with("targetId", ""), "targetId", "required")
	bad(with("extra", 1), "extra", "unknown_field")
	bad(m{}, "targetKind", "required")
	bad(m{}, "ratio", "required")
	bad(m{}, "add", "required")
	bad(m{}, "min", "required")
	// More than two decimals is never rounded, whatever the notation.
	for _, lit := range []string{"0.001", "0.555", "1.005", "9.999", "0.5001", "1e-3", "0.0000000000000000001"} {
		body := fmt.Sprintf(`{"targetKind":"material","targetId":%q,"ratio":%s,"add":0,"min":0}`, pla, lit)
		r := w.code(w.do("POST", rp, w.admin, nil, apitest.RawBody([]byte(body))), 400, "invalid_request")
		if r.FieldErrors()["ratio"] != "invalid" {
			t.Fatalf("%s: %s", lit, r.Body)
		}
	}
	// Targets.
	r := w.code(w.do("POST", rp, w.admin, ruleBody("material", "nope", 1, 0, 0)), 400, "invalid_request")
	if r.FieldErrors()["targetId"] != "not_found" {
		t.Fatalf("%s", r.Body)
	}
	r = w.code(w.do("POST", rp, w.admin, ruleBody("material", old, 1, 0, 0)), 400, "invalid_request")
	if r.FieldErrors()["targetId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
	r = w.code(w.do("POST", rp, w.admin, ruleBody("partbookCategory", "Bearings", 1, 0, 0)), 400, "invalid_request")
	if r.FieldErrors()["targetId"] != "invalid" {
		t.Fatalf("%s", r.Body)
	}
	// A well-formed category cannot be confirmed without partbook.
	w.code(w.do("POST", rp, w.admin, ruleBody("partbookCategory", pbA, 1, 0, 0)), 503, "upstream_unavailable")
	w.wantDraftVersion("6083", "23", 0)

	// Create: ratios are read and written exactly.
	for lit, want := range map[string]string{"0.5": "0.5", "0.50": "0.5", "1": "1", "1.0": "1", "0.05": "0.05", "0.07": "0.07", "10": "10", "0": "0", "5e-1": "0.5", "1.25": "1.25"} {
		mat := str(w.mkMaterial("Mat "+lit, nil)["id"])
		body := fmt.Sprintf(`{"targetKind":"material","targetId":%q,"ratio":%s,"add":3,"min":2}`, mat, lit)
		r := w.status(w.do("POST", rp, w.admin, nil, apitest.RawBody([]byte(body))), 201)
		if !strings.Contains(string(r.Body), `"ratio":`+want+",") {
			t.Fatalf("%s: %s", lit, r.Body)
		}
	}
	rule, r := w.mkRule("6083", "23", good())
	if etag(r) != `"1"` || r.Header.Get("Location") != "/api/v1/projects/6083/23/bom/spare-rules/"+str(rule["id"]) ||
		rule["targetKind"] != "material" || rule["targetId"] != pla || rule["ratio"] != 0.5 || rule["add"] != float64(0) ||
		rule["min"] != float64(1) || rule["version"] != float64(1) {
		t.Fatalf("%v %v", r.Header, rule)
	}
	before := draftVersion(t, w)
	w.code(w.do("POST", rp, w.admin, good()), 409, "rule_exists")
	if draftVersion(t, w) != before {
		t.Fatal("a refused rule bumped the draft")
	}
	list := w.status(w.do("GET", rp, w.admin, nil), 200).JSON(t)["items"].([]any)
	if len(list) != 11 {
		t.Fatalf("%d rules", len(list))
	}
	// Another project has none, and may use the same material.
	w.createProject("6083", "24", nil)
	if l := w.status(w.do("GET", bomPath("6083", "24")+"/spare-rules", w.admin, nil), 200).JSON(t)["items"].([]any); len(l) != 0 {
		t.Fatalf("%v", l)
	}
	w.status(w.do("POST", bomPath("6083", "24")+"/spare-rules", w.admin, good()), 201)

	// The rule applies; retiring its material does not stop it.
	w.mkLine("6083", "23", tr.a200, "item", tr.p401, 3)
	w.status(w.patchItem(tr.p401, m{"materialId": pla}), 200)
	w.mkLine("6083", "23", tr.top, "item", tr.a200, 1)
	items, _, _ := w.totals("6083", "23")
	wantRow(t, items["P-0401"], 3, 2, "rule") // ceil(1.5)
	w.status(w.setMaterialStatus(pla, "retired"), 200)
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 3, 2, "rule")

	// Update: ratio, add and min only.
	id := str(rule["id"])
	rl := rp + "/" + id
	w.code(w.do("PATCH", rl, w.admin, m{"ratio": 1}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("PATCH", rl, w.admin, m{"ratio": 1}, apitest.IfMatch(`"4"`)), 412, "version_conflict")
	for _, body := range []m{{"targetId": alu}, {"targetKind": "partbookCategory"}} {
		w.code(w.do("PATCH", rl, w.admin, body, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 400, "invalid_request")
	}
	for _, body := range []string{`{"ratio":0.001}`, `{"ratio":"1"}`, `{"ratio":11}`, `{"add":10000}`, `{"min":-1}`} {
		w.code(w.do("PATCH", rl, w.admin, nil, apitest.IfMatch(`"1"`), apitest.RawBody([]byte(body))), 400, "invalid_request")
	}
	r = w.status(w.do("PATCH", rl, w.admin, m{"ratio": 0.3, "add": 1}, apitest.IfMatch(`"1"`)), 200)
	up := r.JSON(t)
	if etag(r) != `"2"` || up["ratio"] != 0.3 || up["add"] != float64(1) || up["min"] != float64(1) || up["version"] != float64(2) {
		t.Fatalf("%v %v", r.Header, up)
	}
	before = draftVersion(t, w)
	r = w.status(w.do("PATCH", rl, w.admin, m{"ratio": 0.3, "add": 1, "min": 1}, apitest.IfMatch(`"2"`)), 200)
	if etag(r) != `"2"` || draftVersion(t, w) != before {
		t.Fatalf("no-op write: %s", etag(r))
	}
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 3, 2, "rule") // max(1, ceil(0.9)+1)
	w.code(w.do("PATCH", rp+"/nope", w.admin, m{"ratio": 1}, apitest.IfMatch(`"1"`)), 404, "not_found")
	// A rule of another project is not found here.
	w.code(w.do("PATCH", bomPath("6083", "24")+"/spare-rules/"+id, w.admin, m{"ratio": 1}, apitest.IfMatch(`"1"`)), 404, "not_found")

	// Delete.
	w.code(w.do("DELETE", rl, w.admin, nil, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("DELETE", rl, w.admin, nil, apitest.IfMatch(`"1"`)), 412, "version_conflict")
	w.status(w.do("DELETE", rl, w.admin, nil, apitest.IfMatch(`"2"`)), 204)
	w.code(w.do("DELETE", rl, w.admin, nil, apitest.IfMatch(`"2"`)), 404, "not_found")
	items, _, _ = w.totals("6083", "23")
	wantRow(t, items["P-0401"], 3, 0, "none")
	// A deleted target can have a rule again (the material was retired above,
	// so this uses another one).
	w.mkRule("6083", "23", ruleBody("material", alu, 0.5, 0, 1))

	// Audit log.
	if n := len(w.auditLines(`"action":"spare_rule_create"`, `"objectType":"spare_rule"`)); n != 13 {
		t.Fatalf("spare_rule_create lines: %d", n)
	}
	ul := w.auditLines(`"action":"spare_rule_update"`)
	if len(ul) != 1 || !strings.Contains(ul[0], id) || !strings.Contains(ul[0], `"actor":"root"`) ||
		!strings.Contains(ul[0], `"field":"ratio","from":0.5,"to":0.3`) || !strings.Contains(ul[0], `"field":"add","from":0,"to":1`) ||
		strings.Contains(ul[0], `"field":"min"`) {
		t.Fatalf("%v", ul)
	}
	dl := w.auditLines(`"action":"spare_rule_delete"`)
	if len(dl) != 1 || !strings.Contains(dl[0], id) || !strings.Contains(dl[0], `"field":"ratio","from":0.3,"to":null`) {
		t.Fatalf("%v", dl)
	}
}

func TestBOMTotalsPermissions(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "23", nil) // private
	w.createProject("6083", "pub", m{"visibility": "public"})
	tr := w.buildTree("6083", "23")
	viewer, editor, stranger := w.signIn("v"), w.signIn("e"), w.signIn("s")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.bind("/projects/6083/23", "user", "e", "editor")
	pla := str(w.mkMaterial("PLA+", nil)["id"])
	w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	rule, _ := w.mkRule("6083", "23", ruleBody("material", pla, 1, 0, 0))
	op := overridePath("6083", "23", "item", tr.p401)
	rp := bomPath("6083", "23") + "/spare-rules"

	paths := []string{w.totalsPath("6083", "23"), bomPath("6083", "23") + "/overrides", rp}
	for _, tok := range []string{viewer, editor, w.admin} {
		for _, p := range paths {
			w.status(w.do("GET", p, tok, nil), 200)
		}
	}
	// A viewer cannot write.
	w.code(w.do("PUT", op, viewer, m{"spares": 2}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("PUT", overridePath("6083", "23", "item", tr.a200), viewer, m{"spares": 2}, apitest.Header("If-None-Match", "*")), 403, "forbidden")
	w.code(w.do("DELETE", op, viewer, nil, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("POST", rp, viewer, ruleBody("material", pla, 1, 0, 0)), 403, "forbidden")
	w.code(w.do("PATCH", rp+"/"+str(rule["id"]), viewer, m{"ratio": 2}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("DELETE", rp+"/"+str(rule["id"]), viewer, nil, apitest.IfMatch(`"1"`)), 403, "forbidden")
	// An editor can.
	w.status(w.do("PUT", op, editor, m{"spares": 2}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.do("PATCH", rp+"/"+str(rule["id"]), editor, m{"ratio": 2}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.do("DELETE", rp+"/"+str(rule["id"]), editor, nil, apitest.IfMatch(`"2"`)), 204)
	w.status(w.do("DELETE", op, editor, nil, apitest.IfMatch(`"2"`)), 204)

	// A private project does not exist for a stranger; anonymous gets 401.
	for _, c := range [][2]string{{"GET", paths[0]}, {"GET", paths[1]}, {"GET", paths[2]}} {
		w.code(w.do(c[0], c[1], stranger, nil), 404, "not_found")
		w.code(w.do(c[0], c[1], "", nil), 401, "unauthenticated")
	}
	w.code(w.do("PUT", op, stranger, m{"spares": 2}, apitest.Header("If-None-Match", "*")), 404, "not_found")
	w.code(w.do("DELETE", op, stranger, nil, apitest.IfMatch(`"1"`)), 404, "not_found")
	w.code(w.do("POST", rp, stranger, ruleBody("material", pla, 1, 0, 0)), 404, "not_found")
	w.code(w.do("GET", w.totalsPath("6083", "missing"), stranger, nil), 404, "not_found")

	// A public project is readable by anyone and writable by nobody who is
	// not bound.
	for _, tok := range []string{"", stranger} {
		w.status(w.do("GET", w.totalsPath("6083", "pub"), tok, nil), 200)
		w.status(w.do("GET", bomPath("6083", "pub")+"/overrides", tok, nil), 200)
		w.status(w.do("GET", bomPath("6083", "pub")+"/spare-rules", tok, nil), 200)
	}
	pubTop := w.topID("6083", "pub")
	pop := overridePath("6083", "pub", "item", pubTop)
	w.code(w.do("PUT", pop, "", m{"spares": 1}, apitest.Header("If-None-Match", "*")), 401, "unauthenticated")
	w.code(w.do("PUT", pop, stranger, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 403, "forbidden")
	w.code(w.do("POST", bomPath("6083", "pub")+"/spare-rules", stranger, ruleBody("material", pla, 1, 0, 0)), 403, "forbidden")
}

func TestBOMTotalsPerformance500Lines(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	pid := w.projectDoc("6083", "23").ID
	top := w.topID("6083", "23")
	pla := str(w.mkMaterial("PLA+", nil)["id"])

	// 10 assemblies of 10 parts under the top assembly: 10 + 100 lines from the
	// top, 100 lines from the assemblies to their parts, 290 lines to partbook
	// and custom parts = 500 lines.
	var asms [][]string
	var parts []string
	for i := 0; i < 10; i++ {
		a := str(w.mkItem("6083", "23", "assembly", top, fmt.Sprintf("Asm %d", i))["id"])
		row := []string{a}
		for j := 0; j < 10; j++ {
			p := w.mkItem("6083", "23", "part", a, fmt.Sprintf("Part %d-%d", i, j))
			row = append(row, str(p["id"]))
		}
		asms = append(asms, row)
		parts = append(parts, row[1:]...)
	}
	var customs []string
	for i := 0; i < 10; i++ {
		c, _ := w.mkCustom("6083", "23", m{"name": fmt.Sprintf("Custom %d", i)})
		customs = append(customs, str(c["id"]))
	}
	n := 0
	add := func(parent, kind, child string, qty int) {
		w.insertLine(pid, parent, kind, child, qty)
		n++
	}
	for _, row := range asms {
		add(top, "item", row[0], 2)
		for _, p := range row[1:] {
			add(top, "item", p, 1)
			add(row[0], "item", p, 3)
		}
		for j := 0; j < 29 && n < 500; j++ {
			if j < 10 {
				add(row[0], "custom", customs[j], 2)
			} else {
				add(row[0], "partbook", fmt.Sprintf("%024x", j), 2)
			}
		}
	}
	for n < 500 {
		add(top, "partbook", fmt.Sprintf("%024x", 1000+n), 1)
	}
	if n != 500 {
		t.Fatalf("%d lines", n)
	}
	w.mkRule("6083", "23", ruleBody("material", pla, 0.2, 1, 1))
	for _, id := range parts[:30] {
		w.status(w.putOverride("6083", "23", "item", id, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	}
	// A draft version for the ETag.
	w.mkCustom("6083", "23", m{"name": "Last"})

	// The contract: one validated call.
	items, purchased, _ := w.totals("6083", "23")
	if len(items) != 111 || len(purchased) != 29 {
		t.Fatalf("%d items, %d purchased", len(items), len(purchased))
	}
	// The timing: straight to the handler, best of a few.
	best := time.Hour
	for i := 0; i < 5; i++ {
		start := time.Now()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "http://example.test/api/v1"+w.totalsPath("6083", "23"), nil)
		req.Header.Set("Authorization", "Bearer "+w.admin)
		w.env.Handler.ServeHTTP(rec, req)
		d := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		best = min(best, d)
	}
	t.Logf("GET totals with 500 lines: best of 5 = %v", best)
	if !raceEnabled && best > 200*time.Millisecond {
		t.Fatalf("totals took %v, want at most 200ms", best)
	}
}
