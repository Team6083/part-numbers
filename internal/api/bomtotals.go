package api

import (
	"net/http"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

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

type totalsItemView struct {
	ItemID      string       `json:"itemId"`
	Code        string       `json:"code"`
	PartNumber  string       `json:"partNumber"`
	Name        string       `json:"name"`
	Type        string       `json:"type"`
	Total       int64        `json:"total"`
	Spares      int64        `json:"spares"`
	Required    int64        `json:"required"`
	SpareSource string       `json:"spareSource"`
	Material    *materialRef `json:"material"`
	Revision    *int         `json:"revision"`
}

type totalsPurchasedView struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Brand       string `json:"brand"`
	Model       string `json:"model"`
	Total       int64  `json:"total"`
	Spares      int64  `json:"spares"`
	Required    int64  `json:"required"`
	SpareSource string `json:"spareSource"`
	// Status and CategoryID are set for cached partbook parts only.
	Status     string `json:"status,omitempty"`
	CategoryID string `json:"categoryId,omitempty"`
}

type totalsView struct {
	Version   int64                 `json:"version"`
	Items     []totalsItemView      `json:"items"`
	Purchased []totalsPurchasedView `json:"purchased"`
}

// findAll reads every document of the project from coll into a slice.
func findAll[T any](a *App, r *http.Request, coll string, filter bson.M) ([]T, error) {
	cur, err := a.Store.DB().Collection(coll).Find(r.Context(), filter)
	if err != nil {
		return nil, err
	}
	var out []T
	return out, cur.All(r.Context(), &out)
}

// getTotals answers GET .../totals with a fixed number of queries: the
// draft, the items, the lines, the overrides, the rules, the custom parts and
// the materials, and the cached partbook parts. It never calls partbook.
func (a *App) getTotals(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	ctx := r.Context()
	proj := acc.Project
	// The version is read first, so it is never newer than the content.
	var d store.BOMDraft
	if err := a.Store.BOMDrafts().FindOne(ctx, bson.M{"projectId": proj.ID}).Decode(&d); err != nil && !isNoDocs(err) {
		return err
	}
	items, err := a.projectItems(ctx, proj.ID)
	if err != nil {
		return err
	}
	lines, err := a.projectLines(ctx, proj.ID, nil)
	if err != nil {
		return err
	}
	pf := bson.M{"projectId": proj.ID}
	overrides, err := findAll[store.BOMOverride](a, r, store.CollBOMOverrides, pf)
	if err != nil {
		return err
	}
	rules, err := findAll[store.SpareRule](a, r, store.CollSpareRules, pf)
	if err != nil {
		return err
	}
	customs, err := findAll[store.CustomPart](a, r, store.CollCustomParts, pf)
	if err != nil {
		return err
	}

	var partbookIDs []string
	for i := range lines {
		if lines[i].ChildKind == store.ChildPartbook {
			partbookIDs = append(partbookIDs, lines[i].ChildID)
		}
	}
	cached, err := a.cachedParts(ctx, partbookIDs)
	if err != nil {
		return err
	}
	paths := make(map[string][]string, len(cached))
	for id, c := range cached {
		paths[id] = c.CategoryPath
	}
	res := bom.Calculate(bom.Input{Items: items, Lines: lines, Overrides: overrides, Rules: rules, CategoryPaths: paths})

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
		return err
	}
	slices.SortFunc(shown, func(x, y *store.Item) int { return strings.Compare(x.Code, y.Code) })

	out := totalsView{Version: d.Version, Items: make([]totalsItemView, 0, len(shown)), Purchased: []totalsPurchasedView{}}
	for _, it := range shown {
		am := res.Items[it.ID]
		v := totalsItemView{
			ItemID: it.ID, Code: it.Code, PartNumber: numbering.FullNumber(proj.Prefix, it.Code), Name: it.Name, Type: it.Type,
			Total: am.Total, Spares: am.Spares, Required: am.Required, SpareSource: am.SpareSource, Revision: it.Revision,
		}
		if am.MaterialID != nil {
			v.Material = &materialRef{ID: *am.MaterialID, Name: names[*am.MaterialID]}
		}
		out.Items = append(out.Items, v)
	}

	customByID := make(map[string]*store.CustomPart, len(customs))
	for i := range customs {
		customByID[customs[i].ID] = &customs[i]
	}
	for k := range purchasedKeys {
		am := res.Purchased[k]
		v := totalsPurchasedView{Kind: k.Kind, ID: k.ID, Total: am.Total, Spares: am.Spares, Required: am.Required, SpareSource: am.SpareSource}
		if c := customByID[k.ID]; c != nil && k.Kind == store.ChildCustom {
			v.Name, v.Brand, v.Model = c.Name, c.Brand, c.Model
		}
		if c := cached[k.ID]; c != nil && k.Kind == store.ChildPartbook {
			v.Name, v.Brand, v.Model, v.Status, v.CategoryID = c.Name, c.Brand, c.Model, c.Status, c.CategoryID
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
	slices.SortFunc(out.Purchased, func(x, y totalsPurchasedView) int {
		if c := kindRank(x.Kind) - kindRank(y.Kind); c != 0 {
			return c
		}
		if c := strings.Compare(x.Name, y.Name); c != 0 {
			return c
		}
		return strings.Compare(x.ID, y.ID)
	})
	writeVersioned(w, http.StatusOK, d.Version, out)
	return nil
}
