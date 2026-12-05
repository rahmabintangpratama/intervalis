package httpapi

import (
	"context"
	"encoding/json"
	"io"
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
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestConnectionSecretAPIIsScopedAndNeverReturnsValuesPostgres(t *testing.T) {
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
	schema := "http_secrets_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var ownerID, otherID uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('secrets-api-owner@example.test','unused','operator') RETURNING id`).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('secrets-api-other@example.test','unused','operator') RETURNING id`).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	workspace, err := st.CreateWorkspace(ctx, ownerID, "Secret API workspace")
	if err != nil {
		t.Fatal(err)
	}
	otherWorkspace, err := st.CreateWorkspace(ctx, otherID, "Private secret workspace")
	if err != nil {
		t.Fatal(err)
	}
	const sessionToken, csrfToken = "synthetic-session-token", "synthetic-csrf-token"
	if err := st.CreateSession(ctx, ownerID, auth.HashToken(sessionToken), auth.HashToken(csrfToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("s", 32))
	origin := "https://intervalis.example"
	srv := &Server{Store: st, Config: config.Config{AllowedOrigins: []string{origin}, SecretEncryptionKey: key}}
	handler := srv.Handler()
	request := func(method, path, body, workspaceID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Intervalis-Workspace-ID", workspaceID)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet {
			req.Header.Set("Origin", origin)
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})
			req.Header.Set(csrfHeaderName, csrfToken)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	created := request(http.MethodPost, "/api/v1/connections", `{"name":"Analytics Warehouse","description":"Synthetic connection"}`, workspace.ID.String())
	if created.Code != http.StatusCreated {
		t.Fatalf("create connection failed: %d %s", created.Code, created.Body.String())
	}
	var connectionPayload struct {
		Connection store.WorkspaceConnection `json:"connection"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &connectionPayload); err != nil {
		t.Fatal(err)
	}
	if connectionPayload.Connection.ID == uuid.Nil {
		t.Fatal("create connection returned no ID")
	}
	var connectionAudit string
	if err := pool.QueryRow(ctx, `SELECT details::text FROM intervalis_audit_events WHERE workspace_id=$1 AND action='connection.created'`, workspace.ID).Scan(&connectionAudit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(connectionAudit, "secret") || !strings.Contains(connectionAudit, "Analytics Warehouse") {
		t.Fatalf("connection audit metadata invalid or suspicious: %s", connectionAudit)
	}
	const secretValue = "synthetic-api-secret-value"
	path := "/api/v1/connections/" + connectionPayload.Connection.ID.String() + "/secrets/API_TOKEN"
	written := request(http.MethodPut, path, `{"value":"`+secretValue+`"}`, workspace.ID.String())
	if written.Code != http.StatusOK || strings.Contains(written.Body.String(), secretValue) {
		t.Fatalf("secret write returned status %d or leaked its value: %s", written.Code, written.Body.String())
	}
	listed := request(http.MethodGet, "/api/v1/connections/"+connectionPayload.Connection.ID.String()+"/secrets", "", workspace.ID.String())
	if listed.Code != http.StatusOK || strings.Contains(listed.Body.String(), secretValue) || !strings.Contains(listed.Body.String(), `"current_version":1`) {
		t.Fatalf("secret metadata response was invalid or leaked value: %d %s", listed.Code, listed.Body.String())
	}
	foreign := request(http.MethodGet, "/api/v1/connections/"+connectionPayload.Connection.ID.String()+"/secrets", "", otherWorkspace.ID.String())
	if foreign.Code != http.StatusNotFound {
		t.Fatalf("foreign workspace read returned %d: %s", foreign.Code, foreign.Body.String())
	}
	var ciphertext []byte
	if err := pool.QueryRow(ctx, `SELECT ciphertext FROM workspace_secret_versions WHERE workspace_id=$1`, workspace.ID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), secretValue) {
		t.Fatal("plaintext appeared in the database ciphertext")
	}
	workspaceCtx := store.WithWorkspace(ctx, store.Workspace{ID: workspace.ID, Role: "owner"})
	image := "python@sha256:" + strings.Repeat("a", 64)
	script, err := st.CreateScript(workspaceCtx, store.ScriptInput{Name: "tls-secret-claim-script", Runtime: "python", Image: image, Source: "print('claim test')"})
	if err != nil {
		t.Fatal(err)
	}
	scriptVersion, err := st.PublishScript(workspaceCtx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	workflowRecord, err := st.CreateWorkflow(workspaceCtx, store.WorkflowInput{Name: "tls-secret-claim-workflow", Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: scriptVersion.ID.String(), Secrets: map[string]workflow.SecretBinding{"API_TOKEN": {ConnectionID: connectionPayload.Connection.ID.String(), SecretName: "API_TOKEN"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(workspaceCtx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	workflowRun, err := st.StartWorkflow(workspaceCtx, workflowVersion.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.RunnerToken, srv.Config.RunnerID, srv.Config.ExecutionEnabled = "synthetic-runner-token", "synthetic-runner", true
	handler = srv.Handler()
	claimRequest := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, target, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Authorization", "Bearer synthetic-runner-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	plainClaim := claimRequest("http://intervalis.example/internal/v1/claim")
	if plainClaim.Code != http.StatusServiceUnavailable || !strings.Contains(plainClaim.Body.String(), "TLS is required") {
		t.Fatalf("plaintext secret claim returned %d: %s", plainClaim.Code, plainClaim.Body.String())
	}
	var queuedState string
	if err := pool.QueryRow(ctx, `SELECT state FROM workflow_task_runs WHERE workflow_run_id=$1`, workflowRun.ID).Scan(&queuedState); err != nil || queuedState != "queued" {
		t.Fatalf("plaintext claim changed queued task state to %q: %v", queuedState, err)
	}
	tlsServer := httptest.NewTLSServer(handler)
	defer tlsServer.Close()
	tlsRequest, err := http.NewRequest(http.MethodPost, tlsServer.URL+"/internal/v1/claim", nil)
	if err != nil {
		t.Fatal(err)
	}
	tlsRequest.Header.Set("Authorization", "Bearer synthetic-runner-token")
	tlsResponse, err := tlsServer.Client().Do(tlsRequest)
	if err != nil {
		t.Fatalf("direct TLS claim failed: %v", err)
	}
	tlsBody, readErr := io.ReadAll(tlsResponse.Body)
	_ = tlsResponse.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if tlsResponse.StatusCode != http.StatusOK || tlsResponse.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(tlsBody), `"attempt":{"secret_values"`) {
		t.Fatalf("TLS claim status/cache/shape invalid: %d %q %s", tlsResponse.StatusCode, tlsResponse.Header.Get("Cache-Control"), tlsBody)
	}
	if !strings.Contains(string(tlsBody), `"secret_values":{"API_TOKEN":"`+secretValue+`"}`) {
		t.Fatalf("TLS claim omitted expected private secret envelope: %s", tlsBody)
	}
}
