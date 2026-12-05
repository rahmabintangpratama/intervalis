package httpapi

import (
	"context"
	"encoding/json"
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
}
