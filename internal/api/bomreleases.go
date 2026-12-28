package api

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/partbook"
	"github.com/team6083/part-numbers/internal/store"
)

// Only the label of a release can be changed afterwards; its note and snapshot
// stay as written, and there is no route that deletes one.

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+bomPath+"/releases", a.handle(a.listReleases))
		mux.HandleFunc("POST "+bomPath+"/releases", a.handle(a.createRelease))
		mux.HandleFunc("GET "+bomPath+"/releases/{releaseNo}", a.handle(a.getRelease))
		mux.HandleFunc("PATCH "+bomPath+"/releases/{releaseNo}", a.handle(a.updateRelease))
	})
}

const (
	maxReleaseLabel = 100
	maxReleaseNote  = 2000
)

// Release kinds: a major release is numbered 1, 2, 3; a minor one corrects the
// newest major release and is numbered 1.1, 1.2.
const (
	releaseMajor = "major"
	releaseMinor = "minor"
)

// releaseNoPattern is the only accepted way to write a release number, so each
// release has one URL: no "1.0", "01" or "v1".
var releaseNoPattern = regexp.MustCompile(`^([1-9][0-9]*)(?:\.([1-9][0-9]*))?$`)

// releaseNo is the number of a release as shown and used in URLs: "1", "1.1".
func releaseNo(rel *store.BOMRelease) string {
	if rel.Minor == 0 {
		return strconv.Itoa(rel.Major)
	}
	return strconv.Itoa(rel.Major) + "." + strconv.Itoa(rel.Minor)
}

