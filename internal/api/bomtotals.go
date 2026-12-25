package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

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
		mux.HandleFunc("GET "+bomPath+"/totals", a.handle(a.getTotals))
	})
}

// findAll reads every matching document of coll into a slice.
func findAll[T any](ctx context.Context, a *App, coll string, filter bson.M) ([]T, error) {
	cur, err := a.Store.DB().Collection(coll).Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []T
	return out, cur.All(ctx, &out)
}

// bomData is everything of one project's draft that totals are made from.
type bomData struct {
	items     []store.Item
	lines     []store.BOMLine
	overrides []store.BOMOverride
	rules     []store.SpareRule
	customs   []store.CustomPart
	// cached holds the cache rows of the partbook parts that lines and
	// overrides refer to.
	cached map[string]*store.PartbookPart
}

// loadBOM reads the draft with a fixed number of queries. It never calls
// partbook.
func (a *App) loadBOM(ctx context.Context, projectID string) (*bomData, error) {
	var d bomData
	var err error
	if d.items, err = a.projectItems(ctx, projectID); err != nil {
		return nil, err
	}
	if d.lines, err = a.projectLines(ctx, projectID, nil); err != nil {
		return nil, err
	}
	pf := bson.M{"projectId": projectID}
	if d.overrides, err = findAll[store.BOMOverride](ctx, a, store.CollBOMOverrides, pf); err != nil {
		return nil, err
	}
	if d.rules, err = findAll[store.SpareRule](ctx, a, store.CollSpareRules, pf); err != nil {
		return nil, err
	}
	if d.customs, err = findAll[store.CustomPart](ctx, a, store.CollCustomParts, pf); err != nil {
		return nil, err
	}
	var partbookIDs []string
	for i := range d.lines {
		if d.lines[i].ChildKind == store.ChildPartbook {
			partbookIDs = append(partbookIDs, d.lines[i].ChildID)
		}
	}
	for i := range d.overrides {
		if d.overrides[i].TargetKind == store.ChildPartbook {
			partbookIDs = append(partbookIDs, d.overrides[i].TargetID)
		}
	}
	if d.cached, err = a.cachedParts(ctx, partbookIDs); err != nil {
		return nil, err
	}
	return &d, nil
}

// totals computes the totals of d as GET .../totals shows them.
func (a *App) totals(ctx context.Context, proj *store.Project, d *bomData, version int64) (store.Totals, error) {
	items, lines, cached := d.items, d.lines, d.cached
	paths := make(map[string][]string, len(cached))
	for id, c := range cached {
		paths[id] = c.CategoryPath
	}
	res := bom.Calculate(bom.Input{Items: items, Lines: lines, Overrides: d.overrides, Rules: d.rules, CategoryPaths: paths})

	// Which items to show: the top-level assemblies and every item that a
	// line uses.
	show := map[string]bool{}
	for i := range items {
		if items[i].ParentID == nil && items[i].Type == store.ItemTypeAssembly {
			show[items[i].ID] = true
		}
	}
	purchasedKeys := map[bom.PurchasedKey]bool{}
	for i := range lines {
		switch l := &lines[i]; l.ChildKind {
		case store.ChildItem:
			show[l.ChildID] = true
		default:
			purchasedKeys[bom.PurchasedKey{Kind: l.ChildKind, ID: l.ChildID}] = true
		}
	}
	var shown []*store.Item
	var matIDs []string
	for i := range items {
		it := &items[i]
		if !show[it.ID] {
			continue
		}
		shown = append(shown, it)
		if m := res.Items[it.ID].MaterialID; m != nil {
			matIDs = append(matIDs, *m)
		}
	}
	slices.Sort(matIDs)
	matIDs = slices.Compact(matIDs)
	names, err := a.materialNames(ctx, matIDs)
	if err != nil {
		return store.Totals{}, err
	}
	slices.SortFunc(shown, func(x, y *store.Item) int { return strings.Compare(x.Code, y.Code) })

	out := store.Totals{Version: version, Items: make([]store.TotalsItem, 0, len(shown)), Purchased: []store.TotalsPurchased{}}
	for _, it := range shown {
		am := res.Items[it.ID]
		v := store.TotalsItem{
			ItemID: it.ID, Code: it.Code, PartNumber: numbering.FullNumber(proj.Prefix, it.Code), Name: it.Name, Type: it.Type,
			Total: am.Total, Spares: am.Spares, Required: am.Required, SpareSource: am.SpareSource, Revision: it.Revision,
		}
		if am.MaterialID != nil {
			v.Material = &materialRef{ID: *am.MaterialID, Name: names[*am.MaterialID]}
		}
		out.Items = append(out.Items, v)
	}

	customByID := d.customByID()
	for k := range purchasedKeys {
		am := res.Purchased[k]
		v := store.TotalsPurchased{Kind: k.Kind, ID: k.ID, Total: am.Total, Spares: am.Spares, Required: am.Required, SpareSource: am.SpareSource}
		if c := customByID[k.ID]; c != nil && k.Kind == store.ChildCustom {
			v.Name, v.Brand, v.Model = c.Name, &c.Brand, &c.Model
		}
		if c := cached[k.ID]; c != nil && k.Kind == store.ChildPartbook {
			v.Name, v.Brand, v.Model, v.Status, v.CategoryID = c.Name, c.Brand, c.Model, c.Status, c.CategoryID
			v.Part = c.CurrentDetails()
		}
		out.Purchased = append(out.Purchased, v)
	}
	// Partbook parts first, then custom parts; by name, then id.
	kindRank := func(k string) int {
		if k == store.ChildPartbook {
			return 0
		}
		return 1
	}
	slices.SortFunc(out.Purchased, func(x, y store.TotalsPurchased) int {
		if c := kindRank(x.Kind) - kindRank(y.Kind); c != 0 {
			return c
		}
		if c := strings.Compare(x.Name, y.Name); c != 0 {
			return c
		}
		return strings.Compare(x.ID, y.ID)
	})
	return out, nil
}

func (d *bomData) customByID() map[string]*store.CustomPart {
	m := make(map[string]*store.CustomPart, len(d.customs))
	for i := range d.customs {
		m[d.customs[i].ID] = &d.customs[i]
	}
	return m
}

// getTotals answers GET .../totals.
func (a *App) getTotals(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	ctx := r.Context()
	// The version is read first, so it is never newer than the content.
	var draft store.BOMDraft
	if err := a.Store.BOMDrafts().FindOne(ctx, bson.M{"projectId": acc.Project.ID}).Decode(&draft); err != nil && !isNoDocs(err) {
		return err
	}
	data, err := a.loadBOM(ctx, acc.Project.ID)
	if err != nil {
		return err
	}
	out, err := a.totals(ctx, acc.Project, data, draft.Version)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, draft.Version, out)
	return nil
}
