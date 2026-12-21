package api_test

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

// changePrefix posts a prefix change with the project's current ETag.
func (w *world) changePrefix(token, org, proj string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	cur := w.status(w.do("GET", "/projects/"+org+"/"+proj, w.admin, nil), 200)
	opts = append([]apitest.CallOption{apitest.IfMatch(etag(cur))}, opts...)
	return w.do("POST", "/projects/"+org+"/"+proj+"/prefix", token, body, opts...)
}

func TestPrefixChangeRequiresServerAdmin(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	padmin := w.signIn("padmin")
	w.bind("/projects/6083/23", "user", "padmin", "admin")
	body := m{"prefix": "new-one", "confirmPrefix": "6083-23"}
	// A project admin (and an org admin) gets 403, a stranger 404.
	w.code(w.changePrefix(padmin, "6083", "23", body), 403, "forbidden")
	oadmin := w.signIn("oadmin")
	w.bind("/orgs/6083", "user", "oadmin", "admin")
	w.code(w.changePrefix(oadmin, "6083", "23", body), 403, "forbidden")
	w.code(w.changePrefix(w.signIn("nobody"), "6083", "23", body), 404, "not_found")
	w.code(w.do("POST", "/projects/6083/23/prefix", "", body, apitest.IfMatch(`"1"`)), 401, "unauthenticated")
	if got := w.projectDoc("6083", "23"); got.Prefix != "6083-23" || got.Version != 1 {
		t.Fatalf("%+v", got)
	}
	w.status(w.changePrefix(w.admin, "6083", "23", body), 200)
}

