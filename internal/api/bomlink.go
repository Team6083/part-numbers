package api

import (
	"context"
	"net/http"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

type customPartLink struct {
	PartbookID string `json:"partbookId"`
}

// customPartLinkView is the linked custom part and the number of lines that
// were moved over to the partbook part (merged ones included).
type customPartLinkView struct {
	customPartView
	AffectedLines int `json:"affectedLines"`
}

// linkCustomPart replaces a custom part of the draft by a partbook part.
func (a *App) linkCustomPart(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	ctx := r.Context()
	cp, err := a.loadCustomPart(ctx, acc.Project.ID, r.PathValue("customPartId"))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, cp.Version); aerr != nil {
		return aerr
	}
	var in customPartLink
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if in.PartbookID == "" {
		return httpx.InvalidField("partbookId", httpx.FieldRequired, "Field is required.")
	}
	if cp.LinkedPartbookID != nil {
		return errCustomPartLinked()
	}
	if err := a.checkPartbookChild(ctx, "partbookId", in.PartbookID); err != nil {
		return err
	}

	proj := acc.Project
	var out store.CustomPart
	var affected int
	err = a.bomTx(ctx, proj.ID, func(ctx context.Context) error {
		cur, err := a.loadCustomPart(ctx, proj.ID, cp.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		if cur.LinkedPartbookID != nil {
			return errCustomPartLinked()
		}
		t := now()
		res, err := a.Store.CustomParts().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version}, bson.M{
			"$set": bson.M{"linkedPartbookId": in.PartbookID, "updatedAt": t},
			"$inc": bson.M{"version": 1},
		})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		out = *cur
		out.LinkedPartbookID, out.UpdatedAt, out.Version = &in.PartbookID, t, cur.Version+1
		if affected, err = a.relinkLines(ctx, proj.ID, cur.ID, in.PartbookID); err != nil {
			return err
		}
		if err := a.relinkOverride(ctx, proj.ID, cur.ID, in.PartbookID); err != nil {
			return err
		}
		return a.bumpDraft(ctx, proj.ID)
	})
	if err != nil {
		return err
	}
	a.Audit.Log(ctx, audit.Entry{
		Actor: acc.Principal.Sub, Action: "custom_part_link", ObjectType: "custom_part", ObjectID: out.ID,
		Changes: []audit.Change{{Field: "linkedPartbookId", From: nil, To: in.PartbookID}},
	})
	writeVersioned(w, http.StatusOK, out.Version, customPartLinkView{
		customPartView: newCustomPartView(acc.Principal, a.actorUsers(r.Context(), acc.Principal, out.CreatedBy), &out), AffectedLines: affected,
	})
	return nil
}

// relinkLines turns every line using the custom part into a line using the
// partbook part, inside the transaction ctx. Where the assembly already uses
// that partbook part, the two lines become the existing one: quantities add up
// and the notes are joined by a newline. A sum beyond the limits of a line
// refuses the whole link.
func (a *App) relinkLines(ctx context.Context, projectID, customID, partbookID string) (int, error) {
	lines, err := a.projectLines(ctx, projectID, bson.M{"childKind": store.ChildCustom, "childId": customID})
	if err != nil || len(lines) == 0 {
		return 0, err
	}
	others, err := a.projectLines(ctx, projectID, bson.M{"childKind": store.ChildPartbook, "childId": partbookID})
	if err != nil {
		return 0, err
	}
	existing := make(map[string]*store.BOMLine, len(others))
	for i := range others {
		existing[others[i].ParentItemID] = &others[i]
	}
	t := now()
	for i := range lines {
		l := &lines[i]
		into := existing[l.ParentItemID]
		if into == nil {
			_, err := a.Store.BOMLines().UpdateOne(ctx, bson.M{"_id": l.ID}, bson.M{
				"$set": bson.M{"childKind": store.ChildPartbook, "childId": partbookID, "updatedAt": t},
				"$inc": bson.M{"version": 1},
			})
			if err != nil {
				return 0, err
			}
			continue
		}
		qty := into.Quantity + l.Quantity
		note := joinNotes(into.Note, l.Note)
		if qty > maxLineQuantity {
			return 0, mergeError("The merged quantity of the lines of assembly " + l.ParentItemID + " would exceed 9999.")
		}
		if utf8.RuneCountInString(note) > maxLineNote {
			return 0, mergeError("The merged note of the lines of assembly " + l.ParentItemID + " would exceed 500 characters.")
		}
		if _, err := a.Store.BOMLines().UpdateOne(ctx, bson.M{"_id": into.ID}, bson.M{
			"$set": bson.M{"quantity": qty, "note": note, "updatedAt": t},
			"$inc": bson.M{"version": 1},
		}); err != nil {
			return 0, err
		}
		if _, err := a.Store.BOMLines().DeleteOne(ctx, bson.M{"_id": l.ID}); err != nil {
			return 0, err
		}
	}
	return len(lines), nil
}

func mergeError(message string) error {
	return httpx.InvalidRequest(message, httpx.FieldError{Field: "partbookId", Code: httpx.FieldOutOfRange, Message: message})
}

// joinNotes joins the non-empty notes with a newline.
func joinNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n" + b
}

// relinkOverride moves the override of the custom part to the partbook part.
// An override the partbook part already has wins.
func (a *App) relinkOverride(ctx context.Context, projectID, customID, partbookID string) error {
	custom, err := a.loadOverride(ctx, projectID, store.ChildCustom, customID)
	if err != nil || custom == nil {
		return err
	}
	kept, err := a.loadOverride(ctx, projectID, store.ChildPartbook, partbookID)
	if err != nil {
		return err
	}
	if kept != nil {
		_, err = a.Store.BOMOverrides().DeleteOne(ctx, bson.M{"_id": custom.ID})
		return err
	}
	_, err = a.Store.BOMOverrides().UpdateOne(ctx, bson.M{"_id": custom.ID}, bson.M{
		"$set": bson.M{"targetKind": store.ChildPartbook, "targetId": partbookID, "updatedAt": now()},
		"$inc": bson.M{"version": 1},
	})
	return err
}
