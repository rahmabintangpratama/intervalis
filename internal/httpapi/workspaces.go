package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

func RegisterWorkspaceRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/workspaces", s.public(http.HandlerFunc(s.listWorkspaces)))
	mux.Handle("POST /api/v1/workspaces", s.public(http.HandlerFunc(s.createWorkspace)))
	mux.Handle("PUT /api/v1/workspaces/{id}", s.public(http.HandlerFunc(s.renameWorkspace)))
	mux.Handle("DELETE /api/v1/workspaces/{id}", s.public(http.HandlerFunc(s.deleteWorkspace)))
	mux.Handle("POST /api/v1/workspaces/{id}/members", s.public(http.HandlerFunc(s.addWorkspaceMember)))
	mux.Handle("GET /api/v1/workspaces/{id}/members", s.public(http.HandlerFunc(s.listWorkspaceMembers)))
	mux.Handle("PUT /api/v1/workspaces/{id}/members/{user_id}", s.public(http.HandlerFunc(s.setWorkspaceMember)))
	mux.Handle("DELETE /api/v1/workspaces/{id}/members/{user_id}", s.public(http.HandlerFunc(s.removeWorkspaceMember)))
}

func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := parseWorkspacePath(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	err := s.Store.DeleteWorkspace(ctx, workspaceID, actor.ID, actor.Role == "admin")
	switch {
	case errors.Is(err, store.ErrWorkspaceAccess):
		writeError(w, http.StatusNotFound, "workspace not found")
	case errors.Is(err, store.ErrWorkspaceOwnerRequired):
		writeError(w, http.StatusForbidden, "workspace owner permission required")
	case errors.Is(err, store.ErrWorkspaceNotEmpty):
		writeError(w, http.StatusConflict, "workspace must have no scripts, workflows, schedules, runs, connections, secrets, or artifacts before it can be deleted")
	case errors.Is(err, store.ErrDefaultWorkspace):
		writeError(w, http.StatusConflict, "the default workspace cannot be deleted")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not delete workspace")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) renameWorkspace(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := parseWorkspacePath(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "a workspace name is required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	access, err := s.Store.WorkspaceAccess(ctx, workspaceID, actor.ID, actor.Role == "admin")
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not validate workspace access")
		return
	}
	if actor.Role != "admin" && access.Role != "owner" {
		writeError(w, http.StatusForbidden, "workspace owner permission required")
		return
	}
	workspace, err := s.Store.RenameWorkspace(ctx, workspaceID, actor.ID, input.Name, actor.Role == "admin")
	if errors.Is(err, store.ErrInvalidWorkspaceName) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if errors.Is(err, store.ErrWorkspaceAccess) {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if errors.Is(err, store.ErrWorkspaceOwnerRequired) {
		writeError(w, http.StatusForbidden, "workspace owner permission required")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not rename workspace")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspace": workspace})
}

func (s *Server) addWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := parseWorkspacePath(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := decode(r, &input); err != nil || input.Role != "owner" && input.Role != "editor" && input.Role != "viewer" {
		writeError(w, http.StatusBadRequest, "email and a valid workspace role are required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	workspace, err := s.Store.WorkspaceAccess(ctx, workspaceID, actor.ID, actor.Role == "admin")
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not validate workspace access")
		return
	}
	if actor.Role != "admin" && workspace.Role != "owner" {
		writeError(w, http.StatusForbidden, "workspace owner permission required")
		return
	}
	userID, err := s.Store.FindActiveUserIDByEmail(ctx, input.Email)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "active user not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not find active user")
		return
	}
	err = s.Store.SetWorkspaceMember(ctx, workspaceID, actor.ID, userID, &input.Role, false, actor.Role == "admin")
	if errors.Is(err, store.ErrWorkspaceAccess) {
		writeError(w, http.StatusForbidden, "workspace owner permission required")
		return
	}
	if errors.Is(err, store.ErrLastWorkspaceOwner) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not add workspace member")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListWorkspaces(ctx, user.ID, user.Role == "admin")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list workspaces")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createWorkspace(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	workspace, err := s.Store.CreateWorkspace(ctx, user.ID, input.Name)
	if errors.Is(err, store.ErrInvalidWorkspaceName) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create workspace")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"workspace": workspace})
}

func (s *Server) listWorkspaceMembers(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := parseWorkspacePath(w, r)
	if !ok {
		return
	}
	user, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	if _, err := s.Store.WorkspaceAccess(ctx, workspaceID, user.ID, user.Role == "admin"); err != nil {
		if store.IsNoRows(err) {
			writeError(w, http.StatusNotFound, "workspace not found")
		} else {
			writeError(w, http.StatusServiceUnavailable, "could not validate workspace access")
		}
		return
	}
	items, err := s.Store.ListWorkspaceMembers(ctx, workspaceID, user.ID, user.Role == "admin")
	if errors.Is(err, store.ErrWorkspaceAccess) {
		writeError(w, http.StatusForbidden, "workspace owner permission required")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list workspace members")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) setWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	s.changeWorkspaceMember(w, r, false)
}

func (s *Server) removeWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	s.changeWorkspaceMember(w, r, true)
}

func (s *Server) changeWorkspaceMember(w http.ResponseWriter, r *http.Request, remove bool) {
	workspaceID, ok := parseWorkspacePath(w, r)
	if !ok {
		return
	}
	userID, err := uuid.Parse(r.PathValue("user_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var role *string
	if !remove {
		var input struct {
			Role string `json:"role"`
		}
		if err := decode(r, &input); err != nil || !validWorkspaceRole(input.Role) {
			writeError(w, http.StatusBadRequest, "role must be owner, editor, or viewer")
			return
		}
		role = &input.Role
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	err = s.Store.SetWorkspaceMember(ctx, workspaceID, actor.ID, userID, role, remove, actor.Role == "admin")
	if errors.Is(err, store.ErrWorkspaceAccess) {
		writeError(w, http.StatusForbidden, "workspace owner permission required")
		return
	}
	if errors.Is(err, store.ErrLastWorkspaceOwner) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "workspace or user not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update workspace membership")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseWorkspacePath(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workspace id")
		return uuid.Nil, false
	}
	return id, true
}

func validWorkspaceRole(role string) bool {
	return role == "owner" || role == "editor" || role == "viewer"
}
