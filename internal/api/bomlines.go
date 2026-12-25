package api

import (
	"context"
	"net/http"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+bomPath+"/lines", a.handle(a.listBOMLines))
		mux.HandleFunc("POST "+bomPath+"/lines", a.handle(a.createBOMLine))
		mux.HandleFunc("PATCH "+bomPath+"/lines/{lineId}", a.handle(a.updateBOMLine))
		mux.HandleFunc("DELETE "+bomPath+"/lines/{lineId}", a.handle(a.deleteBOMLine))
	})
}

const (
	minLineQuantity = 1
	maxLineQuantity = 9999
	maxLineNote     = 500
)

func errOutsideSubtree() *httpx.APIError {
	return httpx.Conflict("outside_subtree", "The item is not below the assembly in the item tree.")
}
func errLineExists() *httpx.APIError {
	return httpx.Conflict("line_exists", "The assembly already has a line for this item; change its quantity instead.")
}
func errCustomPartLinked() *httpx.APIError {
	return httpx.Conflict("custom_part_linked", "The custom part is linked to partbook and cannot be changed or used by new lines.")
}

var lineDupIndexes = map[string]*httpx.APIError{"projectId_parentItemId_childKind_childId_unique": errLineExists()}

// ---- views ----

// bomParentView is the assembly of a line as shown on the line.
type bomParentView struct {
	PartNumber string `json:"partNumber"`
	Name       string `json:"name"`
	Status     string `json:"status"`
}

// bomChildView is what a line shows of its child. Which fields are present
// depends on the kind: an item has partNumber, name, type and status; a custom
// part has name, brand, model and linked; a partbook part has name, status,
// categoryId and part from the cache (brand and model instead of part in a row
// from before part existed), and nothing if it was never cached.
type bomChildView struct {
	PartNumber string                 `json:"partNumber,omitempty"`
	Name       string                 `json:"name,omitempty"`
	Type       string                 `json:"type,omitempty"`
	Status     string                 `json:"status,omitempty"`
	Brand      *string                `json:"brand,omitempty"`
	Model      *string                `json:"model,omitempty"`
	Linked     *bool                  `json:"linked,omitempty"`
	CategoryID string                 `json:"categoryId,omitempty"`
	Part       *store.PartbookDetails `json:"part,omitempty"`
}

type bomLineView struct {
	ID           string        `json:"id"`
	ParentItemID string        `json:"parentItemId"`
	Parent       bomParentView `json:"parent"`
	ChildKind    string        `json:"childKind"`
	ChildID      string        `json:"childId"`
	Child        bomChildView  `json:"child"`
	Quantity     int           `json:"quantity"`
	Note         string        `json:"note"`
	Problems     []string      `json:"problems"`
	Version      int64         `json:"version"`
	CreatedAt    time.Time     `json:"createdAt"`
	UpdatedAt    time.Time     `json:"updatedAt"`
}

