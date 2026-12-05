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

func TestDeleteWorkspaceAPIRequiresOwnerAndEmptyWorkspacePostgres(t *testing.T) {
	databaseURL := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "workspace_delete_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaConfig := rootConfig.Copy()
	schemaConfig.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &store.Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var ownerID, editorID, outsiderID, adminID uuid.UUID
	for _, user := range []struct {
		email string
		id    *uuid.UUID
		role  string
	}{{"workspace-delete-api-owner@example.test", &ownerID, "operator"}, {"workspace-delete-api-editor@example.test", &editorID, "operator"}, {"workspace-delete-api-outsider@example.test", &outsiderID, "operator"}, {"workspace-delete-api-admin@example.test", &adminID, "admin"}} {
		if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused',$2) RETURNING id`, strings.ReplaceAll(uuid.NewString(), "-", "")+"-"+user.email, user.role).Scan(user.id); err != nil {
			t.Fatal(err)
		}
	}
	workspace, err := st.CreateWorkspace(ctx, ownerID, "API delete workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,'editor')`, workspace.ID, editorID); err != nil {
		t.Fatal(err)
	}
	const ownerSession, ownerCSRF = "workspace-delete-owner-session", "workspace-delete-owner-csrf"
	const editorSession, editorCSRF = "workspace-delete-editor-session", "workspace-delete-editor-csrf"
	const outsiderSession, outsiderCSRF = "workspace-delete-outsider-session", "workspace-delete-outsider-csrf"
	const adminSession, adminCSRF = "workspace-delete-admin-session", "workspace-delete-admin-csrf"
	for _, session := range []struct {
		user        uuid.UUID
		token, csrf string
	}{{ownerID, ownerSession, ownerCSRF}, {editorID, editorSession, editorCSRF}, {outsiderID, outsiderSession, outsiderCSRF}, {adminID, adminSession, adminCSRF}} {
		if err := st.CreateSession(ctx, session.user, auth.HashToken(session.token), auth.HashToken(session.csrf), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	handler := (&Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}}}).Handler()
	request := func(workspaceID uuid.UUID, session, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/workspaces/"+workspaceID.String(), nil)
		req.Header.Set("Origin", "https://intervalis.example")
		req.Header.Set(csrfHeaderName, csrf)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	if response := request(workspace.ID, editorSession, editorCSRF); response.Code != http.StatusForbidden {
		t.Fatalf("editor workspace deletion returned %d: %s", response.Code, response.Body.String())
	}
	if response := request(workspace.ID, outsiderSession, outsiderCSRF); response.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace delete returned %d: %s", response.Code, response.Body.String())
	}
	workspaceCtx := store.WithWorkspace(ctx, workspace)
	if _, err := st.CreateScript(workspaceCtx, store.ScriptInput{Name: "blocks-api-delete", Runtime: "python", Image: "python@sha256:" + strings.Repeat("a", 64), Source: "pass"}); err != nil {
		t.Fatal(err)
	}
	if response := request(workspace.ID, ownerSession, ownerCSRF); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "no scripts") {
		t.Fatalf("populated workspace deletion returned %d: %s", response.Code, response.Body.String())
	}
	empty, err := st.CreateWorkspace(ctx, ownerID, "API empty workspace")
	if err != nil {
		t.Fatal(err)
	}
	if response := request(empty.ID, ownerSession, ownerCSRF); response.Code != http.StatusNoContent {
		t.Fatalf("empty workspace deletion returned %d: %s", response.Code, response.Body.String())
	}
	var defaultWorkspaceID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&defaultWorkspaceID); err != nil {
		t.Fatal(err)
	}
	if response := request(defaultWorkspaceID, outsiderSession, outsiderCSRF); response.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace delete of default workspace returned %d: %s", response.Code, response.Body.String())
	}
	if response := request(defaultWorkspaceID, adminSession, adminCSRF); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "default workspace") {
		t.Fatalf("default workspace deletion returned %d: %s", response.Code, response.Body.String())
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE action='workspace.deleted' AND target_id=$1 AND workspace_id IS NULL`, empty.ID.String()).Scan(&count); err != nil || count != 1 {
		t.Fatalf("workspace deletion audit count=%d err=%v", count, err)
	}
}
