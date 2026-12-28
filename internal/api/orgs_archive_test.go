package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

// orgCall sends method path as the server admin with the org's current ETag.
func (w *world) orgCall(method, org, suffix string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	cur := w.status(w.do("GET", "/orgs/"+org, w.admin, nil), 200)
	opts = append([]apitest.CallOption{apitest.IfMatch(etag(cur))}, opts...)
	return w.do(method, "/orgs/"+org+suffix, w.admin, body, opts...)
}

func (w *world) archive(org string) *apitest.Resp {
	w.t.Helper()
	return w.status(w.orgCall("POST", org, "/archive", nil), 200)
}

func TestProjectKeyIsUppercasedInDefaultPrefix(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	if p := w.createProject("6083", "26a", nil); p["prefix"] != "6083-26A" || p["key"] != "26a" {
		t.Fatalf("%v", p)
	}
	part := w.mkItem("6083", "26a", "part", w.topID("6083", "26a"), "First")
	if part["partNumber"] != "6083-26A-P-0001" {
		t.Fatalf("%v", part)
	}
	for _, pn := range []string{"6083-26A-P-0001", "6083-26a-P-0001"} {
		got := w.status(w.lookup(w.admin, pn), 200).JSON(t)
		if got["id"] != part["id"] || got["partNumber"] != "6083-26A-P-0001" || got["matchedAlias"] != false {
			t.Fatalf("%s: %v", pn, got)
		}
	}
}