// parseReleaseNo is the reverse of releaseNo.
func parseReleaseNo(s string) (major, minor int, ok bool) {
	parts := releaseNoPattern.FindStringSubmatch(s)
	if parts == nil {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	if parts[2] != "" {
		if minor, err = strconv.Atoi(parts[2]); err != nil {
			return 0, 0, false
		}
	}
	return major, minor, true
}

// Release warning codes. Warnings do not block a release.
const (
	warnPartbookInactive   = "partbook_inactive"
	warnPartbookMissing    = "partbook_missing"
	warnCustomPartUnlinked = "custom_part_unlinked"
)

type releaseSummaryView struct {
	ID           string                 `json:"id"`
	ReleaseNo    string                 `json:"releaseNo"`
	Major        int                    `json:"major"`
	Minor        int                    `json:"minor"`
	Label        string                 `json:"label"`
	Note         string                 `json:"note"`
	DraftVersion int64                  `json:"draftVersion"`
	Warnings     []store.ReleaseWarning `json:"warnings"`
	ReleasedBy   *actorView             `json:"releasedBy,omitempty"`
	ReleasedAt   time.Time              `json:"releasedAt"`
	Version      int64                  `json:"version"`
}

type releaseView struct {
	releaseSummaryView
	Snapshot snapshotView `json:"snapshot"`
}

// snapshotView is the stored snapshot with the ratios of the rules as
// decimals.
type snapshotView struct {
	store.ReleaseSnapshot
	SpareRules []snapshotRuleView `json:"spareRules"`
}

type snapshotRuleView struct {
	store.SnapshotSpareRule
	Ratio bom.Ratio `json:"ratio"`
}

func newReleaseSummaryView(p *auth.Principal, users knownUsers, rel *store.BOMRelease) releaseSummaryView {
	v := releaseSummaryView{
		ID: rel.ID, ReleaseNo: releaseNo(rel), Major: rel.Major, Minor: rel.Minor,
		Label: rel.Label, Note: rel.Note, DraftVersion: rel.DraftVersion,
		Warnings: rel.Warnings, ReleasedAt: rel.ReleasedAt.UTC(), Version: rel.Version,
	}
	v.ReleasedBy = users.actorFor(p, rel.ReleasedBy)
	return v
}

func newReleaseView(p *auth.Principal, users knownUsers, rel *store.BOMRelease) releaseView {
	s := snapshotView{ReleaseSnapshot: rel.Snapshot, SpareRules: make([]snapshotRuleView, len(rel.Snapshot.SpareRules))}
	for i, r := range rel.Snapshot.SpareRules {
		s.SpareRules[i] = snapshotRuleView{SnapshotSpareRule: r, Ratio: bom.Ratio(r.RatioPct)}
	}
	parts := map[string]*store.PartbookDetails{}
	for i := range s.Purchased {
		sp := &s.Purchased[i]
		if t := sp.FetchedAt; t != nil {
			utc := t.UTC()
			sp.FetchedAt = &utc
		}
		if sp.Part != nil {
			sp.Part.FetchedAt = sp.Part.FetchedAt.UTC()
			parts[sp.ID] = sp.Part
		}
	}
	// The totals are stored without the details.
	for i := range s.Totals.Purchased {
		if tp := &s.Totals.Purchased[i]; tp.Kind == store.ChildPartbook {
			tp.Part = parts[tp.ID]
		}
	}
	return releaseView{releaseSummaryView: newReleaseSummaryView(p, users, rel), Snapshot: s}
}

type releaseCreate struct {
	Kind  *string `json:"kind"` // absent is major
	Label string  `json:"label"`
	Note  string  `json:"note"`
}

// createRelease releases the draft the caller has seen: If-Match is the draft
// ETag. The partbook parts are read again before the transaction, which only
// reads the database.
func (a *App) createRelease(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMRelease, false)
	if err != nil {
		return err
	}
	ctx := r.Context()
	proj := acc.Project
	// A missing draft has version 0.
	var draft store.BOMDraft
	if err := a.Store.BOMDrafts().FindOne(ctx, bson.M{"projectId": proj.ID}).Decode(&draft); err != nil && !isNoDocs(err) {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, draft.Version); aerr != nil {
		return aerr
	}
	var in releaseCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	kind := releaseMajor
	if in.Kind != nil {
		kind = *in.Kind
	}
	var fe httpx.FieldErrors
	switch {
	case kind != releaseMajor && kind != releaseMinor:
		fe.Add(refField("kind", httpx.FieldInvalid, "Must be major or minor."))
	case kind == releaseMinor && draft.LastMajor == 0:
		// Still true in the transaction: a release changes the draft version.
		fe.Add(refField("kind", httpx.FieldInvalid, "The first release must be a major one."))
	}
	fe.Add(httpx.CheckName("label", in.Label, 0, maxReleaseLabel))
	if utf8.RuneCountInString(in.Note) > maxReleaseNote {
		fe.Add(refField("note", httpx.FieldTooLong, "Must be at most 2000 characters."))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}

	ids, err := a.draftPartbookIDs(ctx, proj.ID)
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		if !a.Partbook.Configured() {
			return a.partbookError(ctx, partbook.ErrNotConfigured)
		}
		if _, err := a.refetchParts(ctx, ids); err != nil {
			return err
		}
	}

	var rel store.BOMRelease
	err = a.bomTx(ctx, proj.ID, func(ctx context.Context) error {
		var err error
		rel, err = a.release(ctx, r, proj.ID, kind)
		if err != nil {
			return err
		}
		rel.Label, rel.Note, rel.ReleasedBy = in.Label, in.Note, actorOf(acc.Principal)
		_, err = a.Store.BOMReleases().InsertOne(ctx, &rel)
		return err
	})
	if err != nil {
		return mapDup(err, map[string]*httpx.APIError{"projectId_major_minor_unique": httpx.VersionConflict()})
	}
	a.Audit.Log(ctx, audit.Entry{
		Actor: acc.Principal.Sub, Action: "bom_release", ObjectType: "bom_release", ObjectID: rel.ID,
		Changes: []audit.Change{
			{Field: "releaseNo", From: nil, To: releaseNo(&rel)},
			{Field: "draftVersion", From: nil, To: rel.DraftVersion},
		},
	})
	w.Header().Set("Location", bomLocation(acc, "/releases/"+releaseNo(&rel)))
	// This ETag is the release's; the request's If-Match was the draft's.
	writeVersioned(w, http.StatusCreated, rel.Version, newReleaseView(acc.Principal, a.actorUsers(ctx, acc.Principal, rel.ReleasedBy), &rel))
	return nil
}

