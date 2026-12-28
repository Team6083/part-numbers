// Command part-numbers is the part-number allocation API server.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/team6083/part-numbers/internal/api"
	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/config"
	"github.com/team6083/part-numbers/internal/metrics"
	"github.com/team6083/part-numbers/internal/ops"
	"github.com/team6083/part-numbers/internal/store"
)

// Set at build time with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "part-numbers:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	attrs := append([]slog.Attr{slog.String("version", version), slog.String("commit", commit)}, cfg.Attrs()...)
	logger.LogAttrs(context.Background(), slog.LevelInfo, "starting", attrs...)

	startCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.Connect(startCtx, cfg.MongoURI, cfg.MongoDatabase)
	if err != nil {
		return err
	}
	defer func() {
		ctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = st.Close(ctx)
	}()
	if err := st.Ping(startCtx); err != nil {
		return fmt.Errorf("mongodb unreachable: %w", err)
	}
	if err := st.MigrateReleaseNumbers(startCtx); err != nil {
		return fmt.Errorf("migrate release numbers: %w", err)
	}
	if err := st.MigrateBindingRoles(startCtx); err != nil {
		return fmt.Errorf("migrate binding roles: %w", err)
	}
	if err := st.EnsureIndexes(startCtx); err != nil {
		return err
	}
	users := auth.NewUsers(st)
	if err := users.RepairSearchNames(startCtx); err != nil {
		return fmt.Errorf("repair user search names: %w", err)
	}

	m := metrics.New()
	handler := api.NewRouter(api.Deps{
		Store: st, Logger: logger, Audit: audit.New(logger), Config: cfg, Metrics: m,
		Authenticator: &auth.Authenticator{
			Verifier: auth.NewVerifier(cfg, auth.VerifierOptions{Logger: logger}),
			Users:    users,
			Logger:   logger,
		},
		Authorizer: authz.NewLocal(st, cfg.PublicProjectsEnabled),
		Version:    version, Commit: commit,
	})

	rc := ops.RunConfig{
		Logger: logger, API: handler, APIAddr: cfg.ListenAddr,
		DrainDelay: ops.DefaultDrainDelay, ShutdownTimeout: cfg.ShutdownTimeout,
	}
	if cfg.MetricsEnabled() {
		rc.Ops = ops.New(st, m.Registry, logger, version, commit)
		rc.OpsAddr = cfg.MetricsListenAddr
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return ops.Run(ctx, rc)
}
