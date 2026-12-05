package resource

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultTaskLimitsAreValidAndBounded(t *testing.T) {
	limits := DefaultTaskLimits()
	if !limits.Validate() || limits.MemoryBytes != 128*MiB || limits.CPUCores != 0.10 || limits.PIDLimit != 64 || limits.TmpfsBytes != 16*MiB {
		t.Fatalf("unexpected default task limits: %+v", limits)
	}
	for _, invalid := range []TaskLimits{
		{},
		{MemoryBytes: 512 * MiB, CPUCores: 0.10, PIDLimit: 64, TmpfsBytes: 16 * MiB},
		{MemoryBytes: 128 * MiB, CPUCores: 1, PIDLimit: 64, TmpfsBytes: 16 * MiB},
		{MemoryBytes: 128 * MiB, CPUCores: 0.001, PIDLimit: 64, TmpfsBytes: 16 * MiB},
		{MemoryBytes: 128 * MiB, CPUCores: 0.10, PIDLimit: 0, TmpfsBytes: 16 * MiB},
		{MemoryBytes: 128 * MiB, CPUCores: 0.10, PIDLimit: 64, TmpfsBytes: 128 * MiB},
	} {
		if invalid.Validate() {
			t.Fatalf("accepted out-of-policy task limits: %+v", invalid)
		}
	}
}

func TestObserveReadsHostAndCgroupV2Capacity(t *testing.T) {
	paths := fixtureTree(t)
	snapshot, err := Observe(paths)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.HostMemoryTotalBytes != 8*1024*MiB || snapshot.HostMemoryAvailableBytes != 6*1024*MiB {
		t.Fatalf("unexpected host memory metrics: %+v", snapshot)
	}
	if snapshot.CgroupMemoryCurrentBytes != 256*MiB || snapshot.CgroupMemoryMaxBytes != 1024*MiB || snapshot.CgroupMemoryHighBytes != 800*MiB {
		t.Fatalf("unexpected cgroup memory metrics: %+v", snapshot)
	}
	// memory.high - current is lower than both host MemAvailable and memory.max.
	if snapshot.EffectiveMemoryFreeBytes != 544*MiB {
		t.Fatalf("effective memory free = %d, want %d", snapshot.EffectiveMemoryFreeBytes, 544*MiB)
	}
	if snapshot.HostCPUCores != 4 || snapshot.CgroupCPUQuota != 1.5 || snapshot.CgroupCPUSetCores != 2 || snapshot.EffectiveCPUCores != 1.5 {
		t.Fatalf("unexpected CPU metrics: %+v", snapshot)
	}
	if snapshot.HostLoadAverage1 != 0.25 || snapshot.HostLoadPerCPU != 0.0625 {
		t.Fatalf("unexpected load metrics: %+v", snapshot)
	}
	if !snapshot.HostPressure.Memory.Available || snapshot.HostPressure.Memory.Some.Avg10 != 1.25 || snapshot.HostPressure.CPU.Some.Avg10 != 3.5 || snapshot.HostPressure.IO.Some.Avg10 != 0.5 {
		t.Fatalf("unexpected host PSI metrics: %+v", snapshot.HostPressure)
	}
}

func TestObserveHostDoesNotTreatRunnerCgroupAsTaskCapacity(t *testing.T) {
	paths := fixtureTree(t)
	snapshot, err := ObserveHost(paths)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.EffectiveMemoryFreeBytes != 5*1024*MiB {
		t.Fatalf("host admission did not apply the visible common-ancestor memory high limit: %+v", snapshot)
	}
	if snapshot.EffectiveCPUCores != snapshot.HostCPUCores || snapshot.EffectiveCPUCores != 4 {
		t.Fatalf("host admission CPU was incorrectly constrained by the Runner cgroup: %+v", snapshot)
	}
	if snapshot.CgroupMemoryCurrentBytes != 1024*MiB || snapshot.CgroupMemoryMaxBytes != 7*1024*MiB || snapshot.CgroupMemoryHighBytes != 6*1024*MiB {
		t.Fatalf("host admission did not use common ancestor cgroup metrics: %+v", snapshot)
	}
	if snapshot.CgroupCPUQuota != 0 || snapshot.CgroupCPUSetCores != 4 {
		t.Fatalf("host admission unexpectedly used Runner leaf cgroup limits: %+v", snapshot)
	}
}

func TestObserveHostFailsClosedForPrivateCgroupNamespace(t *testing.T) {
	paths := fixtureTree(t)
	writeFixture(t, filepath.Join(paths.ProcRoot, "self", "cgroup"), "0::/\n")
	if _, err := ObserveHost(paths); err == nil {
		t.Fatal("expected private cgroup namespace to make host admission unavailable")
	}
}

