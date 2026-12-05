package resource

import (
	"fmt"
	"math"
	"time"
)

const MiB int64 = 1024 * 1024

type WaitReason string

const (
	Admitted                     WaitReason = ""
	WaitMetricsUnavailable       WaitReason = "resource_metrics_unavailable"
	WaitPressureMetricsMissing   WaitReason = "pressure_metrics_unavailable"
	WaitPolicyInvalid            WaitReason = "resource_policy_invalid"
	WaitRequestInvalid           WaitReason = "resource_request_invalid"
	WaitRequestOverLimit         WaitReason = "per_attempt_limit_exceeded"
	WaitConcurrency              WaitReason = "aggregate_concurrency_limit"
	WaitAggregateMemory          WaitReason = "aggregate_memory_limit"
	WaitAggregateCPU             WaitReason = "aggregate_cpu_limit"
	WaitMemoryHeadroom           WaitReason = "host_memory_headroom"
	WaitCPUHeadroom              WaitReason = "host_cpu_headroom"
	WaitMemoryPressure           WaitReason = "host_memory_pressure"
	WaitCPUPressure              WaitReason = "host_cpu_pressure"
	WaitIOPressure               WaitReason = "host_io_pressure"
	WaitTelemetryStale           WaitReason = "resource_telemetry_stale"
	WaitEnforcementUnavailable   WaitReason = "resource_enforcement_unavailable"
	WaitDockerStorageUnavailable WaitReason = "docker_storage_unavailable"
	WaitDockerStorageReserve     WaitReason = "docker_storage_below_reserve"
)

type TelemetryState string

const (
	TelemetryHealthy     TelemetryState = "healthy"
	TelemetryDegraded    TelemetryState = "degraded"
	TelemetryUnavailable TelemetryState = "unavailable"
	TelemetryInvalid     TelemetryState = "invalid"
	TelemetryStale       TelemetryState = "stale"
)

type StorageTelemetryState string

const (
	StorageTelemetryAvailable   StorageTelemetryState = "available"
	StorageTelemetryUnavailable StorageTelemetryState = "unavailable"
	StorageTelemetryInvalid     StorageTelemetryState = "invalid"
)

const MaxSnapshotAge = 10 * time.Second

// TaskLimits are the hard OCI limits applied to every V1 task attempt. The
// claim transaction snapshots these values so operators can inspect the exact
// limits associated with an attempt after the Runner has gone away.
type TaskLimits struct {
	MemoryBytes int64   `json:"memory_bytes"`
	CPUCores    float64 `json:"cpu_cores"`
	PIDLimit    int     `json:"pid_limit"`
	TmpfsBytes  int64   `json:"tmpfs_bytes"`
}

const (
	DefaultPIDLimit       = 64
	DefaultTaskTmpfsBytes = 16 * MiB
)

func DefaultTaskLimits() TaskLimits {
	policy := DefaultPolicy()
	return TaskLimits{MemoryBytes: policy.DefaultAttemptMemoryBytes, CPUCores: policy.DefaultAttemptCPUCores, PIDLimit: DefaultPIDLimit, TmpfsBytes: DefaultTaskTmpfsBytes}
}

func (l TaskLimits) Validate() bool {
	return l.MemoryBytes > 0 && l.MemoryBytes <= 256*MiB && finitePositive(l.CPUCores) && l.CPUCores >= 0.01 && l.CPUCores <= 0.25 && l.PIDLimit > 0 && l.PIDLimit <= 256 && l.TmpfsBytes > 0 && l.TmpfsBytes <= 64*MiB
}

// PolicyForProfile requires explicit opt-in for a missing host PSI fallback.
// Shared hosts always require all host PSI measurements.
func PolicyForProfile(profile string, allowPressureFallback bool) (Policy, error) {
	p := DefaultPolicy()
	switch profile {
	case "", "shared":
		if allowPressureFallback {
			return Policy{}, fmt.Errorf("shared profile does not allow pressure fallback")
		}
	case "development", "dedicated":
		if allowPressureFallback {
			p.RequireHostMemoryPressure = false
			p.RequireHostCPUPressure = false
			p.RequireHostIOPressure = false
		}
	default:
		return Policy{}, fmt.Errorf("unknown resource profile %q", profile)
	}
	return p, nil
}

