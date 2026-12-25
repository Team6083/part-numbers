package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/partbook"
	"github.com/team6083/part-numbers/internal/store"
)

// This file holds everything that reads partbook: the cache, the checks of
// new references, the refresh, the search and the category list.

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("POST "+bomPath+"/partbook-refresh", a.handle(a.refreshPartbook))
		mux.HandleFunc("GET "+apiPrefix+"/partbook/parts", a.handle(a.searchPartbook))
		mux.HandleFunc("GET "+apiPrefix+"/partbook/categories", a.handle(a.listPartbookCategories))
	})
}

const (
	maxSearchLimit = 20
	maxSearchQuery = 200
)

// partbookError maps a failure of the partbook client to the answer: 500 when
// partbook refused what this service sent, 504 when it did not answer in time,
// 503 for everything else. It is the one place that decides these codes.
// ErrNotFound must be handled by the caller.
func (a *App) partbookError(ctx context.Context, err error) error {
	if errors.Is(err, partbook.ErrNotConfigured) {
		return httpx.UpstreamUnavailable("Partbook is not configured.")
	}
	if errors.Is(err, partbook.ErrRejected) {
		a.Logger.LogAttrs(ctx, slog.LevelError, "partbook rejected our request",
			slog.String("error", err.Error()), slog.String("request_id", httpx.RequestID(ctx)))
		return httpx.Internal()
	}
	a.Logger.LogAttrs(ctx, slog.LevelWarn, "partbook request failed",
		slog.String("error", err.Error()), slog.String("request_id", httpx.RequestID(ctx)))
	if errors.Is(err, partbook.ErrTimeout) {
		return httpx.UpstreamTimeout("Partbook did not answer in time.")
	}
	return httpx.UpstreamUnavailable("Partbook is unavailable.")
}

// cachePart reads one part from partbook into the cache. A part partbook no
// longer has is marked missing if it is cached (the rest of the row is kept);
// the result is then partbook.ErrNotFound, and cached tells whether a row was
// marked. Other errors are partbook's or the database's, unmapped.
func (a *App) cachePart(ctx context.Context, id string, memo *partbook.Memo) (cached bool, err error) {
	p, err := a.Partbook.FetchPart(ctx, id, memo)
	t := now()
	if errors.Is(err, partbook.ErrNotFound) {
		res, uerr := a.Store.PartbookCache().UpdateOne(ctx, bson.M{"partbookId": id}, bson.M{
			"$set": bson.M{"status": store.PartbookMissing, "fetchedAt": t, "updatedAt": t},
			"$inc": bson.M{"version": 1},
		})
		if uerr != nil {
			return false, uerr
		}
		return res.MatchedCount > 0, err
	}
	if err != nil {
		return false, err
	}
	p.Details.FetchedAt = t
	_, err = a.Store.PartbookCache().UpdateOne(ctx, bson.M{"partbookId": id}, bson.M{
		"$set": bson.M{
			"name": p.Details.Name, "part": p.Details, "categoryId": p.CategoryID,
			"categoryPath": p.CategoryPath, "status": p.Details.Status, "fetchedAt": t, "updatedAt": t,
		},
		"$unset":       bson.M{"brand": "", "model": ""},
		"$inc":         bson.M{"version": 1},
		"$setOnInsert": bson.M{"_id": store.NewID(), "createdAt": t},
	}, options.UpdateOne().SetUpsert(true))
	return err == nil, err
}

func isPartbookError(err error) bool {
	return errors.Is(err, partbook.ErrUnavailable) || errors.Is(err, partbook.ErrTimeout) ||
		errors.Is(err, partbook.ErrRejected)
}

// checkPartbookChild confirms that the partbook part a request wants to use
// exists, and caches it. field names the request field holding id. An id with
// the wrong syntax is refused without asking partbook.
func (a *App) checkPartbookChild(ctx context.Context, field, id string) error {
	if !partbookIDRe.MatchString(id) {
		return httpx.InvalidField(field, httpx.FieldInvalid, "Must be 24 lower case hexadecimal characters.")
	}
	_, err := a.cachePart(ctx, id, partbook.NewMemo())
	switch {
	case errors.Is(err, partbook.ErrNotFound):
		return httpx.InvalidField(field, httpx.FieldNotFound, "Part not found in partbook.")
	case isPartbookError(err):
		return a.partbookError(ctx, err)
	}
	return err
}

// checkPartbookCategory confirms that partbook has the category.
func (a *App) checkPartbookCategory(ctx context.Context, field, id string) error {
	_, err := a.Partbook.CategoryPath(ctx, id, nil)
	switch {
	case errors.Is(err, partbook.ErrNotFound):
		return httpx.InvalidField(field, httpx.FieldNotFound, "Category not found in partbook.")
	case err != nil:
		return a.partbookError(ctx, err)
	}
	return nil
}

