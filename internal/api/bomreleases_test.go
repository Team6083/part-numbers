package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/api"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func releasesPath(org, proj string) string { return bomPath(org, proj) + "/releases" }

// release releases the draft of 6083/23 with the given ETag ("" sends none).
func (w *world) release(token, tag string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	if tag != "" {
		opts = append(opts, apitest.IfMatch(tag))
	} else {
		opts = append(opts, apitest.InvalidRequest())
	}
	return w.do("POST", releasesPath("6083", "23"), token, body, opts...)
}

// releaseNow releases the current draft as the server admin.
func (w *world) releaseNow() *apitest.Resp {
	w.t.Helper()
	_, tag := w.draft("6083", "23")
	return w.release(w.admin, tag, m{})
}

func (w *world) releaseCount() int64 {
	w.t.Helper()
	n, err := w.env.Store.BOMReleases().CountDocuments(w.t.Context(), bson.M{})
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *world) setRevision(id string, rev any) {
	w.t.Helper()
	w.status(w.patchItem(id, m{"revision": rev}), 200)
}

func (w *world) warnings(r *apitest.Resp) string {
	w.t.Helper()
	b, err := json.Marshal(r.JSON(w.t)["warnings"])
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

func problemsOf(t *testing.T, r *apitest.Resp) map[string]m {
	t.Helper()
	out := map[string]m{}
	for _, p := range r.JSON(t)["error"].(m)["details"].(m)["problems"].([]any) {
		out[str(p.(m)["code"])] = p.(m)
	}
	return out
}

func sortedStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, str(x))
	}
	slices.Sort(out)
	return out
}

func TestBOMReleaseBlocked(t *testing.T) {
	w, tr := newBOMWorld(t)

	// A project that never wrote a BOM has version 0 and cannot be released.
	r := w.code(w.release(w.admin, `"0"`, m{}), 409, "release_blocked")
	if p := problemsOf(t, r); len(p) != 1 || p["empty_bom"] == nil {
		t.Fatalf("%s", r.Body)
	}
	w.code(w.release(w.admin, `"1"`, m{}), 412, "version_conflict")

	// p401 and p201 are used, p001 is used by an assembly with total 0.
	w.mkLine("6083", "23", tr.top, "item", tr.p401, 1)
	w.mkLine("6083", "23", tr.top, "item", tr.p201, 2)
	w.mkLine("6083", "23", tr.a400, "item", tr.p401, 1)
	spare := str(w.mkItem("6083", "23", "part", tr.a100, "Unused")["id"])
	w.mkLine("6083", "23", tr.a100, "item", spare, 1)
	r = w.code(w.releaseNow(), 409, "release_blocked")
	p := problemsOf(t, r)
	want := []string{tr.p201, tr.p401}
	slices.Sort(want)
	if len(p) != 1 || !slices.Equal(sortedStrings(p["missing_revision"]["itemIds"]), want) || len(p["missing_revision"]["lineIds"].([]any)) != 3 {
		t.Fatalf("%s", r.Body)
	}
	if d, _ := w.draft("6083", "23"); !slices.Equal(problemCodes(d), []string{"missing_revision"}) {
		t.Fatalf("%v", d)
	}

	// All problems are listed at once: an obsolete child, an obsolete parent
	// and a line that left the subtree.
	w.setRevision(tr.p401, 1)
	w.status(w.obsolete(tr.p201), 200)
	w.status(w.obsolete(tr.a100), 409)
	w.insertLine(w.projectDoc("6083", "23").ID, tr.a300, "item", tr.p401, 1)
	r = w.code(w.releaseNow(), 409, "release_blocked")
	p = problemsOf(t, r)
	if len(p) != 3 || p["missing_revision"] == nil || p["obsolete_reference"] == nil || p["outside_subtree"] == nil {
		t.Fatalf("%s", r.Body)
	}
	if w.releaseCount() != 0 || len(w.auditLines("bom_release")) != 0 {
		t.Fatal("a blocked release wrote something")
	}
}