func TestObserveIgnoresSwapAndFailsClosedWhenEssentialMetricsMissing(t *testing.T) {
	paths := fixtureTree(t)
	writeFixture(t, filepath.Join(paths.ProcRoot, "meminfo"), "MemTotal: 2097152 kB\nMemAvailable: 65536 kB\nSwapTotal: 8388608 kB\nSwapFree: 8388608 kB\n")
	snapshot, err := Observe(paths)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.HostMemoryAvailableBytes != 64*MiB {
		t.Fatalf("swap was counted as available memory: %d", snapshot.HostMemoryAvailableBytes)
	}
	writeFixture(t, filepath.Join(paths.ProcRoot, "self", "cgroup"), "1:name=systemd:/\n")
	if _, err := Observe(paths); err == nil {
		t.Fatal("expected non-unified cgroup hierarchy to be unavailable")
	}
}

func TestObserveRejectsCgroupPathEscape(t *testing.T) {
	paths := fixtureTree(t)
	writeFixture(t, filepath.Join(paths.ProcRoot, "self", "cgroup"), "0::/../../outside\n")
	if _, err := Observe(paths); err == nil {
		t.Fatal("expected cgroup path traversal rejection")
	}
}

func TestDecideAdmitsOnlyWhenCapacityHeadroomAndPSIAllow(t *testing.T) {
	policy := testPolicy()
	snapshot := testSnapshot()
	request := policy.DefaultRequest()
	decision := Decide(snapshot, request, Reservations{}, policy)
	if !decision.Admitted || decision.Reason != Admitted {
		t.Fatalf("expected admission, got %+v", decision)
	}

	snapshot.EffectiveMemoryFreeBytes = policy.MemoryHeadroomBytes + request.MemoryLimitBytes - 1
	decision = Decide(snapshot, request, Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitMemoryHeadroom {
		t.Fatalf("expected memory headroom wait, got %+v", decision)
	}

	snapshot = testSnapshot()
	snapshot.HostPressure.CPU.Some.Avg10 = policy.MaxCPUPSISomeAvg10 + 0.1
	decision = Decide(snapshot, request, Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitCPUPressure {
		t.Fatalf("expected CPU PSI wait, got %+v", decision)
	}

	snapshot = testSnapshot()
	snapshot.HostPressure.Memory.Available = false
	decision = Decide(snapshot, request, Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitPressureMetricsMissing {
		t.Fatalf("expected missing pressure metrics wait, got %+v", decision)
	}
}

func TestDecideEnforcesPerAttemptAndAggregateLimits(t *testing.T) {
	policy := testPolicy()
	snapshot := testSnapshot()
	request := policy.DefaultRequest()
	request.MemoryLimitBytes = policy.MaxAttemptMemoryBytes + 1
	if got := Decide(snapshot, request, Reservations{}, policy).Reason; got != WaitRequestOverLimit {
		t.Fatalf("per-attempt limit reason = %q", got)
	}

	request = policy.DefaultRequest()
	res := Reservations{ActiveTasks: 1, MemoryLimitBytes: 128 * MiB, MemoryUsageBytes: 64 * MiB, CPUQuotaCores: 0.1}
	if got := Decide(snapshot, request, res, policy).Reason; got != WaitConcurrency {
		t.Fatalf("concurrency reason = %q", got)
	}

	policy.MaxConcurrentTasks = 2
	if got := Decide(snapshot, request, res, policy).Reason; got != WaitAggregateMemory {
		t.Fatalf("aggregate memory reason = %q", got)
	}
	policy.MaxAggregateMemoryBytes = 512 * MiB
	if got := Decide(snapshot, request, res, policy).Reason; got != WaitAggregateCPU {
		t.Fatalf("aggregate CPU reason = %q", got)
	}
}

func TestDecideFailsClosedOnMissingCapacity(t *testing.T) {
	policy := testPolicy()
	decision := Decide(Snapshot{}, policy.DefaultRequest(), Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitMetricsUnavailable {
		t.Fatalf("expected missing capacity wait, got %+v", decision)
	}
}

func TestDecideEnforcesConfiguredDockerStorageReserve(t *testing.T) {
	policy := testPolicy()
	policy.MinimumDockerFreeBytes = 200
	snapshot := testSnapshot()
	snapshot.StorageTelemetry = StorageTelemetryAvailable
	snapshot.DockerRootFreeBytes = 201
	snapshot.DockerStorageObservedAt = time.Now()
	if got := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy); !got.Admitted || got.MinimumDockerFreeBytes != 200 || got.DockerRootFreeBytes != 201 {
		t.Fatalf("sufficient Docker storage should admit and expose reserve values: %+v", got)
	}

	snapshot.DockerRootFreeBytes = 199
	if got := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy); got.Admitted || got.Reason != WaitDockerStorageReserve {
		t.Fatalf("low Docker free space should wait: %+v", got)
	}

	snapshot.DockerRootFreeBytes = 201
	snapshot.StorageTelemetry = StorageTelemetryUnavailable
	if got := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy); got.Admitted || got.Reason != WaitDockerStorageUnavailable {
		t.Fatalf("missing Docker storage measurement should fail closed: %+v", got)
	}

	snapshot.StorageTelemetry = StorageTelemetryAvailable
	snapshot.DockerStorageObservedAt = time.Now().Add(-MaxSnapshotAge - time.Second)
	if got := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy); got.Admitted || got.Reason != WaitDockerStorageUnavailable || got.StorageTelemetry != StorageTelemetryInvalid {
		t.Fatalf("stale Docker storage measurement should fail closed: %+v", got)
	}
}

