package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

// A share link gives whoever holds its token read access to one release. The
// token is the secret: managing a link needs bom:release, and the token must
// not reach logs or audit records.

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

type shareLinkView struct {
	Token     string      `json:"token"`
	CreatedBy store.Actor `json:"createdBy"`
	CreatedAt time.Time   `json:"createdAt"`
}

func newShareLinkView(l *store.BOMShareLink) shareLinkView {
	return shareLinkView{Token: l.Token, CreatedBy: l.CreatedBy, CreatedAt: l.CreatedAt.UTC()}
}

type sharedReleaseView struct {
	OrgName     string      `json:"orgName"`
	ProjectKey  string      `json:"projectKey"`
	ProjectName string      `json:"projectName"`
	Release     releaseView `json:"release"`
}

// shareTarget authorizes the caller for the share link of the release in the
// path and returns the id of that release.
func (a *App) shareTarget(r *http.Request) (*ProjectAccess, int, string, error) {
	acc, err := a.ProjectAccess(r, authz.BOMRelease, false)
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
	link := store.BOMShareLink{
		ID: store.NewID(), Token: newShareToken(), ProjectID: acc.Project.ID, ReleaseID: releaseID,
		CreatedBy: actorOf(acc.Principal), CreatedAt: now(),
	}
	if _, err := a.Store.BOMShareLinks().InsertOne(r.Context(), &link); err != nil {
		return shareInsertError(err)
	}
	a.auditShareLink(r.Context(), acc, "bom_share_link_create", releaseID)
	w.Header().Set("Location", bomLocation(acc, "/releases/"+strconv.Itoa(no)+"/share-link"))
	httpx.WriteJSON(w, http.StatusCreated, newShareLinkView(&link))
	return nil
}

// shareInsertError maps the errors of inserting a share link. The text of a
// duplicate-key error quotes the duplicate value, which may be the token, so
// only share_link_exists is passed on from one.
func shareInsertError(err error) error {
	exists := httpx.Conflict("share_link_exists", "The release already has a share link; revoke it to create a new one.")
	mapped := mapDup(err, map[string]*httpx.APIError{"releaseId_unique": exists})
	if mapped != error(exists) && store.IsDuplicateKey(err) {
		return errors.New("insert share link: duplicate key")
	}
	return mapped
}

func (a *App) auditShareLink(ctx context.Context, acc *ProjectAccess, action, releaseID string) {
	a.Audit.Log(ctx, audit.Entry{Actor: acc.Principal.Sub, Action: action, ObjectType: "bom_release", ObjectID: releaseID})
}

func (a *App) getShareLink(w http.ResponseWriter, r *http.Request) error {
	_, _, releaseID, err := a.shareTarget(r)
	if err != nil {
		return err
	}
	var link store.BOMShareLink
	if err := a.Store.BOMShareLinks().FindOne(r.Context(), bson.M{"releaseId": releaseID}).Decode(&link); err != nil {
		if isNoDocs(err) {
			return httpx.NotFound("Not found.")
		}
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, newShareLinkView(&link))
	return nil
}

func (a *App) deleteShareLink(w http.ResponseWriter, r *http.Request) error {
	acc, _, releaseID, err := a.shareTarget(r)
	if err != nil {
		return err
	}
	res, err := a.Store.BOMShareLinks().DeleteOne(r.Context(), bson.M{"releaseId": releaseID})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return httpx.NotFound("Not found.")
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
	err := a.Store.BOMShareLinks().FindOne(ctx, bson.M{"token": token}).Decode(&link)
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
		Release: newReleaseView(nil, &rel),
	})
	return nil
}
