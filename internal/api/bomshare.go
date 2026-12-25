package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

// A share link gives whoever holds its token read access to one release. The
// token is the secret: managing a link needs bom:release, and the token must
// not reach logs or audit records. The database has only its hash and an
// encrypted copy.

func init() {
	register(func(mux *httpx.Mux, a *App) {
		const link = bomPath + "/releases/{releaseNo}/share-link"
		mux.HandleFunc("GET "+link, a.handle(a.getShareLink))
		mux.HandleFunc("POST "+link, a.handle(a.createShareLink))
		mux.HandleFunc("DELETE "+link, a.handle(a.deleteShareLink))
		mux.HandleFunc("GET "+apiPrefix+"/shared/bom-releases/{token}", a.handle(a.getSharedRelease))
	})
}

const shareTokenBytes = 32

var shareTokenEncoding = base64.RawURLEncoding.Strict()

func newShareToken() string {
	var b [shareTokenBytes]byte
	_, _ = rand.Read(b[:]) // never fails
	return shareTokenEncoding.EncodeToString(b[:])
}

func validShareToken(s string) bool {
	if len(s) != shareTokenEncoding.EncodedLen(shareTokenBytes) {
		return false
	}
	b, err := shareTokenEncoding.DecodeString(s)
	return err == nil && len(b) == shareTokenBytes
}

// hashShareToken needs no salt or key: the token is 32 random bytes.
func hashShareToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

func shareLinkCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// sealShareToken encrypts token for the link with this id; it cannot be opened
// as the token of another link.
func sealShareToken(key []byte, linkID, token string) ([]byte, error) {
	c, err := shareLinkCipher(key)
	if err != nil {
		return nil, err
	}
	return c.Seal(nil, nil, []byte(token), []byte(linkID)), nil
}

// openShareToken returns nil when the key is unset or not the one the token
// was encrypted with.
func openShareToken(key []byte, l *store.BOMShareLink) *string {
	c, err := shareLinkCipher(key)
	if err != nil {
		return nil
	}
	b, err := c.Open(nil, nil, l.TokenSealed, []byte(l.ID))
	if err != nil {
		return nil
	}
	token := string(b)
	return &token
}

