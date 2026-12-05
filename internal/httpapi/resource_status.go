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
	WaitReason               string    `json:"wait_reason"`
	EffectiveMemoryFreeBytes int64     `json:"effective_memory_free_bytes"`
	EffectiveCPUCores        float64   `json:"effective_cpu_cores"`
	UpdatedAt                time.Time `json:"updated_at"`
}

type resourceStatusReport struct {
	RunnerID                 string  `json:"runner_id"`
	Profile                  string  `json:"profile"`
	Telemetry                string  `json:"telemetry"`
	WaitReason               string  `json:"wait_reason"`
	EffectiveMemoryFreeBytes int64   `json:"effective_memory_free_bytes"`
	EffectiveCPUCores        float64 `json:"effective_cpu_cores"`
}

func (s *Server) reportResourceStatus(w http.ResponseWriter, r *http.Request) {
	var report resourceStatusReport
	if err := decode(r, &report); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	runnerID, ok := currentRunnerID(r)
	if !ok || report.RunnerID != runnerID || !validAdmissionProfile(report.Profile) || !validTelemetryState(report.Telemetry) || len(report.WaitReason) > 128 || report.EffectiveMemoryFreeBytes < 0 || math.IsNaN(report.EffectiveCPUCores) || math.IsInf(report.EffectiveCPUCores, 0) || report.EffectiveCPUCores < 0 {
		writeError(w, http.StatusUnprocessableEntity, "invalid runner resource status")
		return
	}
	status := &runnerResourceStatus{
		RunnerID: report.RunnerID, Profile: report.Profile, Telemetry: report.Telemetry,
		WaitReason: report.WaitReason, EffectiveMemoryFreeBytes: report.EffectiveMemoryFreeBytes,
		EffectiveCPUCores: report.EffectiveCPUCores, UpdatedAt: time.Now().UTC(),
	}
	if s.Store != nil {
		if err := s.Store.RecordRunnerResourceStatus(r.Context(), store.RunnerResourceStatus{
			RunnerID: runnerID, Profile: status.Profile, Telemetry: status.Telemetry, WaitReason: status.WaitReason,
			EffectiveMemoryFreeBytes: status.EffectiveMemoryFreeBytes, EffectiveCPUCores: status.EffectiveCPUCores, UpdatedAt: status.UpdatedAt,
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
				RunnerID: persisted.RunnerID, Profile: persisted.Profile, Telemetry: persisted.Telemetry, WaitReason: persisted.WaitReason,
				EffectiveMemoryFreeBytes: persisted.EffectiveMemoryFreeBytes, EffectiveCPUCores: persisted.EffectiveCPUCores, UpdatedAt: persisted.UpdatedAt,
			}
		} else if !store.IsNoRows(err) {
			writeError(w, http.StatusServiceUnavailable, "could not read runner resource status")
			return
		}
	}
	if status == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"execution_enabled": s.Config.ExecutionEnabled,
			"available":         false,
			"telemetry":         "unavailable",
			"wait_reason":       "no_runner_report",
		})
		return
	}
	copy := *status
	stale := time.Since(copy.UpdatedAt) > 30*time.Second
	telemetry := copy.Telemetry
	if stale {
		telemetry = "stale"
	}
	writeJSON(w, http.StatusOK, map[string]any{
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
	})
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
