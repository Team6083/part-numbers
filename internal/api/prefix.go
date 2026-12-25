package api

import (
	"context"
	"net/http"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("POST "+apiPrefix+"/projects/{org}/{proj}/prefix", a.handle(a.changePrefix))
	})
}

type prefixChange struct {
	Prefix        string `json:"prefix"`
	ConfirmPrefix string `json:"confirmPrefix"`
}

type prefixResult struct {
	Prefix         string `json:"prefix"`
	PreviousPrefix string `json:"previousPrefix,omitempty"`
	AffectedItems  int64  `json:"affectedItems"`
	Version        int64  `json:"version"`
}

// changePrefix changes a project's prefix. Only the project document
// and prefixAliases are written; item documents never are.
func (a *App) changePrefix(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.projectAccess(r, authz.NumberingView, false, false)
	if err != nil {
		return err
	}
	if err := RequireServerAdmin(acc.Principal); err != nil {
		return err
	}
	if err := requireActive(acc.Org); err != nil {
		return err
	}
	if aerr := httpx.CheckIfMatch(r, acc.Project.Version); aerr != nil {
		return aerr
	}
	var in prefixChange
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.ConfirmPrefix == "" {
		fe.Add(&httpx.FieldError{Field: "confirmPrefix", Code: httpx.FieldRequired, Message: "Field is required."})
	}
	if in.Prefix == "" {
		fe.Add(&httpx.FieldError{Field: "prefix", Code: httpx.FieldRequired, Message: "Field is required."})
	} else if numbering.ValidatePrefix(in.Prefix) != nil {
		fe.Add(&httpx.FieldError{Field: "prefix", Code: httpx.FieldInvalid,
			Message: "Prefix must be 2 to 40 letters, digits or single hyphens, not starting or ending with a hyphen."})
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}

	var res prefixResult
	var oldPrefix string
	changed := false
	err = a.Store.RunTx(r.Context(), func(ctx context.Context) error {
		changed = false
		// Re-read everything: this callback may run again after a conflict.
		var proj store.Project
		if err := a.Store.Projects().FindOne(ctx, bson.M{"_id": acc.Project.ID}).Decode(&proj); err != nil {
			if isNoDocs(err) {
				return httpx.NotFound("Not found.")
			}
			return err
		}
		if aerr := httpx.CheckIfMatch(r, proj.Version); aerr != nil {
			return aerr
		}
		if in.ConfirmPrefix != proj.Prefix {
			return httpx.InvalidField("confirmPrefix", httpx.FieldInvalid, "confirmPrefix must equal the current prefix.")
		}
		if in.Prefix == proj.Prefix {
			res = prefixResult{Prefix: proj.Prefix, Version: proj.Version}
			return nil
		}
		newLower := strings.ToLower(in.Prefix)
		if err := a.prefixFree(ctx, newLower, proj.ID); err != nil {
			return err
		}
		// Returning to one of this project's own aliases consumes the alias.
		if _, err := a.Store.PrefixAliases().DeleteOne(ctx, bson.M{"prefixLower": newLower, "projectId": proj.ID}); err != nil {
			return err
		}
		t := now()
		// A change of letter case only keeps the same lookup key, so the old
		// spelling is not worth an alias (lookups ignore case).
		if proj.PrefixLower != newLower {
			if _, err := a.Store.PrefixAliases().InsertOne(ctx, store.PrefixAlias{
				Prefix: proj.Prefix, PrefixLower: proj.PrefixLower, ProjectID: proj.ID, RetiredAt: t,
			}); err != nil {
				return mapDup(err, map[string]*httpx.APIError{"prefixLower_unique": errPrefixTaken()})
			}
		}
		up, err := a.Store.Projects().UpdateOne(ctx, bson.M{"_id": proj.ID, "version": proj.Version}, bson.M{
			"$set": bson.M{"prefix": in.Prefix, "prefixLower": newLower, "updatedAt": t},
			"$inc": bson.M{"version": 1},
		})
		if err != nil {
			return mapDup(err, map[string]*httpx.APIError{"prefixLower_unique": errPrefixTaken()})
		}
		if up.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		n, err := a.Store.Items().CountDocuments(ctx, bson.M{"projectId": proj.ID})
		if err != nil {
			return err
		}
		oldPrefix, changed = proj.Prefix, true
		res = prefixResult{Prefix: in.Prefix, PreviousPrefix: proj.Prefix, AffectedItems: n, Version: proj.Version + 1}
		return nil
	})
	if err != nil {
		return err
	}
	if changed {
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: acc.Principal.Sub, Action: "prefix_change", ObjectType: "project", ObjectID: acc.Project.ID,
			Changes: []audit.Change{
				{Field: "prefix", From: oldPrefix, To: res.Prefix},
				{Field: "affectedItems", From: nil, To: res.AffectedItems},
			},
		})
	}
	writeVersioned(w, http.StatusOK, res.Version, res)
	return nil
}
