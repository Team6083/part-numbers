package api

import (
	"net/http"

	"github.com/team6083/part-numbers/internal/httpx"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/me", a.handle(a.getMe))
	})
}

type meView struct {
	Sub     string   `json:"sub"`
	Name    string   `json:"name"`
	Email   string   `json:"email"`
	Roles   []string `json:"roles"`
	IsAdmin bool     `json:"isAdmin"`
	Allowed bool     `json:"allowed"`
}

func (a *App) getMe(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	roles := p.Roles
	if roles == nil {
		roles = []string{}
	}
	httpx.WriteJSON(w, http.StatusOK, meView{
		Sub: p.Sub, Name: p.Name, Email: p.Email, Roles: roles, IsAdmin: p.IsAdmin, Allowed: p.Allowed,
	})
	return nil
}
