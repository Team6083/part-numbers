package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

const (
	catBearing = "aaaaaaaaaaaaaaaaaaaaaaaa"
	catFlange  = "bbbbbbbbbbbbbbbbbbbbbbbb"
	companyNSK = "cccccccccccccccccccccccc"
	pbGone     = "dddddddddddddddddddddddd"
)

// newPartbookWorld is newBOMWorld with a fake partbook holding pbA (a flange
// bearing, in a subcategory of bearings) and pbB (a plain bearing).
func newPartbookWorld(t *testing.T, env map[string]string) (*world, xxyyTree) {
	t.Helper()
	e := apitest.New(t, apitest.WithPartbook(), apitest.WithEnv(env))
	w := &world{t: t, env: e, admin: e.AdminToken(t, "root")}
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	pb := e.Partbook
	pb.AddCategory(catBearing)
	pb.AddCategory(catFlange, catBearing)
	pb.AddCompany(companyNSK, "NSK")
	pb.PutPart(testutil.FakePart{
		ID: pbA, Name: "Flange bearing", CategoryID: catFlange,
		Parameters: []testutil.FakeParameter{{Name: "Bore", Value: "8", Unit: "mm"}},
		Suppliers:  []testutil.FakeSupplierPart{{ID: "s1", CompanyID: companyNSK, SKU: "SKU-608", ManufacturerPartID: "m1"}},
	},
		testutil.FakeManufacturerPart{ID: "m1", CompanyID: companyNSK, MPN: "F-608"},
		testutil.FakeManufacturerPart{ID: "m2", CompanyID: companyNSK, MPN: "F-609"})
	pb.PutPart(testutil.FakePart{ID: pbB, Name: "Plain bearing", CategoryID: catBearing})
	return w, w.buildTree("6083", "23")
}

func (w *world) lines(org, proj string) []m {
	w.t.Helper()
	var out []m
	for _, l := range w.status(w.do("GET", bomPath(org, proj)+"/lines", w.admin, nil), 200).JSON(w.t)["items"].([]any) {
		out = append(out, l.(m))
	}
	return out
}

func (w *world) refresh(token string) *apitest.Resp {
	w.t.Helper()
	return w.do("POST", bomPath("6083", "23")+"/partbook-refresh", token, nil)
}

func (w *world) search(token, query string, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	return w.do("GET", "/partbook/parts"+query, token, nil, opts...)
}

func (w *world) link(customID, tag, partbookID string) *apitest.Resp {
	w.t.Helper()
	var opts []apitest.CallOption
	if tag == "" {
		opts = append(opts, apitest.InvalidRequest())
	} else {
		opts = append(opts, apitest.IfMatch(tag))
	}
	return w.do("POST", bomPath("6083", "23")+"/custom-parts/"+customID+"/link", w.admin, m{"partbookId": partbookID}, opts...)
}

func (w *world) cacheRow(id string) store.PartbookPart {
	w.t.Helper()
	var p store.PartbookPart
	if err := w.env.Store.PartbookCache().FindOne(w.t.Context(), bson.M{"partbookId": id}).Decode(&p); err != nil {
		w.t.Fatal(err)
	}
	return p
}

// wantDetails checks the part object of pbA on something that shows it, and
// that brand and model are gone.
func wantDetails(t *testing.T, v m, status string) {
	t.Helper()
	part, ok := v["part"].(m)
	if !ok || v["brand"] != nil || v["model"] != nil {
		t.Fatalf("%v", v)
	}
	mps, sps, params := part["manufacturerParts"].([]any), part["supplierParts"].([]any), part["parameters"].([]any)
	if part["name"] != "Flange bearing" || part["status"] != status || part["fetchedAt"] == nil || len(mps) != 2 ||
		mps[0].(m)["mpn"] != "F-608" || mps[1].(m)["company"] != "NSK" || len(sps) != 1 || sps[0].(m)["sku"] != "SKU-608" ||
		str(params) != str([]any{m{"name": "Bore", "value": "8", "unit": "mm"}}) || str(part["category"]) != str([]any{catBearing, catFlange}) {
		t.Fatalf("%v", part)
	}
}

