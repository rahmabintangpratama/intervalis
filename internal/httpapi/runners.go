package httpapi

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
)

var runnerIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func validRunnerName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 120 {
		return false
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func RegisterRunnerAdminRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/system/runners", s.public(s.adminOnly(http.HandlerFunc(s.listRegisteredRunners))))
	mux.Handle("POST /api/v1/system/runners", s.public(s.adminOnly(http.HandlerFunc(s.createRegisteredRunner))))
	mux.Handle("POST /api/v1/system/runners/{id}/revoke", s.public(s.adminOnly(http.HandlerFunc(s.revokeRegisteredRunner))))
	mux.Handle("POST /api/v1/system/runners/{id}/rotate-token", s.public(s.adminOnly(http.HandlerFunc(s.rotateRegisteredRunnerToken))))
}

func (s *Server) listRegisteredRunners(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListRunners(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list runners")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "bootstrap_runner_id": s.Config.RunnerID})
}

func (s *Server) createRegisteredRunner(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := decode(r, &input); err != nil || !runnerIDPattern.MatchString(input.ID) || !validRunnerName(input.Name) {
		writeError(w, http.StatusBadRequest, "runner id and name are required; ids must be 1–64 letters, digits, dots, underscores, or hyphens")
		return
	}
	if input.ID == s.Config.RunnerID {
		writeError(w, http.StatusConflict, "runner id is reserved for the configured bootstrap runner")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	runner, token, err := s.Store.CreateRunner(ctx, actor.ID, input.ID, input.Name)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "runner id is already registered")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not register runner")
		return
	}
	setNoStore(w)
	writeJSON(w, http.StatusCreated, map[string]any{"runner": runner, "token": token})
}

func (s *Server) revokeRegisteredRunner(w http.ResponseWriter, r *http.Request) {
	runnerID, ok := registeredRunnerPathID(w, r)
	if !ok {
		return
	}
	if runnerID == s.Config.RunnerID {
		writeError(w, http.StatusConflict, "the configured bootstrap runner must be disabled through its deployment configuration")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	runner, err := s.Store.RevokeRunner(ctx, actor.ID, runnerID)
	if errors.Is(err, store.ErrRunnerNotFound) {
		writeError(w, http.StatusNotFound, "runner not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not revoke runner")
		return
	}
	writeJSON(w, http.StatusOK, runner)
}

func (s *Server) rotateRegisteredRunnerToken(w http.ResponseWriter, r *http.Request) {
	runnerID, ok := registeredRunnerPathID(w, r)
	if !ok {
		return
	}
	if runnerID == s.Config.RunnerID {
		writeError(w, http.StatusConflict, "the configured bootstrap runner token must be rotated through its deployment configuration")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	runner, token, err := s.Store.RotateRunnerToken(ctx, actor.ID, runnerID)
	if errors.Is(err, store.ErrRunnerNotFound) {
		writeError(w, http.StatusNotFound, "enabled runner not found")
		return
	}
	if errors.Is(err, store.ErrRunnerDisabled) {
		writeError(w, http.StatusConflict, "disabled runner cannot rotate its token")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not rotate runner token")
		return
	}
	setNoStore(w)
	writeJSON(w, http.StatusOK, map[string]any{"runner": runner, "token": token})
}

func registeredRunnerPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	runnerID := r.PathValue("id")
	if !runnerIDPattern.MatchString(runnerID) {
		writeError(w, http.StatusBadRequest, "invalid runner id")
		return "", false
	}
	return runnerID, true
}
