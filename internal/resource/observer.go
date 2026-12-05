package resource

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Paths allows tests to provide a synthetic procfs/cgroup v2 tree. Production
// Linux deployments use DefaultPaths.
type Paths struct {
	ProcRoot   string
	CgroupRoot string
	// ExecutionCgroupRelative selects the delegated systemd/Docker cgroup that
	// will contain task containers. Empty observes the current process cgroup.
	ExecutionCgroupRelative string
}

func DefaultPaths() Paths {
	return Paths{ProcRoot: "/proc", CgroupRoot: "/sys/fs/cgroup"}
}

// Snapshot contains observations only. It does not treat swap as available
// task memory and does not confuse cgroup capacity with current reservations.
type Snapshot struct {
	ObservedAt time.Time

	StorageTelemetry        StorageTelemetryState
	DockerRootFreeBytes     int64
	DockerStorageObservedAt time.Time

	HostMemoryTotalBytes     int64
	HostMemoryAvailableBytes int64
	CgroupMemoryCurrentBytes int64
	CgroupMemoryMaxBytes     int64 // zero means cgroup reports "max" (unbounded)
	CgroupMemoryHighBytes    int64 // zero means cgroup reports "max" or is absent
	EffectiveMemoryFreeBytes int64

	HostCPUCores      float64
	CgroupCPUQuota    float64 // zero means unlimited
	CgroupCPUSetCores float64 // zero means unavailable
	EffectiveCPUCores float64
	HostLoadAverage1  float64
	HostLoadPerCPU    float64

	HostPressure   PressureSet
	CgroupPressure PressureSet
}

// PressureSet holds Linux PSI measurements for each resource controller.
type PressureSet struct {
	Memory Pressure
	CPU    Pressure
	IO     Pressure
}

type Pressure struct {
	Available bool
	Invalid   bool
	Some      PressureAverage
	Full      PressureAverage
}

type PressureAverage struct {
	Avg10  float64
	Avg60  float64
	Avg300 float64
}

