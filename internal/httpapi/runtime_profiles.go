package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
)

func RegisterRuntimeProfileRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("GET /api/v1/runtime-profiles", s.public(http.HandlerFunc(s.listRuntimeProfiles)))
	mux.Handle("GET /api/v1/runtime-registries", s.public(s.adminOnly(http.HandlerFunc(s.listRuntimeRegistries))))
	mux.Handle("POST /api/v1/runtime-profiles", s.public(s.adminOnly(http.HandlerFunc(s.createRuntimeProfile))))
	mux.Handle("POST /api/v1/runtime-profiles/{id}/versions", s.public(s.adminOnly(http.HandlerFunc(s.createRuntimeProfileVersion))))
	mux.Handle("PATCH /api/v1/runtime-profiles/{id}", s.public(s.adminOnly(http.HandlerFunc(s.updateRuntimeProfile))))
}

func (s *Server) listRuntimeRegistries(w http.ResponseWriter, r *http.Request) {
	registries := s.Config.TrustedRegistries
	if len(registries) == 0 {
		for _, image := range s.Config.AllowedImages {
			registry := config.ImageRegistry(image)
			found := false
			for _, existing := range registries {
				if existing == registry {
					found = true
					break
				}
			}
			if !found {
				registries = append(registries, registry)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string][]string{"items": registries})
}

func (s *Server) listRuntimeProfiles(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListRuntimeProfiles(ctx, user.Role == "admin")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list runtime profiles")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createRuntimeProfile(w http.ResponseWriter, r *http.Request) {
	var input store.RuntimeProfileInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	if !s.allowedRuntimeProfileImage(input.Image) {
		writeError(w, http.StatusBadRequest, "image must be digest-pinned and hosted by a trusted registry")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	profile, err := s.Store.CreateRuntimeProfile(ctx, actor.ID, input)
	if err != nil {
		writeRuntimeProfileError(w, err, "could not create runtime profile")
		return
	}
	writeJSON(w, http.StatusCreated, profile)
}

func (s *Server) createRuntimeProfileVersion(w http.ResponseWriter, r *http.Request) {
	profileID, ok := runtimeProfilePathID(w, r)
	if !ok {
		return
	}
	var input store.RuntimeProfileInput
	if err := decode(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	if !s.allowedRuntimeProfileImage(input.Image) {
		writeError(w, http.StatusBadRequest, "image must be digest-pinned and hosted by a trusted registry")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	version, err := s.Store.AddRuntimeProfileVersion(ctx, actor.ID, profileID, input)
	if err != nil {
		writeRuntimeProfileError(w, err, "could not create runtime profile version")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"version": version})
}

func (s *Server) updateRuntimeProfile(w http.ResponseWriter, r *http.Request) {
	profileID, ok := runtimeProfilePathID(w, r)
	if !ok {
		return
	}
	var input struct {
		Name   *string `json:"name"`
		Active *bool   `json:"active"`
	}
	if err := decode(r, &input); err != nil || input.Name == nil && input.Active == nil {
		writeError(w, http.StatusBadRequest, "name or active is required")
		return
	}
	actor, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	if input.Name != nil {
		profile, err := s.Store.RenameRuntimeProfile(ctx, actor.ID, profileID, *input.Name)
		if err != nil {
			writeRuntimeProfileError(w, err, "could not update runtime profile")
			return
		}
		if input.Active == nil {
			writeJSON(w, http.StatusOK, profile)
			return
		}
	}
	if input.Active != nil {
		profile, err := s.Store.SetRuntimeProfileActive(ctx, actor.ID, profileID, *input.Active)
		if err != nil {
			writeRuntimeProfileError(w, err, "could not update runtime profile")
			return
		}
		writeJSON(w, http.StatusOK, profile)
		return
	}
}

func (s *Server) allowedRuntimeProfileImage(image string) bool {
	image = strings.TrimSpace(image)
	registries := s.Config.TrustedRegistries
	if len(registries) == 0 {
		for _, allowed := range s.Config.AllowedImages {
			registry := config.ImageRegistry(allowed)
			found := false
			for _, existing := range registries {
				if existing == registry {
					found = true
					break
				}
			}
			if !found {
				registries = append(registries, registry)
			}
		}
	}
	return config.ImageInTrustedRegistry(image, registries)
}

func runtimeProfilePathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid runtime profile id")
		return uuid.Nil, false
	}
	return id, true
}

func writeRuntimeProfileError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, store.ErrInvalidRuntimeProfile):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrInactiveRuntimeProfile):
		writeError(w, http.StatusConflict, err.Error())
	case store.IsNoRows(err):
		writeError(w, http.StatusNotFound, "runtime profile not found")
	default:
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "runtime_profiles_name_lower_uq" {
			writeError(w, http.StatusConflict, "a runtime profile with that name already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, fallback)
	}
}
