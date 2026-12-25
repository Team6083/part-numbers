package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func (w *world) mkMaterial(name string, extra m) m {
	w.t.Helper()
	body := m{"name": name}
	for k, v := range extra {
		body[k] = v
	}
	return w.status(w.do("POST", "/materials", w.admin, body), 201).JSON(w.t)
}

// setMaterialStatus changes a material's status as the server admin.
func (w *world) setMaterialStatus(id, status string) *apitest.Resp {
	w.t.Helper()
	return w.matCall(w.admin, id, m{"status": status})
}

// matCall sends PATCH /materials/{id} with the current ETag. The current
// version is read from the list, as there is no single-material read.
func (w *world) matCall(token, id string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	var list struct {
		Items []m `json:"items"`
	}
	w.status(w.do("GET", "/materials", w.admin, nil), 200).Decode(w.t, &list)
	for _, it := range list.Items {
		if it["id"] == id {
			tag := `"` + str(int64(it["version"].(float64))) + `"`
			opts = append([]apitest.CallOption{apitest.IfMatch(tag)}, opts...)
			return w.do("PATCH", "/materials/"+id, token, body, opts...)
		}
	}
	w.t.Fatalf("material %s not listed", id)
	return nil
}

func TestMaterialLifecycle(t *testing.T) {
	w := newWorld(t, nil)
	alice := w.signIn("alice")

	// Reading needs a signed-in caller; writing needs a server admin.
	w.code(w.do("GET", "/materials", "", nil), 401, "unauthenticated")
	w.code(w.do("POST", "/materials", alice, m{"name": "PLA"}), 403, "forbidden")
	w.code(w.do("POST", "/materials", "", m{"name": "PLA"}), 401, "unauthenticated")
	if got := w.status(w.do("GET", "/materials", alice, nil), 200).JSON(t)["items"]; len(got.([]any)) != 0 {
		t.Fatalf("%v", got)
	}

	// Create: 201 with ETag and defaults.
	r := w.status(w.do("POST", "/materials", w.admin, m{"name": "3D PLA+"}), 201)
	pla := r.JSON(t)
	if etag(r) != `"1"` || pla["status"] != "active" || pla["sortOrder"] != float64(0) || pla["version"] != float64(1) ||
		r.Header.Get("Location") != "/api/v1/materials/"+str(pla["id"]) {
		t.Fatalf("%v %v", r.Header, pla)
	}
	alu := w.mkMaterial("6061-T6 Aluminium", m{"sortOrder": -5})
	w.mkMaterial("Brass", m{"sortOrder": 10})
	w.mkMaterial("Acrylic", nil) // sortOrder 0, ties with PLA+ and sorts before it by name

	// Names are unique ignoring case; invalid bodies are rejected.
	w.code(w.do("POST", "/materials", w.admin, m{"name": "3d pla+"}), 409, "material_exists")
	w.code(w.do("POST", "/materials", w.admin, m{"name": "6061-T6 ALUMINIUM"}), 409, "material_exists")
	for _, body := range []m{{"name": ""}, {"name": " x"}, {"name": strings.Repeat("n", 101)}, {"name": "x", "status": "retired"}, {}} {
		w.code(w.do("POST", "/materials", w.admin, body, apitest.InvalidRequest()), 400, "invalid_request")
	}

	names := func(path string) []string {
		var list struct {
			Items []m `json:"items"`
		}
		w.status(w.do("GET", path, alice, nil), 200).Decode(t, &list)
		var out []string
		for _, it := range list.Items {
			out = append(out, str(it["name"]))
		}
		return out
	}
	// By sortOrder, then name ("3D" sorts before "Acrylic").
	if got := names("/materials"); strings.Join(got, "|") != "6061-T6 Aluminium|3D PLA+|Acrylic|Brass" {
		t.Fatalf("%v", got)
	}

	// PATCH: If-Match is required, stale tags fail, admin only.
	id := str(alu["id"])
	w.code(w.do("PATCH", "/materials/"+id, w.admin, m{"status": "retired"}, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("PATCH", "/materials/"+id, w.admin, m{"status": "retired"}, apitest.IfMatch(`"9"`)), 412, "version_conflict")
	w.code(w.matCall(alice, id, m{"status": "retired"}), 403, "forbidden")
	w.code(w.do("PATCH", "/materials/"+id, "", m{"status": "retired"}, apitest.IfMatch(`"1"`)), 401, "unauthenticated")
	w.code(w.do("PATCH", "/materials/nope", w.admin, m{"status": "retired"}, apitest.IfMatch(`"1"`)), 404, "not_found")
	w.code(w.matCall(w.admin, id, m{"status": "gone"}, apitest.InvalidRequest()), 400, "invalid_request")
	w.code(w.matCall(w.admin, id, m{"id": "x"}, apitest.InvalidRequest()), 400, "invalid_request")

	// Rename (also case only), retire, reorder.
	up := w.status(w.matCall(w.admin, id, m{"name": "6061-T6 ALUMINIUM", "status": "retired", "sortOrder": 3}), 200)
	if v := up.JSON(t); etag(up) != `"2"` || v["name"] != "6061-T6 ALUMINIUM" || v["status"] != "retired" || v["sortOrder"] != float64(3) {
		t.Fatalf("%v", v)
	}
	// An empty change is not written.
	if same := w.status(w.matCall(w.admin, id, m{"status": "retired"}), 200); etag(same) != `"2"` {
		t.Fatalf("version bumped: %v", same.Header)
	}
	w.code(w.matCall(w.admin, id, m{"name": "brass"}), 409, "material_exists")

	// Filter by status; other values are rejected.
	if got := names("/materials?status=retired"); len(got) != 1 || got[0] != "6061-T6 ALUMINIUM" {
		t.Fatalf("%v", got)
	}
	if got := names("/materials?status=active"); len(got) != 3 {
		t.Fatalf("%v", got)
	}
	w.code(w.do("GET", "/materials?status=gone", alice, nil, apitest.InvalidRequest()), 400, "invalid_request")
}

func TestMaterialAudit(t *testing.T) {
	w := newWorld(t, nil)
	pla := w.mkMaterial("PLA", m{"sortOrder": 2})
	id := str(pla["id"])

	type change struct {
		Field    string
		From, To any
	}
	records := func(action string) (out [][]change) {
		t.Helper()
		for _, l := range w.auditLines(`"action":"`+action+`"`, id) {
			var rec struct {
				Actor, ObjectType, ObjectID string
				Changes                     []change
			}
			if err := json.Unmarshal([]byte(l), &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Actor != "root" || rec.ObjectType != "material" || rec.ObjectID != id {
				t.Fatalf("%s", l)
			}
			out = append(out, rec.Changes)
		}
		return out
	}
	want := "[[{name <nil> PLA} {status <nil> active} {sortOrder <nil> 2}]]"
	if got := str(records("material_create")); got != want {
		t.Fatalf("create: %s", got)
	}

	// No change and a refused change are not audited.
	w.status(w.matCall(w.admin, id, m{"name": "PLA", "sortOrder": 2}), 200)
	w.mkMaterial("Brass", nil)
	w.code(w.matCall(w.admin, id, m{"name": "brass"}), 409, "material_exists")
	if got := records("material_update"); len(got) != 0 {
		t.Fatalf("%v", got)
	}

	// Only the changed fields are listed.
	w.status(w.matCall(w.admin, id, m{"name": "PLA+", "sortOrder": 2, "status": "retired"}), 200)
	want = "[[{name PLA PLA+} {status active retired}]]"
	if got := str(records("material_update")); got != want {
		t.Fatalf("update: %s", got)
	}
}
