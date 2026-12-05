package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/scheduler"
	"github.com/intervalis/intervalis/internal/store"
)

// RegisterScheduleRoutes registers the public schedule endpoints. The caller must wrap
// all routes in the existing public authentication middleware.
func RegisterScheduleRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("POST /api/v1/schedules", s.workspaceEditor(http.HandlerFunc(s.createSchedule)))
	mux.Handle("POST /api/v1/schedules/preview", s.workspaceSelected(http.HandlerFunc(s.previewSchedule)))
	mux.Handle("GET /api/v1/schedules", s.workspaceSelected(http.HandlerFunc(s.listSchedules)))
	mux.Handle("GET /api/v1/schedules/{id}/occurrences", s.workspaceSelected(http.HandlerFunc(s.listScheduleOccurrences)))
	mux.Handle("PUT /api/v1/schedules/{id}", s.workspaceEditor(http.HandlerFunc(s.updateSchedule)))
	mux.Handle("GET /api/v1/schedules/{id}/revisions", s.workspaceSelected(http.HandlerFunc(s.listScheduleRevisions)))
	mux.Handle("POST /api/v1/schedules/{id}/enabled", s.workspaceEditor(http.HandlerFunc(s.setScheduleEnabled)))
	mux.Handle("POST /api/v1/schedules/{id}/backfill", s.workspaceEditor(http.HandlerFunc(s.backfillSchedule)))
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input store.ScheduleInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	item, err := s.Store.UpdateSchedule(ctx, id, actor.ID, input)
	if err != nil {
		if errors.Is(err, store.ErrScheduleDue) {
			writeError(w, http.StatusConflict, "This schedule has a due occurrence waiting for the scheduler. Wait for it to be recorded, then edit the schedule so the occurrence is not skipped.")
			return
		}
		if errors.Is(err, store.ErrScheduleExhausted) {
			writeError(w, http.StatusConflict, "This schedule has no future occurrence. Pause it before changing it, or choose a future start time.")
			return
		}
		if store.IsNoRows(err) {
			writeError(w, http.StatusNotFound, "schedule not found")
			return
		}
		if errors.Is(err, store.ErrInvalidSchedule) {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		var validation *store.WorkflowValidationError
		if errors.As(err, &validation) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": validation.Error(), "issues": validation.Issues})
			return
		}
		writeStoreError(w, err, "could not update schedule")
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) listScheduleRevisions(w http.ResponseWriter, r *http.Request) {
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
	items, err := s.Store.ListScheduleRevisions(ctx, id, limit)
	if err != nil {
		writeStoreError(w, err, "could not list schedule revisions")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type schedulePreviewRequest struct {
	Kind            string     `json:"kind"`
	CronExpression  string     `json:"cron_expression"`
	IntervalSeconds int        `json:"interval_seconds"`
	Timezone        string     `json:"timezone"`
	ExcludedDates   []string   `json:"excluded_dates"`
	StartsAt        time.Time  `json:"starts_at"`
	OnceAt          *time.Time `json:"once_at"`
	Count           int        `json:"count"`
}

type scheduleBackfillRequest struct {
	From    time.Time `json:"from"`
	Through time.Time `json:"through"`
	Limit   int       `json:"limit"`
}

func (s *Server) backfillSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input scheduleBackfillRequest
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	if input.Limit == 0 {
		input.Limit = 100
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	result, err := s.Store.BackfillSchedule(ctx, id, actor.ID, input.From, input.Through, input.Limit)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	if errors.Is(err, store.ErrInvalidBackfill) {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if errors.Is(err, store.ErrBackfillLimitExceeded) {
		writeError(w, http.StatusUnprocessableEntity, "the selected range exceeds the requested occurrence limit; narrow the range or increase the limit up to 100")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not backfill schedule")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) previewSchedule(w http.ResponseWriter, r *http.Request) {
	var input schedulePreviewRequest
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	// Reject out-of-range seconds before converting to time.Duration.
	if input.IntervalSeconds < 0 || input.IntervalSeconds > 365*24*60*60 {
		writeError(w, http.StatusUnprocessableEntity, "interval_seconds must be between 0 and 31536000")
		return
	}
	if input.Count == 0 {
		input.Count = 5
	}
	spec := scheduler.Spec{
		Kind: scheduler.Kind(input.Kind), CronExpression: input.CronExpression,
		Interval: time.Duration(input.IntervalSeconds) * time.Second,
		Timezone: input.Timezone, ExcludedDates: input.ExcludedDates, StartsAt: input.StartsAt, OnceAt: input.OnceAt,
		MisfirePolicy: scheduler.MisfireCatchUp, CatchupLimit: 3,
		OverlapPolicy: scheduler.OverlapForbid, MaxConcurrent: 1,
	}
	items, err := scheduler.PreviewOccurrencesWithExclusions(spec, input.Count)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input store.ScheduleInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	item, err := s.Store.CreateScheduleWithActor(ctx, actor.ID, input)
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
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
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
	item, err := s.Store.SetScheduleEnabledByActor(ctx, id, actor.ID, *input.Enabled)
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