// Policy separates capacity guards from per-attempt limits and aggregate
// reservations. PSI and load thresholds are deterministic guard rails, not a
// predictive model. All PSI values use Linux's percentage scale (0..100).
type Policy struct {
	MemoryHeadroomBytes    int64
	MemoryHeadroomFraction float64
	CPUHeadroomCores       float64
	MinimumDockerFreeBytes int64

	DefaultAttemptMemoryBytes int64
	DefaultAttemptCPUCores    float64
	MaxAttemptMemoryBytes     int64
	MaxAttemptCPUCores        float64

	MaxAggregateMemoryBytes int64
	MaxAggregateCPUCores    float64
	MaxConcurrentTasks      int

	MaxHostLoadPerCPU         float64
	MaxMemoryPSISomeAvg10     float64
	MaxMemoryPSIFullAvg10     float64
	MaxCPUPSISomeAvg10        float64
	MaxIOPSISomeAvg10         float64
	RequireHostMemoryPressure bool
	RequireHostCPUPressure    bool
	RequireHostIOPressure     bool
}

// DefaultPolicy is a conservative starting point for one low-impact task on a
// small Linux host. It is an implementation default, not a validated shared-host-safe
// allocation. Operators must measure and configure host headroom per machine.
func DefaultPolicy() Policy {
	return Policy{
		MemoryHeadroomBytes:       512 * MiB,
		MemoryHeadroomFraction:    0.25,
		CPUHeadroomCores:          0.5,
		DefaultAttemptMemoryBytes: 128 * MiB,
		DefaultAttemptCPUCores:    0.10,
		MaxAttemptMemoryBytes:     256 * MiB,
		MaxAttemptCPUCores:        0.25,
		MaxAggregateMemoryBytes:   256 * MiB,
		MaxAggregateCPUCores:      0.25,
		MaxConcurrentTasks:        1,
		MaxHostLoadPerCPU:         0.70,
		MaxMemoryPSISomeAvg10:     2.0,
		MaxMemoryPSIFullAvg10:     0.5,
		MaxCPUPSISomeAvg10:        10.0,
		MaxIOPSISomeAvg10:         2.0,
		RequireHostMemoryPressure: true,
		RequireHostCPUPressure:    true,
		RequireHostIOPressure:     true,
	}
}

type Request struct {
	MemoryLimitBytes int64
	CPUQuotaCores    float64
}

// Reservations are existing aggregate task limits and measurements. Memory
// used by active tasks is already reflected in host MemAvailable; only the
// unconsumed portion of their reservations is subtracted again to protect
// their expected growth. CPU quota remains reserved in full for predictable
// aggregate enforcement.
type Reservations struct {
	ActiveTasks      int
	MemoryLimitBytes int64
	MemoryUsageBytes int64
	CPUQuotaCores    float64
}

type Decision struct {
	Admitted                         bool
	Reason                           WaitReason
	Telemetry                        TelemetryState
	EffectiveMemoryFreeBytes         int64
	MemoryAfterReservationsBytes     int64
	RequiredMemoryHeadroomBytes      int64
	EffectiveCPUCores                float64
	CPUAvailableAfterReservations    float64
	RequiredCPUHeadroomCores         float64
	AggregateMemoryAfterRequestBytes int64
	AggregateCPUAfterRequestCores    float64
	StorageTelemetry                 StorageTelemetryState
	DockerRootFreeBytes              int64
	MinimumDockerFreeBytes           int64
}

func (p Policy) DefaultRequest() Request {
	return Request{MemoryLimitBytes: p.DefaultAttemptMemoryBytes, CPUQuotaCores: p.DefaultAttemptCPUCores}
}