// release checks the draft, takes its next release number and builds the
// release. It must run inside the transaction that inserts the release. The
// draft version increases too, so the same ETag cannot release twice.
func (a *App) release(ctx context.Context, r *http.Request, projectID, kind string) (store.BOMRelease, error) {
	var none store.BOMRelease
	var draft store.BOMDraft
	if err := a.Store.BOMDrafts().FindOne(ctx, bson.M{"projectId": projectID}).Decode(&draft); err != nil && !isNoDocs(err) {
		return none, err
	}
	if aerr := httpx.CheckIfMatch(r, draft.Version); aerr != nil {
		return none, aerr
	}
	// The prefix is read here so part numbers match the rest of the snapshot.
	var proj store.Project
	if err := a.Store.Projects().FindOne(ctx, bson.M{"_id": projectID}).Decode(&proj); err != nil {
		return none, err
	}
	data, err := a.loadBOM(ctx, projectID)
	if err != nil {
		return none, err
	}
	if problems := bom.DraftProblems(data.lines, bom.NewItems(data.items)); len(problems) > 0 {
		return none, httpx.Conflict("release_blocked", "The draft has problems and cannot be released.").
			WithDetails("problems", problems)
	}
	snapshot, err := a.snapshot(ctx, &proj, data, draft.Version)
	if err != nil {
		return none, err
	}

	major, minor := draft.LastMajor+1, 0
	if kind == releaseMinor {
		major, minor = draft.LastMajor, draft.LastMinor+1
	}
	t := now()
	res, err := a.Store.BOMDrafts().UpdateOne(ctx, bson.M{"projectId": projectID, "version": draft.Version},
		bson.M{"$inc": bson.M{"version": 1}, "$set": bson.M{"lastMajor": major, "lastMinor": minor, "updatedAt": t}})
	if err != nil {
		return none, err
	}
	if res.MatchedCount == 0 {
		return none, httpx.VersionConflict()
	}
	return store.BOMRelease{
		ID: store.NewID(), ProjectID: projectID, Major: major, Minor: minor, DraftVersion: draft.Version,
		Snapshot: snapshot, Warnings: releaseWarnings(data), ReleasedAt: t, Version: 1, CreatedAt: t, UpdatedAt: t,
	}, nil
}

