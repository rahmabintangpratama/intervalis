package httpapi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestRemoveExpiredArtifactFiles(t *testing.T) {
	root := t.TempDir()
	id := uuid.New()
	path := filepath.Join(root, id.String())
	if err := os.WriteFile(path, []byte("synthetic artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveExpiredArtifactFiles(root, []uuid.UUID{id, uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed %d files; want 1", removed)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expired artifact file still exists or could not be checked: %v", err)
	}
}

func TestRemoveExpiredArtifactFilesRefusesNonRegularFile(t *testing.T) {
	root := t.TempDir()
	id := uuid.New()
	path := filepath.Join(root, id.String())
	if err := os.Symlink(filepath.Join(root, "outside"), path); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	if _, err := RemoveExpiredArtifactFiles(root, []uuid.UUID{id}); err == nil {
		t.Fatal("expected a non-regular artifact path to be rejected")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("rejected symlink was removed: %v", err)
	}
}
