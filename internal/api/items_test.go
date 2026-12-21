package api_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

// newWorldWith is newWorld with extra apitest options (for example the serial
// scheme).
func newWorldWith(t *testing.T, env map[string]string, opts ...apitest.Option) *world {
	t.Helper()
	e := apitest.New(t, append([]apitest.Option{apitest.WithEnv(env)}, opts...)...)
	return &world{t: t, env: e, admin: e.AdminToken(t, "root")}
}

func itemsPath(org, proj string) string { return "/projects/" + org + "/" + proj + "/items" }

// listItems returns the items of a project keyed by code.
func (w *world) listItems(org, proj string) map[string]m {
	w.t.Helper()
	r := w.status(w.do("GET", itemsPath(org, proj), w.admin, nil), 200)
	var body struct {
		Items []m `json:"items"`
	}
	r.Decode(w.t, &body)
	out := map[string]m{}
	for _, it := range body.Items {
		out[str(it["code"])] = it
	}
	return out
}

func (w *world) topID(org, proj string) string {
	w.t.Helper()
	return str(w.listItems(org, proj)[w.topCode(org, proj)]["id"])
}

func (w *world) topCode(org, proj string) string {
	w.t.Helper()
	for code, it := range w.listItems(org, proj) {
		if it["parentId"] == nil {
			return code
		}
	}
	w.t.Fatal("no top assembly")
	return ""
}

func (w *world) createItemR(token, org, proj string, body m, opts ...apitest.CallOption) *apitest.Resp {
	return w.do("POST", itemsPath(org, proj), token, body, opts...)
}

// mkItem creates an item as the server admin and returns the response body.
func (w *world) mkItem(org, proj, typ, parent, name string) m {
	w.t.Helper()
	return w.status(w.createItemR(w.admin, org, proj, m{"type": typ, "parentId": parent, "name": name}), 201).JSON(w.t)
}

func (w *world) getItem(id string) *apitest.Resp {
	w.t.Helper()
	return w.status(w.do("GET", "/items/"+id, w.admin, nil), 200)
}

// itemCall sends method /items/{id}{suffix} with the item's current ETag.
func (w *world) itemCall(token, method, id, suffix string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	cur := w.getItem(id)
	opts = append([]apitest.CallOption{apitest.IfMatch(etag(cur))}, opts...)
	return w.do(method, "/items/"+id+suffix, token, body, opts...)
}

func (w *world) patchItem(id string, body m, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	return w.itemCall(w.admin, "PATCH", id, "", body, opts...)
}
func (w *world) obsolete(id string) *apitest.Resp {
	w.t.Helper()
	return w.itemCall(w.admin, "POST", id, "/obsolete", nil)
}
func (w *world) restore(id string) *apitest.Resp {
	w.t.Helper()
	return w.itemCall(w.admin, "POST", id, "/restore", nil)
}

// xxyyTree is the example tree of spec 4.1: 0200 and 0300 under the top
// assembly, 0400 under 0200, parts P-0001, P-0201 and P-0401.
type xxyyTree struct {
	top, a100, a200, a300, a400 string
	p001, p201, p401            string
}

func (w *world) buildTree(org, proj string) xxyyTree {
	w.t.Helper()
	top := w.topID(org, proj)
	var tr xxyyTree
	tr.top = top
	tr.a100 = str(w.mkItem(org, proj, "assembly", top, "Drivetrain")["id"])
	tr.a200 = str(w.mkItem(org, proj, "assembly", top, "Arm")["id"])
	tr.a300 = str(w.mkItem(org, proj, "assembly", top, "Intake")["id"])
	tr.a400 = str(w.mkItem(org, proj, "assembly", tr.a200, "Wrist")["id"])
	tr.p001 = str(w.mkItem(org, proj, "part", top, "Bumper")["id"])
	tr.p201 = str(w.mkItem(org, proj, "part", tr.a200, "Tube")["id"])
	tr.p401 = str(w.mkItem(org, proj, "part", tr.a400, "Plate")["id"])
	return tr
}

