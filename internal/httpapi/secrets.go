package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RegisterSecretRoutes adds workspace editor routes for reusable connections and encrypted
// secret metadata. Secret values are accepted only by PUT and are never returned.
func RegisterSecretRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/connections", s.workspaceSelected(http.HandlerFunc(s.listConnections)))
	mux.Handle("POST /api/v1/connections", s.workspaceEditor(http.HandlerFunc(s.createConnection)))
	mux.Handle("PATCH /api/v1/connections/{id}", s.workspaceEditor(http.HandlerFunc(s.setConnectionEnabled)))
	mux.Handle("GET /api/v1/connections/{id}/secrets", s.workspaceSelected(http.HandlerFunc(s.listConnectionSecrets)))
	mux.Handle("PUT /api/v1/connections/{id}/secrets/{name}", s.workspaceEditor(http.HandlerFunc(s.putConnectionSecret)))
	mux.Handle("PATCH /api/v1/connections/{id}/secrets/{name}", s.workspaceEditor(http.HandlerFunc(s.setConnectionSecretEnabled)))
}

func (s *Server) createConnection(w http.ResponseWriter, r *http.Request) {
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input store.ConnectionInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	result, err := s.Store.CreateWorkspaceConnection(ctx, actor.ID, input)
	if err != nil {
		writeConnectionError(w, err, "could not create connection")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"connection": result})
}

func (s *Server) listConnections(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListWorkspaceConnections(ctx, queryInt(r, "limit", 50))
	if err != nil {
		writeConnectionError(w, err, "could not list connections")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) setConnectionEnabled(w http.ResponseWriter, r *http.Request) {
	id, ok := parseConnectionID(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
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
	result, err := s.Store.SetWorkspaceConnectionEnabled(ctx, actor.ID, id, *input.Enabled)
	if err != nil {
		writeConnectionError(w, err, "could not update connection")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connection": result})
}

func (s *Server) listConnectionSecrets(w http.ResponseWriter, r *http.Request) {
	id, ok := parseConnectionID(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListWorkspaceSecrets(ctx, id)
	if err != nil {
		writeConnectionError(w, err, "could not list connection secrets")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) putConnectionSecret(w http.ResponseWriter, r *http.Request) {
	id, ok := parseConnectionID(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if len(s.Config.SecretEncryptionKey) != 32 {
		writeError(w, http.StatusServiceUnavailable, "secret encryption is not configured on Core")
		return
	}
	var input struct {
		Value string `json:"value"`
	}
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	result, err := s.Store.PutWorkspaceSecret(ctx, actor.ID, id, r.PathValue("name"), input.Value, s.Config.SecretEncryptionKey)
	if err != nil {
		writeConnectionError(w, err, "could not save secret")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": result})
}

func (s *Server) setConnectionSecretEnabled(w http.ResponseWriter, r *http.Request) {
	id, ok := parseConnectionID(w, r)
	if !ok {
		return
	}
	actor, ok := currentUser(r)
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
	result, err := s.Store.SetWorkspaceSecretEnabled(ctx, actor.ID, id, r.PathValue("name"), *input.Enabled)
	if err != nil {
		writeConnectionError(w, err, "could not update secret")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": result})
}

func parseConnectionID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid connection id")
		return uuid.Nil, false
	}
	return id, true
}

func writeConnectionError(w http.ResponseWriter, err error, generic string) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "connection or secret not found")
	case errors.Is(err, store.ErrInvalidSecret):
		writeError(w, http.StatusBadRequest, "secret name or value is invalid")
	case errors.Is(err, store.ErrSecretEncryptionKey):
		writeError(w, http.StatusServiceUnavailable, "secret encryption is not configured on Core")
	case errors.Is(err, store.ErrSecretDisabled):
		writeError(w, http.StatusConflict, "connection is disabled")
	default:
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "a connection with that name already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, generic)
	}
}
