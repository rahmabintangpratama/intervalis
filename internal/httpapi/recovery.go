package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

type reconcileTaskRequest struct {
	Decision   string          `json:"decision"`
	ReasonCode string          `json:"reason_code"`
	Outputs    json.RawMessage `json:"outputs,omitempty"`
}

// RegisterRecoveryRoutes adds workspace-scoped retry and operator
// reconciliation endpoints to the API mux.
func RegisterRecoveryRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("POST /api/v1/workflow-runs/{id}/tasks/{taskKey}/retry", s.workspaceEditor(http.HandlerFunc(s.retryWorkflowTask)))
	mux.Handle("POST /api/v1/workflow-runs/{id}/tasks/{taskKey}/reconcile", s.workspaceSelected(s.operatorOnly(s.workspaceEditor(http.HandlerFunc(s.reconcileWorkflowTask)))))
}

func (s *Server) retryWorkflowTask(w http.ResponseWriter, r *http.Request) {
	runID, ok := recoveryRunID(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	attemptID, err := s.Store.RetryWorkflowTask(ctx, runID, r.PathValue("taskKey"), actor.ID)
	switch {
	case store.IsNoRows(err):
		writeError(w, http.StatusNotFound, "workflow task not found")
	case errors.Is(err, store.ErrRecoveryConflict):
		writeError(w, http.StatusConflict, "workflow task is not eligible for retry; unknown outcomes require operator reconciliation")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not retry workflow task")
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"attempt_id": attemptID, "state": "queued", "pinned_version_preserved": true})
	}
}

func (s *Server) reconcileWorkflowTask(w http.ResponseWriter, r *http.Request) {
	runID, ok := recoveryRunID(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var req reconcileTaskRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	err := s.Store.ReconcileUnknownWorkflowTask(ctx, runID, r.PathValue("taskKey"), actor.ID, req.Decision, req.ReasonCode, req.Outputs)
	switch {
	case store.IsNoRows(err):
		writeError(w, http.StatusNotFound, "unknown workflow task not found")
	case errors.Is(err, store.ErrRecoveryConflict):
		writeError(w, http.StatusConflict, "workflow task is not awaiting reconciliation")
	case errors.Is(err, store.ErrInvalidReconciliation):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not reconcile workflow task")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"workflow_run_id": runID, "task_key": r.PathValue("taskKey"), "decision": req.Decision})
	}
}

func recoveryRunID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow run id")
		return uuid.Nil, false
	}
	return id, true
}
