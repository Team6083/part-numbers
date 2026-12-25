package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/projects/{org}/{proj}/items", a.handle(a.listItems))
		mux.HandleFunc("POST "+apiPrefix+"/projects/{org}/{proj}/items", a.handle(a.createItem))
		mux.HandleFunc("GET "+apiPrefix+"/items/{itemId}", a.handle(a.getItem))
		mux.HandleFunc("PATCH "+apiPrefix+"/items/{itemId}", a.handle(a.updateItem))
		mux.HandleFunc("POST "+apiPrefix+"/items/{itemId}/obsolete", a.handle(a.obsoleteItem))
		mux.HandleFunc("POST "+apiPrefix+"/items/{itemId}/restore", a.handle(a.restoreItem))
	})
}

func itemLocation(id string) string { return apiPrefix + "/items/" + id }

const maxDescription = 2000

func checkDescription(s string) *httpx.FieldError {
	if utf8.RuneCountInString(s) > maxDescription {
		return &httpx.FieldError{Field: "description", Code: httpx.FieldTooLong, Message: "Must be at most 2000 characters."}
	}
	return nil
}

func errInvalidParent(msg string) *httpx.APIError { return httpx.Conflict("invalid_parent", msg) }

func parentField(code, msg string) *httpx.APIError {
	return httpx.InvalidField("parentId", code, msg)
}

func schemeItem(it *store.Item) scheme.Item {
	return scheme.Item{Type: scheme.ItemType(it.Type), Code: it.Code, Data: it.SchemeData}
}

func (a *App) schemeOf(proj *store.Project) (scheme.Scheme, error) {
	sch, ok := a.Schemes.Get(proj.Scheme)
	if !ok {
		return nil, fmt.Errorf("project %s uses unregistered scheme %q", proj.ID, proj.Scheme)
	}
	return sch, nil
}

// ---- reads ----