type shareLinkView struct {
	Token     *string   `json:"token"`
	CreatedBy actorView `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// writeShareLink sends the link with its id as the ETag: a link never changes,
// but the release can get another one.
func (a *App) writeShareLink(w http.ResponseWriter, ctx context.Context, status int, p *auth.Principal, l *store.BOMShareLink, token *string) {
	w.Header().Set("ETag", `"`+l.ID+`"`)
	httpx.WriteJSON(w, status, shareLinkView{Token: token, CreatedBy: a.actorUsers(ctx, p, l.CreatedBy).actor(l.CreatedBy), CreatedAt: l.CreatedAt.UTC()})
}

type sharedReleaseView struct {
	OrgName     string      `json:"orgName"`
	ProjectKey  string      `json:"projectKey"`
	ProjectName string      `json:"projectName"`
	Release     releaseView `json:"release"`
}

// shareTarget authorizes the caller for the share link of the release in the
// path and returns the id of that release. Only creating a link needs an active
// org: a leaked link must be revocable while the org is archived.
func (a *App) shareTarget(r *http.Request) (*ProjectAccess, int, string, error) {
	acc, err := a.projectAccess(r, authz.BOMRelease, false, r.Method == http.MethodPost)
	if err != nil {
		return nil, 0, "", err
	}
	no, err := strconv.Atoi(r.PathValue("releaseNo"))
	if err != nil || no < 1 {
		return nil, 0, "", httpx.NotFound("Not found.")
	}
	var rel struct {
		ID string `bson:"_id"`
	}
	if err := a.Store.BOMReleases().FindOne(r.Context(), bson.M{"projectId": acc.Project.ID, "releaseNo": no},
		options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&rel); err != nil {
		if isNoDocs(err) {
			return nil, 0, "", httpx.NotFound("Not found.")
		}
		return nil, 0, "", err
	}
	return acc, no, rel.ID, nil
}

func (a *App) createShareLink(w http.ResponseWriter, r *http.Request) error {
	acc, no, releaseID, err := a.shareTarget(r)
	if err != nil {
		return err
	}
	if !a.Config.ShareLinksEnabled {
		return httpx.InvalidRequest("Share links are disabled on this server.")
	}
	id, token := store.NewID(), newShareToken()
	sealed, err := sealShareToken(a.Config.ShareLinkKey, id, token)
	if err != nil {
		return err
	}
	link := store.BOMShareLink{
		ID: id, TokenHash: hashShareToken(token), TokenSealed: sealed, ProjectID: acc.Project.ID, ReleaseID: releaseID,
		CreatedBy: actorOf(acc.Principal), CreatedAt: now(),
	}
	if _, err := a.Store.BOMShareLinks().InsertOne(r.Context(), &link); err != nil {
		return mapDup(err, map[string]*httpx.APIError{
			"releaseId_unique": httpx.Conflict("share_link_exists", "The release already has a share link; revoke it to create a new one."),
		})
	}
	a.auditShareLink(r.Context(), acc, "bom_share_link_create", releaseID)
	w.Header().Set("Location", bomLocation(acc, "/releases/"+strconv.Itoa(no)+"/share-link"))
	a.writeShareLink(w, r.Context(), http.StatusCreated, acc.Principal, &link, &token)
	return nil
}

func (a *App) auditShareLink(ctx context.Context, acc *ProjectAccess, action, releaseID string) {
	a.Audit.Log(ctx, audit.Entry{Actor: acc.Principal.Sub, Action: action, ObjectType: "bom_release", ObjectID: releaseID})
}

func (a *App) loadShareLink(ctx context.Context, releaseID string) (*store.BOMShareLink, error) {
	var link store.BOMShareLink
	if err := a.Store.BOMShareLinks().FindOne(ctx, bson.M{"releaseId": releaseID}).Decode(&link); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &link, nil
}

func (a *App) getShareLink(w http.ResponseWriter, r *http.Request) error {
	acc, _, releaseID, err := a.shareTarget(r)
	if err != nil {
		return err
	}
	link, err := a.loadShareLink(r.Context(), releaseID)
	if err != nil {
		return err
	}
	a.writeShareLink(w, r.Context(), http.StatusOK, acc.Principal, link, openShareToken(a.Config.ShareLinkKey, link))
	return nil
}

func (a *App) deleteShareLink(w http.ResponseWriter, r *http.Request) error {
	acc, _, releaseID, err := a.shareTarget(r)
	if err != nil {
		return err
	}
	link, err := a.loadShareLink(r.Context(), releaseID)
	if err != nil {
		return err
	}
	match, aerr := httpx.ParseIfMatch(r)
	if aerr != nil {
		return aerr
	}
	if !match.MatchesTag(link.ID) {
		return httpx.VersionConflict()
	}
	// By id: the link may have been replaced since it was read.
	res, err := a.Store.BOMShareLinks().DeleteOne(r.Context(), bson.M{"_id": link.ID})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return httpx.VersionConflict()
	}
	a.auditShareLink(r.Context(), acc, "bom_share_link_delete", releaseID)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// getSharedRelease is public. It does not authenticate, so a stale token in
// the browser cannot break it, and every reason not to show a release gives
// the same 404.
func (a *App) getSharedRelease(w http.ResponseWriter, r *http.Request) error {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex")
	h.Set("Referrer-Policy", "no-referrer")

	notFound := httpx.NotFound("Not found.")
	token := r.PathValue("token")
	if !a.Config.ShareLinksEnabled || !validShareToken(token) {
		return notFound
	}
	ctx := r.Context()
	var link store.BOMShareLink
	var rel store.BOMRelease
	var proj store.Project
	var org store.Org
	err := a.Store.BOMShareLinks().FindOne(ctx, bson.M{"tokenHash": hashShareToken(token)}).Decode(&link)
	if err == nil {
		err = a.Store.BOMReleases().FindOne(ctx, bson.M{"_id": link.ReleaseID, "projectId": link.ProjectID}).Decode(&rel)
	}
	if err == nil {
		err = a.Store.Projects().FindOne(ctx, bson.M{"_id": link.ProjectID}).Decode(&proj)
	}
	if err == nil {
		err = a.Store.Orgs().FindOne(ctx, bson.M{"_id": proj.OrgID}).Decode(&org)
	}
	if isNoDocs(err) {
		return notFound
	}
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, sharedReleaseView{
		OrgName: org.Name, ProjectKey: org.Key + "/" + proj.Key, ProjectName: proj.Name,
		Release: newReleaseView(nil, nil, &rel),
	})
	return nil
}
