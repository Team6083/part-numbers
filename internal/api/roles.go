package api

import (
	"net/http"

	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/roles", a.handle(a.listRoles))
	})
}

type roleView struct {
	Key     string        `json:"key"`
	Name    string        `json:"name"`
	BuiltIn bool          `json:"builtIn"`
	Scopes  []authz.Scope `json:"scopes"`
}

func (a *App) listRoles(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.Principal(r, false); err != nil {
		return err
	}
	var items []roleView
	for _, role := range authz.Roles() {
		items = append(items, roleView{Key: role.Key, Name: role.Name, BuiltIn: true, Scopes: role.Scopes})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string][]roleView{"items": items})
	return nil
}