// lineViews builds the views of lines of project proj with a fixed number of
// queries: all items of the project, and the custom parts the lines use.
func (a *App) lineViews(ctx context.Context, proj *store.Project, lines []store.BOMLine) ([]bomLineView, error) {
	out := make([]bomLineView, len(lines))
	if len(lines) == 0 {
		return out, nil
	}
	list, err := a.projectItems(ctx, proj.ID)
	if err != nil {
		return nil, err
	}
	items := bom.NewItems(list)
	var customIDs, partbookIDs []string
	for i := range lines {
		switch lines[i].ChildKind {
		case store.ChildCustom:
			customIDs = append(customIDs, lines[i].ChildID)
		case store.ChildPartbook:
			partbookIDs = append(partbookIDs, lines[i].ChildID)
		}
	}
	cached, err := a.cachedParts(ctx, partbookIDs)
	if err != nil {
		return nil, err
	}
	customs := map[string]*store.CustomPart{}
	if len(customIDs) > 0 {
		cur, err := a.Store.CustomParts().Find(ctx, bson.M{"projectId": proj.ID, "_id": bson.M{"$in": customIDs}})
		if err != nil {
			return nil, err
		}
		var cps []store.CustomPart
		if err := cur.All(ctx, &cps); err != nil {
			return nil, err
		}
		for i := range cps {
			customs[cps[i].ID] = &cps[i]
		}
	}
	for i := range lines {
		l := &lines[i]
		v := bomLineView{
			ID: l.ID, ParentItemID: l.ParentItemID, ChildKind: l.ChildKind, ChildID: l.ChildID, Quantity: l.Quantity,
			Note: l.Note, Problems: bom.LineProblems(l, items), Version: l.Version,
			CreatedAt: l.CreatedAt.UTC(), UpdatedAt: l.UpdatedAt.UTC(),
		}
		if p := items[l.ParentItemID]; p != nil {
			v.Parent = bomParentView{PartNumber: numbering.FullNumber(proj.Prefix, p.Code), Name: p.Name, Status: p.Status}
		}
		switch l.ChildKind {
		case store.ChildItem:
			if c := items[l.ChildID]; c != nil {
				v.Child = bomChildView{PartNumber: numbering.FullNumber(proj.Prefix, c.Code), Name: c.Name, Type: c.Type, Status: c.Status}
			}
		case store.ChildCustom:
			if c := customs[l.ChildID]; c != nil {
				linked := c.LinkedPartbookID != nil
				v.Child = bomChildView{Name: c.Name, Brand: &c.Brand, Model: &c.Model, Linked: &linked}
			}
		case store.ChildPartbook:
			if c := cached[l.ChildID]; c != nil {
				v.Child = bomChildView{
					Name: c.Name, Brand: c.Brand, Model: c.Model, Status: c.Status, CategoryID: c.CategoryID,
					Part: c.CurrentDetails(),
				}
			}
		}
		out[i] = v
	}
	return out, nil
}

// ---- reads ----

func (a *App) listBOMLines(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	lines, err := a.projectLines(r.Context(), acc.Project.ID, nil)
	if err != nil {
		return err
	}
	views, err := a.lineViews(r.Context(), acc.Project, lines)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": views})
	return nil
}

// loadLine reads the line addressed by {lineId} of the project; a line of
// another project or none at all is 404.
func (a *App) loadLine(ctx context.Context, projectID, id string) (*store.BOMLine, error) {
	var l store.BOMLine
	if err := a.Store.BOMLines().FindOne(ctx, bson.M{"_id": id, "projectId": projectID}).Decode(&l); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &l, nil
}

// ---- create ----

type bomLineCreate struct {
	ParentItemID string `json:"parentItemId"`
	ChildKind    string `json:"childKind"`
	ChildID      string `json:"childId"`
	Quantity     *int   `json:"quantity"`
	Note         string `json:"note"`
}

func checkQuantity(q *int) *httpx.FieldError {
	switch {
	case q == nil:
		return &httpx.FieldError{Field: "quantity", Code: httpx.FieldRequired, Message: "Field is required."}
	case *q < minLineQuantity || *q > maxLineQuantity:
		return &httpx.FieldError{Field: "quantity", Code: httpx.FieldOutOfRange, Message: "Must be between 1 and 9999."}
	}
	return nil
}

func checkLineNote(s string) *httpx.FieldError {
	if utf8.RuneCountInString(s) > maxLineNote {
		return &httpx.FieldError{Field: "note", Code: httpx.FieldTooLong, Message: "Must be at most 500 characters."}
	}
	return nil
}

