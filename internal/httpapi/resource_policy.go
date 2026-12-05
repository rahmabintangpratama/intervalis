package httpapi

import (
	"net/http"

	"github.com/intervalis/intervalis/internal/resource"
)

// RegisterResourcePolicyRoutes exposes the effective conservative V1 policy
// to administrators. Policy changes remain deployment-managed in this release.
func RegisterResourcePolicyRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/system/resource-policy", s.public(s.adminOnly(http.HandlerFunc(s.getResourcePolicy))))
}

func (s *Server) getResourcePolicy(w http.ResponseWriter, _ *http.Request) {
	p := resource.DefaultPolicy()
	writeJSON(w, http.StatusOK, map[string]any{
		"execution_enabled": s.Config.ExecutionEnabled,
		"editable":          false,
		"policy_version":    "v1-conservative",
		"policy": map[string]any{
			"memory_headroom_bytes":        p.MemoryHeadroomBytes,
			"memory_headroom_fraction":     p.MemoryHeadroomFraction,
			"cpu_headroom_cores":           p.CPUHeadroomCores,
			"default_attempt_memory_bytes": p.DefaultAttemptMemoryBytes,
			"default_attempt_cpu_cores":    p.DefaultAttemptCPUCores,
			"max_attempt_memory_bytes":     p.MaxAttemptMemoryBytes,
			"max_attempt_cpu_cores":        p.MaxAttemptCPUCores,
			"max_aggregate_memory_bytes":   p.MaxAggregateMemoryBytes,
			"max_aggregate_cpu_cores":      p.MaxAggregateCPUCores,
			"max_concurrent_tasks":         p.MaxConcurrentTasks,
			"max_host_load_per_cpu":        p.MaxHostLoadPerCPU,
			"max_memory_psi_some_avg10":    p.MaxMemoryPSISomeAvg10,
			"max_memory_psi_full_avg10":    p.MaxMemoryPSIFullAvg10,
			"max_cpu_psi_some_avg10":       p.MaxCPUPSISomeAvg10,
			"max_io_psi_some_avg10":        p.MaxIOPSISomeAvg10,
			"require_host_memory_pressure": p.RequireHostMemoryPressure,
			"require_host_cpu_pressure":    p.RequireHostCPUPressure,
			"require_host_io_pressure":     p.RequireHostIOPressure,
		},
	})
}
