package api

import (
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"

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
	Key  string `json:"key"`
	Name string `json:"name"`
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
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	t := now()
	org := store.Org{ID: store.NewID(), Key: in.Key, Name: in.Name, Version: 1, CreatedAt: t, UpdatedAt: t}
	if _, err := a.Store.Orgs().InsertOne(r.Context(), &org); err != nil {
		return mapDup(err, map[string]*httpx.APIError{"key_unique": errKeyTaken()})
	}
	writeCreated(w, apiPrefix+"/orgs/"+org.Key, org.Version, newOrgView(&org, store.RoleAdmin))
	return nil
}

// keyError validates an org or project key (field error code "invalid").
func keyError(field, key string) *httpx.FieldError {
	if err := numbering.ValidateKey(key); err != nil {
		return &httpx.FieldError{Field: field, Code: httpx.FieldInvalid, Message: "Key must be 1 to 16 lowercase letters or digits."}
	}
	return nil
}

func (a *App) getOrg(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.OrgAccess(r, OrgView)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, acc.Org.Version, newOrgView(acc.Org, acc.Role))
	return nil
}

type orgUpdate struct {
	Name *string `json:"name"`
}

func (a *App) updateOrg(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.OrgAccess(r, OrgServerAdmin)
	if err != nil {
		return err
	}
	org := acc.Org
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
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	if in.Name != nil && *in.Name != org.Name {
		t := now()
		res, err := a.Store.Orgs().UpdateOne(r.Context(), bson.M{"_id": org.ID, "version": org.Version},
			bson.M{"$set": bson.M{"name": *in.Name, "updatedAt": t}, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		org.Name, org.UpdatedAt, org.Version = *in.Name, t, org.Version+1
	}
	writeVersioned(w, http.StatusOK, org.Version, newOrgView(org, acc.Role))
	return nil
}