func TestOrgPrefixCreateAndValidation(t *testing.T) {
	w := newWorld(t, nil)
	if o := w.createOrg("robo"); o["prefix"] != "ROBO" || o["status"] != "active" || o["archivedAt"] != nil {
		t.Fatalf("%v", o)
	}
	create := func(key, prefix string, opts ...apitest.CallOption) *apitest.Resp {
		return w.do("POST", "/orgs", w.admin, m{"key": key, "name": "N", "prefix": prefix}, opts...)
	}
	// The given case is kept, and the project key is still uppercased.
	if o := w.status(create("mech", "Mech-x"), 201).JSON(t); o["prefix"] != "Mech-x" || o["key"] != "mech" {
		t.Fatalf("%v", o)
	}
	if p := w.createProject("mech", "26a", nil); p["prefix"] != "Mech-x-26A" {
		t.Fatalf("%v", p)
	}
	w.status(create("one", "Z"), 201)
	w.status(create("max", strings.Repeat("y", 23)), 201)
	// The longest org prefix with the longest key is still a valid project prefix.
	if p := w.createProject("max", strings.Repeat("k", 16), nil); len(str(p["prefix"])) != 40 {
		t.Fatalf("%v", p)
	}

	bad := []string{"", strings.Repeat("x", 24), "-A", "A-", "A--B", "A B", "A_B", "A.B", "é"}
	for _, p := range bad {
		r := w.code(create("bad", p, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["prefix"] != "invalid" {
			t.Fatalf("%q: %s", p, r.Body)
		}
		r = w.code(w.orgCall("PATCH", "robo", "", m{"prefix": p}, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["prefix"] != "invalid" {
			t.Fatalf("patch %q: %s", p, r.Body)
		}
	}
	w.code(w.do("GET", "/orgs/bad", w.admin, nil), 404, "not_found")
	if o := w.do("GET", "/orgs/robo", w.admin, nil).JSON(t); o["prefix"] != "ROBO" || o["version"] != float64(1) {
		t.Fatalf("%v", o)
	}
}

func TestOrgPrefixChange(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("robo")
	w.createProject("robo", "old", nil)
	oadmin := w.signIn("oadmin")
	w.bind("/orgs/robo", "user", "oadmin", "admin")
	w.code(w.do("PATCH", "/orgs/robo", oadmin, m{"prefix": "X"}, apitest.IfMatch(`"1"`)), 403, "forbidden")

	r := w.status(w.orgCall("PATCH", "robo", "", m{"prefix": "Bot"}), 200)
	if o := r.JSON(t); o["prefix"] != "Bot" || o["version"] != float64(2) || etag(r) != `"2"` || o["name"] != "Org robo" {
		t.Fatalf("%v", o)
	}
	// Only projects created from now on use it.
	if p := w.status(w.do("GET", "/projects/robo/old", w.admin, nil), 200).JSON(t); p["prefix"] != "ROBO-OLD" || p["version"] != float64(1) {
		t.Fatalf("%v", p)
	}
	if p := w.createProject("robo", "new", nil); p["prefix"] != "Bot-NEW" {
		t.Fatalf("%v", p)
	}
	lines := w.auditLines(`"action":"org_prefix_change"`)
	if len(lines) != 1 || !strings.Contains(lines[0], `"actor":"root"`) || !strings.Contains(lines[0], `"objectType":"org"`) ||
		!strings.Contains(lines[0], `"from":"ROBO"`) || !strings.Contains(lines[0], `"to":"Bot"`) {
		t.Fatalf("%v", lines)
	}

	// The same value changes nothing and writes no audit line.
	r = w.status(w.orgCall("PATCH", "robo", "", m{"prefix": "Bot"}), 200)
	if etag(r) != `"2"` || len(w.auditLines(`"action":"org_prefix_change"`)) != 1 {
		t.Fatalf("no-op: %v", r.Header)
	}
	// A rename alone is not a prefix change.
	w.status(w.orgCall("PATCH", "robo", "", m{"name": "Renamed"}), 200)
	if len(w.auditLines(`"action":"org_prefix_change"`)) != 1 {
		t.Fatal("rename was audited as a prefix change")
	}
}

// Orgs stored before the prefix field existed behave as if it were the
// uppercase key.
func TestOrgWithoutStoredPrefix(t *testing.T) {
	w := newWorld(t, nil)
	at := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := w.env.Store.Orgs().InsertOne(t.Context(), store.Org{
		ID: store.NewID(), Key: "old", Name: "Old", Version: 1, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	if o := w.status(w.do("GET", "/orgs/old", w.admin, nil), 200).JSON(t); o["prefix"] != "OLD" || o["status"] != "active" {
		t.Fatalf("%v", o)
	}
	r := w.status(w.orgCall("PATCH", "old", "", m{"prefix": "OLD"}), 200)
	if etag(r) != `"1"` || len(w.auditLines(`"action":"org_prefix_change"`)) != 0 {
		t.Fatalf("no-op: %v", r.Header)
	}
	if p := w.createProject("old", "x1", nil); p["prefix"] != "OLD-X1" {
		t.Fatalf("%v", p)
	}
	w.status(w.orgCall("PATCH", "old", "", m{"prefix": "New"}), 200)
	if l := w.auditLines(`"action":"org_prefix_change"`); len(l) != 1 || !strings.Contains(l[0], `"from":"OLD"`) {
		t.Fatalf("%v", l)
	}
}

func TestOrgsSharingAPrefixCannotShareAProjectKey(t *testing.T) {
	w := newWorld(t, nil)
	for key, prefix := range map[string]string{"a1": "Team", "b2": "TEAM"} {
		w.status(w.do("POST", "/orgs", w.admin, m{"key": key, "name": "N", "prefix": prefix}), 201)
	}
	w.createProject("a1", "p", nil)
	w.code(w.do("POST", "/orgs/b2/projects", w.admin, m{"key": "p", "name": "P"}), 409, "prefix_taken")
	w.createProject("b2", "q", nil)
}

func TestOrgArchiveLifecycle(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	oadmin := w.signIn("oadmin")
	w.bind("/orgs/6083", "user", "oadmin", "admin")
	stranger := w.signIn("stranger")

	for _, verb := range []string{"archive", "unarchive"} {
		path := "/orgs/6083/" + verb
		w.code(w.do("POST", path, oadmin, nil, apitest.IfMatch(`"1"`)), 403, "forbidden")
		w.code(w.do("POST", path, stranger, nil, apitest.IfMatch(`"1"`)), 404, "not_found")
		w.code(w.do("POST", path, "", nil, apitest.IfMatch(`"1"`)), 401, "unauthenticated")
		w.code(w.do("POST", path, w.admin, nil, apitest.InvalidRequest()), 428, "if_match_required")
		w.code(w.do("POST", path, w.admin, nil, apitest.IfMatch(`"9"`)), 412, "version_conflict")
		w.code(w.do("POST", "/orgs/nope/"+verb, w.admin, nil, apitest.IfMatch(`"1"`)), 404, "not_found")
	}
	// Unarchiving an active org changes nothing.
	r := w.status(w.orgCall("POST", "6083", "/unarchive", nil), 200)
	if etag(r) != `"1"` || r.JSON(t)["status"] != "active" || len(w.auditLines(`"action":"org_unarchive"`)) != 0 {
		t.Fatalf("%v %s", r.Header, r.Body)
	}

	r = w.archive("6083")
	o := r.JSON(t)
	if etag(r) != `"2"` || o["version"] != float64(2) || o["status"] != "archived" || o["archivedAt"] == nil {
		t.Fatalf("%v", o)
	}
	again := w.archive("6083")
	if etag(again) != `"2"` || again.JSON(t)["archivedAt"] != o["archivedAt"] {
		t.Fatalf("repeated archive wrote: %s", again.Body)
	}
	// A repeat still checks If-Match.
	w.code(w.do("POST", "/orgs/6083/archive", w.admin, nil, apitest.IfMatch(`"1"`)), 412, "version_conflict")

	r = w.status(w.orgCall("POST", "6083", "/unarchive", nil), 200)
	if o := r.JSON(t); etag(r) != `"3"` || o["status"] != "active" || o["archivedAt"] != nil {
		t.Fatalf("%v", o)
	}
	if r = w.status(w.orgCall("POST", "6083", "/unarchive", nil), 200); etag(r) != `"3"` {
		t.Fatalf("repeated unarchive wrote: %v", r.Header)
	}

	for action, change := range map[string]string{
		"org_archive":   `"from":"active","to":"archived"`,
		"org_unarchive": `"from":"archived","to":"active"`,
	} {
		lines := w.auditLines(`"action":"` + action + `"`)
		if len(lines) != 1 || !strings.Contains(lines[0], `"actor":"root"`) || !strings.Contains(lines[0], change) {
			t.Fatalf("%s: %v", action, lines)
		}
	}
}

// opCall is a concrete request for one operation of api/openapi.yaml.
type opCall struct {
	path string
	body any
}

// isOrgScoped reports whether the operation path addresses something that
// belongs to an org.
func isOrgScoped(path string) bool {
	for _, p := range []string{"/orgs", "/projects", "/items/", "/part-numbers/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// writesAllowedWhenArchived lists the write operations that do not answer 409
// org_archived. Every other write operation of the spec must have an entry in
// the table of TestArchivedOrgRefusesWritesAndAllowsReads.
var writesAllowedWhenArchived = []string{
	"POST /orgs",                 // creates an org, outside the archived one
	"POST /orgs/{org}/archive",   // idempotent
	"POST /orgs/{org}/unarchive", // the way back
	// A leaked link must be revocable: TestShareLinkArchivedOrg.
	"DELETE /projects/{org}/{proj}/bom/releases/{releaseNo}/share-link",
	// Global resources.
	"POST /materials",
	"PATCH /materials/{materialId}",
}

func TestArchivedOrgRefusesWritesAndAllowsReads(t *testing.T) {
	w := newWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true", "SHARE_LINKS_ENABLED": "true"})
	w.createOrg("6083")
	w.createProject("6083", "23", m{"visibility": "public"})
	w.createProject("6083", "24", nil) // private
	w.createOrg("live")

	tr := w.buildTree("6083", "23")
	w.status(w.patchItem(tr.p401, m{"revision": 1}), 200)
	w.status(w.patchItem(tr.p201, m{"revision": 1}), 200)
	w.status(w.obsolete(tr.p001), 200)

	viewer, padmin, stranger := w.signIn("viewer"), w.signIn("padmin"), w.signIn("stranger")
	orgBinding := str(w.bind("/orgs/6083", "user", "viewer", "viewer").JSON(t)["id"])
	projBinding := str(w.bind("/projects/6083/23", "user", "padmin", "admin").JSON(t)["id"])

	line, _ := w.mkLine("6083", "23", tr.a200, "item", tr.p401, 1)
	custom, _ := w.mkCustom("6083", "23", m{"name": "Screw"})
	w.status(w.putOverride("6083", "23", "item", tr.p401, m{"spares": 2}, apitest.Header("If-None-Match", "*")), 201)
	rule, _ := w.mkRule("6083", "23", ruleBody("material", str(w.mkMaterial("PLA", nil)["id"]), 0.5, 0, 1))
	_, draftTag := w.draft("6083", "23")
	w.status(w.do("POST", bomPath("6083", "23")+"/releases", w.admin, m{}, apitest.IfMatch(draftTag)), 201)
	w.status(w.do("POST", bomPath("6083", "23")+"/releases/1/share-link", w.admin, nil), 201)

	const proj = "/projects/6083/23"
	bomp := bomPath("6083", "23")
	writes := map[string]opCall{
		"PATCH /orgs/{org}":                                  {"/orgs/6083", m{"name": "x"}},
		"POST /orgs/{org}/projects":                          {"/orgs/6083/projects", m{"key": "25", "name": "x"}},
		"POST /orgs/{org}/bindings":                          {"/orgs/6083/bindings", m{"subjectType": "user", "subject": "u", "roles": []string{"viewer"}}},
		"PATCH /orgs/{org}/bindings/{bindingId}":             {"/orgs/6083/bindings/" + orgBinding, m{"roles": []string{"editor"}}},
		"DELETE /orgs/{org}/bindings/{bindingId}":            {"/orgs/6083/bindings/" + orgBinding, nil},
		"PATCH /projects/{org}/{proj}":                       {proj, m{"name": "x"}},
		"POST /projects/{org}/{proj}/prefix":                 {proj + "/prefix", m{"prefix": "zz", "confirmPrefix": "6083-23"}},
		"POST /projects/{org}/{proj}/items":                  {proj + "/items", m{"type": "part", "parentId": tr.a200, "name": "x"}},
		"PATCH /items/{itemId}":                              {"/items/" + tr.p401, m{"name": "x"}},
		"POST /items/{itemId}/obsolete":                      {"/items/" + tr.p401 + "/obsolete", nil},
		"POST /items/{itemId}/restore":                       {"/items/" + tr.p001 + "/restore", nil},
		"POST /projects/{org}/{proj}/bindings":               {proj + "/bindings", m{"subjectType": "user", "subject": "u", "roles": []string{"viewer"}}},
		"PATCH /projects/{org}/{proj}/bindings/{bindingId}":  {proj + "/bindings/" + projBinding, m{"roles": []string{"editor"}}},
		"DELETE /projects/{org}/{proj}/bindings/{bindingId}": {proj + "/bindings/" + projBinding, nil},
		"POST /projects/{org}/{proj}/bom/lines":              {bomp + "/lines", lineBody(tr.a200, "item", tr.p201, 1)},
		"PATCH /projects/{org}/{proj}/bom/lines/{lineId}":    {bomp + "/lines/" + str(line["id"]), m{"quantity": 2}},
		"DELETE /projects/{org}/{proj}/bom/lines/{lineId}":   {bomp + "/lines/" + str(line["id"]), nil},
		"POST /projects/{org}/{proj}/bom/custom-parts":       {bomp + "/custom-parts", m{"name": "x"}},
		"PATCH /projects/{org}/{proj}/bom/custom-parts/{customPartId}": {
			bomp + "/custom-parts/" + str(custom["id"]), m{"name": "x"}},
		"POST /projects/{org}/{proj}/bom/custom-parts/{customPartId}/link": {
			bomp + "/custom-parts/" + str(custom["id"]) + "/link", m{"partbookId": strings.Repeat("a", 24)}},
		"POST /projects/{org}/{proj}/bom/partbook-refresh": {bomp + "/partbook-refresh", nil},
		"PUT /projects/{org}/{proj}/bom/overrides/{targetKind}/{targetId}": {
			bomp + "/overrides/item/" + tr.p401, m{"spares": 3}},
		"DELETE /projects/{org}/{proj}/bom/overrides/{targetKind}/{targetId}": {bomp + "/overrides/item/" + tr.p401, nil},
		"POST /projects/{org}/{proj}/bom/spare-rules": {
			bomp + "/spare-rules", ruleBody("material", "nope", 0.5, 0, 1)},
		"PATCH /projects/{org}/{proj}/bom/spare-rules/{ruleId}":  {bomp + "/spare-rules/" + str(rule["id"]), m{"add": 1}},
		"DELETE /projects/{org}/{proj}/bom/spare-rules/{ruleId}": {bomp + "/spare-rules/" + str(rule["id"]), nil},
		"POST /projects/{org}/{proj}/bom/releases":               {bomp + "/releases", m{}},
		"PATCH /projects/{org}/{proj}/bom/releases/{releaseNo}":  {bomp + "/releases/1", m{"label": "x"}},
		"POST /projects/{org}/{proj}/bom/releases/{releaseNo}/share-link": {
			bomp + "/releases/1/share-link", nil},
	}

	// The spec decides what must be in the table and what is read.
	ops, err := apitest.Operations()
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	var reads []string
	for _, op := range ops {
		documented[op.Key()] = true
		if op.Method == http.MethodGet {
			if isOrgScoped(op.Path) {
				reads = append(reads, op.Path)
			}
			continue
		}
		_, listed := writes[op.Key()]
		if allowed := slices.Contains(writesAllowedWhenArchived, op.Key()); listed == allowed {
			t.Errorf("write operation %q: add it to the table here (or, if it must work in an archived org, to writesAllowedWhenArchived)", op.Key())
		}
		if listed && !slices.Contains(op.Codes, http.StatusConflict) {
			t.Errorf("%q does not document 409", op.Key())
		}
	}
	for key := range writes {
		if !documented[key] {
			t.Errorf("%q is not in api/openapi.yaml", key)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	fill := strings.NewReplacer("{org}", "6083", "{proj}", "23", "{itemId}", tr.p401,
		"{partNumber}", "6083-23-P-0401", "{releaseNo}", "1")
	snapshot := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, path := range reads {
			p := fill.Replace(path)
			if strings.Contains(p, "{") {
				t.Fatalf("no value for a parameter of GET %s", path)
			}
			out[p] = string(w.status(w.do("GET", p, w.admin, nil), 200).Body)
		}
		return out
	}
	w.archive("6083")
	before := snapshot()

	call := func(key, token string, opts ...apitest.CallOption) *apitest.Resp {
		method, _, _ := strings.Cut(key, " ")
		return w.do(method, writes[key].path, token, writes[key].body, append(opts, apitest.InvalidRequest())...)
	}
	for key := range writes {
		t.Run(key, func(t *testing.T) {
			sub := *w
			sub.t = t
			// Before If-Match: neither a missing nor a stale tag matters.
			sub.code(call(key, w.admin), 409, "org_archived")
			sub.code(call(key, w.admin, apitest.IfMatch(`"999"`)), 409, "org_archived")
			// After authentication and permissions.
			sub.code(call(key, viewer), 403, "forbidden")
			sub.code(call(key, ""), 401, "unauthenticated")
		})
	}
	// Someone who cannot see the private project learns nothing about it.
	w.code(w.do("POST", "/projects/6083/24/items", stranger,
		m{"type": "part", "parentId": "x", "name": "x"}), 404, "not_found")
	// A project admin may not change the prefix, archived or not.
	w.code(call("POST /projects/{org}/{proj}/prefix", padmin), 403, "forbidden")
	w.code(call("PATCH /projects/{org}/{proj}", padmin), 409, "org_archived")

	// Nothing was written, and every read still answers.
	for path, body := range snapshot() {
		if body != before[path] {
			t.Errorf("GET %s changed:\n%s\n%s", path, before[path], body)
		}
	}

	// Anonymous reads of the public project keep working.
	for _, path := range []string{proj, proj + "/items", "/items/" + tr.p401, "/part-numbers/6083-23-P-0401",
		bomp, bomp + "/lines", bomp + "/totals", bomp + "/releases", bomp + "/releases/1"} {
		w.status(w.do("GET", path, "", nil), 200)
	}

	// Only the view scopes are left, for admins too.
	wantView := "[numbering:view bom:view core:view]"
	for name, token := range map[string]string{"admin": w.admin, "padmin": padmin, "viewer": viewer, "anonymous": ""} {
		want := wantView
		if name == "anonymous" {
			want = "[numbering:view bom:view]"
		}
		p := w.status(w.do("GET", proj, token, nil), 200).JSON(t)
		if str(p["myScopes"]) != want || p["orgStatus"] != "archived" {
			t.Fatalf("%s: %v %v", name, p["myScopes"], p["orgStatus"])
		}
	}
	for _, it := range w.status(w.do("GET", "/projects", w.admin, nil), 200).JSON(t)["items"].([]any) {
		if p := it.(m); str(p["myScopes"]) != wantView || p["orgStatus"] != "archived" {
			t.Fatalf("%v", p)
		}
	}

	keys := func(query string, token string) string {
		t.Helper()
		var out []string
		for _, it := range w.status(w.do("GET", "/orgs"+query, token, nil), 200).JSON(t)["items"].([]any) {
			out = append(out, str(it.(m)["key"]))
		}
		slices.Sort(out)
		return str(out)
	}
	if got := keys("", w.admin); got != "[6083 live]" {
		t.Fatal(got)
	}
	if got := keys("?status=active", w.admin); got != "[live]" {
		t.Fatal(got)
	}
	if got := keys("?status=archived", w.admin); got != "[6083]" {
		t.Fatal(got)
	}
	// The filter narrows what the caller can see; it does not widen it.
	if got := keys("?status=archived", stranger); got != "[6083]" { // through the public project
		t.Fatal(got)
	}
	if got := keys("?status=active", viewer); got != "[]" {
		t.Fatal(got)
	}
	for _, q := range []string{"?status=gone", "?status=", "?status=Archived"} {
		r := w.code(w.do("GET", "/orgs"+q, w.admin, nil, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["status"] != "invalid" {
			t.Fatalf("%s: %s", q, r.Body)
		}
	}

	// Unarchiving restores writing and the scopes.
	w.status(w.orgCall("POST", "6083", "/unarchive", nil), 200)
	p := w.status(w.do("GET", proj, w.admin, nil), 200).JSON(t)
	if p["orgStatus"] != "active" || !strings.Contains(str(p["myScopes"]), "bom:release") {
		t.Fatalf("%v", p)
	}
	w.status(w.patchItem(tr.p401, m{"name": "Again"}), 200)
	w.mkItem("6083", "23", "part", tr.a200, "New")
	w.mkLine("6083", "23", tr.a200, "item", tr.p201, 1)
	w.createProject("6083", "25", nil)
	w.signIn("u")
	w.bind("/orgs/6083", "user", "u", "viewer")
	w.status(w.orgCall("PATCH", "6083", "", m{"name": "Back"}), 200)
}
