package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RegisterWorkflowRoutes registers script/version and workflow/version endpoints on the
// public API mux. The caller must wrap every route with the public authentication middleware.
func RegisterWorkflowRoutes(mux *http.ServeMux, s *Server) {
	RegisterRuntimeProfileRoutes(mux, s)
	mux.Handle("POST /api/v1/scripts", s.workspaceEditor(http.HandlerFunc(s.createScript)))
	mux.Handle("GET /api/v1/scripts", s.workspaceSelected(http.HandlerFunc(s.listScripts)))
	mux.Handle("GET /api/v1/scripts/{id}", s.workspaceSelected(http.HandlerFunc(s.getScript)))
	mux.Handle("POST /api/v1/scripts/{id}/draft", s.workspaceEditor(http.HandlerFunc(s.createScriptDraft)))
	mux.Handle("POST /api/v1/scripts/{id}/versions/{versionID}/draft", s.workspaceEditor(http.HandlerFunc(s.restoreScriptVersionToDraft)))
	mux.Handle("PATCH /api/v1/scripts/{id}/draft", s.workspaceEditor(http.HandlerFunc(s.updateScriptDraft)))
	mux.Handle("POST /api/v1/scripts/{id}/publish", s.workspaceEditor(http.HandlerFunc(s.publishScript)))
	mux.Handle("POST /api/v1/scripts/{id}/test", s.workspaceEditor(http.HandlerFunc(s.testScriptDraft)))

	mux.Handle("POST /api/v1/workflows", s.workspaceEditor(http.HandlerFunc(s.createWorkflow)))
	mux.Handle("GET /api/v1/workflows", s.workspaceSelected(http.HandlerFunc(s.listWorkflows)))
	mux.Handle("GET /api/v1/workflows/{id}", s.workspaceSelected(http.HandlerFunc(s.getWorkflow)))
	mux.Handle("POST /api/v1/workflows/{id}/draft", s.workspaceEditor(http.HandlerFunc(s.createWorkflowDraft)))
	mux.Handle("POST /api/v1/workflows/{id}/versions/{versionID}/draft", s.workspaceEditor(http.HandlerFunc(s.restoreWorkflowVersionToDraft)))
	mux.Handle("PATCH /api/v1/workflows/{id}/draft", s.workspaceEditor(http.HandlerFunc(s.updateWorkflowDraft)))
	mux.Handle("POST /api/v1/workflows/{id}/publish", s.workspaceEditor(http.HandlerFunc(s.publishWorkflow)))
}

