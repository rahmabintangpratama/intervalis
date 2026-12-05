package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDockerUsageSamplerCollectsAndStops(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	program := "#!/bin/sh\nprintf '%s\\n' '{\"CPUPerc\":\"12.0%\",\"MemUsage\":\"2MiB / 128MiB\"}'\n"
	if err := os.WriteFile(docker, []byte(program), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	stop := startDockerUsageSampler(context.Background(), "synthetic-container")
	time.Sleep(20 * time.Millisecond)
	usage := stop()
	if usage == nil || usage.Samples < 2 || usage.PeakCPUMillicores != 120 || usage.PeakMemoryBytes != 2<<20 {
		t.Fatalf("unexpected usage sample: %#v", usage)
	}
}
