package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

type startWorkflowRequest struct {
	Input json.RawMessage `json:"input"`
}

type rerunWorkflowRequest struct {
	WorkflowVersionID uuid.UUID `json:"workflow_version_id"`
}

func RegisterWorkflowRunRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("POST /api/v1/workflow-versions/{id}/runs", s.workspaceEditor(http.HandlerFunc(s.startWorkflowRun)))
	mux.Handle("GET /api/v1/workflow-runs/{id}", s.workspaceSelected(http.HandlerFunc(s.getWorkflowRun)))
	mux.Handle("POST /api/v1/workflow-runs/{id}/cancel", s.workspaceEditor(http.HandlerFunc(s.cancelWorkflowRun)))
	mux.Handle("POST /api/v1/workflow-runs/{id}/rerun", s.workspaceEditor(http.HandlerFunc(s.rerunWorkflowRun)))
}

func (s *Server) rerunWorkflowRun(w http.ResponseWriter, r *http.Request) {
	sourceID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow run id")
		return
	}
	var req rerunWorkflowRequest
	if err := decode(r, &req); err != nil || req.WorkflowVersionID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "select a published workflow version for this rerun")
		return
	}
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	result, err := s.Store.RerunWorkflow(ctx, sourceID, req.WorkflowVersionID, actor.ID)
	switch {
	case store.IsNoRows(err):
		writeError(w, http.StatusNotFound, "workflow run or selected published version not found")
	case errors.Is(err, store.ErrWorkflowRunNotTerminal):
		writeError(w, http.StatusConflict, "workflow run must finish before rerun")
	case err != nil:
		writeStoreError(w, err, "could not rerun workflow")
	default:
		writeJSON(w, http.StatusAccepted, result)
	}
}

func (s *Server) cancelWorkflowRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow run id")
		return
	}
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	state, err := s.Store.RequestWorkflowCancel(ctx, id, actor.ID)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "workflow run not found")
		return
	}
	if errors.Is(err, store.ErrNotCancelable) {
		writeError(w, http.StatusConflict, "workflow run is already terminal")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not request workflow cancellation")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": state})
}

func (s *Server) startWorkflowRun(w http.ResponseWriter, r *http.Request) {
	workflowVersionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow version id")
		return
	}
	inputSnapshot := json.RawMessage(`{}`)
	if r.ContentLength != 0 {
		var req startWorkflowRequest
		if err := decode(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON request")
			return
		}
		if len(req.Input) != 0 {
			inputSnapshot = req.Input
		}
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	result, err := s.Store.StartWorkflow(ctx, workflowVersionID, inputSnapshot)
	if err != nil {
		var inputErr *store.WorkflowRunInputError
		if errors.As(err, &inputErr) {
			writeError(w, http.StatusUnprocessableEntity, inputErr.Error())
			return
		}
		var validationErr *store.WorkflowValidationError
		if errors.As(err, &validationErr) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": validationErr.Error(), "issues": validationErr.Issues})
			return
		}
		writeStoreError(w, err, "could not start workflow run")
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

func (s *Server) getWorkflowRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow run id")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.GetWorkflowRun(ctx, id)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "workflow run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read workflow run")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
