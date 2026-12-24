// Package apitest builds the complete HTTP handler for end-to-end tests. It is
// separate from testutil because it imports internal/api; tests inside package
// api must therefore be external (package api_test).
package apitest

import (
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/part-numbers/internal/api"
	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/config"
	"github.com/team6083/part-numbers/internal/metrics"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/scheme/schemetest"
	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
)

// Env is a running test service.
type Env struct {
	Handler http.Handler // the full API handler with middleware
	Server  *httptest.Server
	Store   *store.Store
	Issuer  *testutil.Issuer
	Config  *config.Config
	Metrics *metrics.Metrics
	Deps    api.Deps
	Logs    *LogBuffer
	// Partbook is the fake partbook of WithPartbook, else nil.
	Partbook *testutil.Partbook
}

// Option adjusts the environment before the handler is built.
type Option func(*options)

type options struct {
	env      map[string]string
	mutate   func(*api.Deps)
	partbook bool
}

// WithPartbook starts a fake partbook and configures the service to use it.
// Variables given to WithEnv still win, for example PARTBOOK_TIMEOUT.
func WithPartbook() Option { return func(o *options) { o.partbook = true } }

// WithEnv overrides configuration variables (see testutil.Config).
func WithEnv(kv map[string]string) Option { return func(o *options) { o.env = kv } }

// WithDeps lets a test fill in or replace dependencies,
// for example the Authenticator and Authorizer.
func WithDeps(f func(*api.Deps)) Option {
	return func(o *options) {
		prev := o.mutate
		o.mutate = func(d *api.Deps) {
			if prev != nil {
				prev(d)
			}
			f(d)
		}
	}
}

// WithSchemes registers extra numbering schemes: f receives a registry that
// already holds the default schemes (xxyy) and adds its own, for example
// schemetest.Register.
func WithSchemes(f func(*scheme.Registry) error) Option {
	return func(o *options) {
		prev := o.mutate
		o.mutate = func(d *api.Deps) {
			if prev != nil {
				prev(d)
			}
			reg := scheme.Default()
			if err := f(reg); err != nil {
				panic("apitest.WithSchemes: " + err.Error())
			}
			d.Schemes = reg
		}
	}
}

// WithSerialScheme registers the test-only serial scheme (schemetest.Serial).
func WithSerialScheme() Option { return WithSchemes(schemetest.Register) }

// New starts MongoDB (shared per package), an OIDC issuer and the API handler
// with a test configuration. Close is registered with t.Cleanup.
func New(t *testing.T, opts ...Option) *Env {
	t.Helper()
	var o options
	for _, f := range opts {
		f(&o)
	}
	st := testutil.NewStore(t)
	iss := testutil.NewIssuer(t)
	var pb *testutil.Partbook
	env := o.env
	if o.partbook {
		pb = testutil.NewPartbook(t, iss)
		env = map[string]string{
			"PARTBOOK_BASE_URL": pb.URL, "OIDC_SERVICE_CLIENT_ID": testutil.ServiceClientID,
			"OIDC_SERVICE_CLIENT_SECRET": testutil.ServiceClientSecret,
		}
		maps.Copy(env, o.env)
	}
	cfg := testutil.Config(t, iss.URL, env)
	logs := &LogBuffer{}
	logger := slog.New(slog.NewJSONHandler(io.MultiWriter(logs, io.Discard), &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := metrics.New()
	deps := api.Deps{
		Store: st, Logger: logger, Audit: audit.New(logger), Config: cfg, Metrics: m,
		Version: "test", Commit: "test",
	}
	if deps.Authenticator == nil {
		deps.Authenticator = &auth.Authenticator{
			Verifier: auth.NewVerifier(cfg, auth.VerifierOptions{Logger: logger}),
			Users:    auth.NewUsers(st),
			Logger:   logger,
		}
	}
	if deps.Authorizer == nil {
		deps.Authorizer = authz.NewLocal(st, cfg.PublicProjectsEnabled)
	}
	if o.mutate != nil {
		o.mutate(&deps)
	}
	h := api.NewRouter(deps)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Env{Handler: h, Server: srv, Store: st, Issuer: iss, Config: cfg, Metrics: m, Deps: deps, Logs: logs, Partbook: pb}
}