func TestPrefixChangeConfirmAndValidation(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	for _, body := range []m{
		{"prefix": "xx-yy"},                                // confirmPrefix missing
		{"prefix": "xx-yy", "confirmPrefix": ""},           // empty
		{"prefix": "xx-yy", "confirmPrefix": "wrong"},      // mismatch
		{"prefix": "xx-yy", "confirmPrefix": "6083-23 "},   // not trimmed
		{"prefix": "xx-yy", "confirmPrefix": "6083-23-xx"}, // not equal
	} {
		r := w.code(w.changePrefix(w.admin, "6083", "23", body, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["confirmPrefix"] == "" {
			t.Fatalf("%v: no confirmPrefix field error: %s", body, r.Body)
		}
	}
	for _, p := range []string{"", "a", "-ab", "ab-", "a--b", "a b", "a_b", "ab.cd", strings.Repeat("x", 41)} {
		r := w.code(w.changePrefix(w.admin, "6083", "23", m{"prefix": p, "confirmPrefix": "6083-23"}, apitest.InvalidRequest()), 400, "invalid_request")
		if r.FieldErrors()["prefix"] == "" {
			t.Fatalf("%q: %s", p, r.Body)
		}
	}
	w.code(w.changePrefix(w.admin, "6083", "23", m{"prefix": "xx-yy", "confirmPrefix": "6083-23", "x": 1}, apitest.InvalidRequest()), 400, "invalid_request")
	if got := w.projectDoc("6083", "23"); got.Prefix != "6083-23" || got.Version != 1 {
		t.Fatalf("%+v", got)
	}
	// 40 characters is the maximum.
	long := strings.Repeat("x", 40)
	w.status(w.changePrefix(w.admin, "6083", "23", m{"prefix": long, "confirmPrefix": "6083-23"}), 200)
}

func TestPrefixChangeIfMatch(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	body := m{"prefix": "new-one", "confirmPrefix": "6083-23"}
	post := func(opts ...apitest.CallOption) *apitest.Resp {
		return w.do("POST", "/projects/6083/23/prefix", w.admin, body, opts...)
	}
	w.code(post(apitest.InvalidRequest()), 428, "if_match_required")
	w.code(post(apitest.IfMatch("*")), 428, "if_match_required")
	w.code(post(apitest.IfMatch(`"5"`)), 412, "version_conflict")
	w.code(post(apitest.IfMatch(`W/"1"`)), 412, "version_conflict")
	w.code(post(apitest.IfMatch(`abc`), apitest.InvalidRequest()), 400, "invalid_request")
	r := w.status(post(apitest.IfMatch(`"1"`)), 200)
	// The same request replayed is now stale.
	w.code(post(apitest.IfMatch(`"1"`)), 412, "version_conflict")
	if etag(r) != `"2"` {
		t.Fatal(etag(r))
	}
}

func TestPrefixChangeWritesNoItemsAndKeepsAliases(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	doc := w.projectDoc("6083", "23")
	// Two more items, written directly (item endpoints are a later phase).
	for i, code := range []string{"A-0100", "P-0101"} {
		parent := w.items(doc.ID)[0].ID
		if _, err := w.env.Store.Items().InsertOne(t.Context(), store.Item{
			ID: store.NewID(), ProjectID: doc.ID, Type: store.ItemTypePart, Code: code, ParentID: &parent,
			Name: "n", Status: store.StatusActive, Version: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
			SchemeData: bson.M{"i": int64(i)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	before := rawItems(t, w, doc.ID)

	r := w.status(w.changePrefix(w.admin, "6083", "23", m{"prefix": "Robo-23", "confirmPrefix": "6083-23"}), 200)
	res := r.JSON(t)
	if res["prefix"] != "Robo-23" || res["previousPrefix"] != "6083-23" || res["affectedItems"] != float64(3) || res["version"] != float64(2) || etag(r) != `"2"` {
		t.Fatalf("%v", res)
	}
	if after := rawItems(t, w, doc.ID); !reflect.DeepEqual(before, after) {
		t.Fatal("item documents changed during a prefix change")
	}

	// The project shows the new prefix (case preserved) and the old one as previous.
	p := w.status(w.do("GET", "/projects/6083/23", w.admin, nil), 200).JSON(t)
	if p["prefix"] != "Robo-23" || str(p["previousPrefixes"]) != "[6083-23]" {
		t.Fatalf("%v", p)
	}
	var al store.PrefixAlias
	if err := w.env.Store.PrefixAliases().FindOne(t.Context(), bson.M{"prefixLower": "6083-23"}).Decode(&al); err != nil {
		t.Fatal(err)
	}
	if al.ProjectID != doc.ID || al.Prefix != "6083-23" || al.RetiredAt.IsZero() {
		t.Fatalf("%+v", al)
	}
	if got := w.projectDoc("6083", "23"); got.PrefixLower != "robo-23" || got.Version != 2 {
		t.Fatalf("%+v", got)
	}
	// Audit line with old/new prefix and the item count.
	lines := w.auditLines(`"action":"prefix_change"`)
	if len(lines) != 1 || !strings.Contains(lines[0], `"from":"6083-23"`) || !strings.Contains(lines[0], `"to":"Robo-23"`) ||
		!strings.Contains(lines[0], `"to":3`) || !strings.Contains(lines[0], `"actor":"root"`) {
		t.Fatalf("%v", lines)
	}

	// A second change retires the second prefix too, in order.
	w.status(w.changePrefix(w.admin, "6083", "23", m{"prefix": "third", "confirmPrefix": "Robo-23"}), 200)
	p = w.status(w.do("GET", "/projects/6083/23", w.admin, nil), 200).JSON(t)
	if str(p["previousPrefixes"]) != "[6083-23 Robo-23]" {
		t.Fatalf("%v", p["previousPrefixes"])
	}
	// The old confirmation no longer works.
	w.code(w.changePrefix(w.admin, "6083", "23", m{"prefix": "fourth", "confirmPrefix": "Robo-23"}, apitest.InvalidRequest()), 400, "invalid_request")
}

func rawItems(t *testing.T, w *world, projectID string) []bson.Raw {
	t.Helper()
	cur, err := w.env.Store.Items().Find(t.Context(), bson.M{"projectId": projectID}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatal(err)
	}
	var out []bson.Raw
	if err := cur.All(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPrefixTakenAndAliasReuse(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	w.createProject("6083", "24", nil)
	change := func(proj, from, to string) *apitest.Resp {
		return w.changePrefix(w.admin, "6083", proj, m{"prefix": to, "confirmPrefix": from})
	}

	// Another project's current prefix, in any letter case.
	w.code(change("23", "6083-23", "6083-24"), 409, "prefix_taken")
	if got := w.projectDoc("6083", "23"); got.Prefix != "6083-23" || got.Version != 1 {
		t.Fatalf("failed change modified the project: %+v", got)
	}
	// Retire project 24's prefix; it stays reserved for 24 as an alias.
	w.status(change("24", "6083-24", "bee"), 200)
	w.code(change("23", "6083-23", "6083-24"), 409, "prefix_taken")
	w.code(change("23", "6083-23", "bee"), 409, "prefix_taken")
	w.code(change("23", "6083-23", "BEE"), 409, "prefix_taken")
	if n, _ := w.env.Store.PrefixAliases().CountDocuments(t.Context(), bson.M{}); n != 1 {
		t.Fatalf("aliases = %d after rejected changes", n)
	}
	// The alias owner can take its old prefix back; the alias record is consumed.
	r := w.status(change("24", "bee", "6083-24"), 200).JSON(t)
	if r["prefix"] != "6083-24" || r["previousPrefix"] != "bee" {
		t.Fatalf("%v", r)
	}
	p := w.status(w.do("GET", "/projects/6083/24", w.admin, nil), 200).JSON(t)
	if p["prefix"] != "6083-24" || str(p["previousPrefixes"]) != "[bee]" {
		t.Fatalf("%v", p)
	}
	n, _ := w.env.Store.PrefixAliases().CountDocuments(t.Context(), bson.M{"prefixLower": "6083-24"})
	if n != 0 {
		t.Fatal("alias for the restored prefix still exists")
	}
	// ... and "bee" is now an alias of 24, so 23 still cannot have it.
	w.code(change("23", "6083-23", "bee"), 409, "prefix_taken")
	// 6083-23 is free for nobody else; 23 itself may switch away and back.
	w.status(change("23", "6083-23", "other"), 200)
	w.status(change("23", "other", "6083-23"), 200)
}

func TestPrefixSameValueIsNoOp(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	r := w.status(w.changePrefix(w.admin, "6083", "23", m{"prefix": "6083-23", "confirmPrefix": "6083-23"}), 200)
	res := r.JSON(t)
	if _, has := res["previousPrefix"]; has || res["affectedItems"] != float64(0) || res["version"] != float64(1) || etag(r) != `"1"` {
		t.Fatalf("%v %v", res, r.Header)
	}
	if n, _ := w.env.Store.PrefixAliases().CountDocuments(t.Context(), bson.M{}); n != 0 {
		t.Fatal("alias created for a no-op")
	}
	if len(w.auditLines(`"action":"prefix_change"`)) != 0 {
		t.Fatal("no-op was audited")
	}
	// Changing only the letter case is a real change but needs no alias.
	w.createOrg("cd")
	w.createProject("cd", "ab", nil)
	res = w.status(w.changePrefix(w.admin, "cd", "ab", m{"prefix": "CD-ab", "confirmPrefix": "cd-ab"}), 200).JSON(t)
	if res["prefix"] != "CD-ab" || res["affectedItems"] != float64(1) {
		t.Fatalf("%v", res)
	}
	p := w.status(w.do("GET", "/projects/cd/ab", w.admin, nil), 200).JSON(t)
	if p["prefix"] != "CD-ab" || str(p["previousPrefixes"]) != "[]" {
		t.Fatalf("%v", p)
	}
}

func TestConcurrentPrefixClaimsHaveOneWinner(t *testing.T) {
	w := newWorld(t, nil)
	w.createOrg("o")
	keys := []string{"p1", "p2", "p3", "p4", "p5"}
	tags := map[string]string{}
	for _, k := range keys {
		w.createProject("o", k, nil)
		tags[k] = etag(w.status(w.do("GET", "/projects/o/"+k, w.admin, nil), 200))
	}
	var wg sync.WaitGroup
	results := make([]*apitest.Resp, len(keys))
	for i, k := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = w.do("POST", "/projects/o/"+k+"/prefix", w.admin,
				m{"prefix": "contested", "confirmPrefix": "o-" + k}, apitest.IfMatch(tags[k]))
		}()
	}
	wg.Wait()
	won := 0
	for _, r := range results {
		switch {
		case r.Status == 200:
			won++
		case r.Status == 409 && r.ErrorCode() == "prefix_taken":
		case r.Status == 412 && r.ErrorCode() == "version_conflict":
		default:
			t.Fatalf("unexpected: %d %s", r.Status, r.Body)
		}
	}
	if won != 1 {
		t.Fatalf("%d winners", won)
	}
	if n, _ := w.env.Store.Projects().CountDocuments(t.Context(), bson.M{"prefixLower": "contested"}); n != 1 {
		t.Fatalf("%d projects hold the prefix", n)
	}
}
