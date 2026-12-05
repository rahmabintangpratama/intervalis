package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/intervalis/intervalis/internal/store"
)

func TestOpenStoreWithRetryRecovers(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	want := &store.Store{}
	attempts := 0
	got, err := openStoreWithRetry(context.Background(), func(context.Context) (*store.Store, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("database starting")
		}
		return want, nil
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if got != want || attempts != 3 {
		t.Fatalf("got store %p after %d attempts; want %p after 3", got, attempts, want)
	}
}

func TestOpenStoreWithRetryStopsAtStartupDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	lastErr := errors.New("connection refused")
	attempts := 0
	_, err := openStoreWithRetry(ctx, func(context.Context) (*store.Store, error) {
		attempts++
		return nil, lastErr
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), lastErr.Error()) {
		t.Fatalf("expected final connection error, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected startup deadline cause to be preserved, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("made %d attempts after 25ms deadline, want 1", attempts)
	}
}
