package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

// RegisterScheduleRoutes registers the public schedule endpoints. The caller must wrap
// all routes in the existing public authentication middleware.
func RegisterScheduleRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("POST /api/v1/schedules", s.public(http.HandlerFunc(s.createSchedule)))
	mux.Handle("GET /api/v1/schedules", s.public(http.HandlerFunc(s.listSchedules)))
	mux.Handle("GET /api/v1/schedules/{id}/occurrences", s.public(http.HandlerFunc(s.listScheduleOccurrences)))
	mux.Handle("POST /api/v1/schedules/{id}/enabled", s.public(http.HandlerFunc(s.setScheduleEnabled)))
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	var input store.ScheduleInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	item, err := s.Store.CreateSchedule(ctx, input)
	if err != nil {
		if errors.Is(err, store.ErrInvalidSchedule) {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		var validation *store.WorkflowValidationError
		if errors.As(err, &validation) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": validation.Error(), "issues": validation.Issues})
			return
		}
		writeStoreError(w, err, "could not create schedule")
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListSchedules(ctx, limit)
	if err != nil {
		writeStoreError(w, err, "could not list schedules")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) listScheduleOccurrences(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	limit := queryInt(r, "limit", 50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListScheduledOccurrences(ctx, id, limit)
	if err != nil {
		writeStoreError(w, err, "could not list schedule occurrences")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) setScheduleEnabled(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decode(r, &input); err != nil || input.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	item, err := s.Store.SetScheduleEnabled(ctx, id, *input.Enabled)
	if err != nil {
		if errors.Is(err, store.ErrScheduleExhausted) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeStoreError(w, err, "could not update schedule")
		return
	}
	writeJSON(w, http.StatusOK, item)
}
