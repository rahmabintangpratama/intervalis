package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestWorkflowRecoveryRoutesPostgres(t *testing.T) {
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
	schema := "recovery_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var workspaceID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	var actorID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, "recovery-api-"+strings.ReplaceAll(uuid.NewString(), "-", "")+"@example.test").Scan(&actorID); err != nil {
		t.Fatal(err)
	}
	sessionToken, csrfToken := "recovery-session-token", "recovery-csrf-token"
	if err := st.CreateSession(ctx, actorID, auth.HashToken(sessionToken), auth.HashToken(csrfToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var viewerID, editorOperatorID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, "recovery-limited-"+strings.ReplaceAll(uuid.NewString(), "-", "")+"@example.test").Scan(&viewerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,'viewer')`, workspaceID, viewerID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, "recovery-editor-operator-"+strings.ReplaceAll(uuid.NewString(), "-", "")+"@example.test").Scan(&editorOperatorID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,'editor')`, workspaceID, editorOperatorID); err != nil {
		t.Fatal(err)
	}
	foreignWorkspace, err := st.CreateWorkspace(ctx, actorID, "recovery foreign "+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,'editor')`, foreignWorkspace.ID, viewerID); err != nil {
		t.Fatal(err)
	}
	viewerSessionToken, viewerCSRFToken := "recovery-viewer-session-token", "recovery-viewer-csrf-token"
	if err := st.CreateSession(ctx, viewerID, auth.HashToken(viewerSessionToken), auth.HashToken(viewerCSRFToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	operatorEditorSessionToken, operatorEditorCSRFToken := "recovery-operator-editor-session-token", "recovery-operator-editor-csrf-token"
	if err := st.CreateSession(ctx, editorOperatorID, auth.HashToken(operatorEditorSessionToken), auth.HashToken(operatorEditorCSRFToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	workspaceCtx := store.WithWorkspace(ctx, store.Workspace{ID: workspaceID, Role: "owner"})
	image := "python@sha256:" + strings.Repeat("d", 64)
	script, err := st.CreateScript(workspaceCtx, store.ScriptInput{Name: "recovery-api-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10], Runtime: "python", Image: image, Source: "print('recovery')"})
	if err != nil {
		t.Fatal(err)
	}
	version, err := st.PublishScript(workspaceCtx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	definition := workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: version.ID.String()}}}
	workflowRecord, err := st.CreateWorkflow(workspaceCtx, store.WorkflowInput{Name: "recovery-api-workflow-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10], Definition: definition})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(workspaceCtx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}}}
	handler := srv.Handler()
	requestAs := func(method, path, body string, requestedWorkspace uuid.UUID, requestedSession, requestedCSRF string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Intervalis-Workspace-ID", requestedWorkspace.String())
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: requestedSession})
		if method != http.MethodGet {
			req.Header.Set("Origin", "https://intervalis.example")
			req.Header.Set(csrfHeaderName, requestedCSRF)
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: requestedCSRF})
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		return requestAs(method, path, body, workspaceID, sessionToken, csrfToken)
	}
	newRun := func() store.WorkflowRun {
		t.Helper()
		run, err := st.StartWorkflow(workspaceCtx, workflowVersion.ID, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	failedRun := newRun()
	failedAttempt, err := st.Claim(workspaceCtx, "recovery-api-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	limitsResponse := request(http.MethodGet, fmt.Sprintf("/api/v1/workflow-runs/%s", failedRun.ID), "")
	if limitsResponse.Code != http.StatusOK {
		t.Fatalf("workflow detail did not load claimed limits: %d %s", limitsResponse.Code, limitsResponse.Body.String())
	}
	var limitsBody struct {
		Tasks []struct {
			EffectiveLimits *resource.TaskLimits `json:"effective_limits"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(limitsResponse.Body.Bytes(), &limitsBody); err != nil || len(limitsBody.Tasks) != 1 || limitsBody.Tasks[0].EffectiveLimits == nil || *limitsBody.Tasks[0].EffectiveLimits != resource.DefaultTaskLimits() {
		t.Fatalf("workspace-scoped workflow detail omitted attempt limits: %#v err=%v body=%s", limitsBody, err, limitsResponse.Body.String())
	}
	if err := st.Complete(workspaceCtx, failedAttempt.ID, failedAttempt.RunnerID, failedAttempt.FencingToken, "failed", recoveryIntPointer(1), "failed", "synthetic failure", 64*1024); err != nil {
		t.Fatal(err)
	}
	unauthenticated := httptest.NewRecorder()
	handler.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/workflow-runs/%s/tasks/task/retry", failedRun.ID), strings.NewReader(`{}`)))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated retry returned %d, want 401", unauthenticated.Code)
	}
	retryPath := fmt.Sprintf("/api/v1/workflow-runs/%s/tasks/task/retry", failedRun.ID)
	viewerRetry := requestAs(http.MethodPost, retryPath, `{}`, workspaceID, viewerSessionToken, viewerCSRFToken)
	if viewerRetry.Code != http.StatusForbidden {
		t.Fatalf("viewer retry returned %d, want 403: %s", viewerRetry.Code, viewerRetry.Body.String())
	}
	crossWorkspaceRetry := requestAs(http.MethodPost, retryPath, `{}`, foreignWorkspace.ID, viewerSessionToken, viewerCSRFToken)
	if crossWorkspaceRetry.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace retry returned %d, want 404: %s", crossWorkspaceRetry.Code, crossWorkspaceRetry.Body.String())
	}
	retryResponse := requestAs(http.MethodPost, fmt.Sprintf("/api/v1/workflow-runs/%s/tasks/task/retry", failedRun.ID), `{}`, workspaceID, operatorEditorSessionToken, operatorEditorCSRFToken)
	if retryResponse.Code != http.StatusAccepted {
		t.Fatalf("retry endpoint failed: %d %s", retryResponse.Code, retryResponse.Body.String())
	}
	retriedRun, err := st.GetWorkflowRun(workspaceCtx, failedRun.ID)
	if err != nil || len(retriedRun.Tasks) != 1 || retriedRun.Tasks[0].State != "queued" || retriedRun.Tasks[0].ExecutionAttemptID == nil || *retriedRun.Tasks[0].ExecutionAttemptID == failedAttempt.ID {
		t.Fatalf("retry endpoint did not create a new attempt: run=%#v err=%v", retriedRun, err)
	}
	retryAttempt, err := st.Claim(workspaceCtx, "recovery-api-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Complete(workspaceCtx, retryAttempt.ID, retryAttempt.RunnerID, retryAttempt.FencingToken, "succeeded", recoveryIntPointer(0), "done", "", 64*1024); err != nil {
		t.Fatal(err)
	}

	unknownRun := newRun()
	unknownAttempt, err := st.Claim(workspaceCtx, "recovery-api-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Complete(workspaceCtx, unknownAttempt.ID, unknownAttempt.RunnerID, unknownAttempt.FencingToken, "unknown", nil, "last observed", "uncertain execution", 64*1024); err != nil {
		t.Fatal(err)
	}
	reconcilePath := fmt.Sprintf("/api/v1/workflow-runs/%s/tasks/task/reconcile", unknownRun.ID)
	viewerReconcile := requestAs(http.MethodPost, reconcilePath, `{"decision":"failed","reason_code":"external_state_verified"}`, workspaceID, viewerSessionToken, viewerCSRFToken)
	if viewerReconcile.Code != http.StatusForbidden {
		t.Fatalf("viewer reconciliation returned %d, want 403: %s", viewerReconcile.Code, viewerReconcile.Body.String())
	}
	crossWorkspaceReconcile := requestAs(http.MethodPost, reconcilePath, `{"decision":"failed","reason_code":"external_state_verified"}`, foreignWorkspace.ID, viewerSessionToken, viewerCSRFToken)
	if crossWorkspaceReconcile.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace reconciliation returned %d, want 404: %s", crossWorkspaceReconcile.Code, crossWorkspaceReconcile.Body.String())
	}
	reconcileResponse := requestAs(http.MethodPost, reconcilePath, `{"decision":"failed","reason_code":"external_state_verified"}`, workspaceID, operatorEditorSessionToken, operatorEditorCSRFToken)
	if reconcileResponse.Code != http.StatusOK {
		t.Fatalf("reconciliation endpoint failed: %d %s", reconcileResponse.Code, reconcileResponse.Body.String())
	}
	finalRun, err := st.GetWorkflowRun(workspaceCtx, unknownRun.ID)
	if err != nil || finalRun.State != "failed" {
		t.Fatalf("reconciliation endpoint did not close the workflow: run=%#v err=%v", finalRun, err)
	}

	rerunSource := newRun()
	activeRerun := request(http.MethodPost, fmt.Sprintf("/api/v1/workflow-runs/%s/rerun", rerunSource.ID), fmt.Sprintf(`{"workflow_version_id":%q}`, workflowVersion.ID))
	if activeRerun.Code != http.StatusConflict {
		t.Fatalf("active workflow rerun returned %d, want 409: %s", activeRerun.Code, activeRerun.Body.String())
	}
	if _, err := pool.Exec(ctx, `UPDATE workflow_runs SET state='succeeded',finished_at=clock_timestamp() WHERE id=$1`, rerunSource.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkflowDraft(workspaceCtx, workflowRecord.ID); err != nil {
		t.Fatal(err)
	}
	secondWorkflowVersion, err := st.PublishWorkflow(workspaceCtx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	rerunResponse := request(http.MethodPost, fmt.Sprintf("/api/v1/workflow-runs/%s/rerun", rerunSource.ID), fmt.Sprintf(`{"workflow_version_id":%q}`, secondWorkflowVersion.ID))
	if rerunResponse.Code != http.StatusAccepted {
		t.Fatalf("rerun endpoint failed: %d %s", rerunResponse.Code, rerunResponse.Body.String())
	}
	var rerun store.WorkflowRun
	if err := json.Unmarshal(rerunResponse.Body.Bytes(), &rerun); err != nil || rerun.WorkflowVersionID != secondWorkflowVersion.ID || rerun.RerunOfID == nil || *rerun.RerunOfID != rerunSource.ID {
		t.Fatalf("rerun endpoint returned wrong version or lineage: run=%#v err=%v", rerun, err)
	}
}

func recoveryIntPointer(value int) *int { return &value }