// snapshot copies everything the release shows, so that later changes to
// items, materials, the draft or the partbook cache do not reach it.
func (a *App) snapshot(ctx context.Context, proj *store.Project, d *bomData, version int64) (store.ReleaseSnapshot, error) {
	s := store.ReleaseSnapshot{
		Lines: []store.SnapshotLine{}, Overrides: []store.SnapshotOverride{}, SpareRules: []store.SnapshotSpareRule{},
		Items: []store.SnapshotItem{}, Purchased: []store.SnapshotPurchased{},
	}
	var err error
	if s.Totals, err = a.totals(ctx, proj, d, version); err != nil {
		return s, err
	}

	usedItems := map[string]bool{}
	purchased := map[bom.PurchasedKey]bool{}
	use := func(kind, id string) {
		if kind == store.ChildItem {
			usedItems[id] = true
		} else {
			purchased[bom.PurchasedKey{Kind: kind, ID: id}] = true
		}
	}
	for _, l := range d.lines {
		usedItems[l.ParentItemID] = true
		use(l.ChildKind, l.ChildID)
	}
	for _, o := range d.overrides {
		use(o.TargetKind, o.TargetID)
	}
	for _, t := range s.Totals.Items {
		usedItems[t.ItemID] = true
	}

	var matIDs []string
	for i := range d.items {
		if it := &d.items[i]; usedItems[it.ID] && it.MaterialID != nil {
			matIDs = append(matIDs, *it.MaterialID)
		}
	}
	for _, o := range d.overrides {
		if o.MaterialID != nil {
			matIDs = append(matIDs, *o.MaterialID)
		}
	}
	for _, rule := range d.rules {
		if rule.TargetKind == store.RuleMaterial {
			matIDs = append(matIDs, rule.TargetID)
		}
	}
	slices.Sort(matIDs)
	names, err := a.materialNames(ctx, slices.Compact(matIDs))
	if err != nil {
		return s, err
	}
	material := func(id *string) *store.MaterialRef {
		if id == nil {
			return nil
		}
		return &store.MaterialRef{ID: *id, Name: names[*id]}
	}

	for _, l := range d.lines {
		s.Lines = append(s.Lines, store.SnapshotLine{
			ID: l.ID, ParentItemID: l.ParentItemID, ChildKind: l.ChildKind, ChildID: l.ChildID, Quantity: l.Quantity, Note: l.Note,
		})
	}
	for _, o := range d.overrides {
		s.Overrides = append(s.Overrides, store.SnapshotOverride{
			TargetKind: o.TargetKind, TargetID: o.TargetID, Material: material(o.MaterialID), Spares: o.Spares,
		})
	}
	for _, rule := range d.rules {
		sr := store.SnapshotSpareRule{
			ID: rule.ID, TargetKind: rule.TargetKind, TargetID: rule.TargetID,
			RatioPct: rule.RatioPct, Add: rule.Add, Min: rule.Min,
		}
		if rule.TargetKind == store.RuleMaterial {
			sr.TargetName = names[rule.TargetID]
		}
		s.SpareRules = append(s.SpareRules, sr)
	}
	for i := range d.items {
		it := &d.items[i]
		if !usedItems[it.ID] {
			continue
		}
		s.Items = append(s.Items, store.SnapshotItem{
			ItemID: it.ID, Code: it.Code, PartNumber: numbering.FullNumber(proj.Prefix, it.Code), Name: it.Name,
			Type: it.Type, Material: material(it.MaterialID), Revision: it.Revision,
		})
	}
	slices.SortFunc(s.Items, func(x, y store.SnapshotItem) int { return cmp.Compare(x.Code, y.Code) })

	customs := d.customByID()
	for k := range purchased {
		// An override may name a part that does not exist; there is nothing
		// to copy then.
		switch {
		case k.Kind == store.ChildCustom && customs[k.ID] != nil:
			c := customs[k.ID]
			s.Purchased = append(s.Purchased, store.SnapshotPurchased{
				Kind: k.Kind, ID: k.ID, Name: c.Name, Brand: &c.Brand, Model: &c.Model, URL: c.URL, Note: c.Note,
			})
		case k.Kind == store.ChildPartbook && d.cached[k.ID] != nil:
			c := d.cached[k.ID]
			fetched := c.FetchedAt
			s.Purchased = append(s.Purchased, store.SnapshotPurchased{
				Kind: k.Kind, ID: k.ID, Name: c.Name, Part: c.CurrentDetails(), Brand: c.Brand, Model: c.Model, Status: c.Status,
				CategoryID: c.CategoryID, CategoryPath: c.CategoryPath, FetchedAt: &fetched,
			})
		}
	}
	slices.SortFunc(s.Purchased, func(x, y store.SnapshotPurchased) int {
		return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.ID, y.ID))
	})
	return s, nil
}

// releaseWarnings lists the purchased parts used by lines that are inactive or
// gone in partbook, or are custom parts not linked to it.
func releaseWarnings(d *bomData) []store.ReleaseWarning {
	found := map[string][]string{}
	customs := d.customByID()
	for _, l := range d.lines {
		switch l.ChildKind {
		case store.ChildPartbook:
			switch c := d.cached[l.ChildID]; {
			case c == nil || c.Status == store.PartbookMissing:
				found[warnPartbookMissing] = append(found[warnPartbookMissing], l.ChildID)
			case c.Status == store.PartbookInactive:
				found[warnPartbookInactive] = append(found[warnPartbookInactive], l.ChildID)
			}
		case store.ChildCustom:
			if c := customs[l.ChildID]; c != nil && c.LinkedPartbookID == nil {
				found[warnCustomPartUnlinked] = append(found[warnCustomPartUnlinked], l.ChildID)
			}
		}
	}
	out := []store.ReleaseWarning{}
	for _, code := range []string{warnPartbookInactive, warnPartbookMissing, warnCustomPartUnlinked} {
		if ids := found[code]; len(ids) > 0 {
			slices.Sort(ids)
			out = append(out, store.ReleaseWarning{Code: code, IDs: slices.Compact(ids)})
		}
	}
	return out
}

