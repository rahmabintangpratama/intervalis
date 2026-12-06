package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/httpapi"
	"github.com/intervalis/intervalis/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadCore()
	if err != nil {
		logger.Error("configuration failed", "error", err)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	st, err := openStoreWithRetry(ctx, func(ctx context.Context) (*store.Store, error) {
		return store.Open(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	}, logger)
	if err != nil {
		logger.Error("database connection failed during startup", "error", err)
		os.Exit(1)
	}
	st.SecretEncryptionKeyID = cfg.SecretEncryptionKeyID
	defer st.Pool.Close()
	if err := st.Migrate(ctx); err != nil {
		logger.Error("database migration failed", "error", err)
		os.Exit(1)
	}
	// Bounded artifact uploads may reach 16 MiB. Keep the body size capped in
	// the API and allow a slow but healthy upload to finish without raising the
	// header or idle connection deadlines.
	srv := &http.Server{Addr: cfg.ListenAddr, Handler: (&httpapi.Server{Store: st, Config: cfg}).Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 * 1024}
	stop, stopCancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopCancel()
	st.StartQueueNotifications(stop)
	go func() {
		<-stop.Done()
		shutdown, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = srv.Shutdown(shutdown)
	}()
	logger.Info("core listening", "address", cfg.ListenAddr)
	go runScheduler(stop, st, logger)
	go runArtifactCleanup(stop, st, cfg.ArtifactDir, logger)
	go runRetentionCleanup(stop, st, cfg.ArtifactDir, logger)
	var serveErr error
	if cfg.CoreTLSCertFile != "" {
		logger.Info("core TLS listener enabled")
		serveErr = srv.ListenAndServeTLS(cfg.CoreTLSCertFile, cfg.CoreTLSKeyFile)
	} else {
		serveErr = srv.ListenAndServe()
	}
	if err := serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("http server failed", "error", err)
		os.Exit(1)
	}
}

func runArtifactCleanup(ctx context.Context, st *store.Store, root string, logger *slog.Logger) {
	const grace = 24 * time.Hour
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	run := func() {
		cleanupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		removed, err := httpapi.CleanupArtifactOrphans(cleanupCtx, st, root, time.Now().UTC(), grace)
		if err != nil {
			logger.Warn("artifact orphan cleanup failed", "error", err)
			return
		}
		if removed > 0 {
			logger.Info("unreferenced artifact files removed", "count", removed)
		}
	}
	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func runScheduler(ctx context.Context, st *store.Store, logger *slog.Logger) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var lastError string
	tick := func() {
		tickCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		processed, err := st.TickSchedules(tickCtx, time.Now().UTC(), 32)
		if err != nil {
			message := err.Error()
			if message != lastError {
				logger.Warn("schedule tick failed", "error", err)
				lastError = message
			}
			return
		}
		if lastError != "" {
			logger.Info("schedule ticking recovered")
			lastError = ""
		}
		if processed > 0 {
			logger.Info("schedule occurrences materialized", "count", processed)
		}
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}