func (a *App) listItems(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.NumberingView, true)
	if err != nil {
		return err
	}
	b, err := a.newItemBuilder(acc.Principal, acc.Org, acc.Project)
	if err != nil {
		return err
	}
	// One query for all items; folder paths are computed in one pass.
	cur, err := a.Store.Items().Find(r.Context(), bson.M{"projectId": acc.Project.ID},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var items []store.Item
	if err := cur.All(r.Context(), &items); err != nil {
		return err
	}
	if b.materials, err = a.itemMaterialNames(r.Context(), items...); err != nil {
		return err
	}
	b.users = a.itemCreators(r.Context(), acc.Principal, items...)
	nodes := make([]numbering.Node, len(items))
	for i := range items {
		nodes[i] = node(&items[i])
	}
	paths, err := numbering.FolderPaths(nodes, acc.Project.Prefix)
	if err != nil {
		return err
	}
	out := make([]itemView, len(items))
	for i := range items {
		out[i] = b.view(&items[i], paths[items[i].ID])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// itemAccess authenticates, loads the item addressed by {itemId} and
// authorizes scope on its project. A missing item answers like a project the
// caller cannot see.
func (a *App) itemAccess(r *http.Request, scope authz.Scope, allowAnonymous bool) (*ProjectAccess, *store.Item, error) {
	p, err := a.Principal(r, allowAnonymous)
	if err != nil {
		return nil, nil, err
	}
	var it store.Item
	if err := a.Store.Items().FindOne(r.Context(), bson.M{"_id": r.PathValue("itemId")}).Decode(&it); err != nil {
		if isNoDocs(err) {
			return nil, nil, NotFoundFor(p)
		}
		return nil, nil, err
	}
	acc, err := a.ProjectAccessByID(r.Context(), p, it.ProjectID, scope, isWrite(r))
	if err != nil {
		return nil, nil, err
	}
	return acc, &it, nil
}

func (a *App) getItem(w http.ResponseWriter, r *http.Request) error {
	acc, it, err := a.itemAccess(r, authz.NumberingView, true)
	if err != nil {
		return err
	}
	return a.writeItem(w, r.Context(), http.StatusOK, acc.Principal, acc.Org, acc.Project, it)
}

// ---- create ----

type itemCreate struct {
	Type        string  `json:"type"`
	ParentID    *string `json:"parentId"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	// The fields below are spelled out, not embedded, so that decode errors
	// name them as "sourceId" and not "refsIn.sourceId".
	SourceID   nullable[string] `json:"sourceId"`
	MaterialID nullable[string] `json:"materialId"`
	Revision   nullable[int]    `json:"revision"`
}

func (in *itemCreate) refs() refsIn {
	return refsIn{SourceID: in.SourceID, MaterialID: in.MaterialID, Revision: in.Revision}
}

func (a *App) createItem(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.NumberingEdit, false)
	if err != nil {
		return err
	}
	var in itemCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if !scheme.ItemType(in.Type).Valid() {
		fe.Add(&httpx.FieldError{Field: "type", Code: httpx.FieldInvalid, Message: "Must be assembly, part or multibody."})
	}
	if in.ParentID == nil || *in.ParentID == "" {
		fe.Add(&httpx.FieldError{Field: "parentId", Code: httpx.FieldRequired, Message: "Field is required."})
	}
	fe.Add(httpx.CheckName("name", in.Name, 1, 100))
	fe.Add(checkDescription(in.Description))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}

	p := acc.Principal
	var item store.Item
	err = a.treeTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		// Re-read everything: the callback may run again after a conflict.
		var proj store.Project
		if err := a.Store.Projects().FindOne(ctx, bson.M{"_id": acc.Project.ID}).Decode(&proj); err != nil {
			if isNoDocs(err) {
				return httpx.NotFound("Not found.")
			}
			return err
		}
		sch, err := a.schemeOf(&proj)
		if err != nil {
			return err
		}
		var parent store.Item
		if err := a.Store.Items().FindOne(ctx, bson.M{"_id": *in.ParentID, "projectId": proj.ID}).Decode(&parent); err != nil {
			if isNoDocs(err) {
				return parentField(httpx.FieldNotFound, "Parent not found in this project.")
			}
			return err
		}
		if parent.Type != store.ItemTypeAssembly {
			return parentField(httpx.FieldInvalid, "Parent must be an assembly.")
		}
		if parent.Status != store.StatusActive {
			return errInvalidParent("The parent assembly is obsolete.")
		}
		fe, err := a.checkRefs(ctx, refsTarget{Type: in.Type, ProjectID: proj.ID, ParentID: parent.ID}, in.refs())
		if err != nil {
			return err
		}
		if aerr := fe.Err(); aerr != nil {
			return aerr
		}
		res, err := sch.Allocate(scheme.AllocateInput{
			State: proj.SchemeState, Parent: schemeItem(&parent), Type: scheme.ItemType(in.Type),
		})
		if err != nil {
			if errors.Is(err, scheme.ErrExhausted) {
				return httpx.Conflict("numbers_exhausted", "The numbering scheme has run out of numbers.")
			}
			return err
		}
		t := now()
		if _, err := a.Store.Projects().UpdateOne(ctx, bson.M{"_id": proj.ID}, bson.M{
			"$set": bson.M{"schemeState": res.State}, "$inc": bson.M{"treeVersion": 1},
		}); err != nil {
			return err
		}
		if _, err := a.Store.Items().UpdateOne(ctx, bson.M{"_id": parent.ID},
			bson.M{"$set": bson.M{"schemeData": res.ParentData}}); err != nil {
			return err
		}
		item = store.Item{
			ID: store.NewID(), ProjectID: proj.ID, Type: in.Type, Code: res.Code, SchemeData: res.Data,
			ParentID: &parent.ID, SourceID: in.SourceID.Value, MaterialID: in.MaterialID.Value, Revision: in.Revision.Value,
			Name: in.Name, Description: in.Description, Status: store.StatusActive,
			CreatedBy: actorOf(p), Version: 1, CreatedAt: t, UpdatedAt: t,
		}
		if _, err := a.Store.Items().InsertOne(ctx, &item); err != nil {
			if store.IsDuplicateKey(err) {
				// The allocator must make this impossible; never retry.
				return fmt.Errorf("allocated code %q of project %s already exists: %w", res.Code, proj.ID, err)
			}
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if a.Metrics != nil {
		a.Metrics.ItemsCreated.WithLabelValues(item.Type).Inc()
	}
	v, err := a.singleView(r.Context(), p, acc.Org, acc.Project, &item)
	if err != nil {
		return err
	}
	writeCreated(w, itemLocation(item.ID), item.Version, v)
	return nil
}

// ---- update ----

type itemUpdate struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	ParentID    *string `json:"parentId"`
	// Spelled out, not embedded; see itemCreate.
	SourceID   nullable[string] `json:"sourceId"`
	MaterialID nullable[string] `json:"materialId"`
	Revision   nullable[int]    `json:"revision"`
}

func (in *itemUpdate) refs() refsIn {
	return refsIn{SourceID: in.SourceID, MaterialID: in.MaterialID, Revision: in.Revision}
}

func (a *App) updateItem(w http.ResponseWriter, r *http.Request) error {
	acc, it, err := a.itemAccess(r, authz.NumberingEdit, false)
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, it.Version); aerr != nil {
		return aerr
	}
	var in itemUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Name != nil {
		fe.Add(httpx.CheckName("name", *in.Name, 1, 100))
	}
	if in.Description != nil {
		fe.Add(checkDescription(*in.Description))
	}
	if in.ParentID != nil && *in.ParentID == "" {
		fe.Add(&httpx.FieldError{Field: "parentId", Code: httpx.FieldInvalid, Message: "Must not be empty."})
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	p, ctx := acc.Principal, r.Context()

	// A new source must stay under the same parent as the part, which a
	// concurrent reparent of the source could break; such a request goes the
	// way of a tree change.
	setsSource := in.SourceID.Value != nil && !samePtr(in.SourceID.Value, it.SourceID)

	if in.ParentID == nil && !setsSource {
		// Neither: no lock, no transaction; a conditional update on the item
		// version decides.
		fe, err := a.checkRefs(ctx, refsTarget{Type: it.Type, ProjectID: it.ProjectID, ParentID: parentOf(it), Current: it}, in.refs())
		if err != nil {
			return err
		}
		if aerr := fe.Err(); aerr != nil {
			return aerr
		}
		set := bson.M{}
		cur := *it
		if in.Name != nil && *in.Name != it.Name {
			set["name"], it.Name = *in.Name, *in.Name
		}
		if in.Description != nil && *in.Description != it.Description {
			set["description"], it.Description = *in.Description, *in.Description
		}
		applyRefs(in.refs(), &cur, set, it)
		if len(set) > 0 {
			t := now()
			set["updatedAt"] = t
			res, err := a.Store.Items().UpdateOne(ctx, bson.M{"_id": it.ID, "version": it.Version},
				bson.M{"$set": set, "$inc": bson.M{"version": 1}})
			if err != nil {
				return err
			}
			if res.MatchedCount == 0 {
				return httpx.VersionConflict()
			}
			it.UpdatedAt, it.Version = t, it.Version+1
		}
		return a.writeItem(w, ctx, http.StatusOK, p, acc.Org, acc.Project, it)
	}

	// A parentId or a new sourceId: one transaction under the tree lock for
	// the whole request, name and description included.
	var out store.Item
	err = a.treeTx(ctx, acc.Project.ID, func(ctx context.Context) error {
		var cur store.Item
		if err := a.Store.Items().FindOne(ctx, bson.M{"_id": it.ID}).Decode(&cur); err != nil {
			if isNoDocs(err) {
				return httpx.NotFound("Not found.")
			}
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		out = cur
		set := bson.M{}
		if in.Name != nil && *in.Name != cur.Name {
			set["name"], out.Name = *in.Name, *in.Name
		}
		if in.Description != nil && *in.Description != cur.Description {
			set["description"], out.Description = *in.Description, *in.Description
		}
		parentID := parentOf(&cur)
		treeChange := in.ParentID != nil && (cur.ParentID == nil || parentID != *in.ParentID)
		if treeChange {
			parentID = *in.ParentID
			if err := a.checkReparent(ctx, &cur, *in.ParentID); err != nil {
				return err
			}
			if err := a.checkSourcesOnReparent(ctx, &cur, *in.ParentID, in.SourceID.Set); err != nil {
				return err
			}
			if err := a.checkBOMOnReparent(ctx, cur.ProjectID, cur.ID, *in.ParentID); err != nil {
				return err
			}
			set["parentId"], out.ParentID = *in.ParentID, in.ParentID
		}
		fe, err := a.checkRefs(ctx, refsTarget{Type: cur.Type, ProjectID: cur.ProjectID, ParentID: parentID, Current: &cur}, in.refs())
		if err != nil {
			return err
		}
		if aerr := fe.Err(); aerr != nil {
			return aerr
		}
		applyRefs(in.refs(), &cur, set, &out)
		linked := out.SourceID != nil && !samePtr(out.SourceID, cur.SourceID)
		if len(set) == 0 {
			return nil
		}
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.Items().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version},
			bson.M{"$set": set, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		out.UpdatedAt, out.Version = t, cur.Version+1
		// A new source writes the project document too, so that it conflicts
		// with a concurrent move instead of slipping past its check.
		if treeChange || linked {
			return a.bumpTreeVersion(ctx, cur.ProjectID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return a.writeItem(w, ctx, http.StatusOK, p, acc.Org, acc.Project, &out)
}

// parentOf is the parent id of it, or "" for the top assembly.
func parentOf(it *store.Item) string {
	if it.ParentID == nil {
		return ""
	}
	return *it.ParentID
}

func (a *App) bumpTreeVersion(ctx context.Context, projectID string) error {
	_, err := a.Store.Projects().UpdateOne(ctx, bson.M{"_id": projectID}, bson.M{"$inc": bson.M{"treeVersion": 1}})
	return err
}

// checkReparent applies the rules for moving cur under newParentID, in the
// order, reading everything inside the transaction ctx.
func (a *App) checkReparent(ctx context.Context, cur *store.Item, newParentID string) error {
	if cur.ParentID == nil {
		return httpx.Conflict("top_assembly_immutable", "The top-level assembly cannot be moved or made obsolete.")
	}
	var proj store.Project
	if err := a.Store.Projects().FindOne(ctx, bson.M{"_id": cur.ProjectID}).Decode(&proj); err != nil {
		return err
	}
	sch, err := a.schemeOf(&proj)
	if err != nil {
		return err
	}
	if !sch.CanReparent(schemeItem(cur)) {
		return parentField(httpx.FieldInvalid, "Items of this type cannot change parent in this numbering scheme.")
	}
	if cur.Status != store.StatusActive {
		return parentField(httpx.FieldInvalid, "Only active items can change parent.")
	}
	var np store.Item
	if err := a.Store.Items().FindOne(ctx, bson.M{"_id": newParentID, "projectId": cur.ProjectID}).Decode(&np); err != nil {
		if isNoDocs(err) {
			return parentField(httpx.FieldNotFound, "Parent not found in this project.")
		}
		return err
	}
	if np.Type != store.ItemTypeAssembly {
		return parentField(httpx.FieldInvalid, "Parent must be an assembly.")
	}
	if np.Status != store.StatusActive {
		return errInvalidParent("The new parent assembly is obsolete.")
	}
	// Parent pointers are read inside the transaction; the treeVersion bump
	// makes a concurrent tree change conflict instead of slipping past.
	cache := map[string]*string{cur.ID: cur.ParentID, np.ID: np.ParentID}
	var qerr error
	parentOf := func(id string) (*string, bool) {
		if pp, ok := cache[id]; ok {
			return pp, true
		}
		var x store.Item
		err := a.Store.Items().FindOne(ctx, bson.M{"_id": id, "projectId": cur.ProjectID},
			options.FindOne().SetProjection(bson.M{"parentId": 1})).Decode(&x)
		if err != nil {
			if !isNoDocs(err) {
				qerr = err
			}
			return nil, false
		}
		cache[id] = x.ParentID
		return x.ParentID, true
	}
	cycle := numbering.WouldCycle(cur.ID, np.ID, parentOf)
	if qerr != nil {
		return qerr
	}
	if cycle {
		return errInvalidParent("The new parent is the item itself or one of its descendants.")
	}
	return nil
}

// checkSourcesOnReparent keeps a part and its source under one assembly: it
// refuses with 409 invalid_parent a move of cur under newParentID that would
// separate them, and lists the items left behind in details.items. When the
// request also sets sourceId (sourceSet), the new value is what counts for
// cur, and checkRefs validates it against the new parent. Call it inside the
// transaction of the move.
func (a *App) checkSourcesOnReparent(ctx context.Context, cur *store.Item, newParentID string, sourceSet bool) error {
	// The items at the other end of a source reference to or from cur.
	or := bson.A{bson.M{"sourceId": cur.ID}}
	if cur.SourceID != nil && !sourceSet {
		or = append(or, bson.M{"_id": *cur.SourceID})
	}
	res, err := a.Store.Items().Find(ctx,
		bson.M{"projectId": cur.ProjectID, "$or": or, "parentId": bson.M{"$ne": newParentID}},
		options.Find().SetProjection(bson.M{"_id": 1}).SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var left []store.Item
	if err := res.All(ctx, &left); err != nil {
		return err
	}
	if len(left) == 0 {
		return nil
	}
	ids := make([]string, len(left))
	for i := range left {
		ids[i] = left[i].ID
	}
	return errInvalidParent("A part and its source must stay under the same parent assembly.").WithDetails("items", ids)
}

// ---- obsolete / restore ----

func (a *App) obsoleteItem(w http.ResponseWriter, r *http.Request) error {
	return a.setStatus(w, r, store.StatusObsolete)
}

func (a *App) restoreItem(w http.ResponseWriter, r *http.Request) error {
	return a.setStatus(w, r, store.StatusActive)
}

// setStatus implements /obsolete (to=obsolete) and /restore (to=active).
func (a *App) setStatus(w http.ResponseWriter, r *http.Request, to string) error {
	acc, it, err := a.itemAccess(r, authz.NumberingAdmin, false)
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, it.Version); aerr != nil {
		return aerr
	}
	var out store.Item
	changed := false
	err = a.treeTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		changed = false
		var cur store.Item
		if err := a.Store.Items().FindOne(ctx, bson.M{"_id": it.ID}).Decode(&cur); err != nil {
			if isNoDocs(err) {
				return httpx.NotFound("Not found.")
			}
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		out = cur
		if to == store.StatusObsolete {
			if cur.ParentID == nil {
				return httpx.Conflict("top_assembly_immutable", "The top-level assembly cannot be moved or made obsolete.")
			}
			if cur.Status == store.StatusObsolete {
				return nil
			}
			if cur.Type == store.ItemTypeAssembly {
				n, err := a.Store.Items().CountDocuments(ctx, bson.M{
					"projectId": cur.ProjectID, "parentId": cur.ID, "status": store.StatusActive})
				if err != nil {
					return err
				}
				if n > 0 {
					return httpx.Conflict("has_active_children", "The assembly still has active items under it.")
				}
			}
		} else {
			if cur.Status == store.StatusActive {
				return nil
			}
			if cur.ParentID != nil {
				var parent store.Item
				if err := a.Store.Items().FindOne(ctx, bson.M{"_id": *cur.ParentID}).Decode(&parent); err != nil {
					return err
				}
				if parent.Status != store.StatusActive {
					return httpx.Conflict("parent_obsolete", "The parent assembly is obsolete; restore it first.")
				}
			}
		}
		t := now()
		res, err := a.Store.Items().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version},
			bson.M{"$set": bson.M{"status": to, "updatedAt": t}, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		if err := a.bumpTreeVersion(ctx, cur.ProjectID); err != nil {
			return err
		}
		out.Status, out.UpdatedAt, out.Version = to, t, cur.Version+1
		changed = true
		return nil
	})
	if err != nil {
		return err
	}
	if changed {
		action := "item_restore"
		from := store.StatusObsolete
		if to == store.StatusObsolete {
			action, from = "item_obsolete", store.StatusActive
		}
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: acc.Principal.Sub, Action: action, ObjectType: "item", ObjectID: out.ID,
			Changes: []audit.Change{{Field: "status", From: from, To: to}},
		})
	}
	return a.writeItem(w, r.Context(), http.StatusOK, acc.Principal, acc.Org, acc.Project, &out)
}
