package api

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

const overridePath = bomPath + "/overrides"

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+overridePath, a.handle(a.listOverrides))
		mux.HandleFunc("PUT "+overridePath+"/{targetKind}/{targetId}", a.handle(a.putOverride))
		mux.HandleFunc("DELETE "+overridePath+"/{targetKind}/{targetId}", a.handle(a.deleteOverride))
	})
}

const (
	minSpares = 0
	maxSpares = 9999
)

// partbookIDRe is the syntax of a partbook id (part or category): 24 lower
// case hex digits.
var partbookIDRe = regexp.MustCompile(`^[0-9a-f]{24}$`)

var overrideDupIndexes = map[string]*httpx.APIError{"projectId_targetKind_targetId_unique": httpx.VersionConflict()}

type overrideView struct {
	TargetKind string    `json:"targetKind"`
	TargetID   string    `json:"targetId"`
	MaterialID *string   `json:"materialId"`
	Spares     *int      `json:"spares"`
	Version    int64     `json:"version"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func newOverrideView(o *store.BOMOverride) overrideView {
	return overrideView{TargetKind: o.TargetKind, TargetID: o.TargetID, MaterialID: o.MaterialID, Spares: o.Spares,
		Version: o.Version, CreatedAt: o.CreatedAt.UTC(), UpdatedAt: o.UpdatedAt.UTC()}
}

func overrideLocation(acc *ProjectAccess, kind, id string) string {
	return bomLocation(acc, "/overrides/"+kind+"/"+id)
}

// overrideTarget reads {targetKind} of the path. An unknown kind addresses
// nothing and is 404.
func overrideTarget(r *http.Request) (kind, id string, err error) {
	kind, id = r.PathValue("targetKind"), r.PathValue("targetId")
	switch kind {
	case store.ChildItem, store.ChildPartbook, store.ChildCustom:
		return kind, id, nil
	}
	return "", "", httpx.NotFound("Not found.")
}

func (a *App) listOverrides(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	cur, err := a.Store.BOMOverrides().Find(r.Context(), bson.M{"projectId": acc.Project.ID},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var list []store.BOMOverride
	if err := cur.All(r.Context(), &list); err != nil {
		return err
	}
	out := make([]overrideView, len(list))
	for i := range list {
		out[i] = newOverrideView(&list[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

func (a *App) loadOverride(ctx context.Context, projectID, kind, id string) (*store.BOMOverride, error) {
	var o store.BOMOverride
	err := a.Store.BOMOverrides().FindOne(ctx, bson.M{"projectId": projectID, "targetKind": kind, "targetId": id}).Decode(&o)
	if err != nil {
		if isNoDocs(err) {
			return nil, nil
		}
		return nil, err
	}
	return &o, nil
}

// overrideIn is the body of PUT: the whole override. A field that is absent
// or null is cleared.
type overrideIn struct {
	MaterialID nullable[string] `json:"materialId"`
	Spares     nullable[int]    `json:"spares"`
}

func targetField(code, msg string) *httpx.FieldError {
	return &httpx.FieldError{Field: "targetId", Code: code, Message: msg}
}

// checkOverrideTarget checks, inside tx ctx, that the thing the override is
// about can have it, and that materialId may be set on it.
func (a *App) checkOverrideTarget(ctx context.Context, projectID, kind, id string, in overrideIn, cur *store.BOMOverride) error {
	var fe httpx.FieldErrors
	isPart := false
	switch kind {
	case store.ChildItem:
		var it store.Item
		err := a.Store.Items().FindOne(ctx, bson.M{"_id": id, "projectId": projectID},
			options.FindOne().SetProjection(bson.M{"type": 1})).Decode(&it)
		switch {
		case isNoDocs(err):
			return httpx.InvalidRequest("Request validation failed.", *targetField(httpx.FieldNotFound, "Item not found in this project."))
		case err != nil:
			return err
		case it.Type != store.ItemTypePart:
			return httpx.InvalidRequest("Request validation failed.", *targetField(httpx.FieldInvalid, "Only parts can have an override."))
		}
		isPart = true
	case store.ChildCustom:
		var cp store.CustomPart
		err := a.Store.CustomParts().FindOne(ctx, bson.M{"_id": id, "projectId": projectID}).Decode(&cp)
		switch {
		case isNoDocs(err):
			return httpx.InvalidRequest("Request validation failed.", *targetField(httpx.FieldNotFound, "Custom part not found in this project."))
		case err != nil:
			return err
		case cp.LinkedPartbookID != nil:
			return errCustomPartLinked()
		}
	}
	if m := in.MaterialID.Value; m != nil {
		switch {
		case !isPart:
			fe.Add(refField("materialId", httpx.FieldInvalid, "Only parts can have a material override."))
		case cur != nil && cur.MaterialID != nil && *cur.MaterialID == *m:
			// Keeping the current material is not a change, even if the
			// material has been retired since.
		default:
			e, err := a.checkMaterialActive(ctx, *m)
			if err != nil {
				return err
			}
			fe.Add(e)
		}
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	return nil
}

func (a *App) putOverride(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	kind, id, err := overrideTarget(r)
	if err != nil {
		return err
	}
	pre, aerr := httpx.ParsePutPrecondition(r)
	if aerr != nil {
		return aerr
	}
	var in overrideIn
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if kind == store.ChildPartbook && !partbookIDRe.MatchString(id) {
		fe.Add(targetField(httpx.FieldInvalid, "Must be 24 lower case hexadecimal characters."))
	}
	if v := in.Spares.Value; v != nil && (*v < minSpares || *v > maxSpares) {
		fe.Add(refField("spares", httpx.FieldOutOfRange, "Must be between 0 and 9999."))
	}
	if in.MaterialID.Value != nil && *in.MaterialID.Value == "" {
		fe.Add(refField("materialId", httpx.FieldInvalid, "Must not be empty."))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	empty := in.MaterialID.Value == nil && in.Spares.Value == nil

	proj := acc.Project
	var out store.BOMOverride
	var created, deleted bool
	err = a.bomTx(r.Context(), proj.ID, func(ctx context.Context) error {
		created, deleted = false, false
		cur, err := a.loadOverride(ctx, proj.ID, kind, id)
		if err != nil {
			return err
		}
		curVersion := int64(0)
		if cur != nil {
			curVersion = cur.Version
		}
		if aerr := pre.Check(cur != nil, curVersion); aerr != nil {
			return aerr
		}
		if empty && cur == nil {
			return httpx.InvalidRequest("Send a materialId or spares; an override with neither does not exist.")
		}
		if !empty {
			if err := a.checkOverrideTarget(ctx, proj.ID, kind, id, in, cur); err != nil {
				return err
			}
		}
		t := now()
		switch {
		case cur == nil:
			out = store.BOMOverride{
				ID: store.NewID(), ProjectID: proj.ID, TargetKind: kind, TargetID: id,
				MaterialID: in.MaterialID.Value, Spares: in.Spares.Value, Version: 1, CreatedAt: t, UpdatedAt: t,
			}
			if _, err := a.Store.BOMOverrides().InsertOne(ctx, &out); err != nil {
				return err
			}
			created = true
		case empty:
			res, err := a.Store.BOMOverrides().DeleteOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version})
			if err != nil {
				return err
			}
			if res.DeletedCount == 0 {
				return httpx.VersionConflict()
			}
			deleted = true
		default:
			out = *cur
			if samePtr(in.MaterialID.Value, cur.MaterialID) && samePtr(in.Spares.Value, cur.Spares) {
				return nil
			}
			res, err := a.Store.BOMOverrides().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version}, bson.M{
				"$set": bson.M{"materialId": in.MaterialID.Value, "spares": in.Spares.Value, "updatedAt": t},
				"$inc": bson.M{"version": 1},
			})
			if err != nil {
				return err
			}
			if res.MatchedCount == 0 {
				return httpx.VersionConflict()
			}
			out.MaterialID, out.Spares, out.UpdatedAt, out.Version = in.MaterialID.Value, in.Spares.Value, t, cur.Version+1
		}
		return a.bumpDraft(ctx, proj.ID)
	})
	if err != nil {
		return mapDup(err, overrideDupIndexes)
	}
	switch {
	case deleted:
		w.WriteHeader(http.StatusNoContent)
	case created:
		writeCreated(w, overrideLocation(acc, kind, id), out.Version, newOverrideView(&out))
	default:
		writeVersioned(w, http.StatusOK, out.Version, newOverrideView(&out))
	}
	return nil
}

func (a *App) deleteOverride(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	kind, id, err := overrideTarget(r)
	if err != nil {
		return err
	}
	load := func(ctx context.Context) (*store.BOMOverride, error) {
		o, err := a.loadOverride(ctx, acc.Project.ID, kind, id)
		if err == nil && o == nil {
			err = httpx.NotFound("Not found.")
		}
		return o, err
	}
	o, err := load(r.Context())
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, o.Version); aerr != nil {
		return aerr
	}
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		cur, err := load(ctx)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		res, err := a.Store.BOMOverrides().DeleteOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version})
		if err != nil {
			return err
		}
		if res.DeletedCount == 0 {
			return httpx.VersionConflict()
		}
		return a.bumpDraft(ctx, acc.Project.ID)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