func TestBOMReleaseObsoleteParent(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.mkLine("6083", "23", tr.a300, "custom", str(first(w.mkCustom("6083", "23", m{"name": "Screw"}))["id"]), 1)
	w.status(w.obsolete(tr.a300), 200)
	r := w.code(w.releaseNow(), 409, "release_blocked")
	if p := problemsOf(t, r); len(p) != 1 || str(p["obsolete_reference"]["itemIds"]) != str([]any{tr.a300}) {
		t.Fatalf("%s", r.Body)
	}
}

func first[A, B any](a A, _ B) A { return a }

func TestBOMReleasePreconditionsAndValidation(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.mkLine("6083", "23", tr.top, "item", tr.a100, 1)
	_, tag := w.draft("6083", "23")

	w.code(w.release(w.admin, "", m{}), 428, "if_match_required")
	w.code(w.release(w.admin, `"0"`, m{}), 412, "version_conflict")
	w.code(w.release(w.admin, "W/"+tag, m{}), 412, "version_conflict")
	fieldError(t, w.release(w.admin, tag, m{"label": strings.Repeat("a", 101)}, apitest.InvalidRequest()), "label", "too_long")
	fieldError(t, w.release(w.admin, tag, m{"label": " x"}, apitest.InvalidRequest()), "label", "surrounding_whitespace")
	fieldError(t, w.release(w.admin, tag, m{"note": strings.Repeat("a", 2001)}, apitest.InvalidRequest()), "note", "too_long")
	fieldError(t, w.release(w.admin, tag, m{"name": "x"}, apitest.InvalidRequest()), "name", "unknown_field")
	w.code(w.release(w.admin, tag, nil, apitest.InvalidRequest()), 400, "invalid_request")
	if w.releaseCount() != 0 {
		t.Fatal("released")
	}
	r := w.status(w.release(w.admin, tag, m{"label": strings.Repeat("版", 100), "note": strings.Repeat("a", 2000)}), 201)
	if r.Header.Get("Location") != "/api/v1"+releasesPath("6083", "23")+"/1" {
		t.Fatal(r.Header.Get("Location"))
	}
	// The same ETag does not release twice.
	w.code(w.release(w.admin, tag, m{}), 412, "version_conflict")
}

// releaseKind releases the current draft as the server admin with body and
// checks the number of the release.
func (w *world) releaseKind(body m, want string, major, minor int) {
	w.t.Helper()
	_, tag := w.draft("6083", "23")
	r := w.status(w.release(w.admin, tag, body), 201)
	rel := r.JSON(w.t)
	if rel["releaseNo"] != want || rel["major"] != float64(major) || rel["minor"] != float64(minor) {
		w.t.Fatalf("want %s: %s", want, r.Body)
	}
	if loc := r.Header.Get("Location"); loc != "/api/v1"+releasesPath("6083", "23")+"/"+want {
		w.t.Fatal(loc)
	}
	if got := w.status(w.do("GET", releasesPath("6083", "23")+"/"+want, w.admin, nil), 200); string(got.Body) != string(r.Body) {
		w.t.Fatalf("GET %s: %s", want, got.Body)
	}
}

