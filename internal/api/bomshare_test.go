package api_test

import (
	"bytes"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/api"
	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func shareLinkPath(org, proj, no string) string {
	return releasesPath(org, proj) + "/" + no + "/share-link"
}

func sharedPath(token string) string { return "/shared/bom-releases/" + token }

// newShareWorld has the private project 6083/23 with one release and a second,
// unreleased change in its draft.
func newShareWorld(t *testing.T, env map[string]string) *world {
	t.Helper()
	w := newWorld(t, env)
	w.createOrg("6083")
	w.createProject("6083", "23", nil)
	top := w.topID("6083", "23")
	asm := str(w.mkItem("6083", "23", "assembly", top, "Arm")["id"])
	w.mkLine("6083", "23", top, "item", asm, 1)
	w.status(w.releaseNow(), 201)
	return w
}

func sharingOn() map[string]string { return map[string]string{"SHARE_LINKS_ENABLED": "true"} }

// revoke deletes the current link of release no of 6083/23.
func (w *world) revoke(no string) {
	w.t.Helper()
	link := shareLinkPath("6083", "23", no)
	tag := etag(w.status(w.do("GET", link, w.admin, nil), 200))
	w.status(w.do("DELETE", link, w.admin, nil, apitest.IfMatch(tag)), 204)
}

// share creates the link of release no of 6083/23 and returns its token.
func (w *world) share(no string) string {
	w.t.Helper()
	r := w.status(w.do("POST", shareLinkPath("6083", "23", no), w.admin, nil), 201)
	return str(r.JSON(w.t)["token"])
}

func (w *world) linkCount() int64 {
	w.t.Helper()
	n, err := w.env.Store.BOMShareLinks().CountDocuments(w.t.Context(), bson.M{})
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

// noToken fails the test if any of the tokens was logged.
func (w *world) noToken(tokens ...string) {
	w.t.Helper()
	logs := w.env.Logs.String()
	for _, tok := range tokens {
		if tok == "" || strings.Contains(logs, tok) {
			w.t.Fatalf("token %q is empty or in the logs", tok)
		}
	}
}

// A shared release has everything about its partbook parts, as for a member.
func TestSharedReleasePartbookDetails(t *testing.T) {
	w, tr := newPartbookWorld(t, sharingOn())
	w.mkLine("6083", "23", tr.top, "partbook", pbA, 1)
	w.status(w.releaseNow(), 201)
	rel := w.status(w.do("GET", sharedPath(w.share("1")), "", nil), 200).JSON(t)["release"].(m)
	snap := rel["snapshot"].(m)
	wantDetails(t, snap["purchased"].([]any)[0].(m), "active")
	wantDetails(t, snap["totals"].(m)["purchased"].([]any)[0].(m), "active")
}

func TestShareLinkManagement(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	viewer, editor, admin, stranger := w.signIn("v"), w.signIn("e"), w.signIn("a"), w.signIn("s")
	w.bind("/projects/6083/23", "user", "v", "viewer")
	w.bind("/projects/6083/23", "user", "e", "editor")
	w.bind("/projects/6083/23", "user", "a", "admin")
	link := shareLinkPath("6083", "23", "1")

	tag := apitest.IfMatch(`"none"`) // only DELETE looks at it
	w.code(w.do("GET", link, admin, nil), 404, "not_found")
	w.code(w.do("DELETE", link, admin, nil, tag), 404, "not_found")
	for _, method := range []string{"POST", "GET", "DELETE"} {
		w.code(w.do(method, link, viewer, nil, tag), 403, "forbidden")
		w.code(w.do(method, link, editor, nil, tag), 403, "forbidden")
		w.code(w.do(method, link, stranger, nil, tag), 404, "not_found")
		w.code(w.do(method, link, "", nil, tag), 401, "unauthenticated")
		w.code(w.do(method, shareLinkPath("6083", "23", "2"), admin, nil, tag), 404, "not_found")
		for _, bad := range []string{"0", "-1", "x", "1.5"} {
			w.code(w.do(method, shareLinkPath("6083", "23", bad), admin, nil, tag, apitest.InvalidRequest()), 404, "not_found")
		}
	}
	if w.linkCount() != 0 {
		t.Fatal("a rejected call wrote a link")
	}

	r := w.status(w.do("POST", link, admin, nil), 201)
	body := r.JSON(t)
	token := str(body["token"])
	if len(token) != 43 || strings.ContainsAny(token, "+/=") {
		t.Fatalf("token %q", token)
	}
	if body["createdBy"].(m)["id"] != "a" || body["createdAt"] == nil || etag(r) == "" {
		t.Fatalf("%s %v", r.Body, r.Header)
	}
	if got := r.Header.Get("Location"); got != "/api/v1"+link {
		t.Fatal(got)
	}
	w.code(w.do("POST", link, admin, nil), 409, "share_link_exists")
	w.code(w.do("POST", link, w.admin, nil), 409, "share_link_exists")
	if got := w.status(w.do("GET", link, w.admin, nil), 200); string(got.Body) != string(r.Body) || etag(got) != etag(r) {
		t.Fatalf("GET %s %s, created %s %s", got.Body, etag(got), r.Body, etag(r))
	}
	w.status(w.do("GET", sharedPath(token), "", nil), 200)

	w.status(w.do("DELETE", link, admin, nil, apitest.IfMatch(etag(r))), 204)
	w.code(w.do("DELETE", link, admin, nil, apitest.IfMatch(etag(r))), 404, "not_found")
	w.code(w.do("GET", link, admin, nil), 404, "not_found")
	w.code(w.do("GET", sharedPath(token), "", nil), 404, "not_found")

	// A new link has a new token; the old one stays dead.
	second := w.share("1")
	if second == token {
		t.Fatal("same token again")
	}
	w.status(w.do("GET", sharedPath(second), "", nil), 200)
	w.code(w.do("GET", sharedPath(token), "", nil), 404, "not_found")

	id := str(w.status(w.do("GET", releasesPath("6083", "23")+"/1", w.admin, nil), 200).JSON(t)["id"])
	if n := len(w.auditLines(`"bom_share_link_create"`, `"objectType":"bom_release"`, id)); n != 2 {
		t.Fatalf("%d create audit lines", n)
	}
	if n := len(w.auditLines(`"bom_share_link_delete"`, `"objectType":"bom_release"`, id, `"actor":"a"`)); n != 1 {
		t.Fatalf("%d delete audit lines", n)
	}
	w.noToken(token, second)
}

// Sharing goes with releasing: a reviewer may make a release of a private
// project public, take that back, and see a link someone else made.
func TestReviewerSharesPrivateRelease(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	rev := w.signIn("rev")
	w.bind("/projects/6083/23", "user", "rev", "reviewer")
	link := shareLinkPath("6083", "23", "1")

	r := w.status(w.do("POST", link, rev, nil), 201)
	shared := sharedPath(str(r.JSON(t)["token"]))
	w.status(w.do("GET", shared, "", nil), 200)
	w.status(w.do("DELETE", link, rev, nil, apitest.IfMatch(etag(r))), 204)
	w.code(w.do("GET", shared, "", nil), 404, "not_found")

	token := w.share("1")
	if got := w.status(w.do("GET", link, rev, nil), 200).JSON(t); got["token"] != token {
		t.Fatalf("%v", got)
	}
}

func TestShareLinkPublicRead(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	_, tag := w.draft("6083", "23")
	w.status(w.release(w.admin, tag, m{"label": "Second"}), 201)
	token := w.share("1")

	r := w.status(w.do("GET", sharedPath(token), "", nil), 200)
	for k, v := range map[string]string{"Cache-Control": "no-store", "X-Robots-Tag": "noindex", "Referrer-Policy": "no-referrer"} {
		if got := r.Header.Get(k); got != v {
			t.Errorf("%s: %q", k, got)
		}
	}
	body := r.JSON(t)
	if body["orgName"] != "Org 6083" || body["projectKey"] != "6083/23" || body["projectName"] != "Project 23" || len(body) != 4 {
		t.Fatalf("%s", r.Body)
	}
	// The release is what the single read gives, without who released.
	want := w.status(w.do("GET", releasesPath("6083", "23")+"/1", w.admin, nil), 200).JSON(t)
	delete(want, "releasedBy")
	if str(body["release"]) != str(want) {
		t.Fatalf("release %v\nwant %v", body["release"], want)
	}

	// Whatever is in Authorization is not looked at.
	expired := w.user("x", expiredToken)
	w.code(w.do("GET", releasesPath("6083", "23"), expired, nil), 401, "unauthenticated")
	for _, auth := range []string{"Bearer " + expired, "Bearer garbage", "Basic Zm9v"} {
		got := w.status(w.do("GET", sharedPath(token), "", nil, apitest.Header("Authorization", auth)), 200)
		if string(got.Body) != string(r.Body) {
			t.Fatalf("%s: %s", auth, got.Body)
		}
	}
	w.status(w.do("GET", sharedPath(token), w.signIn("stranger"), nil), 200)

	// The token opens nothing else.
	for _, p := range []string{releasesPath("6083", "23"), releasesPath("6083", "23") + "/1", releasesPath("6083", "23") + "/2",
		bomPath("6083", "23"), shareLinkPath("6083", "23", "1")} {
		w.code(w.do("GET", p, "", nil), 401, "unauthenticated")
		w.code(w.do("GET", p, "", nil, apitest.Header("Authorization", "Bearer "+token), apitest.InvalidRequest()), 401, "unauthenticated")
	}
	for _, p := range []string{sharedPath(token) + "/2", sharedPath(token) + "/draft", sharedPath(token) + "/bom"} {
		// These paths are not in openapi.yaml, so they bypass the validator.
		if status, _ := rawDo(w.env.Handler, "GET", p, w.admin, nil, ""); status != 404 {
			t.Fatalf("%s: %d", p, status)
		}
	}
	if got := w.status(w.do("GET", sharedPath(token)+"?releaseNo=2", "", nil), 200); string(got.Body) != string(r.Body) {
		t.Fatalf("%s", got.Body)
	}

	// Unknown and malformed tokens look the same.
	other := "A" + token[1:]
	if other == token {
		other = "B" + token[1:]
	}
	unknown := w.code(w.do("GET", sharedPath(other), "", nil), 404, "not_found")
	for _, bad := range []string{"x", token[:42], token + "A", strings.Repeat("!", 43), strings.Repeat("A", 42) + "B"} {
		got := w.code(w.do("GET", sharedPath(bad), "", nil), 404, "not_found")
		if string(got.Body) != string(unknown.Body) || got.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%q: %s", bad, got.Body)
		}
	}
	w.noToken(token)
}

func TestShareLinksDisabled(t *testing.T) {
	// Off by default, also with public projects on.
	w := newShareWorld(t, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	link := shareLinkPath("6083", "23", "1")
	r := w.code(w.do("POST", link, w.admin, nil), 400, "invalid_request")
	if !strings.Contains(string(r.Body), "Share links are disabled") {
		t.Fatalf("%s", r.Body)
	}
	w.code(w.do("POST", shareLinkPath("6083", "23", "9"), w.admin, nil), 404, "not_found")
	if w.linkCount() != 0 {
		t.Fatal("created")
	}

	// Turn it on, create a link, and turn it off again on the same database.
	router := func(on bool) http.Handler {
		cfg, deps := *w.env.Config, w.env.Deps
		cfg.ShareLinksEnabled = on
		deps.Config = &cfg
		return api.NewRouter(deps)
	}
	off := w.env.Handler
	w.env.Handler = router(true)
	token := w.share("1")
	w.status(w.do("GET", sharedPath(token), "", nil), 200)

	w.env.Handler = off
	got := w.code(w.do("GET", sharedPath(token), "", nil), 404, "not_found")
	unknown := w.code(w.do("GET", sharedPath("nope"), "", nil), 404, "not_found")
	if string(got.Body) != string(unknown.Body) {
		t.Fatalf("%s / %s", got.Body, unknown.Body)
	}
	if body := w.status(w.do("GET", link, w.admin, nil), 200).JSON(t); body["token"] != token {
		t.Fatalf("%v", body)
	}

	w.env.Handler = router(true)
	w.status(w.do("GET", sharedPath(token), "", nil), 200)

	w.env.Handler = off
	w.revoke("1")
	w.env.Handler = router(true)
	w.code(w.do("GET", sharedPath(token), "", nil), 404, "not_found")
	w.noToken(token)
}

func TestShareLinkArchivedOrg(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	_, tag := w.draft("6083", "23")
	w.status(w.release(w.admin, tag, m{}), 201)
	token := w.share("1")
	editor, admin := w.signIn("e"), w.signIn("a")
	w.bind("/projects/6083/23", "user", "e", "editor")
	w.bind("/projects/6083/23", "user", "a", "admin")
	org := w.status(w.do("GET", "/orgs/6083", w.admin, nil), 200)
	w.status(w.do("POST", "/orgs/6083/archive", w.admin, nil, apitest.IfMatch(etag(org))), 200)

	w.code(w.do("POST", shareLinkPath("6083", "23", "2"), w.admin, nil), 409, "org_archived")
	tag = etag(w.status(w.do("GET", shareLinkPath("6083", "23", "1"), w.admin, nil), 200))
	w.status(w.do("GET", sharedPath(token), "", nil), 200)
	if w.linkCount() != 1 {
		t.Fatal("links changed")
	}

	// A leaked link can be revoked, by a project admin too, but not replaced.
	w.code(w.do("DELETE", shareLinkPath("6083", "23", "1"), editor, nil, apitest.IfMatch(tag)), 403, "forbidden")
	w.code(w.do("DELETE", shareLinkPath("6083", "23", "1"), admin, nil, apitest.IfMatch(`"1"`)), 412, "version_conflict")
	w.status(w.do("DELETE", shareLinkPath("6083", "23", "1"), admin, nil, apitest.IfMatch(tag)), 204)
	w.code(w.do("GET", sharedPath(token), "", nil), 404, "not_found")
	w.code(w.do("POST", shareLinkPath("6083", "23", "1"), admin, nil), 409, "org_archived")
}

// Concurrent creates of one link: exactly one succeeds.
func TestShareLinkConcurrentCreate(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	handlers := []http.Handler{w.env.Handler, api.NewRouter(w.env.Deps)}
	link := shareLinkPath("6083", "23", "1")
	for i := range 10 {
		var wg sync.WaitGroup
		var status [6]int
		var code [6]string
		for j := range status {
			wg.Add(1)
			go func() {
				defer wg.Done()
				status[j], code[j] = rawDo(handlers[j%2], "POST", link, w.admin, nil, "")
			}()
		}
		wg.Wait()
		won := 0
		for j := range status {
			switch {
			case status[j] == 201:
				won++
			case status[j] != 409 || code[j] != "share_link_exists":
				t.Errorf("round %d: %d %s", i, status[j], code[j])
			}
		}
		if won != 1 || w.linkCount() != 1 {
			t.Fatalf("round %d: %d succeeded, %d links", i, won, w.linkCount())
		}
		w.revoke("1")
	}
}

func TestShareLinkRevokePrecondition(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	link := shareLinkPath("6083", "23", "1")
	first := etag(w.status(w.do("POST", link, w.admin, nil), 201))

	w.code(w.do("DELETE", link, w.admin, nil, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("DELETE", link, w.admin, nil, apitest.IfMatch("*")), 428, "if_match_required")
	w.code(w.do("DELETE", link, w.admin, nil, apitest.IfMatch("x")), 400, "invalid_request")
	for _, stale := range []string{"W/" + first, `"1"`, `""`} {
		w.code(w.do("DELETE", link, w.admin, nil, apitest.IfMatch(stale)), 412, "version_conflict")
	}

	// A repeated revoke does not reach the link that replaced the revoked one.
	w.status(w.do("DELETE", link, w.admin, nil, apitest.IfMatch(first)), 204)
	r := w.status(w.do("POST", link, w.admin, nil), 201)
	if etag(r) == first {
		t.Fatal("same ETag again")
	}
	w.code(w.do("DELETE", link, w.admin, nil, apitest.IfMatch(first)), 412, "version_conflict")
	w.status(w.do("GET", sharedPath(str(r.JSON(t)["token"])), "", nil), 200)
	w.status(w.do("DELETE", link, w.admin, nil, apitest.IfMatch(etag(r))), 204)
}

// The token is not in the database, and a link whose token cannot be decrypted
// still works and can be revoked.
func TestShareLinkTokenStorage(t *testing.T) {
	w := newShareWorld(t, sharingOn())
	link := shareLinkPath("6083", "23", "1")
	token := w.share("1")
	raw, err := w.env.Store.BOMShareLinks().FindOne(t.Context(), bson.M{}).Raw()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(token)) {
		t.Fatal("the token is stored in the clear")
	}

	for name, key := range map[string][]byte{"unset": nil, "changed": bytes.Repeat([]byte{1}, 32)} {
		cfg, deps := *w.env.Config, w.env.Deps
		cfg.ShareLinkKey = key
		deps.Config = &cfg
		w.env.Handler = api.NewRouter(deps)
		body := w.status(w.do("GET", link, w.admin, nil), 200).JSON(t)
		if v, ok := body["token"]; !ok || v != nil {
			t.Fatalf("%s: %v", name, body)
		}
		w.status(w.do("GET", sharedPath(token), "", nil), 200)
	}
	w.revoke("1")
	w.code(w.do("GET", sharedPath(token), "", nil), 404, "not_found")
}

func expiredToken(tk *testutil.Token) {
	tk.IssuedAt = time.Now().Add(-2 * time.Hour)
	tk.NotBefore = tk.IssuedAt
	tk.Expiry = time.Now().Add(-time.Hour)
}