// listReleases lists the releases without their snapshots, newest first.
func (a *App) listReleases(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	var c struct {
		Major int `json:"major"`
		Minor int `json:"minor"`
	}
	filter := bson.M{"projectId": acc.Project.ID}
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok {
		// A cursor of an older version of the service has no major number.
		if c.Major < 1 {
			return httpx.InvalidField("cursor", httpx.FieldInvalid, "cursor is not valid.")
		}
		filter["$or"] = bson.A{
			bson.M{"major": bson.M{"$lt": c.Major}},
			bson.M{"major": c.Major, "minor": bson.M{"$lt": c.Minor}},
		}
	}
	cur, err := a.Store.BOMReleases().Find(r.Context(), filter, options.Find().
		SetSort(bson.D{{Key: "major", Value: -1}, {Key: "minor", Value: -1}}).SetProjection(bson.M{"snapshot": 0}).SetLimit(int64(page.Limit+1)))
	if err != nil {
		return err
	}
	var list []store.BOMRelease
	if err := cur.All(r.Context(), &list); err != nil {
		return err
	}
	next := ""
	if len(list) > page.Limit {
		list = list[:page.Limit]
		last := &list[len(list)-1]
		c.Major, c.Minor = last.Major, last.Minor
		next = httpx.EncodeCursor(c)
	}
	actors := make([]store.Actor, len(list))
	for i := range list {
		actors[i] = list[i].ReleasedBy
	}
	users := a.actorUsers(r.Context(), acc.Principal, actors...)
	out := make([]releaseSummaryView, len(list))
	for i := range list {
		out[i] = newReleaseSummaryView(acc.Principal, users, &list[i])
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(out, next))
	return nil
}

func (a *App) getRelease(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	rel, err := a.loadRelease(r, acc.Project.ID)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, rel.Version, newReleaseView(acc.Principal, a.actorUsers(r.Context(), acc.Principal, rel.ReleasedBy), rel))
	return nil
}

// loadRelease reads the release of the request's {releaseNo}; one that is
// not written the standard way or has no release is 404.
func (a *App) loadRelease(r *http.Request, projectID string, opts ...options.Lister[options.FindOneOptions]) (*store.BOMRelease, error) {
	major, minor, ok := parseReleaseNo(r.PathValue("releaseNo"))
	if !ok {
		return nil, httpx.NotFound("Not found.")
	}
	var rel store.BOMRelease
	if err := a.Store.BOMReleases().FindOne(r.Context(), bson.M{"projectId": projectID, "major": major, "minor": minor}, opts...).Decode(&rel); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &rel, nil
}

type releaseUpdate struct {
	Label *string `json:"label"`
}

// updateRelease renames a release: If-Match is the release ETag. The snapshot
// is neither read nor written, and the draft is not touched.
func (a *App) updateRelease(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMRelease, false)
	if err != nil {
		return err
	}
	rel, err := a.loadRelease(r, acc.Project.ID, options.FindOne().SetProjection(bson.M{"snapshot": 0}))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, rel.Version); aerr != nil {
		return aerr
	}
	var in releaseUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Label != nil {
		fe.Add(httpx.CheckName("label", *in.Label, 0, maxReleaseLabel))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	if in.Label != nil && *in.Label != rel.Label {
		ctx, old, t := r.Context(), rel.Label, now()
		res, err := a.Store.BOMReleases().UpdateOne(ctx, bson.M{"_id": rel.ID, "version": rel.Version},
			bson.M{"$set": bson.M{"label": *in.Label, "updatedAt": t}, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		rel.Label, rel.UpdatedAt, rel.Version = *in.Label, t, rel.Version+1
		a.Audit.Log(ctx, audit.Entry{
			Actor: acc.Principal.Sub, Action: "bom_release_rename", ObjectType: "bom_release", ObjectID: rel.ID,
			Changes: []audit.Change{{Field: "label", From: old, To: rel.Label}},
		})
	}
	writeVersioned(w, http.StatusOK, rel.Version, newReleaseSummaryView(acc.Principal, a.actorUsers(r.Context(), acc.Principal, rel.ReleasedBy), rel))
	return nil
}
