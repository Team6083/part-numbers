package api

import (
	"errors"
	"net/http"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/me", a.handle(a.getMe))
	})
}

type meView struct {
	Sub     string            `json:"sub"`
	Name    string            `json:"name"`
	Email   string            `json:"email"`
	Roles   []string          `json:"roles"`
	IsAdmin bool              `json:"isAdmin"`
	Allowed bool              `json:"allowed"`
	Profile store.NameProfile `json:"profile,omitempty"`
}

// getMe also answers callers without ALLOWED_ROLES, so that a client can tell
// them why everything else is 403 missing_role.
func (a *App) getMe(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	var authErr *auth.Error
	if errors.As(err, &authErr) && errors.Is(authErr.Kind, auth.ErrMissingRole) && authErr.Principal != nil {
		p, err = authErr.Principal, nil
	}
	if err != nil {
		return err
	}
	if p == nil {
		return httpx.Unauthenticated("Authentication is required.")
	}
	roles, err := a.Authorizer.RolesAnywhere(r.Context(), p)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, meView{
		Sub: p.Sub, Name: p.Name, Email: p.Email, Roles: roles, IsAdmin: p.IsAdmin, Allowed: p.Allowed,
		Profile: p.Profile,
	})
	return nil
}