func (a *App) createBOMLine(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	var in bomLineCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.ParentItemID == "" {
		fe.Add(&httpx.FieldError{Field: "parentItemId", Code: httpx.FieldRequired, Message: "Field is required."})
	}
	switch in.ChildKind {
	case store.ChildItem, store.ChildPartbook, store.ChildCustom:
	case "":
		fe.Add(&httpx.FieldError{Field: "childKind", Code: httpx.FieldRequired, Message: "Field is required."})
	default:
		fe.Add(&httpx.FieldError{Field: "childKind", Code: httpx.FieldInvalid, Message: "Must be item, partbook or custom."})
	}
	switch {
	case in.ChildID == "":
		fe.Add(&httpx.FieldError{Field: "childId", Code: httpx.FieldRequired, Message: "Field is required."})
	case in.ChildKind == store.ChildPartbook && !partbookIDRe.MatchString(in.ChildID):
		fe.Add(&httpx.FieldError{Field: "childId", Code: httpx.FieldInvalid, Message: "Must be 24 lower case hexadecimal characters."})
	}
	fe.Add(checkQuantity(in.Quantity))
	fe.Add(checkLineNote(in.Note))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	proj := acc.Project
	if in.ChildKind == store.ChildPartbook {
		// Everything that does not need partbook is checked first, so that
		// an invalid request is answered as such while partbook is down. The
		// transaction checks both again.
		if _, err := a.checkLineParent(r.Context(), proj.ID, in.ParentItemID); err != nil {
			return err
		}
		if err := a.checkLineNew(r.Context(), proj.ID, &in); err != nil {
			return err
		}
		// Outside the transaction: no network calls inside one.
		if err := a.checkPartbookChild(r.Context(), "childId", in.ChildID); err != nil {
			return err
		}
	}

	var line store.BOMLine
	// An item line reads the tree, a reparent reads the lines; under snapshot
	// isolation the two could both commit and leave an illegal line. Item
	// lines therefore also write the project document, like every tree
	// change, so the later of two concurrent writers conflicts and re-runs.
	err = a.bomTx(r.Context(), proj.ID, func(ctx context.Context) error {
		line = store.BOMLine{}
		parent, err := a.checkLineParent(ctx, proj.ID, in.ParentItemID)
		if err != nil {
			return err
		}
		switch in.ChildKind {
		case store.ChildItem:
			if err := a.checkItemChild(ctx, proj.ID, parent, in.ChildID); err != nil {
				return err
			}
			if err := a.bumpTreeVersion(ctx, proj.ID); err != nil {
				return err
			}
		case store.ChildCustom:
			var cp store.CustomPart
			if err := a.Store.CustomParts().FindOne(ctx, bson.M{"_id": in.ChildID, "projectId": proj.ID}).Decode(&cp); err != nil {
				if isNoDocs(err) {
					return httpx.InvalidField("childId", httpx.FieldNotFound, "Custom part not found in this project.")
				}
				return err
			}
			if cp.LinkedPartbookID != nil {
				return errCustomPartLinked()
			}
		}
		t := now()
		line = store.BOMLine{
			ID: store.NewID(), ProjectID: proj.ID, ParentItemID: parent.ID, ChildKind: in.ChildKind, ChildID: in.ChildID,
			Quantity: *in.Quantity, Note: in.Note, Version: 1, CreatedAt: t, UpdatedAt: t,
		}
		if _, err := a.Store.BOMLines().InsertOne(ctx, &line); err != nil {
			return err
		}
		return a.bumpDraft(ctx, proj.ID)
	})
	if err != nil {
		return mapDup(err, lineDupIndexes)
	}
	views, err := a.lineViews(r.Context(), proj, []store.BOMLine{line})
	if err != nil {
		return err
	}
	writeCreated(w, bomLocation(acc, "/lines/"+line.ID), line.Version, views[0])
	return nil
}

// checkLineParent reads the assembly of a new line: it must be an active
// assembly of the project (400 on field parentItemId).
func (a *App) checkLineParent(ctx context.Context, projectID, id string) (*store.Item, error) {
	var parent store.Item
	if err := a.Store.Items().FindOne(ctx, bson.M{"_id": id, "projectId": projectID}).Decode(&parent); err != nil {
		if isNoDocs(err) {
			return nil, httpx.InvalidField("parentItemId", httpx.FieldNotFound, "Assembly not found in this project.")
		}
		return nil, err
	}
	if parent.Type != store.ItemTypeAssembly {
		return nil, httpx.InvalidField("parentItemId", httpx.FieldInvalid, "Must be an assembly.")
	}
	if parent.Status != store.StatusActive {
		return nil, httpx.InvalidField("parentItemId", httpx.FieldInvalid, "The assembly is obsolete.")
	}
	return &parent, nil
}

