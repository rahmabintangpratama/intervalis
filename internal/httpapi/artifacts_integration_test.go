package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAttemptArtifactUploadDownloadAndWorkspaceDenialPostgres(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "artifacts_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaCfg := rootCfg.Copy()
	schemaCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &store.Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var owner, other uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, uuid.NewString()+"@example.test").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, uuid.NewString()+"@example.test").Scan(&other); err != nil {
		t.Fatal(err)
	}
	workspace, err := st.CreateWorkspace(ctx, owner, "artifact-owner")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateWorkspace(ctx, other, "artifact-other")
	if err != nil {
		t.Fatal(err)
	}
	const session, csrf = "artifact-session", "artifact-csrf"
	if err := st.CreateSession(ctx, owner, auth.HashToken(session), auth.HashToken(csrf), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, other, auth.HashToken("other-session"), auth.HashToken("other-csrf"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	workspaceCtx := store.WithWorkspace(ctx, workspace)
	attempt, err := st.Create(workspaceCtx, "python@sha256:"+strings.Repeat("a", 64), "print('synthetic')", 30)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := st.Claim(workspaceCtx, "artifact-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	srv := &Server{Store: st, Config: config.Config{RunnerToken: "artifact-token", RunnerID: "artifact-runner", ArtifactDir: root, AllowedOrigins: []string{"https://intervalis.example"}}}
	handler := srv.Handler()
	content := []byte("synthetic artifact payload")
	spoofed := httptest.NewRequest(http.MethodPost, "/internal/v1/attempts/"+attempt.ID.String()+"/artifacts", strings.NewReader(string(content)))
	spoofed.Header.Set("Authorization", "Bearer artifact-token")
	spoofed.Header.Set("X-Intervalis-Runner-ID", claimed.RunnerID+"-spoofed")
	spoofed.Header.Set("X-Intervalis-Fencing-Token", strconv.FormatInt(claimed.FencingToken, 10))
	spoofed.Header.Set("X-Intervalis-Filename", "report.txt")
	spoofed.Header.Set("Content-Type", "text/plain")
	spoofedResponse := httptest.NewRecorder()
	handler.ServeHTTP(spoofedResponse, spoofed)
	if spoofedResponse.Code != http.StatusForbidden {
		t.Fatalf("spoofed runner id upload returned %d: %s", spoofedResponse.Code, spoofedResponse.Body.String())
	}
	upload := httptest.NewRequest(http.MethodPost, "/internal/v1/attempts/"+attempt.ID.String()+"/artifacts", strings.NewReader(string(content)))
	upload.Header.Set("Authorization", "Bearer artifact-token")
	upload.Header.Set("X-Intervalis-Runner-ID", claimed.RunnerID)
	upload.Header.Set("X-Intervalis-Fencing-Token", strconv.FormatInt(claimed.FencingToken, 10))
	upload.Header.Set("X-Intervalis-Filename", "../report.txt")
	upload.Header.Set("Content-Type", "text/plain")
	stale := httptest.NewRequest(http.MethodPost, "/internal/v1/attempts/"+attempt.ID.String()+"/artifacts", strings.NewReader(string(content)))
	stale.Header = upload.Header.Clone()
	stale.Header.Set("X-Intervalis-Fencing-Token", strconv.FormatInt(claimed.FencingToken+1, 10))
	staleResponse := httptest.NewRecorder()
	handler.ServeHTTP(staleResponse, stale)
	if staleResponse.Code != http.StatusConflict {
		t.Fatalf("stale fenced upload returned %d: %s", staleResponse.Code, staleResponse.Body.String())
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("stale fenced upload wrote file: entries=%v err=%v", entries, err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, upload)
	if response.Code != http.StatusCreated || strings.Contains(response.Body.String(), root) {
		t.Fatalf("artifact upload returned %d %s", response.Code, response.Body.String())
	}
	var artifactID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM execution_artifacts WHERE attempt_id=$1`, attempt.ID).Scan(&artifactID); err != nil {
		t.Fatal(err)
	}

	request := func(workspaceID string, token, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Intervalis-Workspace-ID", workspaceID)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		if token == "other-session" {
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: "other-csrf"})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	list := request(workspace.ID.String(), session, "/api/v1/attempts/"+attempt.ID.String()+"/artifacts")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"filename":"report.txt"`) || strings.Contains(list.Body.String(), root) {
		t.Fatalf("artifact list status/body: %d %s", list.Code, list.Body.String())
	}
	download := request(workspace.ID.String(), session, "/api/v1/attempts/"+attempt.ID.String()+"/artifacts/"+artifactID.String())
	if download.Code != http.StatusOK || download.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(download.Header().Get("Content-Disposition"), "attachment") || download.Body.String() != string(content) {
		t.Fatalf("artifact download failed: %d %v %q", download.Code, download.Header(), download.Body.String())
	}
	var downloadAudit int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE workspace_id=$1 AND actor_user_id=$2 AND action='artifact.downloaded' AND target_id=$3`, workspace.ID, owner, artifactID.String()).Scan(&downloadAudit); err != nil || downloadAudit != 1 {
		t.Fatalf("artifact download audit count=%d err=%v", downloadAudit, err)
	}
	foreignList := request(foreign.ID.String(), "other-session", "/api/v1/attempts/"+attempt.ID.String()+"/artifacts")
	if foreignList.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace artifact list returned %d: %s", foreignList.Code, foreignList.Body.String())
	}
	foreignDownload := request(foreign.ID.String(), "other-session", "/api/v1/attempts/"+attempt.ID.String()+"/artifacts/"+artifactID.String())
	if foreignDownload.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace download returned %d: %s", foreignDownload.Code, foreignDownload.Body.String())
	}
	file, err := os.Open(root + "/" + artifactID.String())
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	saved, _ := io.ReadAll(file)
	if string(saved) != string(content) {
		t.Fatalf("saved bytes mismatch: %q", saved)
	}
}