// Observe reads Linux host and cgroup v2 capacity. Missing essential files or
// malformed values return an error; callers should defer admission on error.
func Observe(paths Paths) (Snapshot, error) {
	if paths.ProcRoot == "" || paths.CgroupRoot == "" {
		return Snapshot{}, errors.New("proc and cgroup roots are required")
	}
	s, err := ObserveHost(paths)
	if err != nil {
		return Snapshot{}, err
	}
	cgroupPath := paths.ExecutionCgroupRelative
	if cgroupPath == "" {
		cgroupPath, err = readUnifiedCgroup(filepath.Join(paths.ProcRoot, "self", "cgroup"))
		if err != nil {
			return Snapshot{}, fmt.Errorf("read cgroup v2 path: %w", err)
		}
	}
	cgroupDir, err := resolveCgroupDir(paths.CgroupRoot, cgroupPath)
	if err != nil {
		return Snapshot{}, err
	}
	s.CgroupMemoryCurrentBytes, err = readIntegerFile(filepath.Join(cgroupDir, "memory.current"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read cgroup memory.current: %w", err)
	}
	s.CgroupMemoryMaxBytes, err = readLimitFile(filepath.Join(cgroupDir, "memory.max"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read cgroup memory.max: %w", err)
	}
	if v, e := readLimitFile(filepath.Join(cgroupDir, "memory.high")); e == nil {
		s.CgroupMemoryHighBytes = v
	}
	s.EffectiveMemoryFreeBytes = s.HostMemoryAvailableBytes
	if s.CgroupMemoryMaxBytes > 0 {
		s.EffectiveMemoryFreeBytes = min64(s.EffectiveMemoryFreeBytes, max0(s.CgroupMemoryMaxBytes-s.CgroupMemoryCurrentBytes))
	}
	if s.CgroupMemoryHighBytes > 0 {
		s.EffectiveMemoryFreeBytes = min64(s.EffectiveMemoryFreeBytes, max0(s.CgroupMemoryHighBytes-s.CgroupMemoryCurrentBytes))
	}

	s.CgroupCPUQuota, err = readCPUQuota(filepath.Join(cgroupDir, "cpu.max"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read cgroup cpu.max: %w", err)
	}
	if cpus, e := readCPUSet(filepath.Join(cgroupDir, "cpuset.cpus.effective")); e == nil {
		s.CgroupCPUSetCores = cpus
	}
	s.EffectiveCPUCores = s.HostCPUCores
	if s.CgroupCPUSetCores > 0 {
		s.EffectiveCPUCores = math.Min(s.EffectiveCPUCores, s.CgroupCPUSetCores)
	}
	if s.CgroupCPUQuota > 0 {
		s.EffectiveCPUCores = math.Min(s.EffectiveCPUCores, s.CgroupCPUQuota)
	}
	s.CgroupPressure = readPressureSet(cgroupDir)
	s.ObservedAt = time.Now()
	return s, nil
}

// ObserveHost reads only system-wide capacity and pressure. This is the correct
// basis for task admission when Docker task containers are siblings of the
// Runner cgroup: a Runner's memory.current/cpu.max does not include them.
func ObserveHost(paths Paths) (Snapshot, error) {
	if paths.ProcRoot == "" || paths.CgroupRoot == "" {
		return Snapshot{}, errors.New("proc and host cgroup roots are required")
	}
	var s Snapshot
	var err error
	cgroupPath, err := readUnifiedCgroup(filepath.Join(paths.ProcRoot, "self", "cgroup"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read host cgroup namespace: %w", err)
	}
	if filepath.Clean(cgroupPath) == string(filepath.Separator) {
		return Snapshot{}, errors.New("host cgroup ancestors are hidden by a private cgroup namespace")
	}
	s.HostMemoryTotalBytes, s.HostMemoryAvailableBytes, err = readMeminfo(filepath.Join(paths.ProcRoot, "meminfo"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read host memory: %w", err)
	}
	// The mount root is the common cgroup ancestor for Runner and Docker sibling
	// containers. Never use the Runner's leaf cgroup as an aggregate task budget.
	cgroupRoot, err := resolveCgroupDir(paths.CgroupRoot, string(filepath.Separator))
	if err != nil {
		return Snapshot{}, err
	}
	s.CgroupMemoryCurrentBytes, err = readIntegerFile(filepath.Join(cgroupRoot, "memory.current"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read aggregate cgroup memory.current: %w", err)
	}
	s.CgroupMemoryMaxBytes, err = readLimitFile(filepath.Join(cgroupRoot, "memory.max"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read aggregate cgroup memory.max: %w", err)
	}
	if high, e := readLimitFile(filepath.Join(cgroupRoot, "memory.high")); e == nil {
		s.CgroupMemoryHighBytes = high
	}
	s.EffectiveMemoryFreeBytes = s.HostMemoryAvailableBytes
	if s.CgroupMemoryMaxBytes > 0 {
		s.EffectiveMemoryFreeBytes = min64(s.EffectiveMemoryFreeBytes, max0(s.CgroupMemoryMaxBytes-s.CgroupMemoryCurrentBytes))
	}
	if s.CgroupMemoryHighBytes > 0 {
		s.EffectiveMemoryFreeBytes = min64(s.EffectiveMemoryFreeBytes, max0(s.CgroupMemoryHighBytes-s.CgroupMemoryCurrentBytes))
	}
	s.HostCPUCores, err = readHostCPUCores(filepath.Join(paths.ProcRoot, "stat"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read host CPU count: %w", err)
	}
	s.CgroupCPUQuota, err = readCPUQuota(filepath.Join(cgroupRoot, "cpu.max"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read aggregate cgroup cpu.max: %w", err)
	}
	if cpus, e := readCPUSet(filepath.Join(cgroupRoot, "cpuset.cpus.effective")); e == nil {
		s.CgroupCPUSetCores = cpus
	}
	s.EffectiveCPUCores = s.HostCPUCores
	if s.CgroupCPUSetCores > 0 {
		s.EffectiveCPUCores = math.Min(s.EffectiveCPUCores, s.CgroupCPUSetCores)
	}
	if s.CgroupCPUQuota > 0 {
		s.EffectiveCPUCores = math.Min(s.EffectiveCPUCores, s.CgroupCPUQuota)
	}
	s.HostLoadAverage1, err = readLoadAverage(filepath.Join(paths.ProcRoot, "loadavg"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read host load average: %w", err)
	}
	s.HostLoadPerCPU = s.HostLoadAverage1 / s.HostCPUCores
	s.HostPressure = readPressureSet(filepath.Join(paths.ProcRoot, "pressure"))
	s.ObservedAt = time.Now()
	return s, nil
}

func readMeminfo(file string) (total, available int64, err error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, 0, err
	}
	var totalSeen, availableSeen bool
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[2] != "kB" {
			continue
		}
		v, parseErr := strconv.ParseInt(fields[1], 10, 64)
		if parseErr != nil || v < 0 {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			total = v * 1024
			totalSeen = true
		case "MemAvailable":
			available = v * 1024
			availableSeen = true
		}
	}
	if !totalSeen || !availableSeen || total <= 0 {
		return 0, 0, errors.New("MemTotal or MemAvailable missing/invalid")
	}
	return total, min64(available, total), nil
}

func readUnifiedCgroup(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.SplitN(s.Text(), ":", 3)
		if len(line) == 3 && line[0] == "0" && line[1] == "" {
			return line[2], nil
		}
	}
	if err := s.Err(); err != nil {
		return "", err
	}
	return "", errors.New("unified cgroup v2 entry not found")
}

func resolveCgroupDir(root, path string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(path))
	if filepath.IsAbs(clean) {
		clean = strings.TrimLeft(clean, string(filepath.Separator))
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("cgroup path escapes cgroup root")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(rootAbs, clean)
	if dir != rootAbs && !strings.HasPrefix(dir, rootAbs+string(filepath.Separator)) {
		return "", errors.New("resolved cgroup path escapes cgroup root")
	}
	return dir, nil
}

func readIntegerFile(file string) (int64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || v < 0 {
		return 0, errors.New("expected a non-negative integer")
	}
	return v, nil
}

func readLimitFile(file string) (int64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	v := strings.TrimSpace(string(b))
	if v == "max" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("expected a non-negative integer or max")
	}
	return n, nil
}

func readCPUQuota(file string) (float64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(b))
	if len(fields) != 2 {
		return 0, errors.New("expected quota and period")
	}
	period, err := strconv.ParseFloat(fields[1], 64)
	if err != nil || period <= 0 {
		return 0, errors.New("invalid CPU quota period")
	}
	if fields[0] == "max" {
		return 0, nil
	}
	quota, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || quota <= 0 {
		return 0, errors.New("invalid CPU quota")
	}
	return quota / period, nil
}

func readCPUSet(file string) (float64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, part := range strings.Split(strings.TrimSpace(string(b)), ",") {
		if part == "" {
			continue
		}
		rangeParts := strings.Split(part, "-")
		start, err := strconv.Atoi(rangeParts[0])
		if err != nil || start < 0 {
			return 0, errors.New("invalid cpuset range")
		}
		end := start
		if len(rangeParts) > 2 {
			return 0, errors.New("invalid cpuset range")
		}
		if len(rangeParts) == 2 {
			end, err = strconv.Atoi(rangeParts[1])
			if err != nil || end < start {
				return 0, errors.New("invalid cpuset range")
			}
		}
		count += end - start + 1
	}
	if count == 0 {
		return 0, errors.New("empty cpuset")
	}
	return float64(count), nil
}

func readHostCPUCores(file string) (float64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && strings.HasPrefix(fields[0], "cpu") && fields[0] != "cpu" {
			if _, err := strconv.Atoi(strings.TrimPrefix(fields[0], "cpu")); err == nil {
				count++
			}
		}
	}
	if count == 0 {
		return 0, errors.New("no CPU entries in /proc/stat")
	}
	return float64(count), nil
}

func readLoadAverage(file string) (float64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0, errors.New("empty load average")
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, errors.New("invalid load average")
	}
	return v, nil
}

func readPressureSet(dir string) PressureSet {
	var p PressureSet
	for _, resource := range []string{"memory", "cpu", "io"} {
		b, err := os.ReadFile(filepath.Join(dir, resource))
		if err != nil {
			continue
		}
		measurement := parsePressureFile(string(b))
		switch resource {
		case "memory":
			p.Memory = measurement
		case "cpu":
			p.CPU = measurement
		case "io":
			p.IO = measurement
		}
	}
	return p
}

func parsePressureFile(content string) Pressure {
	var p Pressure
	avg, err := parsePressureAverage(content, "some")
	if err != nil {
		p.Invalid = true
		return p
	}
	p.Some = avg
	p.Available = true
	if avg, err := parsePressureAverage(content, "full"); err == nil {
		p.Full = avg
	} else if strings.Contains(content, "full") {
		p.Invalid = true
	}
	return p
}

func parsePressureAverage(content, kind string) (PressureAverage, error) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != kind {
			continue
		}
		var a PressureAverage
		seen := map[string]bool{}
		for _, field := range fields[1:] {
			kv := strings.SplitN(field, "=", 2)
			if len(kv) != 2 {
				continue
			}
			v, err := strconv.ParseFloat(kv[1], 64)
			if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				return PressureAverage{}, errors.New("invalid pressure average")
			}
			switch kv[0] {
			case "avg10":
				a.Avg10 = v
				seen[kv[0]] = true
			case "avg60":
				a.Avg60 = v
				seen[kv[0]] = true
			case "avg300":
				a.Avg300 = v
				seen[kv[0]] = true
			}
		}
		if seen["avg10"] && seen["avg60"] && seen["avg300"] {
			return a, nil
		}
	}
	return PressureAverage{}, errors.New("pressure average not found")
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max0(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}