// checkLineNew reports 409 line_exists if the assembly already has a line for
// the child. The unique index is what guarantees it.
func (a *App) checkLineNew(ctx context.Context, projectID string, in *bomLineCreate) error {
	n, err := a.Store.BOMLines().CountDocuments(ctx, bson.M{
		"projectId": projectID, "parentItemId": in.ParentItemID, "childKind": in.ChildKind, "childId": in.ChildID})
	if err != nil {
		return err
	}
	if n > 0 {
		return errLineExists()
	}
	return nil
}

// checkItemChild validates the item child of a new line inside the
// transaction ctx: same project, active, a part or assembly (400 on field
// childId), and a strict descendant of parent (409 outside_subtree).
func (a *App) checkItemChild(ctx context.Context, projectID string, parent *store.Item, childID string) error {
	var child store.Item
	if err := a.Store.Items().FindOne(ctx, bson.M{"_id": childID, "projectId": projectID}).Decode(&child); err != nil {
		if isNoDocs(err) {
			return httpx.InvalidField("childId", httpx.FieldNotFound, "Item not found in this project.")
		}
		return err
	}
	if child.Type != store.ItemTypePart && child.Type != store.ItemTypeAssembly {
		return httpx.InvalidField("childId", httpx.FieldInvalid, "Only parts and assemblies can be used.")
	}
	if child.Status != store.StatusActive {
		return httpx.InvalidField("childId", httpx.FieldInvalid, "The item is obsolete.")
	}
	cache := map[string]*string{child.ID: child.ParentID, parent.ID: parent.ParentID}
	var qerr error
	parentOf := func(id string) (*string, bool) {
		if pp, ok := cache[id]; ok {
			return pp, true
		}
		var x store.Item
		err := a.Store.Items().FindOne(ctx, bson.M{"_id": id, "projectId": projectID},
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
	ok := bom.IsStrictDescendant(child.ID, parent.ID, parentOf)
	if qerr != nil {
		return qerr
	}
	if !ok {
		return errOutsideSubtree()
	}
	return nil
}

// ---- update ----

type bomLineUpdate struct {
	Quantity *int    `json:"quantity"`
	Note     *string `json:"note"`
}

func (a *App) updateBOMLine(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	line, err := a.loadLine(r.Context(), acc.Project.ID, r.PathValue("lineId"))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, line.Version); aerr != nil {
		return aerr
	}
	var in bomLineUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Quantity != nil {
		fe.Add(checkQuantity(in.Quantity))
	}
	if in.Note != nil {
		fe.Add(checkLineNote(*in.Note))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	var out store.BOMLine
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		cur, err := a.loadLine(ctx, acc.Project.ID, line.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		out = *cur
		set := bson.M{}
		if in.Quantity != nil && *in.Quantity != cur.Quantity {
			set["quantity"], out.Quantity = *in.Quantity, *in.Quantity
		}
		if in.Note != nil && *in.Note != cur.Note {
			set["note"], out.Note = *in.Note, *in.Note
		}
		if len(set) == 0 {
			return nil
		}
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.BOMLines().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version},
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
	views, err := a.lineViews(r.Context(), acc.Project, []store.BOMLine{out})
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, out.Version, views[0])
	return nil
}

// ---- delete ----

func (a *App) deleteBOMLine(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	line, err := a.loadLine(r.Context(), acc.Project.ID, r.PathValue("lineId"))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, line.Version); aerr != nil {
		return aerr
	}
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		cur, err := a.loadLine(ctx, acc.Project.ID, line.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		res, err := a.Store.BOMLines().DeleteOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version})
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