func (s *Server) createScript(w http.ResponseWriter, r *http.Request) {
	var input store.ScriptInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	if input.RuntimeProfileVersionID != "" {
		profile, err := s.Store.RuntimeProfileVersionForSelection(ctx, input.RuntimeProfileVersionID)
		if err != nil {
			writeRuntimeProfileError(w, err, "could not validate runtime profile")
			return
		}
		if !s.allowedRuntimeProfileImage(profile.Image) {
			writeError(w, http.StatusBadRequest, "runtime profile image is outside the trusted registry policy")
			return
		}
		input.Runtime = profile.Runtime
		input.Image = profile.Image
	} else if !allowedImage(s.Config.AllowedImages, input.Image) {
		writeError(w, http.StatusBadRequest, "image is not in the administrator allowlist")
		return
	}
	result, err := s.Store.CreateScript(ctx, input)
	if err != nil {
		writeStoreError(w, err, "could not create script")
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func existingDraftHasProfile(ctx context.Context, st *store.Store, scriptID uuid.UUID, profileVersionID string) bool {
	script, err := st.GetScript(ctx, scriptID)
	if err != nil {
		return false
	}
	for _, version := range script.Versions {
		if version.PublishedAt == nil && version.RuntimeProfileVersionID == profileVersionID {
			return true
		}
	}
	return false
}

func (s *Server) listScripts(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListScripts(ctx, limit)
	if err != nil {
		writeStoreError(w, err, "could not list scripts")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getScript(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.GetScript(ctx, id)
	if err != nil {
		writeStoreError(w, err, "could not read script")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) createScriptDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.CreateScriptDraft(ctx, id)
	if err != nil {
		writeStoreError(w, err, "could not create script draft")
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *Server) restoreScriptVersionToDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	sourceVersionID, err := uuid.Parse(r.PathValue("versionID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid script version id")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.CreateScriptDraftFromVersion(ctx, id, sourceVersionID)
	if err != nil {
		writeStoreError(w, err, "could not restore script version to draft")
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *Server) updateScriptDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	var input store.ScriptInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	if input.RuntimeProfileVersionID != "" {
		profile, err := s.Store.RuntimeProfileVersionForSelection(ctx, input.RuntimeProfileVersionID)
		if errors.Is(err, store.ErrInactiveRuntimeProfile) {
			// Allow source edits to retain an exact version already pinned by
			// this draft. New selections still require an active profile, and
			// PublishScript independently rejects inactive profile versions.
			if existingDraftHasProfile(ctx, s.Store, id, input.RuntimeProfileVersionID) {
				profile, err = s.Store.RuntimeProfileVersionForExistingDraft(ctx, input.RuntimeProfileVersionID)
			}
		}
		if err != nil {
			writeRuntimeProfileError(w, err, "could not validate runtime profile")
			return
		}
		if !s.allowedRuntimeProfileImage(profile.Image) {
			writeError(w, http.StatusBadRequest, "runtime profile image is outside the trusted registry policy")
			return
		}
		input.Runtime = profile.Runtime
		input.Image = profile.Image
	} else if !allowedImage(s.Config.AllowedImages, input.Image) {
		writeError(w, http.StatusBadRequest, "image is not in the administrator allowlist")
		return
	}
	result, err := s.Store.UpdateScriptDraft(ctx, id, input)
	if err != nil {
		writeStoreError(w, err, "could not update script draft")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) publishScript(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.PublishScript(ctx, id, s.Config.AllowedImages)
	if err != nil {
		writeStoreError(w, err, "could not publish script")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type scriptDraftTestRequest struct {
	Inputs json.RawMessage `json:"inputs"`
}

func (s *Server) testScriptDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	var req scriptDraftTestRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	attempt, err := s.Store.CreateScriptDraftTest(ctx, id, req.Inputs, s.Config.AllowedImages)
	if errors.Is(err, store.ErrInvalidScriptTestInput) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err, "could not queue script draft test")
		return
	}
	writeJSON(w, http.StatusAccepted, summary(attempt))
}

func (s *Server) createWorkflow(w http.ResponseWriter, r *http.Request) {
	var input store.WorkflowInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.CreateWorkflow(ctx, input)
	if err != nil {
		writeStoreError(w, err, "could not create workflow")
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *Server) listWorkflows(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListWorkflows(ctx, limit)
	if err != nil {
		writeStoreError(w, err, "could not list workflows")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.GetWorkflow(ctx, id)
	if err != nil {
		writeStoreError(w, err, "could not read workflow")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) createWorkflowDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.CreateWorkflowDraft(ctx, id)
	if err != nil {
		writeStoreError(w, err, "could not create workflow draft")
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *Server) restoreWorkflowVersionToDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	sourceVersionID, err := uuid.Parse(r.PathValue("versionID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workflow version id")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.CreateWorkflowDraftFromVersion(ctx, id, sourceVersionID)
	if err != nil {
		writeStoreError(w, err, "could not restore workflow version to draft")
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *Server) updateWorkflowDraft(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	var definition workflow.Definition
	if err := decode(r, &definition); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.UpdateWorkflowDraft(ctx, id, definition)
	if err != nil {
		writeStoreError(w, err, "could not update workflow draft")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) publishWorkflow(w http.ResponseWriter, r *http.Request) {
	id, ok := definitionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.PublishWorkflow(ctx, id)
	if err != nil {
		var validation *store.WorkflowValidationError
		if errors.As(err, &validation) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": validation.Error(), "issues": validation.Issues})
			return
		}
		writeStoreError(w, err, "could not publish workflow")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func definitionID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid definition id")
		return uuid.Nil, false
	}
	return id, true
}

func writeStoreError(w http.ResponseWriter, err error, generic string) {
	if errors.Is(err, store.ErrInactiveRuntimeProfile) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "definition or draft not found")
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			writeError(w, http.StatusConflict, "a definition with that name or draft version already exists")
			return
		case "23514", "22P02", "22023":
			writeError(w, http.StatusBadRequest, "definition violates a data constraint")
			return
		}
	}
	if strings.Contains(err.Error(), "must be ") || strings.Contains(err.Error(), "exceeds ") || strings.Contains(err.Error(), "requires ") || strings.Contains(err.Error(), "allowlist") {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, generic)
}