func TestBOMReleaseNumbers(t *testing.T) {
	w, tr := newBOMWorld(t)
	list := releasesPath("6083", "23")

	// Without a major release there is nothing to correct.
	fieldError(t, w.release(w.admin, `"0"`, m{"kind": "minor"}), "kind", "invalid")
	w.mkLine("6083", "23", tr.top, "item", tr.a100, 1)
	before, tag := w.draft("6083", "23")
	fieldError(t, w.release(w.admin, tag, m{"kind": "minor"}), "kind", "invalid")
	for _, bad := range []any{"", "patch", "Major", 1} {
		fieldError(t, w.release(w.admin, tag, m{"kind": bad}, apitest.InvalidRequest()), "kind", "invalid")
	}
	if after, _ := w.draft("6083", "23"); after["version"] != before["version"] || w.releaseCount() != 0 {
		t.Fatal("something was released")
	}

	w.releaseKind(m{}, "1", 1, 0)
	w.releaseKind(m{"kind": "minor"}, "1.1", 1, 1)
	w.releaseKind(m{"kind": "minor"}, "1.2", 1, 2)
	w.releaseKind(m{"kind": "major"}, "2", 2, 0)
	w.releaseKind(m{"kind": "minor"}, "2.1", 2, 1)

	for _, limit := range []int{1, 2, 3, 50} {
		var nos []string
		cursor := ""
		for {
			page := w.status(w.do("GET", list+fmt.Sprintf("?limit=%d", limit)+cursor, w.admin, nil), 200).JSON(t)
			for _, it := range page["items"].([]any) {
				nos = append(nos, str(it.(m)["releaseNo"]))
			}
			if page["nextCursor"] == nil {
				break
			}
			cursor = "&cursor=" + str(page["nextCursor"])
		}
		if !slices.Equal(nos, []string{"2.1", "2", "1.2", "1.1", "1"}) {
			t.Fatalf("limit %d: %v", limit, nos)
		}
	}
	old := httpx.EncodeCursor(m{"before": 2})
	fieldError(t, w.do("GET", list+"?cursor="+old, w.admin, nil), "cursor", "invalid")

	for _, missing := range []string{"3", "1.3", "2.2"} {
		w.code(w.do("GET", list+"/"+missing, w.admin, nil), 404, "not_found")
	}
	for _, bad := range []string{"0", "-1", "x", "v1", "V1", "1.0", "01", "1.01", "1.", ".1", "0.1", "1.1.1", "+1", "1%20", "1%0A", "99999999999999999999", "1.99999999999999999999"} {
		w.code(w.do("GET", list+"/"+bad, w.admin, nil, apitest.InvalidRequest()), 404, "not_found")
		w.code(w.do("PATCH", list+"/"+bad, w.admin, m{"label": "x"}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 404, "not_found")
		w.code(w.do("GET", list+"/"+bad+"/share-link", w.admin, nil, apitest.InvalidRequest()), 404, "not_found")
	}
	if r := w.status(w.do("PATCH", list+"/1.1", w.admin, m{"label": "fix"}, apitest.IfMatch(`"1"`)), 200).JSON(t); r["releaseNo"] != "1.1" || r["label"] != "fix" {
		t.Fatalf("%v", r)
	}
}

// Releases keep their content whatever changes afterwards.
func TestBOMReleaseIsFrozen(t *testing.T) {
	w, tr := newPartbookWorld(t, nil)
	pla := str(w.mkMaterial("PLA+", nil)["id"])
	alu := str(w.mkMaterial("Aluminium", nil)["id"])
	w.status(w.patchItem(tr.p401, m{"materialId": pla, "revision": 2}), 200)
	l1, l1r := w.mkLine("6083", "23", tr.top, "item", tr.p401, 3)
	w.mkLine("6083", "23", tr.a200, "partbook", pbA, 2)
	w.mkLine("6083", "23", tr.top, "item", tr.a200, 2)
	cp, _ := w.mkCustom("6083", "23", m{"name": "Screw", "brand": "Acme", "url": "https://example.com/s", "note": "M3"})
	cid := str(cp["id"])
	w.mkLine("6083", "23", tr.top, "custom", cid, 8)
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{"materialId": alu, "spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	w.status(w.putOverride("6083", "23", "partbook", pbB, m{"spares": 1}, apitest.Header("If-None-Match", "*")), 201)
	rule, _ := w.mkRule("6083", "23", ruleBody("partbookCategory", catBearing, 0.5, 0, 0))
	w.mkRule("6083", "23", ruleBody("material", alu, 1, 0, 0))

	before, tag := w.draft("6083", "23")
	wantTotals := w.status(w.do("GET", w.totalsPath("6083", "23"), w.admin, nil), 200).JSON(t)
	reads := w.env.Partbook.Calls("/parts/" + pbB)
	r := w.status(w.release(w.admin, tag, m{"label": "Regionals", "note": "first"}), 201)
	// Override-only partbook parts are read again too.
	if w.env.Partbook.Calls("/parts/"+pbB) != reads+1 {
		t.Fatal("the override's part was not refetched")
	}
	rel := r.JSON(t)
	w.wantDraftVersion("6083", "23", int(before["version"].(float64))+1)
	if rel["releaseNo"] != "1" || rel["draftVersion"] != before["version"] || rel["label"] != "Regionals" || rel["note"] != "first" {
		t.Fatalf("%s", r.Body)
	}
	if rel["releasedBy"].(m)["id"] != "root" {
		t.Fatalf("%v", rel["releasedBy"])
	}
	if got := w.warnings(r); got != `[{"code":"custom_part_unlinked","ids":["`+cid+`"]}]` {
		t.Fatal(got)
	}
	snap := rel["snapshot"].(m)
	// The release read the parts again, so only the time of that differs.
	for _, v := range []any{snap["totals"], wantTotals} {
		p := v.(m)["purchased"].([]any)[0].(m)
		wantDetails(t, p, "active")
		delete(p["part"].(m), "fetchedAt")
	}
	if str(snap["totals"]) != str(wantTotals) {
		t.Fatalf("totals %v\nwant %v", snap["totals"], wantTotals)
	}
	for _, k := range []string{"lines", "overrides", "spareRules", "items", "purchased"} {
		if len(snap[k].([]any)) == 0 {
			t.Fatalf("no %s in the snapshot", k)
		}
	}
	for _, needle := range []string{"ratio:0.5", "targetName:Aluminium", "name:PLA+", "partNumber:6083-23-P-0401", "mpn:F-608", "sku:SKU-608", "url:https://example.com/s", "name:Plain bearing"} {
		if !strings.Contains(str(snap), needle) {
			t.Errorf("snapshot lacks %q: %v", needle, snap)
		}
	}
	if len(w.auditLines("bom_release", str(rel["id"]), `"releaseNo"`)) != 1 {
		t.Fatal("no audit line")
	}
	get := func(no int) string {
		t.Helper()
		return string(w.status(w.do("GET", releasesPath("6083", "23")+fmt.Sprintf("/%d", no), w.admin, nil), 200).Body)
	}
	frozen := get(1)
	if frozen != string(r.Body) {
		t.Fatalf("GET differs from the 201:\n%s\n%s", frozen, r.Body)
	}

	// Change everything the release was made of.
	w.status(w.patchItem(tr.p401, m{"name": "Renamed", "revision": 3, "materialId": nil}), 200)
	w.status(w.patchItem(tr.a200, m{"name": "Renamed arm"}), 200)
	w.status(w.do("PATCH", "/materials/"+alu, w.admin, m{"name": "Aluminium 7075"}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.lineCall(w.admin, "PATCH", "6083", "23", str(l1["id"]), etag(l1r), m{"quantity": 9, "note": "changed"}), 200)
	w.status(w.do("PATCH", bomPath("6083", "23")+"/custom-parts/"+cid, w.admin, m{"name": "Bolt"}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.do("PATCH", bomPath("6083", "23")+"/spare-rules/"+str(rule["id"]), w.admin, m{"ratio": 2}, apitest.IfMatch(`"1"`)), 200)
	w.status(w.do("DELETE", overridePath("6083", "23", "partbook", pbB), w.admin, nil, apitest.IfMatch(`"1"`)), 204)
	w.env.Partbook.PutPart(testutil.FakePart{ID: pbA, Name: "New bearing", CategoryID: catBearing, Status: "inactive"})
	w.status(w.refresh(w.admin), 200)
	w.status(w.link(cid, `"2"`, pbB), 200)
	if get(1) != frozen {
		t.Fatalf("release 1 changed:\n%s\n%s", get(1), frozen)
	}

	// Releases 2 and 3; the inactive part is a warning.
	for no := 2; no <= 3; no++ {
		r := w.status(w.releaseNow(), 201)
		if r.JSON(t)["releaseNo"] != fmt.Sprint(no) {
			t.Fatalf("%s", r.Body)
		}
		if got := w.warnings(r); got != `[{"code":"partbook_inactive","ids":["`+pbA+`"]}]` {
			t.Fatal(got)
		}
	}
	if get(1) != frozen {
		t.Fatal("release 1 changed")
	}

	// The list is newest first, without snapshots, with cursor pages.
	var nos []string
	cursor := ""
	for pages := 0; pages < 3; pages++ {
		page := w.status(w.do("GET", releasesPath("6083", "23")+"?limit=2"+cursor, w.admin, nil), 200).JSON(t)
		for _, it := range page["items"].([]any) {
			if _, ok := it.(m)["snapshot"]; ok || it.(m)["warnings"] == nil {
				t.Fatalf("%v", it)
			}
			nos = append(nos, str(it.(m)["releaseNo"]))
		}
		if page["nextCursor"] == nil {
			break
		}
		cursor = "&cursor=" + str(page["nextCursor"])
	}
	if !slices.Equal(nos, []string{"3", "2", "1"}) {
		t.Fatalf("%v", nos)
	}
	fieldError(t, w.do("GET", releasesPath("6083", "23")+"?cursor=!!", w.admin, nil), "cursor", "invalid")
	fieldError(t, w.do("GET", releasesPath("6083", "23")+"?limit=0", w.admin, nil, apitest.InvalidRequest()), "limit", "invalid")
	w.code(w.do("GET", releasesPath("6083", "23")+"/4", w.admin, nil), 404, "not_found")
	for _, bad := range []string{"0", "-1", "x", "1.5"} {
		w.code(w.do("GET", releasesPath("6083", "23")+"/"+bad, w.admin, nil, apitest.InvalidRequest()), 404, "not_found")
	}
}

func TestBOMReleasePartbook(t *testing.T) {
	w, tr := newPartbookWorld(t, map[string]string{"PARTBOOK_TIMEOUT": "500ms"})

	// A draft without partbook parts does not call partbook.
	w.mkLine("6083", "23", tr.top, "item", tr.a100, 1)
	w.env.Partbook.Fail(500)
	w.status(w.releaseNow(), 201)
	w.env.Partbook.Fail(0)

	w.mkLine("6083", "23", tr.top, "partbook", pbA, 1)
	before, tag := w.draft("6083", "23")
	w.env.Partbook.Fail(500)
	w.code(w.release(w.admin, tag, m{}), 503, "upstream_unavailable")
	w.env.Partbook.Fail(0)
	w.env.Partbook.Slow(2 * time.Second)
	w.code(w.release(w.admin, tag, m{}), 504, "upstream_timeout")
	w.env.Partbook.Slow(0)
	if after, _ := w.draft("6083", "23"); after["version"] != before["version"] || w.releaseCount() != 1 {
		t.Fatal("something was released")
	}

	// A part partbook no longer has is marked missing and warned about.
	w.env.Partbook.DeletePart(pbA)
	r := w.status(w.release(w.admin, tag, m{}), 201)
	if got := w.warnings(r); got != `[{"code":"partbook_missing","ids":["`+pbA+`"]}]` {
		t.Fatal(got)
	}
	if w.cacheRow(pbA).Status != "missing" {
		t.Fatal("not marked missing")
	}
	snap := r.JSON(t)["snapshot"].(m)
	wantDetails(t, snap["purchased"].([]any)[0].(m), "missing")
	wantDetails(t, snap["totals"].(m)["purchased"].([]any)[0].(m), "missing")
}

func TestBOMReleasePartbookNotConfigured(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.insertLine(w.projectDoc("6083", "23").ID, tr.top, "partbook", pbA, 1)
	w.code(w.release(w.admin, `"0"`, m{}), 503, "upstream_unavailable")
}

// Two releases with the same ETag: exactly one succeeds.
func TestBOMConcurrentReleases(t *testing.T) {
	const rounds = 10
	for _, replicas := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d replicas", replicas), func(t *testing.T) {
			w, tr := newBOMWorld(t)
			w.mkLine("6083", "23", tr.top, "item", tr.a100, 1)
			handlers := []http.Handler{w.env.Handler, w.env.Handler}
			if replicas > 1 {
				handlers[1] = api.NewRouter(w.env.Deps)
			}
			for i := range rounds {
				_, tag := w.draft("6083", "23")
				var wg sync.WaitGroup
				var status [2]int
				var code [2]string
				for j := range 2 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						status[j], code[j] = rawDo(handlers[j], "POST", releasesPath("6083", "23"), w.admin, m{}, tag)
					}()
				}
				wg.Wait()
				won := 0
				for j := range 2 {
					switch {
					case status[j] == 201:
						won++
					case status[j] != 412 || code[j] != "version_conflict":
						t.Errorf("round %d: %d %s", i, status[j], code[j])
					}
				}
				if won != 1 || w.releaseCount() != int64(i+1) {
					t.Fatalf("round %d: %d succeeded, %d releases", i, won, w.releaseCount())
				}
			}
			list := w.status(w.do("GET", releasesPath("6083", "23"), w.admin, nil), 200).JSON(t)["items"].([]any)
			for i, it := range list {
				if it.(m)["releaseNo"] != fmt.Sprint(rounds-i) {
					t.Fatalf("%v", list)
				}
			}
		})
	}
}

