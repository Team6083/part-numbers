package api

import (
	"bytes"
	"context"
	"encoding/json"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

// nullable is a JSON value that tells "absent" from "null": Set is true when
// the key was present, Value is nil when it was null.
type nullable[T any] struct {
	Set   bool
	Value *T
}

func (n *nullable[T]) UnmarshalJSON(data []byte) error {
	n.Set = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		n.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

// refsIn is the part of an item request that points at other documents or
// carries manufacturing data: sourceId, materialId and revision. null clears.
type refsIn struct {
	SourceID   nullable[string] `json:"sourceId"`
	MaterialID nullable[string] `json:"materialId"`
	Revision   nullable[int]    `json:"revision"`
}

const (
	minRevision = 1
	maxRevision = 99
)

// refsTarget describes the item the references are checked for. On create,
// the item does not exist yet and Current is nil.
type refsTarget struct {
	Type      string
	ProjectID string
	ParentID  string      // the parent the item has after the request
	Current   *store.Item // nil on create
}

func refField(field, code, msg string) *httpx.FieldError {
	return &httpx.FieldError{Field: field, Code: code, Message: msg}
}

// checkRefs validates the sourceId, materialId and revision of a request and
// returns every field error. A non-nil error is an infrastructure failure.
// null is always accepted: it clears the field, or does nothing if it is
// already empty. ctx may be a transaction context.
func (a *App) checkRefs(ctx context.Context, t refsTarget, in refsIn) (httpx.FieldErrors, error) {
	var fe httpx.FieldErrors

	if v := in.SourceID.Value; v != nil {
		e, err := a.checkSource(ctx, t, *v)
		if err != nil {
			return nil, err
		}
		fe.Add(e)
	}
	if v := in.MaterialID.Value; v != nil {
		e, err := a.checkMaterial(ctx, t, *v)
		if err != nil {
			return nil, err
		}
		fe.Add(e)
	}
	if v := in.Revision.Value; v != nil {
		switch {
		case t.Type != store.ItemTypePart:
			fe.Add(refField("revision", httpx.FieldInvalid, "Only parts have a revision."))
		case *v < minRevision || *v > maxRevision:
			fe.Add(refField("revision", httpx.FieldOutOfRange, "Must be between 1 and 99."))
		}
	}
	return fe, nil
}

func (a *App) checkSource(ctx context.Context, t refsTarget, id string) (*httpx.FieldError, error) {
	if t.Type != store.ItemTypePart {
		return refField("sourceId", httpx.FieldInvalid, "Only parts have a source."), nil
	}
	var src store.Item
	err := a.Store.Items().FindOne(ctx, bson.M{"_id": id, "projectId": t.ProjectID},
		options.FindOne().SetProjection(bson.M{"type": 1, "parentId": 1})).Decode(&src)
	if err != nil {
		if isNoDocs(err) {
			return refField("sourceId", httpx.FieldNotFound, "Source not found in this project."), nil
		}
		return nil, err
	}
	if src.Type != store.ItemTypeMultibody {
		return refField("sourceId", httpx.FieldInvalid, "The source must be a multibody part."), nil
	}
	if src.ParentID == nil || *src.ParentID != t.ParentID {
		return refField("sourceId", httpx.FieldInvalid, "The source must be under the same parent assembly."), nil
	}
	return nil, nil
}

func (a *App) checkMaterial(ctx context.Context, t refsTarget, id string) (*httpx.FieldError, error) {
	if t.Type != store.ItemTypePart && t.Type != store.ItemTypeMultibody {
		return refField("materialId", httpx.FieldInvalid, "Only parts and multibody parts have a material."), nil
	}
	// Keeping the material an item already has is not a change, even if the
	// material has been retired since.
	if c := t.Current; c != nil && c.MaterialID != nil && *c.MaterialID == id {
		return nil, nil
	}
	return a.checkMaterialActive(ctx, id)
}

// checkMaterialActive reports a field error on materialId unless id is an
// existing, active material.
func (a *App) checkMaterialActive(ctx context.Context, id string) (*httpx.FieldError, error) {
	var m store.Material
	err := a.Store.Materials().FindOne(ctx, bson.M{"_id": id},
		options.FindOne().SetProjection(bson.M{"status": 1})).Decode(&m)
	if err != nil {
		if isNoDocs(err) {
			return refField("materialId", httpx.FieldNotFound, "Material not found."), nil
		}
		return nil, err
	}
	if m.Status != store.MaterialActive {
		return refField("materialId", httpx.FieldInvalid, "The material is retired."), nil
	}
	return nil, nil
}

func samePtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// applyRefs records the changes of in against cur into set (a $set document)
// and out (the item as it will be stored).
func applyRefs(in refsIn, cur *store.Item, set bson.M, out *store.Item) {
	if in.SourceID.Set && !samePtr(in.SourceID.Value, cur.SourceID) {
		set["sourceId"], out.SourceID = in.SourceID.Value, in.SourceID.Value
	}
	if in.MaterialID.Set && !samePtr(in.MaterialID.Value, cur.MaterialID) {
		set["materialId"], out.MaterialID = in.MaterialID.Value, in.MaterialID.Value
	}
	if in.Revision.Set && !samePtr(in.Revision.Value, cur.Revision) {
		set["revision"], out.Revision = in.Revision.Value, in.Revision.Value
	}
}

// materialNames returns the names of the materials with the given ids in one
// query.
func (a *App) materialNames(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	cur, err := a.Store.Materials().Find(ctx, bson.M{"_id": bson.M{"$in": ids}},
		options.Find().SetProjection(bson.M{"name": 1}))
	if err != nil {
		return nil, err
	}
	var mats []store.Material
	if err := cur.All(ctx, &mats); err != nil {
		return nil, err
	}
	for _, m := range mats {
		out[m.ID] = m.Name
	}
	return out, nil
}

// itemMaterialNames resolves the materials of items with a single query.
func (a *App) itemMaterialNames(ctx context.Context, items ...store.Item) (map[string]string, error) {
	seen := map[string]bool{}
	var ids []string
	for i := range items {
		if id := items[i].MaterialID; id != nil && !seen[*id] {
			seen[*id] = true
			ids = append(ids, *id)
		}
	}
	return a.materialNames(ctx, ids)
}
