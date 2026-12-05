package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/intervalis/intervalis/internal/store"
)

const (
	dbRetryInitialDelay = 250 * time.Millisecond
	dbRetryMaxDelay     = 2 * time.Second
)

func openStoreWithRetry(ctx context.Context, open func(context.Context) (*store.Store, error), logger *slog.Logger) (*store.Store, error) {
	delay := dbRetryInitialDelay
	var lastErr error
	for {
		st, err := open(ctx)
		if err == nil {
			if lastErr != nil {
				logger.Info("database connection recovered during startup")
			}
			return st, nil
		}
		lastErr = err
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("database startup stopped: %w", errors.Join(ctx.Err(), lastErr))
		case <-timer.C:
		}
		logger.Warn("database unavailable during startup; retrying", "error", lastErr, "retry_in", delay)
		delay *= 2
		if delay > dbRetryMaxDelay {
			delay = dbRetryMaxDelay
		}
	}
}
