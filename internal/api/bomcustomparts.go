package api

import (
	"context"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+bomPath+"/custom-parts", a.handle(a.listCustomParts))
		mux.HandleFunc("POST "+bomPath+"/custom-parts", a.handle(a.createCustomPart))
		mux.HandleFunc("PATCH "+bomPath+"/custom-parts/{customPartId}", a.handle(a.updateCustomPart))
		mux.HandleFunc("POST "+bomPath+"/custom-parts/{customPartId}/link", a.handle(a.linkCustomPart))
	})
}

const (
	maxCustomName  = 200
	maxCustomBrand = 100
	maxCustomModel = 100
	maxCustomURL   = 2000
	maxCustomNote  = 2000
)

type customPartView struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Brand            string     `json:"brand"`
	Model            string     `json:"model"`
	URL              string     `json:"url"`
	Note             string     `json:"note"`
	LinkedPartbookID *string    `json:"linkedPartbookId"`
	CreatedBy        *actorView `json:"createdBy,omitempty"`
	Version          int64      `json:"version"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

func newCustomPartView(p *auth.Principal, users knownUsers, c *store.CustomPart) customPartView {
	v := customPartView{
		ID: c.ID, Name: c.Name, Brand: c.Brand, Model: c.Model, URL: c.URL, Note: c.Note,
		LinkedPartbookID: c.LinkedPartbookID, Version: c.Version,
		CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC(),
	}
	v.CreatedBy = users.actorFor(p, c.CreatedBy)
	return v
}

func checkCustomURL(s string) *httpx.FieldError {
	if s == "" {
		return nil
	}
	if utf8.RuneCountInString(s) > maxCustomURL {
		return &httpx.FieldError{Field: "url", Code: httpx.FieldTooLong, Message: "Must be at most 2000 characters."}
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return &httpx.FieldError{Field: "url", Code: httpx.FieldInvalid, Message: "Must be an absolute http or https URL."}
	}
	return nil
}

func checkCustomNote(s string) *httpx.FieldError {
	if utf8.RuneCountInString(s) > maxCustomNote {
		return &httpx.FieldError{Field: "note", Code: httpx.FieldTooLong, Message: "Must be at most 2000 characters."}
	}
	return nil
}

// ---- list ----

// listCustomParts answers GET .../custom-parts. ?linked=false lists the parts
// not linked to partbook, ?linked=true the linked ones; any other value is
// 400.
func (a *App) listCustomParts(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	filter := bson.M{"projectId": acc.Project.ID}
	if q := r.URL.Query(); q.Has("linked") {
		switch q.Get("linked") {
		case "false":
			filter["linkedPartbookId"] = nil
		case "true":
			filter["linkedPartbookId"] = bson.M{"$ne": nil}
		default:
			return httpx.InvalidField("linked", httpx.FieldInvalid, "Must be true or false.")
		}
	}
	cur, err := a.Store.CustomParts().Find(r.Context(), filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var parts []store.CustomPart
	if err := cur.All(r.Context(), &parts); err != nil {
		return err
	}
	actors := make([]store.Actor, len(parts))
	for i := range parts {
		actors[i] = parts[i].CreatedBy
	}
	users := a.actorUsers(r.Context(), acc.Principal, actors...)
	out := make([]customPartView, len(parts))
	for i := range parts {
		out[i] = newCustomPartView(acc.Principal, users, &parts[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// ---- create ----

type customPartCreate struct {
	Name  string `json:"name"`
	Brand string `json:"brand"`
	Model string `json:"model"`
	URL   string `json:"url"`
	Note  string `json:"note"`
}

func (a *App) createCustomPart(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	var in customPartCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	fe.Add(httpx.CheckName("name", in.Name, 1, maxCustomName))
	fe.Add(httpx.CheckName("brand", in.Brand, 0, maxCustomBrand))
	fe.Add(httpx.CheckName("model", in.Model, 0, maxCustomModel))
	fe.Add(checkCustomURL(in.URL))
	fe.Add(checkCustomNote(in.Note))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	t := now()
	cp := store.CustomPart{
		ID: store.NewID(), ProjectID: acc.Project.ID, Name: in.Name, Brand: in.Brand, Model: in.Model, URL: in.URL,
		Note: in.Note, CreatedBy: actorOf(acc.Principal), Version: 1, CreatedAt: t, UpdatedAt: t,
	}
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		if _, err := a.Store.CustomParts().InsertOne(ctx, &cp); err != nil {
			return err
		}
		return a.bumpDraft(ctx, acc.Project.ID)
	})
	if err != nil {
		return err
	}
	writeCreated(w, bomLocation(acc, "/custom-parts/"+cp.ID), cp.Version, newCustomPartView(acc.Principal, a.actorUsers(r.Context(), acc.Principal, cp.CreatedBy), &cp))
	return nil
}

// ---- update ----

// customPartUpdate: a text field that is absent or null is left alone; an
// empty string clears brand, model, url and note (name cannot be empty).
type customPartUpdate struct {
	Name  *string `json:"name"`
	Brand *string `json:"brand"`
	Model *string `json:"model"`
	URL   *string `json:"url"`
	Note  *string `json:"note"`
}

func (a *App) loadCustomPart(ctx context.Context, projectID, id string) (*store.CustomPart, error) {
	var c store.CustomPart
	if err := a.Store.CustomParts().FindOne(ctx, bson.M{"_id": id, "projectId": projectID}).Decode(&c); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &c, nil
}

func (a *App) updateCustomPart(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	cp, err := a.loadCustomPart(r.Context(), acc.Project.ID, r.PathValue("customPartId"))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, cp.Version); aerr != nil {
		return aerr
	}
	var in customPartUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Name != nil {
		fe.Add(httpx.CheckName("name", *in.Name, 1, maxCustomName))
	}
	if in.Brand != nil {
		fe.Add(httpx.CheckName("brand", *in.Brand, 0, maxCustomBrand))
	}
	if in.Model != nil {
		fe.Add(httpx.CheckName("model", *in.Model, 0, maxCustomModel))
	}
	if in.URL != nil {
		fe.Add(checkCustomURL(*in.URL))
	}
	if in.Note != nil {
		fe.Add(checkCustomNote(*in.Note))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	var out store.CustomPart
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		cur, err := a.loadCustomPart(ctx, acc.Project.ID, cp.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		if cur.LinkedPartbookID != nil {
			return errCustomPartLinked()
		}
		out = *cur
		set := bson.M{}
		change := func(field string, in *string, cur string, dst *string) {
			if in != nil && *in != cur {
				set[field], *dst = *in, *in
			}
		}
		change("name", in.Name, cur.Name, &out.Name)
		change("brand", in.Brand, cur.Brand, &out.Brand)
		change("model", in.Model, cur.Model, &out.Model)
		change("url", in.URL, cur.URL, &out.URL)
		change("note", in.Note, cur.Note, &out.Note)
		if len(set) == 0 {
			return nil
		}
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.CustomParts().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version},
			bson.M{"$set": set, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		out.UpdatedAt, out.Version = t, cur.Version+1
		return a.bumpDraft(ctx, acc.Project.ID)
	})
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, out.Version, newCustomPartView(acc.Principal, a.actorUsers(r.Context(), acc.Principal, out.CreatedBy), &out))
	return nil
}
