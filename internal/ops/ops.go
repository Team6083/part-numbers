// Package ops serves /healthz, /readyz and /metrics on the ops port and runs
// the servers through startup and graceful shutdown (standard section 5).
package ops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/team6083/part-numbers/internal/httpx"
)

// Pinger checks a required dependency (MongoDB).
type Pinger interface {
	Ping(ctx context.Context) error
}

// Ops is the ops-port handler and its readiness state.
type Ops struct {
	pinger       Pinger
	registry     *prometheus.Registry
	logger       *slog.Logger
	version      string
	commit       string
	shuttingDown atomic.Bool
}

// New creates the ops handler. readyz pings pinger; IdP availability is
// deliberately not checked.
func New(pinger Pinger, registry *prometheus.Registry, logger *slog.Logger, version, commit string) *Ops {
	return &Ops{pinger: pinger, registry: registry, logger: logger, version: version, commit: commit}
}

// SetShuttingDown makes /readyz answer 503 from now on.
func (o *Ops) SetShuttingDown() { o.shuttingDown.Store(true) }

// Handler returns the ops routes with the standard middleware applied.
func (o *Ops) Handler() http.Handler {
	mux := httpx.NewMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", o.readyz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(o.registry, promhttp.HandlerOpts{}))
	return httpx.Wrap(mux, httpx.Options{
		Logger: o.logger, Version: o.version, Commit: o.commit,
		SkipAccessLog: func(r *http.Request, status int) bool {
			return status < 400 && (r.URL.Path == "/healthz" || r.URL.Path == "/readyz")
		},
		// Not ready (shutting down, or MongoDB unreachable) is an expected
		// state, not a server error.
		ExpectedFailure: func(r *http.Request, status int) bool {
			return status == http.StatusServiceUnavailable && r.URL.Path == "/readyz"
		},
	})
}

func (o *Ops) readyz(w http.ResponseWriter, r *http.Request) {
	if o.shuttingDown.Load() {
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "shutting_down"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := o.pinger.Ping(ctx); err != nil {
		o.logger.Warn("readiness check failed", "dependency", "mongodb", "error", err.Error(),
			"request_id", httpx.RequestID(r.Context()))
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// RunConfig describes the servers Run manages.
type RunConfig struct {
	Logger  *slog.Logger
	API     http.Handler
	APIAddr string
	// Ops and OpsAddr may be nil/empty to run without an ops server
	// (METRICS_LISTEN_ADDR=off).
	Ops     *Ops
	OpsAddr string
	// DrainDelay is how long to keep serving after readyz turns 503 (5s in
	// production, per the standard).
	DrainDelay      time.Duration
	ShutdownTimeout time.Duration
	// OnListen, if set, receives the bound addresses (used by tests).
	OnListen func(apiAddr, opsAddr string)
}

// DefaultDrainDelay is the pause between readyz turning 503 and the listeners
// closing, giving Kubernetes time to remove the pod from its endpoints.
const DefaultDrainDelay = 5 * time.Second

func newServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
}

// Run listens on both addresses and serves until ctx is cancelled (SIGTERM),
// then shuts down gracefully: readyz -> 503, keep serving for DrainDelay, stop
// accepting connections and wait up to ShutdownTimeout for in-flight requests.
// A listen or serve failure is returned immediately (the caller exits 1).
func Run(ctx context.Context, c RunConfig) error {
	apiLn, err := net.Listen("tcp", c.APIAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", c.APIAddr, err)
	}
	api := newServer(c.API)
	var opsLn net.Listener
	var opsSrv *http.Server
	if c.Ops != nil {
		if opsLn, err = net.Listen("tcp", c.OpsAddr); err != nil {
			_ = apiLn.Close()
			return fmt.Errorf("listen on %s: %w", c.OpsAddr, err)
		}
		opsSrv = newServer(c.Ops.Handler())
	}
	if c.OnListen != nil {
		opsAddr := ""
		if opsLn != nil {
			opsAddr = opsLn.Addr().String()
		}
		c.OnListen(apiLn.Addr().String(), opsAddr)
	}

	errCh := make(chan error, 2)
	serve := func(name string, s *http.Server, ln net.Listener) {
		c.Logger.Info("listening", "server", name, "addr", ln.Addr().String())
		if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("%s server: %w", name, err)
		}
	}
	go serve("api", api, apiLn)
	if opsSrv != nil {
		go serve("ops", opsSrv, opsLn)
	}

	select {
	case err := <-errCh:
		_ = api.Close()
		if opsSrv != nil {
			_ = opsSrv.Close()
		}
		return err
	case <-ctx.Done():
	}

	c.Logger.Info("shutdown requested; draining", "drain_delay", c.DrainDelay.String())
	if c.Ops != nil {
		c.Ops.SetShuttingDown()
	}
	select {
	case <-time.After(c.DrainDelay):
	case err := <-errCh:
		return err
	}
	sctx, cancel := context.WithTimeout(context.Background(), c.ShutdownTimeout)
	defer cancel()
	var shutdownErr error
	if err := api.Shutdown(sctx); err != nil {
		shutdownErr = fmt.Errorf("api shutdown: %w", err)
	}
	if opsSrv != nil {
		if err := opsSrv.Shutdown(sctx); err != nil && shutdownErr == nil {
			shutdownErr = fmt.Errorf("ops shutdown: %w", err)
		}
	}
	c.Logger.Info("shutdown complete")
	return shutdownErr
}
