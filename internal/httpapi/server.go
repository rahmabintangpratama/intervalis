package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/store"
)

type Server struct {
	Store            *store.Store
	Config           config.Config
	resourceStatusMu sync.RWMutex
	resourceStatus   *runnerResourceStatus
}

func currentUser(r *http.Request) (store.AuthUser, bool) {
	user, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	return user, ok
}

type runnerIdentityContextKey struct{}

func currentRunnerID(r *http.Request) (string, bool) {
	id, ok := r.Context().Value(runnerIdentityContextKey{}).(string)
	return id, ok && id != ""
}

type createRequest struct {
	Image             string `json:"image"`
	Script            string `json:"script"`
	TimeoutSeconds    int    `json:"timeout_seconds"`
	UnlimitedDuration bool   `json:"unlimited_duration"`
}
type completionRequest struct {
	RunnerID      string                  `json:"runner_id"`
	FencingToken  int64                   `json:"fencing_token"`
	State         string                  `json:"state"`
	ExitCode      *int                    `json:"exit_code"`
	Logs          string                  `json:"logs"`
	Error         string                  `json:"error"`
	Outputs       json.RawMessage         `json:"outputs,omitempty"`
	ObservedUsage *resource.ObservedUsage `json:"observed_usage,omitempty"`
}
type heartbeatRequest struct {
	RunnerID     string `json:"runner_id"`
	FencingToken int64  `json:"fencing_token"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /api/v1/auth/status", s.authStatus)
	mux.HandleFunc("POST /api/v1/auth/setup", s.authSetup)
	mux.HandleFunc("POST /api/v1/auth/login", s.authLogin)
	mux.Handle("POST /api/v1/auth/logout", s.public(http.HandlerFunc(s.authLogout)))
	mux.Handle("GET /api/v1/auth/me", s.public(http.HandlerFunc(s.authMe)))
	RegisterWorkspaceRoutes(mux, s)
	mux.Handle("GET /api/v1/users", s.public(s.adminOnly(http.HandlerFunc(s.listUsers))))
	mux.Handle("POST /api/v1/users", s.public(s.adminOnly(http.HandlerFunc(s.createUser))))
	mux.Handle("PATCH /api/v1/users/{id}", s.public(s.adminOnly(http.HandlerFunc(s.updateUser))))
	mux.Handle("GET /api/v1/audit-events", s.public(s.adminOnly(http.HandlerFunc(s.listAuditEvents))))
	mux.Handle("GET /api/v1/workspace/audit-events", s.workspaceSelected(http.HandlerFunc(s.listWorkspaceAuditEvents)))
	mux.Handle("POST /api/v1/runs", s.workspaceEditor(http.HandlerFunc(s.createRun)))
	mux.Handle("POST /api/v1/runs/{id}/cancel", s.workspaceEditor(http.HandlerFunc(s.cancelRun)))
	mux.Handle("GET /api/v1/runtime-images", s.public(http.HandlerFunc(s.runtimeImages)))
	mux.Handle("GET /api/v1/runs", s.workspaceSelected(http.HandlerFunc(s.listRuns)))
	mux.Handle("GET /api/v1/runs/{id}", s.workspaceSelected(http.HandlerFunc(s.getRun)))
	RegisterWorkflowRoutes(mux, s)
	RegisterWorkflowRunRoutes(mux, s)
	mux.Handle("GET /api/v1/workflow-runs", s.workspaceSelected(http.HandlerFunc(s.listWorkflowHistory)))
	RegisterRecoveryRoutes(mux, s)
	RegisterScheduleRoutes(mux, s)
	RegisterSecretRoutes(mux, s)
	RegisterArtifactRoutes(mux, s)
	RegisterRetentionRoutes(mux, s)
	RegisterUsageRoutes(mux, s)
	RegisterResourcePolicyRoutes(mux, s)
	RegisterRunnerAdminRoutes(mux, s)
	mux.Handle("GET /api/v1/system/resources", s.public(http.HandlerFunc(s.getResourceStatus)))
	mux.Handle("GET /internal/v1/status", s.runner(http.HandlerFunc(s.runnerStatus)))
	mux.Handle("POST /internal/v1/claim", s.runner(http.HandlerFunc(s.claim)))
	mux.Handle("POST /internal/v1/resource-status", s.runner(http.HandlerFunc(s.reportResourceStatus)))
	mux.Handle("POST /internal/v1/attempts/{id}/heartbeat", s.runner(http.HandlerFunc(s.heartbeat)))
	mux.Handle("POST /internal/v1/attempts/{id}/ownership", s.runner(http.HandlerFunc(s.ownership)))
	mux.Handle("POST /internal/v1/attempts/{id}/complete", s.runner(http.HandlerFunc(s.complete)))
	if s.Config.UIDir != "" {
		files := http.FileServer(http.Dir(s.Config.UIDir))
		mux.Handle("GET /", spaFiles(s.Config.UIDir, files))
	}
	return requestLimits(mux)
}

func spaFiles(dir string, files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/internal/") {
			http.NotFound(w, r)
			return
		}
		clean := strings.TrimPrefix(filepath.Clean("/"+r.URL.Path), "/")
		if clean != "." {
			if info, err := os.Stat(filepath.Join(dir, clean)); err == nil && !info.IsDir() {
				files.ServeHTTP(w, r)
				return
			}
		}
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
}

func requestLimits(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		maxBody := int64(256 * 1024)
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/internal/v1/attempts/") && strings.HasSuffix(r.URL.Path, "/artifacts") {
			maxBody = 16*1024*1024 + 1
		}
		if r.ContentLength > maxBody {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) public(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setNoStore(w)
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || cookie.Value == "" {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if s.Store == nil {
			writeError(w, http.StatusServiceUnavailable, "authentication store is unavailable")
			return
		}
		ctx, cancel := httpTimeout(r, 3*time.Second)
		defer cancel()
		session, err := s.Store.GetSession(ctx, auth.HashToken(cookie.Value))
		if err != nil {
			if !store.IsNoRows(err) {
				writeError(w, http.StatusServiceUnavailable, "could not validate session")
				return
			}
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if isUnsafeMethod(r.Method) {
			if !s.validOrigin(r) {
				writeError(w, http.StatusForbidden, "request origin is not allowed")
				return
			}
			csrfCookie, cookieErr := r.Cookie(csrfCookieName)
			csrfHeader := r.Header.Get(csrfHeaderName)
			if cookieErr != nil || csrfHeader == "" || !constantStringEqual(csrfCookie.Value, csrfHeader) ||
				!constantStringEqual(auth.HashToken(csrfHeader), session.CSRFHash) {
				writeError(w, http.StatusForbidden, "valid CSRF token required")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authUserContextKey{}, session.User)))
	})
}

func (s *Server) operatorOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
		if !ok || (user.Role != "admin" && user.Role != "operator") {
			writeError(w, http.StatusForbidden, "operator role required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) workspaceSelected(next http.Handler) http.Handler {
	return s.public(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := currentUser(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		workspaceID, err := uuid.Parse(r.Header.Get("X-Intervalis-Workspace-ID"))
		if err != nil {
			writeError(w, http.StatusPreconditionRequired, "select a workspace")
			return
		}
		ctx, cancel := httpTimeout(r, 3*time.Second)
		defer cancel()
		workspace, err := s.Store.WorkspaceAccess(ctx, workspaceID, user.ID, user.Role == "admin")
		if store.IsNoRows(err) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "could not validate workspace access")
			return
		}
		next.ServeHTTP(w, r.WithContext(store.WithWorkspace(r.Context(), workspace)))
	}))
}

func (s *Server) workspaceEditor(next http.Handler) http.Handler {
	return s.workspaceSelected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workspace, ok := store.WorkspaceFromContext(r.Context())
		if !ok || (workspace.Role != "owner" && workspace.Role != "editor") {
			writeError(w, http.StatusForbidden, "workspace editor permission required")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

func (s *Server) adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
		if !ok || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "administrator role required")
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (s *Server) runner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		got, hasPrefix := strings.CutPrefix(authorization, "Bearer ")
		if !hasPrefix || got == "" || len(got) > 256 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var runnerID string
		bootstrapToken := s.Config.RunnerToken
		if bootstrapToken != "" && len(got) == len(bootstrapToken) && subtle.ConstantTimeCompare([]byte(got), []byte(bootstrapToken)) == 1 {
			runnerID = s.Config.RunnerID
		} else {
			if s.Store == nil {
				writeError(w, http.StatusServiceUnavailable, "runner registry is unavailable")
				return
			}
			ctx, cancel := httpTimeout(r, 3*time.Second)
			defer cancel()
			id, err := s.Store.AuthenticateRunner(ctx, auth.HashToken(got))
			if errors.Is(err, store.ErrRunnerNotFound) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "could not authenticate runner")
				return
			}
			runnerID = id
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), runnerIdentityContextKey{}, runnerID)))
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := httpTimeout(r, 2*time.Second)
	defer cancel()
	if err := s.Store.Pool.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	if req.Image == "" || !allowedImage(s.Config.AllowedImages, req.Image) {
		writeError(w, http.StatusBadRequest, "image is not in the administrator allowlist")
		return
	}
	if len(req.Script) == 0 || len(req.Script) > 128*1024 {
		writeError(w, http.StatusBadRequest, "script must be between 1 byte and 128 KiB")
		return
	}
	if req.UnlimitedDuration {
		user, ok := currentUser(r)
		if !ok || user.Role != "admin" {
			writeError(w, http.StatusForbidden, "administrator permission is required for unlimited execution")
			return
		}
		req.TimeoutSeconds = 0
	} else {
		if req.TimeoutSeconds == 0 {
			req.TimeoutSeconds = 30
		}
		if req.TimeoutSeconds < 1 || req.TimeoutSeconds > 3600 {
			writeError(w, http.StatusBadRequest, "timeout_seconds must be between 1 and 3600")
			return
		}
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	a, err := s.Store.Create(ctx, req.Image, req.Script, req.TimeoutSeconds)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not queue run")
		return
	}
	writeJSON(w, http.StatusAccepted, summary(a))
}

func (s *Server) runtimeImages(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string][]string{"items": append([]string(nil), s.Config.AllowedImages...)})
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 25)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	var before *store.Cursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		var err error
		before, err = decodeCursor(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.List(ctx, limit+1, before)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list runs")
		return
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	summaries := make([]runSummary, 0, len(items))
	for _, a := range items {
		summaries = append(summaries, summary(a))
	}
	var next any
	if hasMore {
		encoded, err := encodeCursor(items[len(items)-1])
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not encode cursor")
			return
		}
		next = encoded
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": summaries, "next_cursor": next})
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid run id")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	a, err := s.Store.Get(ctx, id)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read run")
		return
	}
	writeJSON(w, http.StatusOK, summary(a))
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	if !s.Config.ExecutionEnabled {
		w.Header().Set("X-Intervalis-Claim-Reason", "execution_disabled")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	runnerID, ok := currentRunnerID(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "runner identity is unavailable")
		return
	}
	var a store.Attempt
	var err error
	waited := false
	for {
		a, err = s.Store.ClaimSecure(ctx, runnerID, s.Config.LeaseDuration, s.Config.SecretEncryptionKey, r.TLS != nil)
		if !store.IsNoRows(err) {
			break
		}
		if waited {
			w.Header().Set("X-Intervalis-Claim-Reason", "queue_empty")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		waited = true
		maxConcurrent := s.Store.MaxConcurrentTasks
		if err := s.Store.WaitForQueuedWork(ctx, 20*time.Second, maxConcurrent, r.TLS != nil); err != nil {
			if ctx.Err() != nil {
				return
			}
			writeError(w, http.StatusInternalServerError, "could not wait for queued work")
			return
		}
	}
	if errors.Is(err, store.ErrSecretTransport) {
		writeError(w, http.StatusServiceUnavailable, "TLS is required between Core and Runner before secret-bearing tasks can be claimed")
		return
	}
	if errors.Is(err, store.ErrSecretEncryptionKey) {
		writeError(w, http.StatusServiceUnavailable, "Core secret encryption key is unavailable or cannot decrypt the pinned secret version")
		return
	}
	if errors.Is(err, store.ErrSecretDisabled) {
		writeError(w, http.StatusServiceUnavailable, "a pinned task secret or its connection is disabled; enable it before execution can continue")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not claim attempt")
		return
	}
	if len(a.SecretValues) == 0 {
		writeJSON(w, http.StatusOK, a)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	secretValues := a.SecretValues
	a.SecretValues = nil
	writeJSON(w, http.StatusOK, map[string]any{"attempt": a, "secret_values": secretValues})
	for name := range secretValues {
		secretValues[name] = ""
	}
}

func (s *Server) runnerStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"execution_enabled": s.Config.ExecutionEnabled})
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req heartbeatRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	runnerID, ok := currentRunnerID(r)
	if !ok || req.RunnerID != runnerID {
		writeError(w, http.StatusForbidden, "runner identity mismatch")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	cancelRequested, err := s.Store.Heartbeat(ctx, id, req.RunnerID, req.FencingToken, s.Config.LeaseDuration)
	if errors.Is(err, store.ErrNotOwned) {
		writeError(w, http.StatusConflict, "attempt ownership lost")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "heartbeat failed")
		return
	}
	if cancelRequested {
		w.Header().Set("X-Intervalis-Cancel", "true")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid run id")
		return
	}
	actor, ok := r.Context().Value(authUserContextKey{}).(store.AuthUser)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx, cancel := httpTimeout(r, 8*time.Second)
	defer cancel()
	state, err := s.Store.RequestCancel(ctx, id, actor.ID)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if errors.Is(err, store.ErrNotCancelable) {
		writeError(w, http.StatusConflict, "run is already terminal")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not request cancellation")
		return
	}
	status := http.StatusAccepted
	if state == "cancelled" {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]string{"id": id.String(), "state": state})
}

func (s *Server) ownership(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req heartbeatRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	runnerID, ok := currentRunnerID(r)
	if !ok || req.RunnerID != runnerID {
		writeError(w, http.StatusForbidden, "runner identity mismatch")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	valid, err := s.Store.OwnsLiveLease(ctx, id, req.RunnerID, req.FencingToken)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ownership check failed")
		return
	}
	if !valid {
		writeError(w, http.StatusConflict, "attempt lease is not live")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req completionRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return
	}
	runnerID, ok := currentRunnerID(r)
	if !ok || req.RunnerID != runnerID {
		writeError(w, http.StatusForbidden, "runner identity mismatch")
		return
	}
	if !store.ValidateTerminal(req.State) {
		writeError(w, http.StatusBadRequest, "invalid terminal state")
		return
	}
	if req.ObservedUsage != nil && !req.ObservedUsage.Validate() {
		writeError(w, http.StatusBadRequest, "invalid observed resource usage")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	err := s.Store.CompleteWithUsage(ctx, id, req.RunnerID, req.FencingToken, req.State, req.ExitCode, req.Logs, req.Error, req.Outputs, req.ObservedUsage, s.Config.MaxLogBytes)
	if errors.Is(err, store.ErrNotOwned) {
		writeError(w, http.StatusConflict, "attempt ownership lost")
		return
	}
	if errors.Is(err, store.ErrInvalidTaskOutput) {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if errors.Is(err, store.ErrInvalidObservedUsage) {
		writeError(w, http.StatusBadRequest, "invalid observed resource usage")
		return
	}
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "attempt not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "completion failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func pathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid attempt id")
		return uuid.Nil, false
	}
	return id, true
}
func allowedImage(images []string, image string) bool {
	for _, v := range images {
		if image == v {
			return true
		}
	}
	return false
}

type runSummary struct {
	ID              string                  `json:"id"`
	State           string                  `json:"state"`
	Image           string                  `json:"image"`
	CreatedAt       time.Time               `json:"created_at"`
	StartedAt       *time.Time              `json:"started_at,omitempty"`
	FinishedAt      *time.Time              `json:"finished_at,omitempty"`
	ExitCode        *int                    `json:"exit_code,omitempty"`
	Logs            string                  `json:"logs"`
	Error           string                  `json:"error,omitempty"`
	AttemptNumber   int                     `json:"attempt_number"`
	TimeoutSeconds  int                     `json:"timeout_seconds"`
	Output          json.RawMessage         `json:"output,omitempty"`
	EffectiveLimits *resource.TaskLimits    `json:"effective_limits,omitempty"`
	ObservedUsage   *resource.ObservedUsage `json:"observed_usage,omitempty"`
}

func summary(a store.Attempt) runSummary {
	return runSummary{ID: a.ID.String(), State: a.State, Image: a.Image, CreatedAt: a.CreatedAt, StartedAt: a.StartedAt, FinishedAt: a.FinishedAt, ExitCode: a.ExitCode, Logs: a.Logs, Error: a.Error, AttemptNumber: a.AttemptNumber, TimeoutSeconds: a.TimeoutSeconds, Output: a.OutputSnapshot, EffectiveLimits: a.EffectiveLimits, ObservedUsage: a.ObservedUsage}
}
func queryInt(r *http.Request, key string, fallback int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		return fallback
	}
	return n
}

type cursorPayload struct {
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

func encodeCursor(a store.Attempt) (string, error) {
	b, err := json.Marshal(cursorPayload{CreatedAt: a.CreatedAt, ID: a.ID.String()})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func decodeCursor(raw string) (*store.Cursor, error) {
	if len(raw) > 512 {
		return nil, errors.New("cursor too long")
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	var p cursorPayload
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err = d.Decode(&p); err != nil {
		return nil, err
	}
	if err = d.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid trailing cursor data")
	}
	id, err := uuid.Parse(p.ID)
	if err != nil || p.CreatedAt.IsZero() {
		return nil, errors.New("invalid cursor values")
	}
	return &store.Cursor{CreatedAt: p.CreatedAt, ID: id}, nil
}
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("multiple JSON values")
	}
	return nil
}
func httpTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
