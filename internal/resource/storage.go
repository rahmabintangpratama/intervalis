package resource

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// DockerRootAvailableBytes returns filesystem-available bytes for an explicitly
// mounted, read-only Docker data-root. It does not inspect or modify its files.
func DockerRootAvailableBytes(path string) (int64, error) {
	return dockerRootAvailableBytes(path, "/proc/self/mountinfo")
}

func dockerRootAvailableBytes(path, mountInfoPath string) (int64, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(filepath.Separator) {
		return 0, errors.New("Docker root mount path must be a clean absolute non-root path")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return 0, errors.New("Docker root mount path must be a real directory")
	}
	readOnly, err := readOnlyMountAt(mountInfoPath, path)
	if err != nil {
		return 0, err
	}
	if !readOnly {
		return 0, errors.New("Docker root mount is not read-only")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return 0, err
	}
	blockSize := int64(fs.Bsize)
	if blockSize <= 0 || fs.Bavail > math.MaxInt64/uint64(blockSize) {
		return 0, errors.New("Docker root filesystem reported invalid available capacity")
	}
	return int64(fs.Bavail) * blockSize, nil
}

func readOnlyMountAt(mountInfoPath, path string) (bool, error) {
	data, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return false, err
	}
	want := escapeMountField(path)
	found := false
	readOnly := false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[4] != want {
			continue
		}
		found = true
		readOnly = false
		for _, option := range strings.Split(fields[5], ",") {
			if option == "ro" {
				readOnly = true
				break
			}
		}
	}
	return found && readOnly, nil
}

func escapeMountField(value string) string {
	value = strings.ReplaceAll(value, `\`, `\134`)
	value = strings.ReplaceAll(value, " ", `\040`)
	value = strings.ReplaceAll(value, "\t", `\011`)
	value = strings.ReplaceAll(value, "\n", `\012`)
	return value
}
