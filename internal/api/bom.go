package api

import (
	"context"
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

const bomPath = apiPrefix + "/projects/{org}/{proj}/bom"

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+bomPath, a.handle(a.getBOM))
	})
}

// bomLocation is the URL of a resource below the BOM of the project.
func bomLocation(acc *ProjectAccess, suffix string) string {
	return apiPrefix + "/projects/" + acc.Org.Key + "/" + acc.Project.Key + "/bom" + suffix
}

// bomTx runs a write to the BOM of project projectID. BOM writes share the
// per-project queue and the retry loop of tree changes (see treeTx): each one
// bumps the draft version in the same transaction, so concurrent writers to
// one draft conflict on that document instead of losing an increment.
func (a *App) bomTx(ctx context.Context, projectID string, fn func(ctx context.Context) error) error {
	return a.treeTx(ctx, projectID, fn)
}

// bumpDraft adds one to the version of the project's draft, creating the
// draft on the first write. Call it inside the transaction of the write.
func (a *App) bumpDraft(ctx context.Context, projectID string) error {
	t := now()
	_, err := a.Store.BOMDrafts().UpdateOne(ctx, bson.M{"projectId": projectID}, bson.M{
		"$inc":         bson.M{"version": 1},
		"$set":         bson.M{"updatedAt": t},
		"$setOnInsert": bson.M{"_id": store.NewID(), "lastMajor": 0, "lastMinor": 0, "createdAt": t},
	}, options.UpdateOne().SetUpsert(true))
	return err
}

// projectItems reads the fields of every item of the project that BOM code
// needs, in one query.
func (a *App) projectItems(ctx context.Context, projectID string) ([]store.Item, error) {
	cur, err := a.Store.Items().Find(ctx, bson.M{"projectId": projectID}, options.Find().
		SetProjection(bson.M{"projectId": 1, "type": 1, "code": 1, "name": 1, "parentId": 1, "status": 1,
			"materialId": 1, "revision": 1}))
	if err != nil {
		return nil, err
	}
	var items []store.Item
	if err := cur.All(ctx, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// projectLines reads every line of the project in creation order.
func (a *App) projectLines(ctx context.Context, projectID string, extra bson.M) ([]store.BOMLine, error) {
	filter := bson.M{"projectId": projectID}
	for k, v := range extra {
		filter[k] = v
	}
	cur, err := a.Store.BOMLines().Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var lines []store.BOMLine
	if err := cur.All(ctx, &lines); err != nil {
		return nil, err
	}
	return lines, nil
}

type bomDraftView struct {
	Version   int64         `json:"version"`
	LineCount int           `json:"lineCount"`
	Problems  []bom.Problem `json:"problems"`
}

func (a *App) getBOM(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	ctx := r.Context()
	// The version is read before the lines: a write in between makes the
	// version older than the content, never newer, so a client that acts on
	// the ETag fails safe.
	var d store.BOMDraft
	if err := a.Store.BOMDrafts().FindOne(ctx, bson.M{"projectId": acc.Project.ID}).Decode(&d); err != nil && !isNoDocs(err) {
		return err
	}
	lines, err := a.projectLines(ctx, acc.Project.ID, nil)
	if err != nil {
		return err
	}
	var items []store.Item
	if len(lines) > 0 {
		if items, err = a.projectItems(ctx, acc.Project.ID); err != nil {
			return err
		}
	}
	writeVersioned(w, http.StatusOK, d.Version, bomDraftView{
		Version: d.Version, LineCount: len(lines), Problems: bom.DraftProblems(lines, bom.NewItems(items)),
	})
	return nil
}