func TestItemNumbering(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)

	// A new project has only the top assembly 0000.
	items := w.listItems("6083", "23")
	if len(items) != 1 || items["A-0000"]["partNumber"] != "6083-23-A-0000" || items["A-0000"]["folderPath"] != "" ||
		items["A-0000"]["parentId"] != nil || items["A-0000"]["name"] != "Project 23" {
		t.Fatalf("%v", items)
	}
	top := str(items["A-0000"]["id"])

	// First assembly is A-0100, the first part under it P-0101.
	r := w.status(w.createItemR(w.admin, "6083", "23", m{"type": "assembly", "parentId": top, "name": "Drive", "description": "d"}), 201)
	a := r.JSON(t)
	if a["code"] != "A-0100" || a["partNumber"] != "6083-23-A-0100" || a["folderPath"] != "6083-23-A-0100" ||
		a["status"] != "active" || a["version"] != float64(1) || a["parentId"] != top || a["scheme"] != "xxyy" ||
		a["projectKey"] != "6083/23" || a["description"] != "d" || str(a["schemeData"]) != "map[assemblyNo:1 partNo:0]" {
		t.Fatalf("%v", a)
	}
	if cb, _ := a["createdBy"].(m); cb["id"] != "root" || cb["name"] == "" {
		t.Fatalf("createdBy: %v", a["createdBy"])
	}
	if r.Header.Get("Location") != "/api/v1/items/"+str(a["id"]) || etag(r) != `"1"` {
		t.Fatalf("%v", r.Header)
	}
	p := w.mkItem("6083", "23", "part", str(a["id"]), "Gear")
	if p["code"] != "P-0101" || p["folderPath"] != "6083-23-A-0100" || p["description"] != "" {
		t.Fatalf("%v", p)
	}
	// Counters are not exposed.
	if str(p["schemeData"]) != "map[assemblyNo:1 partNo:1]" {
		t.Fatalf("%v", p["schemeData"])
	}

	// An obsolete number is never issued again.
	w.status(w.obsolete(str(p["id"])), 200)
	p2 := w.mkItem("6083", "23", "part", str(a["id"]), "Gear 2")
	if p2["code"] != "P-0102" {
		t.Fatalf("%v", p2)
	}
	// Same for assemblies: obsolete the newest one, the next is still new.
	a2 := w.mkItem("6083", "23", "assembly", top, "Arm")
	w.status(w.obsolete(str(a2["id"])), 200)
	if a3 := w.mkItem("6083", "23", "assembly", top, "Arm 2"); a3["code"] != "A-0300" {
		t.Fatalf("%v", a3)
	}
	if got := w.metricCount("part"); got != 2 {
		t.Fatalf("items_created{part} = %v", got)
	}
}