func TestUnconfiguredDockerStorageDoesNotChangeExistingAdmission(t *testing.T) {
	policy := testPolicy()
	snapshot := testSnapshot()
	snapshot.StorageTelemetry = StorageTelemetryUnavailable
	decision := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy)
	if !decision.Admitted || decision.StorageTelemetry != StorageTelemetryUnavailable || decision.MinimumDockerFreeBytes != 0 {
		t.Fatalf("zero reserve should preserve current admission while reporting unavailable storage: %+v", decision)
	}
}

func TestDefaultPolicyFailsClosedWhenHostIOPressureIsMissing(t *testing.T) {
	policy := DefaultPolicy()
	snapshot := testSnapshot()
	snapshot.HostPressure.IO.Available = false
	decision := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitPressureMetricsMissing {
		t.Fatalf("missing host I/O pressure should defer admission, got %+v", decision)
	}
}

func TestProfilePressureFallbackIsExplicitAndSharedRemainsStrict(t *testing.T) {
	dev, err := PolicyForProfile("development", false)
	if err != nil || !dev.RequireHostMemoryPressure || !dev.RequireHostCPUPressure || !dev.RequireHostIOPressure {
		t.Fatalf("development must default to strict pressure policy: policy=%+v err=%v", dev, err)
	}
	dev, err = PolicyForProfile("development", true)
	if err != nil || dev.RequireHostMemoryPressure || dev.RequireHostCPUPressure || dev.RequireHostIOPressure {
		t.Fatalf("explicit development fallback not applied: policy=%+v err=%v", dev, err)
	}
	dedicated, err := PolicyForProfile("dedicated", true)
	if err != nil || dedicated.RequireHostMemoryPressure || dedicated.RequireHostCPUPressure || dedicated.RequireHostIOPressure {
		t.Fatalf("explicit dedicated fallback not applied: policy=%+v err=%v", dedicated, err)
	}
	if _, err := PolicyForProfile("shared", true); err == nil {
		t.Fatal("shared profile must reject pressure fallback")
	}
	shared, err := PolicyForProfile("shared", false)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := testSnapshot()
	snapshot.HostPressure = PressureSet{}
	if got := Decide(snapshot, shared.DefaultRequest(), Reservations{}, shared); got.Admitted || got.Reason != WaitPressureMetricsMissing {
		t.Fatalf("shared profile must fail closed without PSI: %+v", got)
	}
	if got := Decide(snapshot, dev.DefaultRequest(), Reservations{}, dev); !got.Admitted || got.Telemetry != TelemetryDegraded {
		t.Fatalf("explicit fallback should admit with verified non-PSI metrics and expose degradation: %+v", got)
	}
}

func TestMalformedPressureNeverUsesFallback(t *testing.T) {
	policy, err := PolicyForProfile("development", true)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := testSnapshot()
	snapshot.HostPressure.Memory = Pressure{Invalid: true}
	decision := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitMetricsUnavailable || decision.Telemetry != TelemetryInvalid {
		t.Fatalf("malformed PSI must fail closed under fallback: %+v", decision)
	}

	parsed := parsePressureFile("some avg10=NaN avg60=0 avg300=0 total=1\n")
	if parsed.Available || !parsed.Invalid {
		t.Fatalf("malformed PSI file was not distinguished from absence: %+v", parsed)
	}
}

func TestDecideRejectsStaleSnapshot(t *testing.T) {
	policy := testPolicy()
	snapshot := testSnapshot()
	snapshot.ObservedAt = time.Now().Add(-MaxSnapshotAge - time.Second)
	decision := Decide(snapshot, policy.DefaultRequest(), Reservations{}, policy)
	if decision.Admitted || decision.Reason != WaitTelemetryStale || decision.Telemetry != TelemetryStale {
		t.Fatalf("stale resource snapshot must fail closed: %+v", decision)
	}
}