// Decide fails closed: missing capacity or required pressure metrics always
// return a wait reason. It never counts swap as memory capacity.
func Decide(s Snapshot, request Request, reservations Reservations, policy Policy) Decision {
	storageTelemetry := s.StorageTelemetry
	if storageTelemetry == "" {
		storageTelemetry = StorageTelemetryUnavailable
	}
	d := Decision{
		EffectiveMemoryFreeBytes: s.EffectiveMemoryFreeBytes,
		EffectiveCPUCores:        s.EffectiveCPUCores,
		Telemetry:                TelemetryHealthy,
		StorageTelemetry:         storageTelemetry,
		DockerRootFreeBytes:      s.DockerRootFreeBytes,
		MinimumDockerFreeBytes:   policy.MinimumDockerFreeBytes,
	}
	if !validPolicy(policy) {
		d.Reason = WaitPolicyInvalid
		return d
	}
	if request.MemoryLimitBytes <= 0 || !finitePositive(request.CPUQuotaCores) || reservations.ActiveTasks < 0 || reservations.MemoryLimitBytes < 0 || reservations.MemoryUsageBytes < 0 || !finiteNonnegative(reservations.CPUQuotaCores) {
		d.Reason = WaitRequestInvalid
		return d
	}
	if request.MemoryLimitBytes > policy.MaxAttemptMemoryBytes || request.CPUQuotaCores > policy.MaxAttemptCPUCores {
		d.Reason = WaitRequestOverLimit
		return d
	}
	if policy.MinimumDockerFreeBytes > 0 {
		if storageTelemetry != StorageTelemetryAvailable || s.DockerRootFreeBytes < 0 || s.DockerStorageObservedAt.IsZero() || time.Since(s.DockerStorageObservedAt) > MaxSnapshotAge || time.Until(s.DockerStorageObservedAt) > time.Second {
			d.StorageTelemetry = StorageTelemetryInvalid
			d.Reason = WaitDockerStorageUnavailable
			return d
		}
		if s.DockerRootFreeBytes < policy.MinimumDockerFreeBytes {
			d.Reason = WaitDockerStorageReserve
			return d
		}
	}
	if s.HostMemoryTotalBytes <= 0 || s.HostMemoryAvailableBytes < 0 || s.EffectiveMemoryFreeBytes < 0 || !finitePositive(s.HostCPUCores) || !finitePositive(s.EffectiveCPUCores) || !finiteNonnegative(s.HostLoadAverage1) || !finiteNonnegative(s.HostLoadPerCPU) {
		d.Reason = WaitMetricsUnavailable
		d.Telemetry = TelemetryUnavailable
		return d
	}
	if s.ObservedAt.IsZero() || time.Since(s.ObservedAt) > MaxSnapshotAge || time.Until(s.ObservedAt) > time.Second {
		d.Reason = WaitTelemetryStale
		d.Telemetry = TelemetryStale
		return d
	}
	if !validPressure(s.HostPressure) || !validPressure(s.CgroupPressure) {
		d.Reason = WaitMetricsUnavailable
		d.Telemetry = TelemetryInvalid
		return d
	}
	if !s.HostPressure.Memory.Available || !s.HostPressure.CPU.Available || !s.HostPressure.IO.Available {
		d.Telemetry = TelemetryDegraded
	}
	if policy.RequireHostMemoryPressure && !s.HostPressure.Memory.Available || policy.RequireHostCPUPressure && !s.HostPressure.CPU.Available || policy.RequireHostIOPressure && !s.HostPressure.IO.Available {
		d.Reason = WaitPressureMetricsMissing
		d.Telemetry = TelemetryUnavailable
		return d
	}
	if reservations.ActiveTasks+1 > policy.MaxConcurrentTasks {
		d.Reason = WaitConcurrency
		return d
	}

	d.AggregateMemoryAfterRequestBytes = reservations.MemoryLimitBytes + request.MemoryLimitBytes
	if d.AggregateMemoryAfterRequestBytes > policy.MaxAggregateMemoryBytes {
		d.Reason = WaitAggregateMemory
		return d
	}
	d.AggregateCPUAfterRequestCores = reservations.CPUQuotaCores + request.CPUQuotaCores
	if d.AggregateCPUAfterRequestCores > policy.MaxAggregateCPUCores {
		d.Reason = WaitAggregateCPU
		return d
	}

	d.RequiredMemoryHeadroomBytes = max64(policy.MemoryHeadroomBytes, int64(float64(s.HostMemoryTotalBytes)*policy.MemoryHeadroomFraction))
	unconsumedReservation := max64(0, reservations.MemoryLimitBytes-reservations.MemoryUsageBytes)
	d.MemoryAfterReservationsBytes = max64(0, s.EffectiveMemoryFreeBytes-unconsumedReservation)
	if d.MemoryAfterReservationsBytes < d.RequiredMemoryHeadroomBytes+request.MemoryLimitBytes {
		d.Reason = WaitMemoryHeadroom
		return d
	}

	d.RequiredCPUHeadroomCores = policy.CPUHeadroomCores
	// Keep host headroom for external applications, then apply the selected
	// execution cgroup's own quota/cpuset capacity. A small task slice can still
	// run on a large host without reserving host CPUs inside that slice twice.
	hostCPUBudget := maxFloat(0, s.HostCPUCores-policy.CPUHeadroomCores)
	taskCPUBudget := math.Min(s.EffectiveCPUCores, hostCPUBudget)
	d.CPUAvailableAfterReservations = taskCPUBudget - reservations.CPUQuotaCores
	if d.CPUAvailableAfterReservations < request.CPUQuotaCores || s.HostLoadPerCPU > policy.MaxHostLoadPerCPU {
		d.Reason = WaitCPUHeadroom
		return d
	}
	if policy.RequireHostMemoryPressure || s.HostPressure.Memory.Available {
		if s.HostPressure.Memory.Available && (over(s.HostPressure.Memory.Some.Avg10, policy.MaxMemoryPSISomeAvg10) || over(s.HostPressure.Memory.Full.Avg10, policy.MaxMemoryPSIFullAvg10)) {
			d.Reason = WaitMemoryPressure
			return d
		}
	}
	if policy.RequireHostCPUPressure || s.HostPressure.CPU.Available {
		if s.HostPressure.CPU.Available && over(s.HostPressure.CPU.Some.Avg10, policy.MaxCPUPSISomeAvg10) {
			d.Reason = WaitCPUPressure
			return d
		}
	}
	if policy.RequireHostIOPressure || s.HostPressure.IO.Available {
		if s.HostPressure.IO.Available && over(s.HostPressure.IO.Some.Avg10, policy.MaxIOPSISomeAvg10) {
			d.Reason = WaitIOPressure
			return d
		}
	}
	// Cgroup pressure cannot replace host pressure on shared systems, but a
	// visible common-ancestor pressure signal still blocks unsafe admission.
	if s.CgroupPressure.Memory.Available && (over(s.CgroupPressure.Memory.Some.Avg10, policy.MaxMemoryPSISomeAvg10) || over(s.CgroupPressure.Memory.Full.Avg10, policy.MaxMemoryPSIFullAvg10)) {
		d.Reason = WaitMemoryPressure
		return d
	}
	if s.CgroupPressure.CPU.Available && over(s.CgroupPressure.CPU.Some.Avg10, policy.MaxCPUPSISomeAvg10) {
		d.Reason = WaitCPUPressure
		return d
	}
	if s.CgroupPressure.IO.Available && over(s.CgroupPressure.IO.Some.Avg10, policy.MaxIOPSISomeAvg10) {
		d.Reason = WaitIOPressure
		return d
	}
	d.Admitted = true
	d.Reason = Admitted
	return d
}