func fieldError(t *testing.T, r *apitest.Resp, field, code string) {
	t.Helper()
	if r.Status != 400 || r.FieldErrors()[field] != code {
		t.Fatalf("want 400 %s %s, got %d %s", field, code, r.Status, r.Body)
	}
}

func TestBOMPartbookLines(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)

	line, _ := w.mkLine("6083", "23", tr.a200, "partbook", pbA, 2)
	child := line["child"].(m)
	wantDetails(t, child, "active")
	if child["name"] != "Flange bearing" || child["status"] != "active" || child["categoryId"] != catFlange {
		t.Fatalf("child %v", child)
	}
	row := w.cacheRow(pbA)
	if str(row.CategoryPath) != str([]string{catBearing, catFlange}) || row.Version != 1 || row.FetchedAt.IsZero() {
		t.Fatalf("%+v", row)
	}
	// A second line of the same part reads partbook again.
	w.mkLine("6083", "23", tr.a400, "partbook", pbA, 1)
	if w.cacheRow(pbA).Version != 2 || w.env.Partbook.Calls("/parts/"+pbA) != 2 {
		t.Fatal("the cache was not refreshed")
	}
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbA, 1)), 409, "line_exists")
	fieldError(t, w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbGone, 1)), "childId", "not_found")
	fieldError(t, w.addLine("6083", "23", lineBody(tr.a200, "partbook", "PB-1", 1)), "childId", "invalid")
	if n := w.env.Issuer.TokenRequests(); n != 1 {
		t.Fatalf("%d token requests", n)
	}

	// Reads never call partbook.
	w.env.Partbook.Fail(500)
	wantDetails(t, w.lines("6083", "23")[0]["child"].(m), "active")
	_, purchased, _ := w.totals("6083", "23")
	p := purchased[0]
	if p["name"] != "Flange bearing" || p["status"] != "active" || p["categoryId"] != catFlange {
		t.Fatalf("%v", p)
	}
	wantDetails(t, p, "active")
	// Two adds; the refused duplicate never got that far.
	if w.env.Partbook.Calls("/parts/"+pbA) != 2 {
		t.Fatal("a read called partbook")
	}
}

func TestBOMPartbookOutage(t *testing.T) {
	w, tr := newPartbookWorld(t, map[string]string{"PARTBOOK_TIMEOUT": "500ms"})
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 1)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Screw"})
	rules := bomPath("6083", "23") + "/spare-rules"

	check := func(status int, code string) {
		t.Helper()
		before, _ := w.draft("6083", "23")
		w.code(w.addLine("6083", "23", lineBody(tr.a400, "partbook", pbB, 1)), status, code)
		w.code(w.link(str(cp["id"]), `"1"`, pbB), status, code)
		w.code(w.refresh(w.admin), status, code)
		w.code(w.search(w.admin, "?q=bearing"), status, code)
		w.code(w.do("POST", rules, w.admin, ruleBody("partbookCategory", catBearing, 1, 0, 0)), status, code)
		after, _ := w.draft("6083", "23")
		if after["version"] != before["version"] {
			t.Fatal("a failed operation changed the draft")
		}
		w.lines("6083", "23")
		w.totals("6083", "23")
	}
	w.env.Partbook.Fail(500)
	check(503, "upstream_unavailable")
	w.env.Partbook.Fail(0)
	w.env.Partbook.Slow(2 * time.Second)
	check(504, "upstream_timeout")
	w.mkLine("6083", "23", tr.a200, "item", tr.a400, 1)
}

