package api

import (
	"context"
	"errors"
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/part-numbers/{partNumber}", a.handle(a.lookupPartNumber))
	})
}

// prefixLookup backs numbering.PrefixLookup with projects.prefixLower and
// prefixAliases.prefixLower. It looks at every project, whatever the caller
// may see; authorization happens afterwards on the resolved project.
func (a *App) prefixLookup(ctx context.Context, prefixLower string) (numbering.PrefixHit, bool, error) {
	proj := options.FindOne().SetProjection(bson.M{"scheme": 1})
	var pr store.Project
	err := a.Store.Projects().FindOne(ctx, bson.M{"prefixLower": prefixLower}, proj).Decode(&pr)
	if err == nil {
		return numbering.PrefixHit{ProjectID: pr.ID, Scheme: pr.Scheme}, true, nil
	}
	if !isNoDocs(err) {
		return numbering.PrefixHit{}, false, err
	}
	var al store.PrefixAlias
	err = a.Store.PrefixAliases().FindOne(ctx, bson.M{"prefixLower": prefixLower}).Decode(&al)
	if err != nil {
		if isNoDocs(err) {
			return numbering.PrefixHit{}, false, nil
		}
		return numbering.PrefixHit{}, false, err
	}
	err = a.Store.Projects().FindOne(ctx, bson.M{"_id": al.ProjectID}, proj).Decode(&pr)
	if err != nil {
		if isNoDocs(err) {
			return numbering.PrefixHit{}, false, nil
		}
		return numbering.PrefixHit{}, false, err
	}
	return numbering.PrefixHit{ProjectID: pr.ID, Scheme: pr.Scheme, Alias: true}, true, nil
}

func (a *App) lookupPartNumber(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, true)
	if err != nil {
		return err
	}
	ctx := r.Context()
	sp, err := numbering.SplitPartNumber(ctx, r.PathValue("partNumber"), a.Schemes, a.prefixLookup)
	if err != nil {
		switch {
		case errors.Is(err, numbering.ErrInvalidChars):
			return httpx.InvalidField("partNumber", httpx.FieldInvalid, "Only letters, digits and '-' are allowed.")
		case errors.Is(err, numbering.ErrNoMatch):
			return NotFoundFor(p)
		}
		return err
	}
	// No view permission looks exactly like no such part number.
	acc, err := a.ProjectAccessByID(ctx, p, sp.ProjectID, authz.NumberingView, false)
	if err != nil {
		return err
	}
	var it store.Item
	if err := a.Store.Items().FindOne(ctx, bson.M{"projectId": sp.ProjectID, "code": sp.Parsed.Code}).Decode(&it); err != nil {
		if isNoDocs(err) {
			return NotFoundFor(p)
		}
		return err
	}
	if sp.Parsed.TypeKnown && string(sp.Parsed.Type) != it.Type {
		return NotFoundFor(p)
	}
	v, err := a.singleView(ctx, p, acc.Org, acc.Project, &it)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, it.Version, itemLookupView{itemView: v, MatchedAlias: sp.Alias})
	return nil
}
