package httpapi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// RemoveExpiredArtifactFiles removes only UUID files whose metadata was
// committed as deleted by the retention transaction. Missing files are safe.
func RemoveExpiredArtifactFiles(configuredRoot string, ids []uuid.UUID) (int, error) {
	root, err := artifactRoot(configuredRoot)
	if err != nil {
		return 0, fmt.Errorf("validate artifact directory: %w", err)
	}
	removed := 0
	for _, id := range ids {
		if id == uuid.Nil {
			return removed, errors.New("invalid expired artifact ID")
		}
		path := filepath.Join(root, id.String())
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, err
		}
		if !info.Mode().IsRegular() {
			return removed, fmt.Errorf("expired artifact %s is not a regular file", id)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}