func TestBOMPartbookLineLocalChecksFirst(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 1)
	w.env.Partbook.Fail(500)
	calls := w.env.Partbook.Calls("/parts/" + pbB)

	invalid := apitest.InvalidRequest()
	fieldError(t, w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbB, 0), invalid), "quantity", "out_of_range")
	fieldError(t, w.addLine("6083", "23", lineBody(tr.a200, "partbook", "PB-1", 1)), "childId", "invalid")
	fieldError(t, w.addLine("6083", "23", m{"parentItemId": tr.a200, "childKind": "partbook", "childId": pbB,
		"quantity": 1, "note": strings.Repeat("n", 501)}, invalid), "note", "too_long")
	fieldError(t, w.addLine("6083", "23", lineBody("nope", "partbook", pbB, 1)), "parentItemId", "not_found")
	fieldError(t, w.addLine("6083", "23", lineBody(tr.p401, "partbook", pbB, 1)), "parentItemId", "invalid")
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbA, 1)), 409, "line_exists")
	if got := w.env.Partbook.Calls("/parts/" + pbB); got != calls || w.env.Partbook.Calls("/parts/"+pbA) != 1 {
		t.Fatal("an invalid request reached partbook")
	}
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbB, 1)), 503, "upstream_unavailable")
	w.wantDraftVersion("6083", "23", 1)
}

func TestBOMPartbookRejectedRequest(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 1)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Screw"})
	_, tag := w.draft("6083", "23")
	w.env.Partbook.Fail(400)
	for _, r := range []*apitest.Resp{
		w.addLine("6083", "23", lineBody(tr.a400, "partbook", pbB, 1)),
		w.link(str(cp["id"]), `"1"`, pbB),
		w.refresh(w.admin),
		w.search(w.admin, "?q=typed-by-user"),
		w.do("POST", bomPath("6083", "23")+"/spare-rules", w.admin, ruleBody("partbookCategory", catBearing, 1, 0, 0)),
		w.do("POST", bomPath("6083", "23")+"/releases", w.admin, m{}, apitest.IfMatch(tag)),
	} {
		w.code(r, 500, "internal_error")
	}
	if _, after := w.draft("6083", "23"); after != tag {
		t.Fatal("a failed operation changed the draft")
	}
	var logged []string
	for _, l := range strings.Split(w.env.Logs.String(), "\n") {
		if strings.Contains(l, "partbook rejected our request") {
			logged = append(logged, l)
		}
	}
	all := strings.Join(logged, "\n")
	if len(logged) != 6 || !strings.Contains(logged[0], `"level":"ERROR"`) ||
		!strings.Contains(all, "GET /api/v1/parts/"+pbB+": status 400") {
		t.Fatalf("%d lines: %s", len(logged), all)
	}
	if strings.Contains(all, "eyJ") || strings.Contains(all, "typed-by-user") {
		t.Fatalf("leak: %s", all)
	}
}

func TestBOMPartbookForwardsRequestID(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	check := func(from int, id string) int {
		t.Helper()
		ids := w.env.Partbook.RequestIDs()
		if id == "" || len(ids) <= from {
			t.Fatalf("id %q, %d calls after %d", id, len(ids), from)
		}
		for _, got := range ids[from:] {
			if got != id {
				t.Fatalf("partbook got request id %q, want %q", got, id)
			}
		}
		return len(ids)
	}
	// The caller's id, also on the token request it causes.
	w.status(w.do("POST", bomPath("6083", "23")+"/lines", w.admin, lineBody(tr.a200, "partbook", pbA, 1),
		apitest.Header("X-Request-ID", "caller-id-1")), 201)
	n := check(0, "caller-id-1")
	if got := w.env.Issuer.TokenRequestID(); got != "caller-id-1" {
		t.Fatalf("token request id %q", got)
	}
	// An id the service made itself.
	r := w.status(w.search(w.admin, "?q=bear"), 200)
	check(n, r.Header.Get("X-Request-ID"))
}