func TestBOMReleasePermissions(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "23", nil) // private
	w.createProject("6083", "pub", m{"visibility": "public"})
	viewer, editor, admin, stranger := w.signIn("v"), w.signIn("e"), w.signIn("a"), w.signIn("s")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.bind("/projects/6083/23", "user", "e", "editor")
	w.bind("/projects/6083/23", "user", "a", "admin")
	top := w.topID("6083", "23")
	asm := str(w.mkItem("6083", "23", "assembly", top, "A")["id"])
	w.mkLine("6083", "23", top, "item", asm, 1)
	_, tag := w.draft("6083", "23")

	w.code(w.release(viewer, tag, m{}), 403, "forbidden")
	w.code(w.release(editor, tag, m{}), 403, "forbidden")
	w.code(w.release(stranger, tag, m{}), 404, "not_found")
	w.code(w.release("", tag, m{}), 401, "unauthenticated")
	w.status(w.release(admin, tag, m{}), 201)

	list := releasesPath("6083", "23")
	for _, p := range []string{list, list + "/1"} {
		for _, tok := range []string{viewer, editor, admin} {
			w.status(w.do("GET", p, tok, nil), 200)
		}
		w.code(w.do("GET", p, stranger, nil), 404, "not_found")
		w.code(w.do("GET", p, "", nil), 401, "unauthenticated")
	}

	rename := func(token string) *apitest.Resp {
		return w.do("PATCH", list+"/1", token, m{"label": "x"}, apitest.IfMatch(`"1"`))
	}
	w.code(rename(viewer), 403, "forbidden")
	w.code(rename(editor), 403, "forbidden")
	w.code(rename(stranger), 404, "not_found")
	w.code(rename(""), 401, "unauthenticated")
	w.status(rename(admin), 200)

	// A public project is readable anonymously, without who released.
	pubTop := w.topID("6083", "pub")
	pubAsm := str(w.mkItem("6083", "pub", "assembly", pubTop, "A")["id"])
	w.mkLine("6083", "pub", pubTop, "item", pubAsm, 1)
	pub := releasesPath("6083", "pub")
	w.code(w.do("POST", pub, stranger, m{}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.status(w.do("POST", pub, w.admin, m{}, apitest.IfMatch(`"1"`)), 201)
	one := w.status(w.do("GET", pub+"/1", "", nil), 200).JSON(t)
	items := w.status(w.do("GET", pub, "", nil), 200).JSON(t)["items"].([]any)
	if one["version"] != float64(1) || items[0].(m)["version"] != float64(1) {
		t.Fatalf("%v", one)
	}
	if one["releasedBy"] != nil || items[0].(m)["releasedBy"] != nil {
		t.Fatalf("%v", one)
	}
}

func TestBOMReleaseRename(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.mkLine("6083", "23", tr.top, "item", tr.a100, 1)
	_, tag := w.draft("6083", "23")
	created := w.status(w.release(w.admin, tag, m{"label": "Regionals", "note": "first"}), 201)
	if created.Header.Get("ETag") != `"1"` || created.JSON(t)["version"] != float64(1) {
		t.Fatalf("%q %s", created.Header.Get("ETag"), created.Body)
	}
	draft, _ := w.draft("6083", "23")
	one := releasesPath("6083", "23") + "/1"
	get := func() *apitest.Resp {
		t.Helper()
		return w.status(w.do("GET", one, w.admin, nil), 200)
	}
	before := get().JSON(t)
	patch := func(tag string, body any, opts ...apitest.CallOption) *apitest.Resp {
		t.Helper()
		if tag != "" {
			opts = append(opts, apitest.IfMatch(tag))
		} else {
			opts = append(opts, apitest.InvalidRequest())
		}
		return w.do("PATCH", one, w.admin, body, opts...)
	}

	w.code(patch("", m{"label": "x"}), 428, "if_match_required")
	w.code(patch(`"2"`, m{"label": "x"}), 412, "version_conflict")
	w.code(patch(`W/"1"`, m{"label": "x"}), 412, "version_conflict")
	fieldError(t, patch(`"1"`, m{"label": strings.Repeat("a", 101)}, apitest.InvalidRequest()), "label", "too_long")
	fieldError(t, patch(`"1"`, m{"label": "x "}, apitest.InvalidRequest()), "label", "surrounding_whitespace")
	fieldError(t, patch(`"1"`, m{"note": "x"}, apitest.InvalidRequest()), "note", "unknown_field")
	for _, body := range []m{{}, {"label": nil}, {"label": "Regionals"}} {
		r := w.status(patch(`"1"`, body), 200)
		if r.Header.Get("ETag") != `"1"` || r.JSON(t)["version"] != float64(1) || r.JSON(t)["label"] != "Regionals" {
			t.Fatalf("%v: %s", body, r.Body)
		}
	}
	if len(w.auditLines("bom_release_rename")) != 0 {
		t.Fatal("a refused or empty rename was audit logged")
	}

	r := w.status(patch(`"1"`, m{"label": "Championship"}), 200)
	body := r.JSON(t)
	if r.Header.Get("ETag") != `"2"` || body["version"] != float64(2) || body["label"] != "Championship" || body["note"] != "first" || body["snapshot"] != nil {
		t.Fatalf("%q %s", r.Header.Get("ETag"), r.Body)
	}
	w.code(patch(`"1"`, m{"label": "late"}), 412, "version_conflict")
	after := get()
	got := after.JSON(t)
	if after.Header.Get("ETag") != `"2"` || got["label"] != "Championship" || got["note"] != "first" ||
		str(got["snapshot"]) != str(before["snapshot"]) || got["releasedAt"] != before["releasedAt"] {
		t.Fatalf("%s", after.Body)
	}
	if len(w.auditLines("bom_release_rename", str(body["id"]), `"label"`, "Regionals", "Championship")) != 1 {
		t.Fatal("no audit line")
	}

	r = w.status(patch(`"2"`, m{"label": ""}), 200)
	if r.JSON(t)["label"] != "" || r.JSON(t)["version"] != float64(3) {
		t.Fatalf("%s", r.Body)
	}
	list := w.status(w.do("GET", releasesPath("6083", "23"), w.admin, nil), 200).JSON(t)["items"].([]any)
	if list[0].(m)["version"] != float64(3) || list[0].(m)["label"] != "" {
		t.Fatalf("%v", list)
	}
	// Renaming leaves the draft alone.
	w.wantDraftVersion("6083", "23", int(draft["version"].(float64)))

	for _, no := range []string{"2", "0", "x"} {
		w.code(w.do("PATCH", releasesPath("6083", "23")+"/"+no, w.admin, m{"label": "x"},
			apitest.IfMatch(`"1"`), apitest.InvalidRequest()), 404, "not_found")
	}
}

// Two renames with the same ETag: exactly one succeeds.
func TestBOMConcurrentReleaseRenames(t *testing.T) {
	w, tr := newBOMWorld(t)
	w.mkLine("6083", "23", tr.top, "item", tr.a100, 1)
	w.status(w.releaseNow(), 201)
	for i := range 10 {
		tag := fmt.Sprintf(`"%d"`, i+1)
		var wg sync.WaitGroup
		var status [2]int
		var code [2]string
		for j := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				status[j], code[j] = rawDo(w.env.Handler, "PATCH", releasesPath("6083", "23")+"/1", w.admin,
					m{"label": fmt.Sprintf("round %d, %d", i, j)}, tag)
			}()
		}
		wg.Wait()
		won := 0
		for j := range 2 {
			switch {
			case status[j] == 200:
				won++
			case status[j] != 412 || code[j] != "version_conflict":
				t.Errorf("round %d: %d %s", i, status[j], code[j])
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d succeeded", i, won)
		}
	}
}
