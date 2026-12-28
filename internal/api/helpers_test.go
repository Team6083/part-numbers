package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestMain(m *testing.M) { testutil.TestMainWith(m, checkOperationCoverage) }

type m = map[string]any

// world is a test environment with a server admin token.
type world struct {
	t     *testing.T
	env   *apitest.Env
	admin string
}

func newWorld(t *testing.T, env map[string]string) *world {
	t.Helper()
	e := apitest.New(t, apitest.WithEnv(env))
	return &world{t: t, env: e, admin: e.AdminToken(t, "root")}
}

func (w *world) do(method, path, token string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	return w.env.Do(w.t, method, path, token, body, opts...)
}

// status fails the test unless r has the wanted status, and returns r.
func (w *world) status(r *apitest.Resp, want int) *apitest.Resp {
	w.t.Helper()
	if r.Status != want {
		w.t.Fatalf("status %d, want %d: %s", r.Status, want, r.Body)
	}
	return r
}

// code asserts an error response with the status and error code.
func (w *world) code(r *apitest.Resp, status int, code string) *apitest.Resp {
	w.t.Helper()
	if r.Status != status || r.ErrorCode() != code {
		w.t.Fatalf("got %d %q, want %d %q: %s", r.Status, r.ErrorCode(), status, code, r.Body)
	}
	return r
}

func (w *world) user(sub string, mods ...func(*testutil.Token)) string {
	return w.env.Bearer(w.t, sub, mods...)
}

// signIn makes the user known to the users collection and returns the token.
func (w *world) signIn(sub string, mods ...func(*testutil.Token)) string {
	w.t.Helper()
	tok := w.user(sub, mods...)
	w.status(w.do("GET", "/me", tok, nil), 200)
	return tok
}

func (w *world) createOrg(key string) m {
	w.t.Helper()
	return w.status(w.do("POST", "/orgs", w.admin, m{"key": key, "name": "Org " + key}), 201).JSON(w.t)
}

func (w *world) createProject(org, key string, extra m) m {
	w.t.Helper()
	body := m{"key": key, "name": "Project " + key}
	for k, v := range extra {
		body[k] = v
	}
	return w.status(w.do("POST", "/orgs/"+org+"/projects", w.admin, body), 201).JSON(w.t)
}

func etag(r *apitest.Resp) string { return r.Header.Get("ETag") }

// bind creates a binding as the server admin and returns its response.
func (w *world) bind(scopePath, subjectType, subject string, roles ...string) *apitest.Resp {
	w.t.Helper()
	return w.status(w.do("POST", scopePath+"/bindings", w.admin,
		m{"subjectType": subjectType, "subject": subject, "roles": roles}), 201)
}

func (w *world) projectDoc(org, proj string) store.Project {
	w.t.Helper()
	var o store.Org
	if err := w.env.Store.Orgs().FindOne(w.t.Context(), bson.M{"key": org}).Decode(&o); err != nil {
		w.t.Fatal(err)
	}
	var p store.Project
	if err := w.env.Store.Projects().FindOne(w.t.Context(), bson.M{"orgId": o.ID, "key": proj}).Decode(&p); err != nil {
		w.t.Fatal(err)
	}
	return p
}

func (w *world) items(projectID string) []store.Item {
	w.t.Helper()
	cur, err := w.env.Store.Items().Find(w.t.Context(), bson.M{"projectId": projectID})
	if err != nil {
		w.t.Fatal(err)
	}
	var out []store.Item
	if err := cur.All(w.t.Context(), &out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// auditLines returns the audit log lines that contain every needle.
func (w *world) auditLines(needles ...string) []string {
	var out []string
	for _, l := range strings.Split(w.env.Logs.String(), "\n") {
		if !strings.Contains(l, `"msg":"audit"`) {
			continue
		}
		ok := true
		for _, n := range needles {
			ok = ok && strings.Contains(l, n)
		}
		if ok {
			out = append(out, l)
		}
	}
	return out
}

func str(v any) string { return fmt.Sprint(v) }

var _ = http.StatusOK
