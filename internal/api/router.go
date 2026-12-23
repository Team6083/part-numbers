// Package api holds the business HTTP handlers. Each resource lives in its own
// file and registers its routes from an init function through register, so
// adding a resource never requires editing this file.
//
// Tests of this package must be external (package api_test) because the test
// helpers in testutil/apitest import it.
package api

import (
	"log/slog"
	"net/http"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/config"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/metrics"
	"github.com/team6083/part-numbers/internal/partbook"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/store"
)

// Authenticator turns a request's credentials into a caller identity
// (implemented by auth.Authenticator).
type Authenticator interface {
	// Authenticate verifies the bearer token of r. A request without a token
	// is not an error: it returns (nil, nil), the anonymous principal, so
	// handlers can decide whether anonymous access is allowed. Failures are
	// *auth.Error values; map them with auth.AsAPIError.
	Authenticate(r *http.Request) (*auth.Principal, error)
}

// Authorizer decides what a caller may do (implemented by authz.Local);
// handlers only ever go through it.
type Authorizer = authz.Authorizer

// Deps is everything handlers need.
type Deps struct {
	Store         *store.Store
	Logger        *slog.Logger
	Audit         *audit.Logger
	Config        *config.Config
	Metrics       *metrics.Metrics
	Authenticator Authenticator
	Authorizer    Authorizer
	// Partbook reads purchased parts; nil builds a client from Config.
	Partbook *partbook.Client
	// Schemes is the numbering scheme registry; nil means scheme.Default()
	// (only xxyy). Tests register extra schemes on their own registry.
	Schemes *scheme.Registry
	Version string
	Commit  string
}

type registrar func(mux *httpx.Mux, a *App)

var registrars []registrar

// register is called from init functions in the per-resource files.
func register(r registrar) { registrars = append(registrars, r) }

// NewRouter builds the full API handler: every registered route wrapped in the
// standard middleware chain.
func NewRouter(d Deps) http.Handler {
	mux := httpx.NewMux()
	a := newApp(d)
	for _, r := range registrars {
		r(mux, a)
	}
	var origins []string
	if d.Config != nil {
		origins = d.Config.CORSAllowedOrigins
	}
	return httpx.Wrap(mux, httpx.Options{
		Logger: d.Logger, Metrics: d.Metrics, Version: d.Version, Commit: d.Commit, CORSOrigins: origins,
	})
}

// RoutePatterns returns the ServeMux pattern ("GET /api/v1/orgs/{org}") of
// every registered route. Used by the OpenAPI contract test.
func RoutePatterns() []string {
	mux := httpx.NewMux()
	a := newApp(Deps{})
	for _, r := range registrars {
		r(mux, a)
	}
	return mux.Patterns()
}
