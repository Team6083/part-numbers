// Package api holds the business HTTP handlers. Each resource lives in its own
// file and registers its routes from an init function through register, so
// adding a resource never requires editing this file.
//
// Tests of this package must be external (package api_test) because the test
// helpers in testutil/apitest import it.
package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/team6083/part-numbers/server/internal/audit"
	"github.com/team6083/part-numbers/server/internal/config"
	"github.com/team6083/part-numbers/server/internal/httpx"
	"github.com/team6083/part-numbers/server/internal/metrics"
	"github.com/team6083/part-numbers/server/internal/store"
)

// Authenticator turns a request's credentials into a caller identity.
// Phase 2 (internal/auth) provides the implementation and refines the types.
type Authenticator interface {
	// Authenticate verifies the bearer token of r. A request without a token
	// is not an error: it returns (nil, nil) so handlers can decide whether
	// anonymous access is allowed.
	Authenticate(r *http.Request) (principal any, err error)
}

// Authorizer decides what a caller may do. Phase 2 (internal/authz) provides
// the implementation and refines the types; handlers only ever go through it.
type Authorizer interface {
	Permitted(ctx context.Context, principal any, project *store.Project, scope string) (bool, error)
}

// Deps is everything handlers need.
type Deps struct {
	Store         *store.Store
	Logger        *slog.Logger
	Audit         *audit.Logger
	Config        *config.Config
	Metrics       *metrics.Metrics
	Authenticator Authenticator
	Authorizer    Authorizer
	Version       string
	Commit        string
}

type registrar func(mux *httpx.Mux, d Deps)

var registrars []registrar

// register is called from init functions in the per-resource files.
func register(r registrar) { registrars = append(registrars, r) }

// NewRouter builds the full API handler: every registered route wrapped in the
// standard middleware chain.
func NewRouter(d Deps) http.Handler {
	mux := httpx.NewMux()
	for _, r := range registrars {
		r(mux, d)
	}
	var origins []string
	if d.Config != nil {
		origins = d.Config.CORSAllowedOrigins
	}
	return httpx.Wrap(mux, httpx.Options{
		Logger: d.Logger, Metrics: d.Metrics, Version: d.Version, Commit: d.Commit, CORSOrigins: origins,
	})
}