func TestBOMPartbookTokenFailure(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	w.env.Issuer.SetTokenFail(true)
	w.code(w.addLine("6083", "23", lineBody(tr.a200, "partbook", pbA, 1)), 503, "upstream_unavailable")
	w.env.Issuer.SetTokenFail(false)
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 1)
	logs := w.env.Logs.String()
	if strings.Contains(logs, testutil.ServiceClientSecret) || strings.Contains(logs, "eyJ") {
		t.Fatal("a credential was logged")
	}
}

func TestBOMPartbookNotConfigured(t *testing.T) {
	w, _ := newBOMWorld(t)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Screw"})
	w.code(w.link(str(cp["id"]), `"1"`, pbA), 503, "upstream_unavailable")
	w.code(w.refresh(w.admin), 503, "upstream_unavailable")
	w.code(w.search(w.admin, "?q=x"), 503, "upstream_unavailable")
}

// A row cached before the details existed shows its brand and model until the
// part is read again.
func TestBOMPartbookOldCacheRow(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	w.mkLine("6083", "23", tr.top, "partbook", pbA, 1)
	if _, err := w.env.Store.PartbookCache().UpdateOne(t.Context(), bson.M{"partbookId": pbA},
		bson.M{"$unset": bson.M{"part": ""}, "$set": bson.M{"brand": "NSK", "model": "F-608"}}); err != nil {
		t.Fatal(err)
	}
	old := func(v m) {
		t.Helper()
		if _, ok := v["part"]; ok || v["brand"] != "NSK" || v["model"] != "F-608" {
			t.Fatalf("%v", v)
		}
	}
	old(w.lines("6083", "23")[0]["child"].(m))
	_, purchased, _ := w.totals("6083", "23")
	old(purchased[0])

	// Gone in partbook: nothing newer can be read, so it is released as is.
	part, mps := testutil.FakePart{ID: pbA, Name: "Flange bearing", CategoryID: catFlange}, testutil.FakeManufacturerPart{CompanyID: companyNSK, MPN: "F-608"}
	w.env.Partbook.DeletePart(pbA)
	snap := w.status(w.releaseNow(), 201).JSON(t)["snapshot"].(m)
	old(snap["purchased"].([]any)[0].(m))
	old(snap["totals"].(m)["purchased"].([]any)[0].(m))

	w.env.Partbook.PutPart(part, mps)
	w.status(w.refresh(w.admin), 200)
	if v := w.lines("6083", "23")[0]["child"].(m); v["part"] == nil || v["brand"] != nil || v["model"] != nil {
		t.Fatalf("%v", v)
	}
	// The release keeps what it was made with.
	snap = w.status(w.do("GET", releasesPath("6083", "23")+"/1", w.admin, nil), 200).JSON(t)["snapshot"].(m)
	old(snap["purchased"].([]any)[0].(m))
}

// A row that has both was last written by an older version, which leaves part
// alone: part is outdated and must not be shown.
func TestBOMPartbookRowFromOlderVersion(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	w.mkLine("6083", "23", tr.top, "partbook", pbA, 1)
	if _, err := w.env.Store.PartbookCache().UpdateOne(t.Context(), bson.M{"partbookId": pbA},
		bson.M{"$set": bson.M{"name": "Renamed", "brand": "SKF", "model": "NEW"}}); err != nil {
		t.Fatal(err)
	}
	_, purchased, _ := w.totals("6083", "23")
	for _, v := range []m{w.lines("6083", "23")[0]["child"].(m), purchased[0]} {
		if _, ok := v["part"]; ok || v["name"] != "Renamed" || v["brand"] != "SKF" || v["model"] != "NEW" {
			t.Fatalf("%v", v)
		}
	}
	w.status(w.refresh(w.admin), 200)
	wantDetails(t, w.lines("6083", "23")[0]["child"].(m), "active")
}