func (w *world) metricCount(typ string) float64 {
	w.t.Helper()
	mfs, err := w.env.Metrics.Registry.Gather()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "part_numbers_items_created_total" {
			continue
		}
		for _, mm := range mf.GetMetric() {
			for _, l := range mm.GetLabel() {
				if l.GetName() == "type" && l.GetValue() == typ {
					return mm.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestItemPartNumberUnderOtherAssemblyKeepsXX(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	tr := w.buildTree("6083", "23")
	items := w.listItems("6083", "23")
	// 0400 sits under 0200 yet its part gets XX=04 and YY=01.
	if items["P-0401"]["id"] != tr.p401 || items["P-0201"]["id"] != tr.p201 || items["P-0001"]["id"] != tr.p001 {
		t.Fatalf("%v", items)
	}
	if items["P-0001"]["folderPath"] != "" {
		t.Fatalf("%v", items["P-0001"])
	}
}

func TestItemCreateExhaustion(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	top := w.topID("6083", "23")
	proj := w.projectDoc("6083", "23")
	ctx := t.Context()

	// Assemblies: XX 99 is the last one; seed the counter instead of 99 requests.
	set := func(filter bson.M, field string, v int64) {
		if _, err := w.env.Store.Projects().UpdateOne(ctx, filter, bson.M{"$set": bson.M{field: v}}); err != nil {
			t.Fatal(err)
		}
	}
	set(bson.M{"_id": proj.ID}, "schemeState.nextAssemblyNo", 99)
	last := w.mkItem("6083", "23", "assembly", top, "Last")
	if last["code"] != "A-9900" {
		t.Fatalf("%v", last)
	}
	before := w.projectDoc("6083", "23")
	nItems := len(w.items(proj.ID))
	w.code(w.createItemR(w.admin, "6083", "23", m{"type": "assembly", "parentId": top, "name": "x"}), 409, "numbers_exhausted")
	after := w.projectDoc("6083", "23")
	if after.TreeVersion != before.TreeVersion || fmt.Sprint(after.SchemeState) != fmt.Sprint(before.SchemeState) ||
		len(w.items(proj.ID)) != nItems {
		t.Fatalf("state changed by a failed allocation: %+v -> %+v", before, after)
	}
	// Parts are unaffected by the assembly counter exhaustion.
	if p := w.mkItem("6083", "23", "part", top, "ok"); p["code"] != "P-0001" {
		t.Fatalf("%v", p)
	}
}

func TestItemCreatePartExhaustion(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	top := w.topID("6083", "23")
	asm := w.mkItem("6083", "23", "assembly", top, "Asm")
	id := str(asm["id"])
	setNext := func(n int64) {
		if _, err := w.env.Store.Items().UpdateOne(t.Context(), bson.M{"_id": id},
			bson.M{"$set": bson.M{"schemeData.nextPartNo": n}}); err != nil {
			t.Fatal(err)
		}
	}
	setNext(99)
	if p := w.mkItem("6083", "23", "part", id, "Last"); p["code"] != "P-0199" {
		t.Fatalf("%v", p)
	}
	proj := w.projectDoc("6083", "23")
	before, n := w.items(proj.ID), 0
	w.code(w.createItemR(w.admin, "6083", "23", m{"type": "part", "parentId": id, "name": "x"}), 409, "numbers_exhausted")
	after := w.items(proj.ID)
	if len(after) != len(before) || w.projectDoc("6083", "23").TreeVersion != proj.TreeVersion {
		t.Fatalf("state changed")
	}
	for _, it := range after {
		if it.ID == id {
			if fmt.Sprint(it.SchemeData["nextPartNo"]) != "100" {
				t.Fatalf("counter moved: %v", it.SchemeData)
			}
			n++
		}
	}
	if n != 1 {
		t.Fatal("parent missing")
	}
}

func TestItemCreateValidation(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	w.createProject("6083", "24", nil)
	top := w.topID("6083", "23")
	other := w.topID("6083", "24")
	asm := str(w.mkItem("6083", "23", "assembly", top, "Asm")["id"])
	part := str(w.mkItem("6083", "23", "part", asm, "Part")["id"])
	obs := str(w.mkItem("6083", "23", "assembly", top, "Obs")["id"])
	w.status(w.obsolete(obs), 200)
	proj := w.projectDoc("6083", "23")
	n := len(w.items(proj.ID))

	bad := []struct {
		name  string
		body  m
		field string
	}{
		{"assembly without parentId", m{"type": "assembly", "name": "x"}, "parentId"},
		{"part without parentId", m{"type": "part", "name": "x"}, "parentId"},
		{"empty parentId", m{"type": "part", "parentId": "", "name": "x"}, "parentId"},
		{"parent missing", m{"type": "part", "parentId": "nope", "name": "x"}, "parentId"},
		{"parent in another project", m{"type": "part", "parentId": other, "name": "x"}, "parentId"},
		{"parent is a part", m{"type": "part", "parentId": part, "name": "x"}, "parentId"},
		{"no type", m{"parentId": top, "name": "x"}, "type"},
		{"bad type", m{"type": "cots", "parentId": top, "name": "x"}, "type"},
		{"no name", m{"type": "part", "parentId": top}, "name"},
		{"empty name", m{"type": "part", "parentId": top, "name": ""}, "name"},
		{"padded name", m{"type": "part", "parentId": top, "name": " x"}, "name"},
		{"long name", m{"type": "part", "parentId": top, "name": strings.Repeat("n", 101)}, "name"},
		{"long description", m{"type": "part", "parentId": top, "name": "x", "description": strings.Repeat("d", 2001)}, "description"},
		{"unknown field", m{"type": "part", "parentId": top, "name": "x", "code": "P-0999"}, "code"},
	}
	for _, c := range bad {
		r := w.code(w.createItemR(w.admin, "6083", "23", c.body, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()[c.field] == "" {
			t.Errorf("%s: no field error for %s: %s", c.name, c.field, r.Body)
		}
	}
	// Limits that are fine.
	w.status(w.createItemR(w.admin, "6083", "23", m{"type": "part", "parentId": top, "name": strings.Repeat("n", 100),
		"description": strings.Repeat("d", 2000)}), 201)
	// An obsolete parent is a 409, not a 400.
	w.code(w.createItemR(w.admin, "6083", "23", m{"type": "part", "parentId": obs, "name": "x"}), 409, "invalid_parent")
	if got := len(w.items(proj.ID)); got != n+1 {
		t.Fatalf("items %d, want %d", got, n+1)
	}
}

func TestItemCreateConcurrent(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	top := w.topID("6083", "23")
	asm := str(w.mkItem("6083", "23", "assembly", top, "Asm")["id"])

	const n = 50
	var wg sync.WaitGroup
	res := make([]*apitest.Resp, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i] = w.createItemR(w.admin, "6083", "23", m{"type": "part", "parentId": asm, "name": fmt.Sprintf("p%d", i)})
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i, r := range res {
		if r.Status != 201 {
			t.Fatalf("request %d: %d %s", i, r.Status, r.Body)
		}
		seen[str(r.JSON(t)["code"])] = true
	}
	if len(seen) != n {
		t.Fatalf("%d distinct codes, want %d", len(seen), n)
	}
	for i := 1; i <= n; i++ {
		if !seen[fmt.Sprintf("P-01%02d", i)] {
			t.Fatalf("missing P-01%02d in %v", i, seen)
		}
	}
	// A 51st one fails only when the counter is really exhausted (99).
	if got := w.projectDoc("6083", "23").TreeVersion; got < n+2 {
		t.Fatalf("treeVersion %d", got)
	}
}
