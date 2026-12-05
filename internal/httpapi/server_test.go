package httpapi

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
)

func TestRunAPIRequiresBearerToken(t *testing.T) {
	s := &Server{Config: config.Config{PublicToken: "expected", RunnerToken: "runner"}}
	for _, path := range []string{"/api/v1/runs", "/api/v1/runs/not-a-uuid"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatalf("%s: expected 401, got %d", path, w.Code)
		}
	}
}

func TestWorkflowRunAPIRequiresBearerToken(t *testing.T) {
	s := &Server{Config: config.Config{PublicToken: "expected"}}
	for _, path := range []string{
		"/api/v1/workflow-versions/00000000-0000-0000-0000-000000000001/runs",
		"/api/v1/workflow-runs/not-a-uuid",
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if strings.Contains(path, "/workflow-runs/") {
			req = httptest.NewRequest(http.MethodGet, path, nil)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401, got %d", path, w.Code)
		}
	}
}

func TestWorkflowRunRoutesRejectInvalidIDs(t *testing.T) {
	s := &Server{Config: config.Config{PublicToken: "expected"}}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/workflow-versions/not-a-uuid/runs"},
		{http.MethodGet, "/api/v1/workflow-runs/not-a-uuid"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer expected")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s %s returned %d, want 400", tc.method, tc.path, w.Code)
		}
	}
}

func TestClaimReportsDisabledWithoutClaiming(t *testing.T) {
	s := &Server{Config: config.Config{RunnerToken: "runner-secret", ExecutionEnabled: false, RunnerID: "runner-local"}}
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/claim", nil)
	req.Header.Set("Authorization", "Bearer runner-secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Intervalis-Claim-Reason"); got != "execution_disabled" {
		t.Fatalf("waiting reason=%q", got)
	}
}

func TestRunnerStatusExposesExecutionGateOnlyToRunner(t *testing.T) {
	s := &Server{Config: config.Config{RunnerToken: "runner-secret", ExecutionEnabled: false}}
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/status", nil)
	unauth := httptest.NewRecorder()
	s.Handler().ServeHTTP(unauth, req)
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status returned %d", unauth.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/internal/v1/status", nil)
	req.Header.Set("Authorization", "Bearer runner-secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"execution_enabled":false`) {
		t.Fatalf("unexpected runner status: %d %s", w.Code, w.Body.String())
	}
}

func TestRuntimeImagesReturnsConfiguredAllowlistOnlyWithAuth(t *testing.T) {
	s := &Server{Config: config.Config{PublicToken: "api-secret", AllowedImages: []string{"python@sha256:" + strings.Repeat("a", 64)}}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runtime-images", nil)
	req.Header.Set("Authorization", "Bearer api-secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), s.Config.AllowedImages[0]) {
		t.Fatalf("runtime image allowlist missing: status=%d body=%s", w.Code, w.Body.String())
	}
	bad := httptest.NewRequest(http.MethodGet, "/api/v1/runtime-images", nil)
	wb := httptest.NewRecorder()
	s.Handler().ServeHTTP(wb, bad)
	if wb.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated runtime list returned %d", wb.Code)
	}
}

func TestKeysetCursorRoundTripAndRejectsMalformedValues(t *testing.T) {
	a := store.Attempt{ID: uuid.New(), CreatedAt: time.Date(2026, 12, 5, 1, 2, 3, 456789000, time.UTC)}
	encoded, err := encodeCursor(a)
	if err != nil {
		t.Fatal(err)
	}
	c, err := decodeCursor(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != a.ID || !c.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("cursor did not round-trip: %#v", c)
	}
	if _, err := decodeCursor(base64.RawURLEncoding.EncodeToString([]byte(`{"id":"bad","created_at":"now"}`))); err == nil {
		t.Fatal("malformed cursor accepted")
	}
}

func TestImageAllowlistRequiresExactMatch(t *testing.T) {
	images := []string{"python:3.12-alpine@sha256:abc"}
	if !allowedImage(images, images[0]) {
		t.Fatal("pinned image should be allowed")
	}
	if allowedImage(images, "python:3.12-alpine") {
		t.Fatal("mutable tag must not match pinned allowlist entry")
	}
}

func TestStaticFilesAndSPAFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("shell"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.js"), []byte("bundle"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Config: config.Config{UIDir: dir}}
	for _, tc := range []struct{ path, want string }{{"/", "shell"}, {"/workflows/123", "shell"}, {"/assets/app.js", "bundle"}} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Fatalf("%s: got status %d body %q", tc.path, w.Code, w.Body.String())
		}
	}
}
