package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

const artifactMaxBytes int64 = 16 << 20

func RegisterArtifactRoutes(mux *http.ServeMux, s *Server) {
	mux.Handle("POST /internal/v1/attempts/{id}/artifacts", s.runner(http.HandlerFunc(s.uploadAttemptArtifact)))
	mux.Handle("GET /api/v1/attempts/{id}/artifacts", s.workspaceSelected(http.HandlerFunc(s.listAttemptArtifacts)))
	mux.Handle("GET /api/v1/attempts/{id}/artifacts/{artifactID}", s.workspaceSelected(http.HandlerFunc(s.downloadAttemptArtifact)))
}

func (s *Server) uploadAttemptArtifact(w http.ResponseWriter, r *http.Request) {
	attemptID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid attempt id")
		return
	}
	runnerID := r.Header.Get("X-Intervalis-Runner-ID")
	fencingToken, err := strconvInt64(r.Header.Get("X-Intervalis-Fencing-Token"))
	if runnerID == "" || err != nil {
		writeError(w, http.StatusBadRequest, "runner identity and fencing token are required")
		return
	}
	authenticatedRunnerID, ok := currentRunnerID(r)
	if !ok || runnerID != authenticatedRunnerID {
		writeError(w, http.StatusForbidden, "runner identity mismatch")
		return
	}
	if fencingToken < 0 {
		writeError(w, http.StatusBadRequest, "fencing token is invalid")
		return
	}
	if r.ContentLength > artifactMaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "artifact exceeds 16 MiB")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType == "" || strings.ContainsAny(mediaType, "\r\n") {
		writeError(w, http.StatusBadRequest, "valid artifact content type required")
		return
	}
	filename, err := artifactFilename(r.Header.Get("X-Intervalis-Filename"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid artifact filename required")
		return
	}
	validateCtx, validateCancel := httpTimeout(r, 5*time.Second)
	defer validateCancel()
	if err := s.Store.ValidateArtifactAttempt(validateCtx, attemptID, runnerID, fencingToken); err != nil {
		switch {
		case store.IsNoRows(err):
			writeError(w, http.StatusNotFound, "attempt not found")
		case errors.Is(err, store.ErrArtifactAttemptUnavailable):
			writeError(w, http.StatusConflict, "attempt no longer accepts artifacts")
		default:
			writeError(w, http.StatusInternalServerError, "could not validate artifact attempt")
		}
		return
	}
	root, err := artifactRoot(s.Config.ArtifactDir)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	tmp, err := os.CreateTemp(root, ".upload-*.tmp")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err = tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(r.Body, artifactMaxBytes+1))
	if copyErr != nil {
		_ = tmp.Close()
		writeError(w, http.StatusBadRequest, "could not read artifact")
		return
	}
	if n == 0 {
		_ = tmp.Close()
		writeError(w, http.StatusBadRequest, "artifact must not be empty")
		return
	}
	if n > artifactMaxBytes {
		_ = tmp.Close()
		writeError(w, http.StatusRequestEntityTooLarge, "artifact exceeds 16 MiB")
		return
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	if err = tmp.Close(); err != nil {
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	id := uuid.New()
	destination := filepath.Join(root, id.String())
	if err = os.Rename(tmpPath, destination); err != nil {
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	ctx, cancel := httpTimeout(r, 10*time.Second)
	defer cancel()
	artifact := store.Artifact{ID: id, AttemptID: attemptID, Filename: filename, MediaType: mediaType, SizeBytes: n, SHA256: hex.EncodeToString(hasher.Sum(nil)), StorageName: id.String()}
	created, err := s.Store.RegisterArtifact(ctx, attemptID, runnerID, fencingToken, artifact)
	if err != nil {
		_ = os.Remove(destination)
		switch {
		case store.IsNoRows(err):
			writeError(w, http.StatusNotFound, "attempt not found")
		case errors.Is(err, store.ErrArtifactAttemptUnavailable):
			writeError(w, http.StatusConflict, "attempt no longer accepts artifacts")
		case errors.Is(err, store.ErrArtifactLimit):
			writeError(w, http.StatusConflict, "attempt artifact limit reached")
		default:
			writeError(w, http.StatusInternalServerError, "could not persist artifact metadata")
		}
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) listAttemptArtifacts(w http.ResponseWriter, r *http.Request) {
	attemptID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid attempt id")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListAttemptArtifacts(ctx, attemptID)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "attempt not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list artifacts")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) downloadAttemptArtifact(w http.ResponseWriter, r *http.Request) {
	attemptID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid attempt id")
		return
	}
	artifactID, err := uuid.Parse(r.PathValue("artifactID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid artifact id")
		return
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	item, err := s.Store.GetAttemptArtifact(ctx, attemptID, artifactID)
	if store.IsNoRows(err) {
		writeError(w, http.StatusNotFound, "artifact not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read artifact metadata")
		return
	}
	root, err := artifactRoot(s.Config.ArtifactDir)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "artifact storage is unavailable")
		return
	}
	path := filepath.Join(root, item.StorageName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != item.SizeBytes {
		writeError(w, http.StatusNotFound, "artifact file is unavailable")
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeError(w, http.StatusNotFound, "artifact file is unavailable")
		return
	}
	defer f.Close()
	user, ok := currentUser(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := s.Store.AuditArtifactDownload(ctx, user.ID, attemptID, artifactID); err != nil {
		writeError(w, http.StatusInternalServerError, "could not record artifact access")
		return
	}
	contentDisposition := mime.FormatMediaType("attachment", map[string]string{"filename": item.Filename})
	w.Header().Set("Content-Type", item.MediaType)
	w.Header().Set("Content-Disposition", contentDisposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", item.SizeBytes))
	w.Header().Set("ETag", `"`+item.SHA256+`"`)
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = io.Copy(w, io.LimitReader(f, artifactMaxBytes+1))
}

func artifactRoot(configured string) (string, error) {
	if !filepath.IsAbs(configured) {
		return "", errors.New("artifact directory must be absolute")
	}
	root := filepath.Clean(configured)
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("artifact directory must be a real directory")
	}
	return root, nil
}

func artifactFilename(value string) (string, error) {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "\\", "/")
	value = filepath.Base(value)
	value = strings.TrimSpace(value)
	if value == "" || value == "." || value == ".." || len(value) > 255 {
		return "", errors.New("invalid filename")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", errors.New("invalid filename")
		}
	}
	return value, nil
}

func strconvInt64(value string) (int64, error) {
	return strconv.ParseInt(value, 10, 64)
}
