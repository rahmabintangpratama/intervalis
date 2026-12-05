package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/intervalis/intervalis/internal/config"
)

func TestResourcePolicyReportsConservativeDefaultsAsReadOnly(t *testing.T) {
	s := &Server{Config: config.Config{ExecutionEnabled: true}}
	w := httptest.NewRecorder()
	s.getResourcePolicy(w, httptest.NewRequest("GET", "/api/v1/system/resource-policy", nil))
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var response struct {
		ExecutionEnabled bool   `json:"execution_enabled"`
		Editable         bool   `json:"editable"`
		Version          string `json:"policy_version"`
		Policy           struct {
			DefaultMemory    int64   `json:"default_attempt_memory_bytes"`
			DefaultCPU       float64 `json:"default_attempt_cpu_cores"`
			Concurrent       int     `json:"max_concurrent_tasks"`
			RequireMemoryPSI bool    `json:"require_host_memory_pressure"`
		} `json:"policy"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.ExecutionEnabled || response.Editable || response.Version != "v1-conservative" || response.Policy.DefaultMemory != 128*1024*1024 || response.Policy.DefaultCPU != 0.10 || response.Policy.Concurrent != 1 || !response.Policy.RequireMemoryPSI {
		t.Fatalf("unexpected policy response: %+v", response)
	}
}
