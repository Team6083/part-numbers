package api

import (
	"context"

	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

// checkBOMOnReparent is what the item code asks before it moves item itemID
// under newParentID: it refuses with 409 bom_conflict when a draft line would
// stop being legal (its item child would no longer be below its parent) and
// lists those lines in details.lines. Call it inside the tree transaction of
// the move, after the move itself has been validated.
//
// It reads the lines inside that transaction, and item-line creation (see
// createBOMLine) writes the project document like every tree change does, so a
// line added at the same moment conflicts with the move instead of slipping
// past this check.
func (a *App) checkBOMOnReparent(ctx context.Context, projectID, itemID, newParentID string) error {
	lines, err := a.projectLines(ctx, projectID, map[string]any{"childKind": store.ChildItem})
	if err != nil || len(lines) == 0 {
		return err
	}
	items, err := a.projectItems(ctx, projectID)
	if err != nil {
		return err
	}
	broken := bom.BrokenByMove(lines, bom.NewItems(items).ParentOf(), itemID, newParentID)
	if len(broken) == 0 {
		return nil
	}
	type brokenLine struct {
		LineID       string `json:"lineId"`
		ParentItemID string `json:"parentItemId"`
		ChildItemID  string `json:"childItemId"`
	}
	out := make([]brokenLine, len(broken))
	for i, l := range broken {
		out[i] = brokenLine{LineID: l.ID, ParentItemID: l.ParentItemID, ChildItemID: l.ChildID}
	}
	return httpx.Conflict("bom_conflict", "The move would leave bill of materials lines whose item is no longer below its assembly.").
		WithDetails("lines", out)
}