func validPolicy(p Policy) bool {
	if p.MemoryHeadroomBytes < 0 || p.MinimumDockerFreeBytes < 0 || !finiteNonnegative(p.MemoryHeadroomFraction) || p.MemoryHeadroomFraction > 1 || !finiteNonnegative(p.CPUHeadroomCores) {
		return false
	}
	if p.DefaultAttemptMemoryBytes <= 0 || !finitePositive(p.DefaultAttemptCPUCores) || p.MaxAttemptMemoryBytes < p.DefaultAttemptMemoryBytes || !finitePositive(p.MaxAttemptCPUCores) || p.MaxAttemptCPUCores < p.DefaultAttemptCPUCores {
		return false
	}
	if p.MaxAggregateMemoryBytes < p.DefaultAttemptMemoryBytes || !finitePositive(p.MaxAggregateCPUCores) || p.MaxAggregateCPUCores < p.DefaultAttemptCPUCores || p.MaxConcurrentTasks < 1 || !finiteNonnegative(p.MaxHostLoadPerCPU) {
		return false
	}
	for _, threshold := range []float64{p.MaxMemoryPSISomeAvg10, p.MaxMemoryPSIFullAvg10, p.MaxCPUPSISomeAvg10, p.MaxIOPSISomeAvg10} {
		if threshold < 0 || threshold > 100 || math.IsNaN(threshold) || math.IsInf(threshold, 0) {
			return false
		}
	}
	return true
}

func over(value, maximum float64) bool { return value > maximum }

func finiteNonnegative(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func finitePositive(value float64) bool { return value > 0 && finiteNonnegative(value) }

func validPressure(set PressureSet) bool {
	for _, pressure := range []Pressure{set.Memory, set.CPU, set.IO} {
		if pressure.Invalid {
			return false
		}
		if !pressure.Available {
			continue
		}
		for _, avg := range []PressureAverage{pressure.Some, pressure.Full} {
			for _, value := range []float64{avg.Avg10, avg.Avg60, avg.Avg300} {
				if !finiteNonnegative(value) || value > 100 {
					return false
				}
			}
		}
	}
	return true
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
