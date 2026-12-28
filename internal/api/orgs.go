package api

import (
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/orgs", a.handle(a.listOrgs))
		mux.HandleFunc("POST "+apiPrefix+"/orgs", a.handle(a.createOrg))
		mux.HandleFunc("GET "+apiPrefix+"/orgs/{org}", a.handle(a.getOrg))
		mux.HandleFunc("PATCH "+apiPrefix+"/orgs/{org}", a.handle(a.updateOrg))
		mux.HandleFunc("POST "+apiPrefix+"/orgs/{org}/archive", a.handle(a.setOrgArchived(true)))
		mux.HandleFunc("POST "+apiPrefix+"/orgs/{org}/unarchive", a.handle(a.setOrgArchived(false)))
	})
}

func (a *App) listOrgs(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	filter, err := a.Authorizer.OrgFilter(r.Context(), p)
	if err != nil {
		return err
	}
	if q := r.URL.Query(); q.Has("status") {
		var archivedAt any // null also matches orgs without the field
		switch q.Get("status") {
		case store.OrgActive:
		case store.OrgArchived:
			archivedAt = bson.M{"$ne": nil}
		default:
			return httpx.InvalidField("status", httpx.FieldInvalid, "Must be active or archived.")
		}
		filter = bson.M{"$and": bson.A{filter, bson.M{"archivedAt": archivedAt}}}
	}
	orgs, next, err := pageByID(r.Context(), a.Store.Orgs(), filter, page, func(o *store.Org) string { return o.ID })
	if err != nil {
		return err
	}
	views := make([]orgView, 0, len(orgs))
	for i := range orgs {
		v, err := a.orgView(r.Context(), p, &orgs[i])
		if err != nil {
			return err
		}
		views = append(views, v)
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(views, next))
	return nil
}

type orgCreate struct {
	Key    string  `json:"key"`
	Name   string  `json:"name"`
	Prefix *string `json:"prefix"`
}

func (a *App) createOrg(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	if err := RequireServerAdmin(p); err != nil {
		return err
	}
	var in orgCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	fe.Add(keyError("key", in.Key))
	fe.Add(httpx.CheckName("name", in.Name, 1, 100))
	prefix := numbering.DefaultOrgPrefix(in.Key)
	if in.Prefix != nil {
		prefix = *in.Prefix
		fe.Add(orgPrefixError(prefix))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	t := now()
	org := store.Org{ID: store.NewID(), Key: in.Key, Name: in.Name, Prefix: prefix, Version: 1, CreatedAt: t, UpdatedAt: t}
	if _, err := a.Store.Orgs().InsertOne(r.Context(), &org); err != nil {
		return mapDup(err, map[string]*httpx.APIError{"key_unique": errKeyTaken()})
	}
	v, err := a.orgView(r.Context(), p, &org)
	if err != nil {
		return err
	}
	writeCreated(w, apiPrefix+"/orgs/"+org.Key, org.Version, v)
	return nil
}

// keyError validates an org or project key (field error code "invalid").
func keyError(field, key string) *httpx.FieldError {
	if err := numbering.ValidateKey(key); err != nil {
		return &httpx.FieldError{Field: field, Code: httpx.FieldInvalid, Message: "Key must be 1 to 16 lowercase letters or digits."}
	}
	return nil
}

func orgPrefixError(prefix string) *httpx.FieldError {
	if numbering.ValidateOrgPrefix(prefix) != nil {
		return &httpx.FieldError{Field: "prefix", Code: httpx.FieldInvalid,
			Message: "Prefix must be 1 to 23 letters, digits or single hyphens, not starting or ending with a hyphen."}
	}
	return nil
}

func (a *App) getOrg(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.OrgAccess(r, OrgView)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, acc.Org.Version, newOrgView(acc.Org, acc.Grant))
	return nil
}

type orgUpdate struct {
	Name   *string `json:"name"`
	Prefix *string `json:"prefix"`
}

// updateOrg changes the name and the prefix. The prefix only matters when a
// project is created: existing projects keep theirs.
func (a *App) updateOrg(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.OrgAccess(r, OrgServerAdmin)
	if err != nil {
		return err
	}
	org := acc.Org
	if err := requireActive(org); err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, org.Version); aerr != nil {
		return aerr
	}
	var in orgUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Name != nil {
		fe.Add(httpx.CheckName("name", *in.Name, 1, 100))
	}
	if in.Prefix != nil {
		fe.Add(orgPrefixError(*in.Prefix))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	set := bson.M{}
	oldPrefix := orgPrefix(org)
	if in.Name != nil && *in.Name != org.Name {
		set["name"], org.Name = *in.Name, *in.Name
	}
	prefixChanged := in.Prefix != nil && *in.Prefix != oldPrefix
	if prefixChanged {
		set["prefix"], org.Prefix = *in.Prefix, *in.Prefix
	}
	if len(set) > 0 {
		if err := a.writeOrg(r, org, set); err != nil {
			return err
		}
	}
	if prefixChanged {
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: acc.Principal.Sub, Action: "org_prefix_change", ObjectType: "org", ObjectID: org.ID,
			Changes: []audit.Change{{Field: "prefix", From: oldPrefix, To: org.Prefix}},
		})
	}
	writeVersioned(w, http.StatusOK, org.Version, newOrgView(org, acc.Grant))
	return nil
}

// writeOrg stores set if org is still at the version that was read, and moves
// org to the new version.
func (a *App) writeOrg(r *http.Request, org *store.Org, set bson.M) error {
	t := now()
	set["updatedAt"] = t
	res, err := a.Store.Orgs().UpdateOne(r.Context(), bson.M{"_id": org.ID, "version": org.Version},
		bson.M{"$set": set, "$inc": bson.M{"version": 1}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return httpx.VersionConflict()
	}
	org.UpdatedAt, org.Version = t, org.Version+1
	return nil
}

// setOrgArchived archives or unarchives an org. Archiving writes the org only;
// everything in it becomes read-only through the check in access.go. A write
// that passed the check just before still completes. The key, the prefixes and
// the part numbers stay taken. Repeating a call changes nothing.
func (a *App) setOrgArchived(archive bool) handler {
	action := "org_unarchive"
	if archive {
		action = "org_archive"
	}
	return func(w http.ResponseWriter, r *http.Request) error {
		acc, err := a.OrgAccess(r, OrgServerAdmin)
		if err != nil {
			return err
		}
		org := acc.Org
		if aerr := httpx.CheckIfMatch(r, org.Version); aerr != nil {
			return aerr
		}
		if org.Archived() != archive {
			from := org.Status()
			var at *time.Time
			if archive {
				t := now()
				at = &t
			}
			org.ArchivedAt = at
			if err := a.writeOrg(r, org, bson.M{"archivedAt": at}); err != nil {
				return err
			}
			a.Audit.Log(r.Context(), audit.Entry{
				Actor: acc.Principal.Sub, Action: action, ObjectType: "org", ObjectID: org.ID,
				Changes: []audit.Change{{Field: "status", From: from, To: org.Status()}},
			})
		}
		writeVersioned(w, http.StatusOK, org.Version, newOrgView(org, acc.Grant))
		return nil
	}
}
