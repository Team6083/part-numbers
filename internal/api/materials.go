package api

import (
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/materials", a.handle(a.listMaterials))
		mux.HandleFunc("POST "+apiPrefix+"/materials", a.handle(a.createMaterial))
		mux.HandleFunc("PATCH "+apiPrefix+"/materials/{materialId}", a.handle(a.updateMaterial))
	})
}

type materialView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	SortOrder int       `json:"sortOrder"`
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func newMaterialView(m *store.Material) materialView {
	return materialView{ID: m.ID, Name: m.Name, Status: m.Status, SortOrder: m.SortOrder, Version: m.Version,
		CreatedAt: m.CreatedAt.UTC(), UpdatedAt: m.UpdatedAt.UTC()}
}

func errMaterialExists() *httpx.APIError {
	return httpx.Conflict("material_exists", "A material with this name already exists.")
}

func validMaterialStatus(s string) bool {
	return s == store.MaterialActive || s == store.MaterialRetired
}

func (a *App) listMaterials(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.Principal(r, false); err != nil {
		return err
	}
	filter := bson.M{}
	if q := r.URL.Query(); q.Has("status") {
		st := q.Get("status")
		if !validMaterialStatus(st) {
			return httpx.InvalidField("status", httpx.FieldInvalid, "Must be active or retired.")
		}
		filter["status"] = st
	}
	cur, err := a.Store.Materials().Find(r.Context(), filter, options.Find().SetSort(
		bson.D{{Key: "sortOrder", Value: 1}, {Key: "nameLower", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var mats []store.Material
	if err := cur.All(r.Context(), &mats); err != nil {
		return err
	}
	out := make([]materialView, len(mats))
	for i := range mats {
		out[i] = newMaterialView(&mats[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

type materialCreate struct {
	Name      string `json:"name"`
	SortOrder *int   `json:"sortOrder"`
}

func (a *App) createMaterial(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	if err := RequireServerAdmin(p); err != nil {
		return err
	}
	var in materialCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	fe.Add(httpx.CheckName("name", in.Name, 1, 100))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	t := now()
	m := store.Material{
		ID: store.NewID(), Name: in.Name, NameLower: strings.ToLower(in.Name), Status: store.MaterialActive,
		Version: 1, CreatedAt: t, UpdatedAt: t,
	}
	if in.SortOrder != nil {
		m.SortOrder = *in.SortOrder
	}
	if _, err := a.Store.Materials().InsertOne(r.Context(), &m); err != nil {
		return mapDup(err, map[string]*httpx.APIError{"nameLower_unique": errMaterialExists()})
	}
	a.Audit.Log(r.Context(), audit.Entry{
		Actor: p.Sub, Action: "material_create", ObjectType: "material", ObjectID: m.ID,
		Changes: []audit.Change{
			{Field: "name", From: nil, To: m.Name},
			{Field: "status", From: nil, To: m.Status},
			{Field: "sortOrder", From: nil, To: m.SortOrder},
		},
	})
	writeCreated(w, apiPrefix+"/materials/"+m.ID, m.Version, newMaterialView(&m))
	return nil
}

type materialUpdate struct {
	Name      *string `json:"name"`
	Status    *string `json:"status"`
	SortOrder *int    `json:"sortOrder"`
}

func (a *App) updateMaterial(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	if err := RequireServerAdmin(p); err != nil {
		return err
	}
	ctx := r.Context()
	var m store.Material
	if err := a.Store.Materials().FindOne(ctx, bson.M{"_id": r.PathValue("materialId")}).Decode(&m); err != nil {
		if isNoDocs(err) {
			return httpx.NotFound("Not found.")
		}
		return err
	}
	if aerr := httpx.CheckIfMatch(r, m.Version); aerr != nil {
		return aerr
	}
	var in materialUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Name != nil {
		fe.Add(httpx.CheckName("name", *in.Name, 1, 100))
	}
	if in.Status != nil && !validMaterialStatus(*in.Status) {
		fe.Add(&httpx.FieldError{Field: "status", Code: httpx.FieldInvalid, Message: "Must be active or retired."})
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	set := bson.M{}
	var changes []audit.Change
	if in.Name != nil && *in.Name != m.Name {
		changes = append(changes, audit.Change{Field: "name", From: m.Name, To: *in.Name})
		set["name"], set["nameLower"] = *in.Name, strings.ToLower(*in.Name)
		m.Name = *in.Name
	}
	if in.Status != nil && *in.Status != m.Status {
		changes = append(changes, audit.Change{Field: "status", From: m.Status, To: *in.Status})
		set["status"], m.Status = *in.Status, *in.Status
	}
	if in.SortOrder != nil && *in.SortOrder != m.SortOrder {
		changes = append(changes, audit.Change{Field: "sortOrder", From: m.SortOrder, To: *in.SortOrder})
		set["sortOrder"], m.SortOrder = *in.SortOrder, *in.SortOrder
	}
	if len(set) > 0 {
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.Materials().UpdateOne(ctx, bson.M{"_id": m.ID, "version": m.Version},
			bson.M{"$set": set, "$inc": bson.M{"version": 1}})
		if err != nil {
			return mapDup(err, map[string]*httpx.APIError{"nameLower_unique": errMaterialExists()})
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		m.UpdatedAt, m.Version = t, m.Version+1
		a.Audit.Log(ctx, audit.Entry{
			Actor: p.Sub, Action: "material_update", ObjectType: "material", ObjectID: m.ID, Changes: changes,
		})
	}
	writeVersioned(w, http.StatusOK, m.Version, newMaterialView(&m))
	return nil
}
