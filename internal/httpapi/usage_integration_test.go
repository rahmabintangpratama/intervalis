package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestUsageReportIsAdminScopedAndExcludesUnknownDurationPostgres(t *testing.T) {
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
	schema := "usage_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var workspaceID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	var admin, viewer uuid.UUID
	for _, user := range []struct {
		role string
		id   *uuid.UUID
	}{{"admin", &admin}, {"viewer", &viewer}} {
		if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused',$2) RETURNING id`, uuid.NewString()+"@example.test", user.role).Scan(user.id); err != nil {
			t.Fatal(err)
		}
	}
	const adminSession, adminCSRF = "usage-admin-session", "usage-admin-csrf"
	const viewerSession, viewerCSRF = "usage-viewer-session", "usage-viewer-csrf"
	for _, session := range []struct {
		user        uuid.UUID
		token, csrf string
	}{{admin, adminSession, adminCSRF}, {viewer, viewerSession, viewerCSRF}} {
		if err := st.CreateSession(ctx, session.user, auth.HashToken(session.token), auth.HashToken(session.csrf), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC()
	insertAttempt := func(state string, created time.Time, started, finished *time.Time) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO execution_attempts(workspace_id,image,runtime,script,timeout_seconds,state,created_at,started_at,finished_at)
			VALUES($1,'test.invalid/runtime@sha256:'||repeat('a',64),'python','synthetic',60,$2,$3,$4,$5) RETURNING id`,
			workspaceID, state, created, started, finished).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	started := now.Add(-time.Hour)
	succeededAt := started.Add(30 * time.Second)
	succeeded := insertAttempt("succeeded", now.Add(-time.Hour), &started, &succeededAt)
	failedStart := now.Add(-2 * time.Hour)
	failedEnd := failedStart.Add(15 * time.Second)
	insertAttempt("failed", now.Add(-2*time.Hour), &failedStart, &failedEnd)
	unknownEnd := now.Add(-30 * time.Minute)
	unknownStart := unknownEnd.Add(-90 * time.Minute)
	insertAttempt("unknown", now.Add(-2*time.Hour), &unknownStart, &unknownEnd)
	insertAttempt("queued", now.Add(-time.Minute), nil, nil)
	insertAttempt("cancel_requested", now.Add(-time.Minute), nil, nil)
	cancelledAt := now.Add(-30 * time.Second)
	insertAttempt("cancelled", now.Add(-time.Minute), nil, &cancelledAt)
	insertAttempt("succeeded", now.Add(-8*24*time.Hour), &started, &succeededAt)
	if _, err := pool.Exec(ctx, `INSERT INTO execution_artifacts(id,workspace_id,attempt_id,filename,media_type,size_bytes,sha256)
		VALUES($1,$2,$3,'report.json','application/json',1234,$4)`, uuid.New(), workspaceID, succeeded, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}

	srv := &Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}}}
	handler := srv.Handler()
	request := func(path, session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	adminResponse := request("/api/v1/system/usage?window=7d", adminSession)
	if adminResponse.Code != http.StatusOK {
		t.Fatalf("admin usage status=%d body=%s", adminResponse.Code, adminResponse.Body.String())
	}
	body := adminResponse.Body.String()
	for _, fragment := range []string{`"total":6`, `"queued":1`, `"running":0`, `"cancel_requested":1`, `"succeeded":1`, `"failed":1`, `"cancelled":1`, `"unknown":1`, `"count":3`, `"execution_seconds":45`, `"bytes":1234`} {
		if !strings.Contains(body, fragment) {
			t.Fatalf("usage report missing %q: %s", fragment, body)
		}
	}
	if response := request("/api/v1/system/usage?window=all", adminSession); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid usage window status=%d body=%s", response.Code, response.Body.String())
	}
	if response := request("/api/v1/system/usage?window=7d", viewerSession); response.Code != http.StatusForbidden {
		t.Fatalf("viewer usage status=%d body=%s", response.Code, response.Body.String())
	}
}
