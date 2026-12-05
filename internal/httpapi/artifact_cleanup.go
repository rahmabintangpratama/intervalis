package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

// CleanupArtifactOrphans removes only old, unregistered regular artifact files
// and stale upload-temp files from the private directory. The grace period
// protects the rename-before-database-commit upload window.
func CleanupArtifactOrphans(ctx context.Context, st *store.Store, configuredRoot string, now time.Time, grace time.Duration) (int, error) {
	if grace <= 0 {
		return 0, errors.New("artifact cleanup grace period must be positive")
	}
	root, err := artifactRoot(configuredRoot)
	if err != nil {
		return 0, err
	}
	registered, err := st.RegisteredArtifactNames(ctx)
	if err != nil {
		return 0, fmt.Errorf("read registered artifacts: %w", err)
	}
	return removeUnregisteredArtifactFiles(ctx, root, registered, now, grace)
}

func removeUnregisteredArtifactFiles(ctx context.Context, root string, registered map[string]struct{}, now time.Time, grace time.Duration) (int, error) {
	directory, err := os.Open(root)
	if err != nil {
		return 0, err
	}
	defer directory.Close()
	removed := 0
	for {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		entries, readErr := directory.ReadDir(256)
		for _, entry := range entries {
			name := entry.Name()
			id, parseErr := uuid.Parse(name)
			registeredName := parseErr == nil && id.String() == name
			staleUploadTemp := strings.HasPrefix(name, ".upload-") && strings.HasSuffix(name, ".tmp")
			if !registeredName && !staleUploadTemp {
				continue
			}
			if registeredName {
				if _, ok := registered[name]; ok {
					continue
				}
			}
			path := filepath.Join(root, name)
			info, err := os.Lstat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return removed, err
			}
			if !info.Mode().IsRegular() || info.ModTime().After(now) || now.Sub(info.ModTime()) < grace {
				continue
			}
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return removed, err
			}
			removed++
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return removed, readErr
		}
	}
	return removed, nil
}
