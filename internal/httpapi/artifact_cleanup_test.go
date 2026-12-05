package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRemoveUnregisteredArtifactFilesUsesUUIDGraceAndFileType(t *testing.T) {
	root := t.TempDir()
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	oldOrphan := uuid.NewString()
	referenced := uuid.NewString()
	recent := uuid.NewString()
	oldUploadTemp := ".upload-old.tmp"
	recentUploadTemp := ".upload-recent.tmp"
	for _, name := range []string{oldOrphan, referenced, recent, oldUploadTemp, recentUploadTemp} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(root, oldOrphan), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, referenced), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, oldUploadTemp), old, old); err != nil {
		t.Fatal(err)
	}
	nonUUID := filepath.Join(root, "keep-me")
	if err := os.WriteFile(nonUUID, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	oldDirectory := filepath.Join(root, uuid.NewString())
	if err := os.Mkdir(oldDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldDirectory, old, old); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(root, uuid.NewString())
	if err := os.Symlink(nonUUID, symlinkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(symlinkPath, old, old); err != nil {
		t.Fatal(err)
	}

	removed, err := removeUnregisteredArtifactFiles(context.Background(), root, map[string]struct{}{referenced: {}}, now, 24*time.Hour)
	if err != nil || removed != 2 {
		t.Fatalf("removed=%d err=%v, want exactly one old orphan and one stale upload temp", removed, err)
	}
	for _, name := range []string{oldOrphan, oldUploadTemp} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("orphan %s remains: %v", name, err)
		}
	}
	for _, name := range []string{referenced, recent, recentUploadTemp, "keep-me", filepath.Base(oldDirectory), filepath.Base(symlinkPath)} {
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Fatalf("non-candidate %s was removed: %v", name, err)
		}
	}
}

func TestRemoveUnregisteredArtifactFilesStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	removed, err := removeUnregisteredArtifactFiles(ctx, t.TempDir(), nil, time.Now(), time.Hour)
	if err == nil || removed != 0 {
		t.Fatalf("removed=%d err=%v, want immediate cancellation", removed, err)
	}
}
