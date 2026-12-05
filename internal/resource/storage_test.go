package resource

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerRootAvailableBytesRequiresReadOnlyMountAndReportsCapacity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "docker root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	mountInfo := filepath.Join(t.TempDir(), "mountinfo")
	line := fmt.Sprintf("36 25 0:32 / %s ro,relatime - ext4 /dev/synthetic ro\n", escapeMountField(root))
	if err := os.WriteFile(mountInfo, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	bytes, err := dockerRootAvailableBytes(root, mountInfo)
	if err != nil || bytes <= 0 {
		t.Fatalf("read-only Docker-root capacity = %d, %v", bytes, err)
	}

	if err := os.WriteFile(mountInfo, []byte(strings.Replace(line, "ro,relatime", "rw,relatime", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dockerRootAvailableBytes(root, mountInfo); err == nil {
		t.Fatal("writable Docker-root mount was accepted")
	}
}

func TestDockerRootAvailableBytesRejectsUnverifiedPaths(t *testing.T) {
	for _, path := range []string{"relative", "/", filepath.Join(t.TempDir(), "missing")} {
		if _, err := dockerRootAvailableBytes(path, filepath.Join(t.TempDir(), "missing-mountinfo")); err == nil {
			t.Fatalf("unverified Docker root path %q was accepted", path)
		}
	}
	root := t.TempDir()
	link := filepath.Join(t.TempDir(), "docker-root-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := dockerRootAvailableBytes(link, filepath.Join(t.TempDir(), "mountinfo")); err == nil {
		t.Fatal("symlink Docker root path was accepted")
	}
}