func testPolicy() Policy {
	p := Policy{
		MemoryHeadroomBytes:       512 * MiB,
		DefaultAttemptMemoryBytes: 64 * MiB,
		DefaultAttemptCPUCores:    0.1,
		MaxAttemptMemoryBytes:     128 * MiB,
		MaxAttemptCPUCores:        0.25,
		MaxAggregateMemoryBytes:   128 * MiB,
		MaxAggregateCPUCores:      0.1,
		MaxConcurrentTasks:        1,
		MaxHostLoadPerCPU:         0.7,
		MaxMemoryPSISomeAvg10:     2,
		MaxMemoryPSIFullAvg10:     0.5,
		MaxCPUPSISomeAvg10:        10,
		MaxIOPSISomeAvg10:         2,
		RequireHostMemoryPressure: true,
		RequireHostCPUPressure:    true,
	}
	return p
}

func testSnapshot() Snapshot {
	s := Snapshot{
		ObservedAt:               time.Now(),
		HostMemoryTotalBytes:     8 * 1024 * MiB,
		HostMemoryAvailableBytes: 4 * 1024 * MiB,
		CgroupMemoryCurrentBytes: 4 * 1024 * MiB,
		CgroupMemoryMaxBytes:     8 * 1024 * MiB,
		EffectiveMemoryFreeBytes: 4 * 1024 * MiB,
		HostCPUCores:             8,
		CgroupCPUQuota:           2,
		CgroupCPUSetCores:        2,
		EffectiveCPUCores:        2,
		HostLoadAverage1:         0.2,
		HostLoadPerCPU:           0.1,
		HostPressure: PressureSet{
			Memory: Pressure{Available: true, Some: PressureAverage{Avg10: 0.1}, Full: PressureAverage{Avg10: 0.1}},
			CPU:    Pressure{Available: true, Some: PressureAverage{Avg10: 0.1}},
			IO:     Pressure{Available: true, Some: PressureAverage{Avg10: 0.1}},
		},
	}
	return s
}

func fixtureTree(t *testing.T) Paths {
	t.Helper()
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	cgroup := filepath.Join(root, "sys", "fs", "cgroup")
	leaf := filepath.Join(cgroup, "intervalis")
	writeFixture(t, filepath.Join(cgroup, "memory.current"), "1073741824\n")
	writeFixture(t, filepath.Join(cgroup, "memory.max"), "7516192768\n")
	writeFixture(t, filepath.Join(cgroup, "memory.high"), "6442450944\n")
	writeFixture(t, filepath.Join(cgroup, "cpu.max"), "max 100000\n")
	writeFixture(t, filepath.Join(cgroup, "cpuset.cpus.effective"), "0-3\n")
	writeFixture(t, filepath.Join(proc, "meminfo"), "MemTotal: 8388608 kB\nMemAvailable: 6291456 kB\nSwapTotal: 8388608 kB\nSwapFree: 8388608 kB\n")
	writeFixture(t, filepath.Join(proc, "self", "cgroup"), "0::/intervalis\n")
	writeFixture(t, filepath.Join(proc, "stat"), "cpu 1 2 3 4 5 6 7 8 0 0\ncpu0 1 2 3 4 5 6 7 8 0 0\ncpu1 1 2 3 4 5 6 7 8 0 0\ncpu2 1 2 3 4 5 6 7 8 0 0\ncpu3 1 2 3 4 5 6 7 8 0 0\n")
	writeFixture(t, filepath.Join(proc, "loadavg"), "0.25 0.50 0.75 1/42 123")
	writeFixture(t, filepath.Join(leaf, "memory.current"), "268435456\n")
	writeFixture(t, filepath.Join(leaf, "memory.max"), "1073741824\n")
	writeFixture(t, filepath.Join(leaf, "memory.high"), "838860800\n")
	writeFixture(t, filepath.Join(leaf, "cpu.max"), "150000 100000\n")
	writeFixture(t, filepath.Join(leaf, "cpuset.cpus.effective"), "0-1\n")
	writeFixture(t, filepath.Join(proc, "pressure", "memory"), "some avg10=1.25 avg60=2.00 avg300=3.00 total=100\nfull avg10=0.25 avg60=0.50 avg300=0.75 total=20\n")
	writeFixture(t, filepath.Join(proc, "pressure", "cpu"), "some avg10=3.5 avg60=4.5 avg300=5.5 total=100\n")
	writeFixture(t, filepath.Join(proc, "pressure", "io"), "some avg10=0.5 avg60=1.5 avg300=2.5 total=100\nfull avg10=0.1 avg60=0.2 avg300=0.3 total=10\n")
	return Paths{ProcRoot: proc, CgroupRoot: cgroup}
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