func TestBOMPartbookRefreshAndMissing(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	r := w.status(w.refresh(w.admin), 200)
	if r.JSON(t)["updated"] != float64(0) || w.env.Issuer.TokenRequests() != 0 {
		t.Fatalf("%s", r.Body)
	}
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 1)
	w.mkLine("6083", "23", tr.a400, "partbook", pbA, 1)
	w.mkLine("6083", "23", tr.a200, "partbook", pbB, 1)
	// An override for a part partbook never had is skipped.
	w.status(w.putOverride("6083", "23", "partbook", pbGone, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	_, tag := w.draft("6083", "23")
	companyReads := w.env.Partbook.Calls("/companies/" + companyNSK)
	categoryReads := w.env.Partbook.Calls("/categories/" + catBearing)

	w.env.Partbook.PutPart(testutil.FakePart{ID: pbB, Name: "Plain bearing 2", CategoryID: catBearing, Status: "inactive"},
		testutil.FakeManufacturerPart{CompanyID: companyNSK, MPN: "P-2"})
	w.env.Partbook.DeletePart(pbA)
	r = w.status(w.refresh(w.admin), 200)
	if r.JSON(t)["updated"] != float64(2) {
		t.Fatalf("%s", r.Body)
	}
	a, b := w.cacheRow(pbA), w.cacheRow(pbB)
	if a.Status != "missing" || a.Name != "Flange bearing" || a.Details == nil || len(a.CategoryPath) != 2 {
		t.Fatalf("%+v", a)
	}
	if b.Status != "inactive" || b.Name != "Plain bearing 2" || b.Details.ManufacturerParts[0].MPN != "P-2" {
		t.Fatalf("%+v", b)
	}
	if _, after := w.draft("6083", "23"); after != tag {
		t.Fatalf("refresh changed the draft version: %s -> %s", tag, after)
	}
	if w.env.Partbook.Calls("/companies/"+companyNSK) != companyReads+1 || w.env.Partbook.Calls("/categories/"+catBearing) != categoryReads+1 {
		t.Fatal("a company or category was read more than once in one request")
	}
	got := w.lines("6083", "23")[0]["child"].(m)
	if got["status"] != "missing" {
		t.Fatalf("%v", got)
	}
	wantDetails(t, got, "missing")
	// The details keep the time they were read, not when the part was missed.
	if !a.FetchedAt.After(a.Details.FetchedAt) || got["part"].(m)["fetchedAt"] != a.Details.FetchedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("row %v, details %v, shown %v", a.FetchedAt, a.Details.FetchedAt, got["part"])
	}
	// A new line for the deleted part is refused.
	fieldError(t, w.addLine("6083", "23", lineBody(tr.top, "partbook", pbA, 1)), "childId", "not_found")

	// Adding a line also marks a cached part that is gone.
	w.env.Partbook.DeletePart(pbB)
	fieldError(t, w.addLine("6083", "23", lineBody(tr.top, "partbook", pbB, 1)), "childId", "not_found")
	if w.cacheRow(pbB).Status != "missing" {
		t.Fatal("not marked missing")
	}
}

func TestBOMPartbookCategoryRules(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	rules := bomPath("6083", "23") + "/spare-rules"
	fieldError(t, w.do("POST", rules, w.admin, ruleBody("partbookCategory", pbGone, 1, 0, 0)), "targetId", "not_found")
	w.mkLine("6083", "23", tr.top, "partbook", pbA, 10)
	w.mkLine("6083", "23", tr.top, "partbook", pbB, 4)
	rows := func() (flange, plain m) {
		t.Helper()
		_, purchased, _ := w.totals("6083", "23")
		return purchased[0], purchased[1]
	}
	w.mkRule("6083", "23", ruleBody("partbookCategory", catBearing, 0.5, 0, 0))
	f, p := rows()
	wantRow(t, f, 10, 5, "rule")
	wantRow(t, p, 4, 2, "rule")
	w.mkRule("6083", "23", ruleBody("partbookCategory", catFlange, 0, 1, 0))
	f, p = rows()
	wantRow(t, f, 10, 1, "rule")
	wantRow(t, p, 4, 2, "rule")
}

