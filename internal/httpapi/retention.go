package httpapi

import (
	"net/http"
	"time"

	"github.com/intervalis/intervalis/internal/store"
)

func RegisterRetentionRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/system/retention", s.public(s.adminOnly(http.HandlerFunc(s.getRetentionPolicy))))
	mux.Handle("PUT /api/v1/system/retention", s.public(s.adminOnly(http.HandlerFunc(s.setRetentionPolicy))))
	mux.Handle("POST /api/v1/system/retention/preview", s.public(s.adminOnly(http.HandlerFunc(s.previewRetention))))
}

func (s *Server) getRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	policy, err := s.Store.GetRetentionPolicy(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not load retention policy")
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

func (s *Server) setRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ExecutionHistoryDays int `json:"execution_history_days"`
		ArtifactDays         int `json:"artifact_days"`
	}
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "valid execution_history_days and artifact_days are required")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	policy, err := s.Store.SetRetentionPolicy(ctx, actor.ID, input.ExecutionHistoryDays, input.ArtifactDays)
	if err == store.ErrInvalidRetentionPolicy {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update retention policy")
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

func (s *Server) previewRetention(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	preview, err := s.Store.PreviewRetention(ctx, time.Now())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not preview retention policy")
		return
	}
	writeJSON(w, http.StatusOK, preview)
}