// cachedParts reads the cache rows of ids, by partbook id.
func (a *App) cachedParts(ctx context.Context, ids []string) (map[string]*store.PartbookPart, error) {
	out := map[string]*store.PartbookPart{}
	if len(ids) == 0 {
		return out, nil
	}
	cur, err := a.Store.PartbookCache().Find(ctx, bson.M{"partbookId": bson.M{"$in": ids}})
	if err != nil {
		return nil, err
	}
	var list []store.PartbookPart
	if err := cur.All(ctx, &list); err != nil {
		return nil, err
	}
	for i := range list {
		out[list[i].PartbookID] = &list[i]
	}
	return out, nil
}

// draftPartbookIDs lists the partbook parts the draft's lines and overrides
// refer to, without duplicates.
func (a *App) draftPartbookIDs(ctx context.Context, projectID string) ([]string, error) {
	var ids []string
	for _, q := range []struct{ coll, kind, field string }{
		{store.CollBOMLines, "childKind", "childId"},
		{store.CollBOMOverrides, "targetKind", "targetId"},
	} {
		var found []string
		err := a.Store.DB().Collection(q.coll).Distinct(ctx, q.field,
			bson.M{"projectId": projectID, q.kind: store.ChildPartbook}).Decode(&found)
		if err != nil {
			return nil, err
		}
		ids = append(ids, found...)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// refreshPartbook reads every partbook part of the draft again. It changes
// only the cache, not the draft, so the draft version stays. A failure stops
// at once; rows already refreshed stay refreshed.
func (a *App) refreshPartbook(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if !a.Partbook.Configured() {
		return a.partbookError(ctx, partbook.ErrNotConfigured)
	}
	ids, err := a.draftPartbookIDs(ctx, acc.Project.ID)
	if err != nil {
		return err
	}
	updated, err := a.refetchParts(ctx, ids)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"updated": updated})
	return nil
}

// refetchParts reads the parts from partbook into the cache and returns how
// many cache rows it wrote. It stops at the first failure to use partbook and
// returns the error to answer with.
func (a *App) refetchParts(ctx context.Context, ids []string) (updated int, err error) {
	memo := partbook.NewMemo()
	for _, id := range ids {
		// An override may name anything with the right syntax; a part that
		// was never cached and does not exist is skipped.
		cached, err := a.cachePart(ctx, id, memo)
		switch {
		case isPartbookError(err):
			return updated, a.partbookError(ctx, err)
		case err != nil && !errors.Is(err, partbook.ErrNotFound):
			return updated, err
		}
		if cached {
			updated++
		}
	}
	return updated, nil
}

type partbookHitView struct {
	PartbookID string `json:"partbookId"`
	Name       string `json:"name"`
	CategoryID string `json:"categoryId"`
	Status     string `json:"status"`
}

// searchPartbook passes a name search on to partbook. It does not write the
// cache: a search result lacks most of what the cache holds.
func (a *App) searchPartbook(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	ctx := r.Context()
	ok, err := a.Authorizer.HasScopeAnywhere(ctx, p, authz.BOMEdit)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Forbidden("You do not have permission to do this.")
	}
	q := r.URL.Query().Get("q")
	switch {
	case strings.TrimSpace(q) == "":
		return httpx.InvalidField("q", httpx.FieldRequired, "Field is required.")
	case utf8.RuneCountInString(q) > maxSearchQuery:
		return httpx.InvalidField("q", httpx.FieldTooLong, "Must be at most 200 characters.")
	}
	page, aerr := httpx.ParsePage(r, maxSearchLimit)
	if aerr != nil {
		return aerr
	}
	hits, err := a.Partbook.Search(ctx, q, page.Limit)
	if err != nil {
		return a.partbookError(ctx, err)
	}
	out := make([]partbookHitView, len(hits))
	for i, h := range hits {
		out[i] = partbookHitView{PartbookID: h.ID, Name: h.Name, CategoryID: h.CategoryID, Status: h.Status}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

type partbookCategoryView struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	ParentID *string `json:"parentId"`
}

// listPartbookCategories passes partbook's category list on to any signed-in
// caller; it needs no role on a project. It does not write the cache.
func (a *App) listPartbookCategories(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.Principal(r, false); err != nil {
		return err
	}
	ctx := r.Context()
	cats, err := a.Partbook.ListCategories(ctx)
	if err != nil {
		return a.partbookError(ctx, err)
	}
	out := make([]partbookCategoryView, len(cats))
	for i, c := range cats {
		out[i] = partbookCategoryView(c)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}