func TestBOMLinkCustomPart(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Old bearing"})
	cid := str(cp["id"])
	// 0200 uses both, so they merge; 0400 uses only the custom part.
	existing := w.status(w.addLine("6083", "23", m{"parentItemId": tr.a200, "childKind": "partbook", "childId": pbA, "quantity": 2, "note": "left"}), 201).JSON(t)
	merged := w.status(w.addLine("6083", "23", m{"parentItemId": tr.a200, "childKind": "custom", "childId": cid, "quantity": 3, "note": "right"}), 201).JSON(t)
	moved, _ := w.mkLine("6083", "23", tr.a400, "custom", cid, 5)
	w.status(w.putOverride("6083", "23", "custom", cid, m{"spares": 7}, apitest.Header("If-None-Match", "*")), 201)
	w.status(w.putOverride("6083", "23", "partbook", pbA, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	before, _ := w.draft("6083", "23")

	w.code(w.link(cid, "", pbA), 428, "if_match_required")
	w.code(w.link(cid, `"9"`, pbA), 412, "version_conflict")
	fieldError(t, w.link(cid, `"1"`, pbGone), "partbookId", "not_found")
	fieldError(t, w.link(cid, `"1"`, "nope"), "partbookId", "invalid")
	w.code(w.link("nope", `"1"`, pbA), 404, "not_found")

	r := w.status(w.link(cid, `"1"`, pbA), 200)
	got := r.JSON(t)
	if etag(r) != `"2"` || got["linkedPartbookId"] != pbA || got["affectedLines"] != float64(2) || got["id"] != cid {
		t.Fatalf("%s", r.Body)
	}
	byID := map[string]m{}
	for _, l := range w.lines("6083", "23") {
		byID[str(l["id"])] = l
	}
	if len(byID) != 2 || byID[str(merged["id"])] != nil {
		t.Fatalf("%v", byID)
	}
	e, mv := byID[str(existing["id"])], byID[str(moved["id"])]
	if e["quantity"] != float64(5) || e["note"] != "left\nright" || e["version"] != float64(2) {
		t.Fatalf("merged line %v", e)
	}
	if mv["childKind"] != "partbook" || mv["childId"] != pbA || mv["quantity"] != float64(5) || mv["version"] != float64(2) {
		t.Fatalf("moved line %v", mv)
	}
	overrides := w.status(w.do("GET", bomPath("6083", "23")+"/overrides", w.admin, nil), 200).JSON(t)["items"].([]any)
	if len(overrides) != 1 || overrides[0].(m)["targetKind"] != "partbook" || overrides[0].(m)["spares"] != float64(1) {
		t.Fatalf("%v", overrides)
	}
	w.wantDraftVersion("6083", "23", int(before["version"].(float64))+1)
	if len(w.auditLines("custom_part_link", cid, pbA)) != 1 {
		t.Fatal("no audit line")
	}

	w.code(w.link(cid, `"2"`, pbB), 409, "custom_part_linked")
	w.code(w.do("PATCH", bomPath("6083", "23")+"/custom-parts/"+cid, w.admin, m{"name": "x"}, apitest.IfMatch(`"2"`)), 409, "custom_part_linked")
	w.code(w.addLine("6083", "23", lineBody(tr.top, "custom", cid, 1)), 409, "custom_part_linked")
	w.code(w.putOverride("6083", "23", "custom", cid, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 409, "custom_part_linked")

	// Without a partbook override the custom one moves over; no lines is fine.
	other, _ := w.mkCustom("6083", "23", m{"name": "Unused"})
	w.status(w.putOverride("6083", "23", "custom", str(other["id"]), m{"spares": 4}, apitest.Header("If-None-Match", "*")), 201)
	r = w.status(w.link(str(other["id"]), `"1"`, pbB), 200)
	if r.JSON(t)["affectedLines"] != float64(0) {
		t.Fatalf("%s", r.Body)
	}
	o := w.status(w.do("GET", bomPath("6083", "23")+"/overrides", w.admin, nil), 200).JSON(t)["items"].([]any)
	if last := o[len(o)-1].(m); len(o) != 2 || last["targetKind"] != "partbook" || last["targetId"] != pbB || last["spares"] != float64(4) {
		t.Fatalf("%v", o)
	}
}

func TestBOMLinkMergeLimits(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Screw"})
	cid := str(cp["id"])
	// A line that would be moved before the one that cannot merge.
	w.mkLine("6083", "23", tr.a400, "custom", cid, 1)
	w.mkLine("6083", "23", tr.a200, "custom", cid, 9999)
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 1)
	note := strings.Repeat("n", 250)
	w.status(w.addLine("6083", "23", m{"parentItemId": tr.top, "childKind": "custom", "childId": cid, "quantity": 1, "note": note}), 201)
	top, topResp := w.mkLine("6083", "23", tr.top, "partbook", pbB, 1)
	w.status(w.lineCall(w.admin, "PATCH", "6083", "23", str(top["id"]), etag(topResp), m{"note": note}), 200)
	// The lines without the cached data, which a refused link does refresh.
	lines := func() string {
		ls := w.lines("6083", "23")
		for _, l := range ls {
			delete(l, "child")
		}
		return str(ls)
	}
	before := lines()
	_, tag := w.draft("6083", "23")

	fieldError(t, w.link(cid, `"1"`, pbA), "partbookId", "out_of_range") // quantity
	fieldError(t, w.link(cid, `"1"`, pbB), "partbookId", "out_of_range") // note: 250+1+250
	if _, after := w.draft("6083", "23"); after != tag || lines() != before {
		t.Fatal("a refused link changed the draft")
	}
}

func TestBOMPartbookSearch(t *testing.T) {
	w, _ := newPartbookWorld(t, nil)
	editor, viewer, orgEditor := w.signIn("e"), w.signIn("v"), w.signIn("oe")
	w.bind("/projects/6083/23", "user", "e", "editor")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.createOrg("empty")
	w.bind("/orgs/empty", "user", "oe", "editor")

	r := w.status(w.search(editor, "?q=bear"), 200)
	items := r.JSON(t)["items"].([]any)
	want := m{"partbookId": pbA, "name": "Flange bearing", "categoryId": catFlange, "status": "active"}
	if len(items) != 2 || str(items[0]) != str(want) {
		t.Fatalf("%s", r.Body)
	}
	if n := len(w.status(w.search(editor, "?q=bear&limit=1"), 200).JSON(t)["items"].([]any)); n != 1 {
		t.Fatalf("%d results", n)
	}
	w.status(w.search(w.admin, "?q=bear&limit=500", apitest.InvalidRequest()), 200)
	if n, _ := w.env.Store.PartbookCache().CountDocuments(t.Context(), bson.M{}); n != 0 {
		t.Fatal("search wrote the cache")
	}
	fieldError(t, w.search(editor, "", apitest.InvalidRequest()), "q", "required")
	fieldError(t, w.search(editor, "?q=%20", apitest.InvalidRequest()), "q", "required")
	fieldError(t, w.search(editor, "?q="+strings.Repeat("a", 201), apitest.InvalidRequest()), "q", "too_long")
	fieldError(t, w.search(editor, "?q=a&limit=0", apitest.InvalidRequest()), "limit", "invalid")
	w.code(w.search(viewer, "?q=a"), 403, "forbidden")
	w.code(w.search(w.user("stranger"), "?q=a"), 403, "forbidden")
	w.code(w.search("", "?q=a"), http.StatusUnauthorized, "unauthenticated")
	// An org role counts once the org has a project.
	w.code(w.search(orgEditor, "?q=a"), 403, "forbidden")
	w.createProject("empty", "p", nil)
	w.status(w.search(orgEditor, "?q=a"), 200)
	// Editing part numbers or BOMs elsewhere is not needed to refresh: that
	// needs bom:edit on the project itself.
	w.code(w.refresh(viewer), 403, "forbidden")
	w.status(w.refresh(editor), 200)
}

func (w *world) categories(token string) *apitest.Resp {
	w.t.Helper()
	return w.do("GET", "/partbook/categories", token, nil)
}

func TestPartbookCategories(t *testing.T) {
	w, _ := newPartbookWorld(t, nil)
	w.env.Partbook.NameCategory(catBearing, "Bearings")
	w.env.Partbook.NameCategory(catFlange, "Angular bearings")

	r := w.status(w.categories(w.admin), 200)
	// Partbook's order, by name.
	want := []any{
		m{"id": catFlange, "name": "Angular bearings", "parentId": catBearing},
		m{"id": catBearing, "name": "Bearings", "parentId": nil},
	}
	if got := r.JSON(t)["items"]; str(got) != str(want) {
		t.Fatalf("%s", r.Body)
	}
	if n, _ := w.env.Store.PartbookCache().CountDocuments(t.Context(), bson.M{}); n != 0 {
		t.Fatal("the list wrote the cache")
	}
}

func TestPartbookCategoriesEmpty(t *testing.T) {
	e := apitest.New(t, apitest.WithPartbook())
	w := &world{t: t, env: e, admin: e.AdminToken(t, "root")}
	r := w.status(w.categories(w.admin), 200)
	if got := strings.TrimSpace(string(r.Body)); got != `{"items":[]}` {
		t.Fatalf("%s", got)
	}
}

func TestPartbookCategoriesAccess(t *testing.T) {
	w, _ := newPartbookWorld(t, nil)
	viewer := w.signIn("v")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.status(w.categories(viewer), 200)
	w.status(w.categories(w.user("stranger")), 200)
	w.code(w.categories(""), http.StatusUnauthorized, "unauthenticated")

	restricted, _ := newPartbookWorld(t, map[string]string{"ALLOWED_ROLES": "pn-user"})
	restricted.code(restricted.categories(restricted.user("outsider")), 403, "missing_role")
	if restricted.env.Partbook.Calls("/categories") != 0 {
		t.Fatal("a refused request reached partbook")
	}
}

func TestPartbookCategoriesFailures(t *testing.T) {
	w, _ := newPartbookWorld(t, map[string]string{"PARTBOOK_TIMEOUT": "500ms"})
	for _, c := range []struct {
		partbook, status int
		code             string
	}{
		{500, 503, "upstream_unavailable"},
		{404, 503, "upstream_unavailable"},
		{400, 500, "internal_error"},
	} {
		w.env.Partbook.Fail(c.partbook)
		w.code(w.categories(w.admin), c.status, c.code)
	}
	w.env.Partbook.Fail(0)
	w.env.Partbook.Slow(2 * time.Second)
	w.code(w.categories(w.admin), 504, "upstream_timeout")

	off, _ := newBOMWorld(t)
	off.code(off.categories(off.admin), 503, "upstream_unavailable")
}

func TestPartbookTokenTimeout(t *testing.T) {
	w, _ := newPartbookWorld(t, map[string]string{"PARTBOOK_TIMEOUT": "500ms"})
	w.env.Issuer.SetTokenDelay(2 * time.Second)
	w.code(w.categories(w.admin), 504, "upstream_timeout")
	if w.env.Partbook.Calls("/categories") != 0 {
		t.Fatal("partbook was called without a token")
	}
	w.env.Issuer.SetTokenDelay(0)
	w.status(w.categories(w.admin), 200)
}
