package httpapi

import (
	"math"
	"net/http"
	"time"

	"github.com/intervalis/intervalis/internal/store"
)

type runnerResourceStatus struct {
	RunnerID                 string    `json:"runner_id"`
	Profile                  string    `json:"profile"`
	Telemetry                string    `json:"telemetry"`
	StorageTelemetry         string    `json:"storage_telemetry"`
	WaitReason               string    `json:"wait_reason"`
	EffectiveMemoryFreeBytes int64     `json:"effective_memory_free_bytes"`
	EffectiveCPUCores        float64   `json:"effective_cpu_cores"`
	DockerRootFreeBytes      int64     `json:"docker_root_free_bytes"`
	MinimumDockerFreeBytes   int64     `json:"minimum_docker_free_bytes"`
	UpdatedAt                time.Time `json:"updated_at"`
}

type resourceStatusReport struct {
	RunnerID                 string  `json:"runner_id"`
	Profile                  string  `json:"profile"`
	Telemetry                string  `json:"telemetry"`
	StorageTelemetry         string  `json:"storage_telemetry"`
	WaitReason               string  `json:"wait_reason"`
	EffectiveMemoryFreeBytes int64   `json:"effective_memory_free_bytes"`
	EffectiveCPUCores        float64 `json:"effective_cpu_cores"`
	DockerRootFreeBytes      int64   `json:"docker_root_free_bytes"`
	MinimumDockerFreeBytes   int64   `json:"minimum_docker_free_bytes"`
}

func (s *Server) reportResourceStatus(w http.ResponseWriter, r *http.Request) {
	var report resourceStatusReport
	if err := decode(r, &report); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	runnerID, ok := currentRunnerID(r)
	if report.StorageTelemetry == "" {
		// Storage fields remain optional on the wire for older Runners.
		report.StorageTelemetry = "unavailable"
	}
	if !ok || report.RunnerID != runnerID || !validAdmissionProfile(report.Profile) || !validTelemetryState(report.Telemetry) ||
		!validStorageTelemetry(report.StorageTelemetry) || len(report.WaitReason) > 128 || report.EffectiveMemoryFreeBytes < 0 ||
		math.IsNaN(report.EffectiveCPUCores) || math.IsInf(report.EffectiveCPUCores, 0) || report.EffectiveCPUCores < 0 ||
		report.DockerRootFreeBytes < 0 || report.MinimumDockerFreeBytes < 0 ||
		(report.StorageTelemetry != "available" && report.DockerRootFreeBytes != 0) {
		writeError(w, http.StatusUnprocessableEntity, "invalid runner resource status")
		return
	}
	status := &runnerResourceStatus{
		RunnerID: report.RunnerID, Profile: report.Profile, Telemetry: report.Telemetry, StorageTelemetry: report.StorageTelemetry,
		WaitReason: report.WaitReason, EffectiveMemoryFreeBytes: report.EffectiveMemoryFreeBytes,
		EffectiveCPUCores: report.EffectiveCPUCores, DockerRootFreeBytes: report.DockerRootFreeBytes,
		MinimumDockerFreeBytes: report.MinimumDockerFreeBytes, UpdatedAt: time.Now().UTC(),
	}
	if s.Store != nil {
		if err := s.Store.RecordRunnerResourceStatus(r.Context(), store.RunnerResourceStatus{
			RunnerID: runnerID, Profile: status.Profile, Telemetry: status.Telemetry, StorageTelemetry: status.StorageTelemetry, WaitReason: status.WaitReason,
			EffectiveMemoryFreeBytes: status.EffectiveMemoryFreeBytes, EffectiveCPUCores: status.EffectiveCPUCores,
			DockerRootFreeBytes: status.DockerRootFreeBytes, MinimumDockerFreeBytes: status.MinimumDockerFreeBytes, UpdatedAt: status.UpdatedAt,
		}); err != nil {
			writeError(w, http.StatusServiceUnavailable, "could not persist runner resource status")
			return
		}
	}
	s.resourceStatusMu.Lock()
	s.resourceStatus = status
	s.resourceStatusMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getResourceStatus(w http.ResponseWriter, r *http.Request) {
	s.resourceStatusMu.RLock()
	status := s.resourceStatus
	s.resourceStatusMu.RUnlock()
	if status == nil && s.Store != nil {
		ctx, cancel := httpTimeout(r, 3*time.Second)
		defer cancel()
		persisted, err := s.Store.LatestRunnerResourceStatus(ctx)
		if err == nil {
			status = &runnerResourceStatus{
				RunnerID: persisted.RunnerID, Profile: persisted.Profile, Telemetry: persisted.Telemetry, StorageTelemetry: persisted.StorageTelemetry, WaitReason: persisted.WaitReason,
				EffectiveMemoryFreeBytes: persisted.EffectiveMemoryFreeBytes, EffectiveCPUCores: persisted.EffectiveCPUCores,
				DockerRootFreeBytes: persisted.DockerRootFreeBytes, MinimumDockerFreeBytes: persisted.MinimumDockerFreeBytes, UpdatedAt: persisted.UpdatedAt,
			}
		} else if !store.IsNoRows(err) {
			writeError(w, http.StatusServiceUnavailable, "could not read runner resource status")
			return
		}
	}
	if status == nil {
		response := map[string]any{
			"execution_enabled": s.Config.ExecutionEnabled,
			"available":         false,
			"telemetry":         "unavailable",
			"wait_reason":       "no_runner_report",
		}
		if isInstanceAdmin(r) {
			response["storage_telemetry"] = "unavailable"
			response["docker_root_free_bytes"] = int64(0)
			response["minimum_docker_free_bytes"] = int64(0)
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	copy := *status
	stale := time.Since(copy.UpdatedAt) > 30*time.Second
	telemetry := copy.Telemetry
	if stale {
		telemetry = "stale"
	}
	response := map[string]any{
		"execution_enabled":           s.Config.ExecutionEnabled,
		"available":                   true,
		"stale":                       stale,
		"runner_id":                   copy.RunnerID,
		"profile":                     copy.Profile,
		"telemetry":                   telemetry,
		"wait_reason":                 copy.WaitReason,
		"effective_memory_free_bytes": copy.EffectiveMemoryFreeBytes,
		"effective_cpu_cores":         copy.EffectiveCPUCores,
		"updated_at":                  copy.UpdatedAt,
	}
	if isInstanceAdmin(r) {
		response["storage_telemetry"] = copy.StorageTelemetry
		response["docker_root_free_bytes"] = copy.DockerRootFreeBytes
		response["minimum_docker_free_bytes"] = copy.MinimumDockerFreeBytes
	}
	writeJSON(w, http.StatusOK, response)
}

func isInstanceAdmin(r *http.Request) bool {
	user, ok := currentUser(r)
	return ok && user.Role == "admin"
}

func validAdmissionProfile(profile string) bool {
	return profile == "development" || profile == "dedicated" || profile == "shared"
}

func validTelemetryState(state string) bool {
	switch state {
	case "healthy", "degraded", "unavailable", "invalid", "stale":
		return true
	default:
		return false
	}
}

func validStorageTelemetry(state string) bool {
	switch state {
	case "available", "unavailable", "invalid":
		return true
	default:
		return false
	}
}
