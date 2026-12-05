package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
)

type createUserRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

type updateUserRequest struct {
	Role     *string `json:"role,omitempty"`
	Active   *bool   `json:"is_active,omitempty"`
	Password *string `json:"password,omitempty"`
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	users, err := s.Store.ListUsers(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list users")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": users})
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var req createUserRequest
	if err := decode(r, &req); err != nil || !validEmail(req.Email) || !validNewPassword(req.Password) || !validManagedRole(req.Role) {
		writeError(w, http.StatusBadRequest, "provide a valid email, a password of at least 12 characters, and a valid role")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	hash, err := hashPassword(ctx, req.Password)
	if err != nil {
		if errors.Is(err, errPasswordCapacity) || ctx.Err() != nil {
			writeError(w, http.StatusServiceUnavailable, "authentication capacity is busy")
		} else {
			writeError(w, http.StatusInternalServerError, "could not create user credentials")
		}
		return
	}
	user, err := s.Store.CreateManagedUser(ctx, actor.ID, normalizeEmail(req.Email), hash, req.Role)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "a user with this email already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not create user")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": user})
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	targetID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var req updateUserRequest
	if err := decode(r, &req); err != nil || (req.Role == nil && req.Active == nil && req.Password == nil) {
		writeError(w, http.StatusBadRequest, "provide at least one user change")
		return
	}
	if req.Role != nil && !validManagedRole(*req.Role) {
		writeError(w, http.StatusBadRequest, "invalid role")
		return
	}
	if req.Password != nil && !validNewPassword(*req.Password) {
		writeError(w, http.StatusBadRequest, "password must contain at least 12 characters")
		return
	}
	if actor.ID == targetID && ((req.Role != nil && *req.Role != "admin") || (req.Active != nil && !*req.Active)) {
		writeError(w, http.StatusConflict, "you cannot demote or deactivate your own account")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	var passwordHash *string
	if req.Password != nil {
		hash, hashErr := hashPassword(ctx, *req.Password)
		if hashErr != nil {
			if errors.Is(hashErr, errPasswordCapacity) || ctx.Err() != nil {
				writeError(w, http.StatusServiceUnavailable, "authentication capacity is busy")
			} else {
				writeError(w, http.StatusInternalServerError, "could not update user credentials")
			}
			return
		}
		passwordHash = &hash
	}
	user, err := s.Store.UpdateManagedUser(ctx, actor.ID, targetID, req.Role, req.Active, passwordHash)
	if errors.Is(err, store.ErrLastAdmin) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update user")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (s *Server) listAuditEvents(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 200 {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and 200")
			return
		}
		limit = value
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	events, err := s.Store.ListAuditEvents(ctx, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list audit events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

func (s *Server) listWorkspaceAuditEvents(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 50)
	if limit < 1 || limit > 200 {
		writeError(w, http.StatusBadRequest, "limit must be between 1 and 200")
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(query) > 120 {
		writeError(w, http.StatusBadRequest, "search query must be at most 120 characters")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	events, err := s.Store.SearchWorkspaceAuditEvents(ctx, limit, query)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list workspace audit events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

func validManagedRole(role string) bool {
	return role == "admin" || role == "operator" || role == "viewer"
}
