package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestWorkflowHistoryEndpointIsWorkspaceScopedAndPagedPostgres(t *testing.T) {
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
	schema := "workflow_history_api_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var adminID, viewerID uuid.UUID
	for _, user := range []struct {
		role string
		id   *uuid.UUID
	}{{"admin", &adminID}, {"viewer", &viewerID}} {
		if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused',$2) RETURNING id`, uuid.NewString()+"@example.test", user.role).Scan(user.id); err != nil {
			t.Fatal(err)
		}
	}
	workspaceA, err := st.CreateWorkspace(ctx, adminID, "History A")
	if err != nil {
		t.Fatal(err)
	}
	workspaceB, err := st.CreateWorkspace(ctx, adminID, "History B")
	if err != nil {
		t.Fatal(err)
	}
	viewerRole := "viewer"
	if err := st.SetWorkspaceMember(ctx, workspaceA.ID, adminID, viewerID, &viewerRole, false, true); err != nil {
		t.Fatal(err)
	}
	const adminSession, viewerSession = "workflow-history-admin-session", "workflow-history-viewer-session"
	for _, session := range []struct {
		user  uuid.UUID
		token string
	}{{adminID, adminSession}, {viewerID, viewerSession}} {
		if err := st.CreateSession(ctx, session.user, auth.HashToken(session.token), auth.HashToken("csrf-"+session.token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	insertWorkflow := func(workspace store.Workspace, name string) uuid.UUID {
		t.Helper()
		var workflowID, versionID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions(workspace_id,name) VALUES($1,$2) RETURNING id`, workspace.ID, name).Scan(&workflowID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO workflow_versions(workspace_id,workflow_id,version,definition,published_at)
			VALUES($1,$2,1,'{"tasks":[]}'::jsonb,clock_timestamp()) RETURNING id`, workspace.ID, workflowID).Scan(&versionID); err != nil {
			t.Fatal(err)
		}
		return versionID
	}
	versionA := insertWorkflow(workspaceA, "Alpha%_workflow")
	versionA2 := insertWorkflow(workspaceA, "Alpha standard workflow")
	versionB := insertWorkflow(workspaceB, "Foreign workspace workflow")
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertRun := func(workspace store.Workspace, version uuid.UUID, state string, createdAt time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO workflow_runs(workspace_id,workflow_version_id,state,input_snapshot,created_at)
			VALUES($1,$2,$3,'{}'::jsonb,$4)`, workspace.ID, version, state, createdAt); err != nil {
			t.Fatal(err)
		}
	}
	insertRun(workspaceA, versionA, "queued", now)
	insertRun(workspaceA, versionA2, "succeeded", now.Add(-time.Second))
	insertRun(workspaceA, versionA, "failed", now.Add(-2*time.Second))
	insertRun(workspaceB, versionB, "succeeded", now.Add(time.Second))

	handler := (&Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}}}).Handler()
	request := func(path, session, workspaceID string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		if workspaceID != "" {
			req.Header.Set("X-Intervalis-Workspace-ID", workspaceID)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	type page struct {
		Items      []store.WorkflowRunHistoryItem `json:"items"`
		NextCursor *string                        `json:"next_cursor"`
	}
	decodePage := func(response *httptest.ResponseRecorder) page {
		t.Helper()
		var result page
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode response %q: %v", response.Body.String(), err)
		}
		return result
	}
	basePath := "/api/v1/workflow-runs"
	firstResponse := request(basePath+"?limit=2", adminSession, workspaceA.ID.String())
	if firstResponse.Code != http.StatusOK {
		t.Fatalf("first history page status=%d body=%s", firstResponse.Code, firstResponse.Body.String())
	}
	first := decodePage(firstResponse)
	if len(first.Items) != 2 || first.NextCursor == nil || first.Items[0].State != "queued" || first.Items[1].State != "succeeded" {
		t.Fatalf("unexpected first history page: %#v", first)
	}
	if strings.Contains(firstResponse.Body.String(), "Foreign workspace workflow") {
		t.Fatalf("selected workspace response included another workspace: %s", firstResponse.Body.String())
	}
	foreignSearch := request(basePath+"?q=Foreign%20workspace%20workflow", adminSession, workspaceA.ID.String())
	if foreignSearch.Code != http.StatusOK {
		t.Fatalf("foreign name search status=%d body=%s", foreignSearch.Code, foreignSearch.Body.String())
	}
	if results := decodePage(foreignSearch); len(results.Items) != 0 {
		t.Fatalf("search returned workflow from another workspace: %#v", results.Items)
	}
	secondResponse := request(basePath+"?limit=2&cursor="+url.QueryEscape(*first.NextCursor), adminSession, workspaceA.ID.String())
	if secondResponse.Code != http.StatusOK {
		t.Fatalf("second history page status=%d body=%s", secondResponse.Code, secondResponse.Body.String())
	}
	second := decodePage(secondResponse)
	if len(second.Items) != 1 || second.Items[0].State != "failed" || second.NextCursor != nil {
		t.Fatalf("unexpected second history page: %#v", second)
	}
	literalResponse := request(basePath+"?q=%25_", viewerSession, workspaceA.ID.String())
	if literalResponse.Code != http.StatusOK {
		t.Fatalf("literal search status=%d body=%s", literalResponse.Code, literalResponse.Body.String())
	}
	literal := decodePage(literalResponse)
	if len(literal.Items) != 2 || literal.Items[0].WorkflowName != "Alpha%_workflow" || literal.Items[1].WorkflowName != "Alpha%_workflow" {
		t.Fatalf("literal query did not preserve %% and _: %#v", literal)
	}
	filteredResponse := request(basePath+"?q=Alpha&state=succeeded", adminSession, workspaceA.ID.String())
	filtered := decodePage(filteredResponse)
	if filteredResponse.Code != http.StatusOK || len(filtered.Items) != 1 || filtered.Items[0].State != "succeeded" || filtered.Items[0].WorkflowName != "Alpha standard workflow" {
		t.Fatalf("combined filter status=%d page=%#v body=%s", filteredResponse.Code, filtered, filteredResponse.Body.String())
	}
	for _, invalidPath := range []string{basePath + "?state=skipped", basePath + "?q=" + strings.Repeat("a", 121), basePath + "?cursor=not-a-cursor"} {
		if response := request(invalidPath, adminSession, workspaceA.ID.String()); response.Code != http.StatusBadRequest {
			t.Errorf("invalid query %q status=%d body=%s", invalidPath, response.Code, response.Body.String())
		}
	}
	if response := request(basePath, viewerSession, workspaceB.ID.String()); response.Code != http.StatusNotFound {
		t.Fatalf("viewer selected unjoined workspace status=%d body=%s", response.Code, response.Body.String())
	}
	if response := request(basePath, adminSession, ""); response.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing selected workspace status=%d body=%s", response.Code, response.Body.String())
	}
}
