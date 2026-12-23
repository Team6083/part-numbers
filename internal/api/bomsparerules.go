package api

import (
	"context"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

const spareRulePath = bomPath + "/spare-rules"

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+spareRulePath, a.handle(a.listSpareRules))
		mux.HandleFunc("POST "+spareRulePath, a.handle(a.createSpareRule))
		mux.HandleFunc("PATCH "+spareRulePath+"/{ruleId}", a.handle(a.updateSpareRule))
		mux.HandleFunc("DELETE "+spareRulePath+"/{ruleId}", a.handle(a.deleteSpareRule))
	})
}

const (
	minRuleCount = 0
	maxRuleCount = 9999
)

func errRuleExists() *httpx.APIError {
	return httpx.Conflict("rule_exists", "A spare rule for this material or category already exists; change it instead.")
}

var ruleDupIndexes = map[string]*httpx.APIError{"projectId_targetKind_targetId_unique": errRuleExists()}

type spareRuleView struct {
	ID         string    `json:"id"`
	TargetKind string    `json:"targetKind"`
	TargetID   string    `json:"targetId"`
	Ratio      bom.Ratio `json:"ratio"`
	Add        int       `json:"add"`
	Min        int       `json:"min"`
	Version    int64     `json:"version"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func newSpareRuleView(r *store.SpareRule) spareRuleView {
	return spareRuleView{ID: r.ID, TargetKind: r.TargetKind, TargetID: r.TargetID, Ratio: bom.Ratio(r.RatioPct),
		Add: r.Add, Min: r.Min, Version: r.Version, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC()}
}

// ratioIn is the ratio of a request, kept as the literal that was sent so
// that it is read exactly (see bom.ParseRatio) and never goes through a
// float. A missing field and null are both "not sent".
type ratioIn struct {
	Set bool
	Raw []byte
}

func (r *ratioIn) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	r.Set, r.Raw = true, append([]byte(nil), data...)
	return nil
}

// check parses the ratio. required makes a missing ratio an error.
func (r ratioIn) check(required bool) (bom.Ratio, *httpx.FieldError) {
	if !r.Set {
		if required {
			return 0, refField("ratio", httpx.FieldRequired, "Field is required.")
		}
		return 0, nil
	}
	v, ok, inRange := bom.ParseRatio(r.Raw)
	switch {
	case ok:
		return v, nil
	case !inRange:
		return 0, refField("ratio", httpx.FieldOutOfRange, "Must be between 0 and 10.")
	}
	return 0, refField("ratio", httpx.FieldInvalid, "Must be a number with at most two decimals.")
}

func checkRuleCount(field string, v *int, required bool) *httpx.FieldError {
	switch {
	case v == nil && required:
		return refField(field, httpx.FieldRequired, "Field is required.")
	case v != nil && (*v < minRuleCount || *v > maxRuleCount):
		return refField(field, httpx.FieldOutOfRange, "Must be between 0 and 9999.")
	}
	return nil
}

// checkPartbookCategory is the one place that decides whether a partbook
// category may be the target of a spare rule. Partbook is not integrated yet
// and is treated as an unconfigured upstream; when the client exists this is
// where the category is looked up, returning 400 invalid_request for an
// unknown category.
func (a *App) checkPartbookCategory(_ context.Context, _ string) error {
	return httpx.UpstreamUnavailable("Partbook is not configured.")
}

// ---- list ----

func (a *App) listSpareRules(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMView, true)
	if err != nil {
		return err
	}
	cur, err := a.Store.SpareRules().Find(r.Context(), bson.M{"projectId": acc.Project.ID},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var list []store.SpareRule
	if err := cur.All(r.Context(), &list); err != nil {
		return err
	}
	out := make([]spareRuleView, len(list))
	for i := range list {
		out[i] = newSpareRuleView(&list[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

func (a *App) loadRule(ctx context.Context, projectID, id string) (*store.SpareRule, error) {
	var rule store.SpareRule
	if err := a.Store.SpareRules().FindOne(ctx, bson.M{"_id": id, "projectId": projectID}).Decode(&rule); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &rule, nil
}

// ---- create ----

type spareRuleCreate struct {
	TargetKind string  `json:"targetKind"`
	TargetID   string  `json:"targetId"`
	Ratio      ratioIn `json:"ratio"`
	Add        *int    `json:"add"`
	Min        *int    `json:"min"`
}

// checkMaterialTarget is checkMaterialActive for the targetId of a rule.
func (a *App) checkMaterialTarget(ctx context.Context, id string) error {
	e, err := a.checkMaterialActive(ctx, id)
	if err != nil {
		return err
	}
	if e != nil {
		e.Field = "targetId"
		return httpx.InvalidRequest("Request validation failed.", *e)
	}
	return nil
}

func (a *App) createSpareRule(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	var in spareRuleCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	switch in.TargetKind {
	case store.RuleMaterial, store.RulePartbookCategory:
	case "":
		fe.Add(refField("targetKind", httpx.FieldRequired, "Field is required."))
	default:
		fe.Add(refField("targetKind", httpx.FieldInvalid, "Must be material or partbookCategory."))
	}
	switch {
	case in.TargetID == "":
		fe.Add(refField("targetId", httpx.FieldRequired, "Field is required."))
	case in.TargetKind == store.RulePartbookCategory && !partbookIDRe.MatchString(in.TargetID):
		fe.Add(refField("targetId", httpx.FieldInvalid, "Must be 24 lower case hexadecimal characters."))
	}
	ratio, rerr := in.Ratio.check(true)
	fe.Add(rerr)
	fe.Add(checkRuleCount("add", in.Add, true))
	fe.Add(checkRuleCount("min", in.Min, true))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	if in.TargetKind == store.RulePartbookCategory {
		if err := a.checkPartbookCategory(r.Context(), in.TargetID); err != nil {
			return err
		}
	}

	proj := acc.Project
	t := now()
	rule := store.SpareRule{
		ID: store.NewID(), ProjectID: proj.ID, TargetKind: in.TargetKind, TargetID: in.TargetID,
		RatioPct: int(ratio), Add: *in.Add, Min: *in.Min, Version: 1, CreatedAt: t, UpdatedAt: t,
	}
	err = a.bomTx(r.Context(), proj.ID, func(ctx context.Context) error {
		if in.TargetKind == store.RuleMaterial {
			if err := a.checkMaterialTarget(ctx, in.TargetID); err != nil {
				return err
			}
		}
		if _, err := a.Store.SpareRules().InsertOne(ctx, &rule); err != nil {
			return err
		}
		return a.bumpDraft(ctx, proj.ID)
	})
	if err != nil {
		return mapDup(err, ruleDupIndexes)
	}
	a.Audit.Log(r.Context(), audit.Entry{
		Actor: acc.Principal.Sub, Action: "spare_rule_create", ObjectType: "spare_rule", ObjectID: rule.ID,
		Changes: []audit.Change{
			{Field: "targetKind", From: nil, To: rule.TargetKind},
			{Field: "targetId", From: nil, To: rule.TargetID},
			{Field: "ratio", From: nil, To: bom.Ratio(rule.RatioPct)},
			{Field: "add", From: nil, To: rule.Add},
			{Field: "min", From: nil, To: rule.Min},
		},
	})
	writeCreated(w, bomLocation(acc, "/spare-rules/"+rule.ID), rule.Version, newSpareRuleView(&rule))
	return nil
}

// ---- update ----

// spareRuleUpdate: a field that is absent or null is left alone. The target
// of a rule cannot change.
type spareRuleUpdate struct {
	Ratio ratioIn `json:"ratio"`
	Add   *int    `json:"add"`
	Min   *int    `json:"min"`
}

func (a *App) updateSpareRule(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	rule, err := a.loadRule(r.Context(), acc.Project.ID, r.PathValue("ruleId"))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, rule.Version); aerr != nil {
		return aerr
	}
	var in spareRuleUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	ratio, rerr := in.Ratio.check(false)
	fe.Add(rerr)
	fe.Add(checkRuleCount("add", in.Add, false))
	fe.Add(checkRuleCount("min", in.Min, false))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	var out store.SpareRule
	var changes []audit.Change
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		cur, err := a.loadRule(ctx, acc.Project.ID, rule.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		out, changes = *cur, nil
		set := bson.M{}
		if in.Ratio.Set && int(ratio) != cur.RatioPct {
			set["ratioPct"], out.RatioPct = int(ratio), int(ratio)
			changes = append(changes, audit.Change{Field: "ratio", From: bom.Ratio(cur.RatioPct), To: ratio})
		}
		if in.Add != nil && *in.Add != cur.Add {
			set["add"], out.Add = *in.Add, *in.Add
			changes = append(changes, audit.Change{Field: "add", From: cur.Add, To: *in.Add})
		}
		if in.Min != nil && *in.Min != cur.Min {
			set["min"], out.Min = *in.Min, *in.Min
			changes = append(changes, audit.Change{Field: "min", From: cur.Min, To: *in.Min})
		}
		if len(set) == 0 {
			return nil
		}
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.SpareRules().UpdateOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version},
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
	if len(changes) > 0 {
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: acc.Principal.Sub, Action: "spare_rule_update", ObjectType: "spare_rule", ObjectID: out.ID, Changes: changes,
		})
	}
	writeVersioned(w, http.StatusOK, out.Version, newSpareRuleView(&out))
	return nil
}

// ---- delete ----

func (a *App) deleteSpareRule(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.BOMEdit, false)
	if err != nil {
		return err
	}
	rule, err := a.loadRule(r.Context(), acc.Project.ID, r.PathValue("ruleId"))
	if err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, rule.Version); aerr != nil {
		return aerr
	}
	var gone store.SpareRule
	err = a.bomTx(r.Context(), acc.Project.ID, func(ctx context.Context) error {
		cur, err := a.loadRule(ctx, acc.Project.ID, rule.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, cur.Version); aerr != nil {
			return aerr
		}
		res, err := a.Store.SpareRules().DeleteOne(ctx, bson.M{"_id": cur.ID, "version": cur.Version})
		if err != nil {
			return err
		}
		if res.DeletedCount == 0 {
			return httpx.VersionConflict()
		}
		gone = *cur
		return a.bumpDraft(ctx, acc.Project.ID)
	})
	if err != nil {
		return err
	}
	a.Audit.Log(r.Context(), audit.Entry{
		Actor: acc.Principal.Sub, Action: "spare_rule_delete", ObjectType: "spare_rule", ObjectID: gone.ID,
		Changes: []audit.Change{
			{Field: "targetKind", From: gone.TargetKind, To: nil},
			{Field: "targetId", From: gone.TargetID, To: nil},
			{Field: "ratio", From: bom.Ratio(gone.RatioPct), To: nil},
			{Field: "add", From: gone.Add, To: nil},
			{Field: "min", From: gone.Min, To: nil},
		},
	})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
