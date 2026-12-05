package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestScriptDraftTestAPIValidatesInputsAndWorkspaceScopePostgres(t *testing.T) {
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
	schema := "script_draft_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	for _, account := range []struct {
		email string
		id    *uuid.UUID
	}{{"draft-test-api-owner@example.test", &ownerID}, {"draft-test-api-other@example.test", &otherID}} {
		if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, account.email).Scan(account.id); err != nil {
			t.Fatal(err)
		}
	}
	workspace, err := st.CreateWorkspace(ctx, ownerID, "Draft test owner workspace")
	if err != nil {
		t.Fatal(err)
	}
	otherWorkspace, err := st.CreateWorkspace(ctx, otherID, "Draft test other workspace")
	if err != nil {
		t.Fatal(err)
	}
	image := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	ownerContext := store.WithWorkspace(ctx, workspace)
	script, err := st.CreateScript(ownerContext, store.ScriptInput{
		Name: "draft-test-api-script", Runtime: "python", Image: image, Source: "print('api draft')",
		Parameters: json.RawMessage(`{"required":["batch"],"batch":{"type":"string"},"count":{"type":"integer"}}`),
		Outputs:    json.RawMessage(`{"total":{"type":"integer"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	const ownerSession, ownerCSRF = "draft-test-api-owner-session", "draft-test-api-owner-csrf"
	const otherSession, otherCSRF = "draft-test-api-other-session", "draft-test-api-other-csrf"
	for _, session := range []struct {
		user  uuid.UUID
		token string
		csrf  string
	}{{ownerID, ownerSession, ownerCSRF}, {otherID, otherSession, otherCSRF}} {
		if err := st.CreateSession(ctx, session.user, auth.HashToken(session.token), auth.HashToken(session.csrf), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	origin := "https://intervalis.example"
	handler := (&Server{Store: st, Config: config.Config{AllowedOrigins: []string{origin}, AllowedImages: []string{image}}}).Handler()
	request := func(session, csrf, workspaceID, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-Intervalis-Workspace-ID", workspaceID)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
		req.Header.Set("X-Intervalis-CSRF", csrf)
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	path := "/api/v1/scripts/" + script.ID.String() + "/test"
	missing := request(ownerSession, ownerCSRF, workspace.ID.String(), path, `{"inputs":{"count":1}}`)
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("missing required input returned %d: %s", missing.Code, missing.Body.String())
	}
	wrongType := request(ownerSession, ownerCSRF, workspace.ID.String(), path, `{"inputs":{"batch":7}}`)
	if wrongType.Code != http.StatusBadRequest {
		t.Fatalf("wrong input type returned %d: %s", wrongType.Code, wrongType.Body.String())
	}
	valid := request(ownerSession, ownerCSRF, workspace.ID.String(), path, `{"inputs":{"batch":"synthetic-api-42","count":2}}`)
	if valid.Code != http.StatusAccepted {
		t.Fatalf("valid script draft test returned %d: %s", valid.Code, valid.Body.String())
	}
	var queued struct {
		ID    uuid.UUID `json:"id"`
		State string    `json:"state"`
	}
	if err := json.Unmarshal(valid.Body.Bytes(), &queued); err != nil || queued.ID == uuid.Nil || queued.State != "queued" {
		t.Fatalf("script test response = %s, %v", valid.Body.String(), err)
	}
	if strings.Contains(valid.Body.String(), "synthetic-api-42") || strings.Contains(valid.Body.String(), "output_schema") || strings.Contains(valid.Body.String(), "input_snapshot") {
		t.Fatalf("script test response exposed its input or schema: %s", valid.Body.String())
	}
	claimed, err := st.Claim(ownerContext, "draft-test-api-runner", time.Minute)
	if err != nil || claimed.ID != queued.ID || !json.Valid(claimed.InputSnapshot) || !json.Valid(claimed.OutputSchema) {
		t.Fatalf("Runner claim did not receive the draft input/output contract: %#v, %v", claimed, err)
	}
	zero := 0
	if err := st.CompleteWithOutputs(ownerContext, claimed.ID, claimed.RunnerID, claimed.FencingToken, "succeeded", &zero, "draft test complete", "", json.RawMessage(`{"total":42}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	detailRequest := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+queued.ID.String(), nil)
	detailRequest.Header.Set("X-Intervalis-Workspace-ID", workspace.ID.String())
	detailRequest.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSession})
	detailResponse := httptest.NewRecorder()
	handler.ServeHTTP(detailResponse, detailRequest)
	var detail map[string]json.RawMessage
	if detailResponse.Code != http.StatusOK || json.Unmarshal(detailResponse.Body.Bytes(), &detail) != nil || !equalScriptTestJSON(detail["output"], json.RawMessage(`{"total":42}`)) {
		t.Fatalf("authorized run detail did not expose validated output: %d %s", detailResponse.Code, detailResponse.Body.String())
	}
	if _, hasInputs := detail["input_snapshot"]; hasInputs {
		t.Fatalf("ordinary run detail exposed the input snapshot: %s", detailResponse.Body.String())
	}
	failedQueuedResponse := request(ownerSession, ownerCSRF, workspace.ID.String(), path, `{"inputs":{"batch":"synthetic-api-fail"}}`)
	if failedQueuedResponse.Code != http.StatusAccepted {
		t.Fatalf("queue second script test: %d %s", failedQueuedResponse.Code, failedQueuedResponse.Body.String())
	}
	var failedQueued struct {
		ID uuid.UUID `json:"id"`
	}
	if err := json.Unmarshal(failedQueuedResponse.Body.Bytes(), &failedQueued); err != nil || failedQueued.ID == uuid.Nil {
		t.Fatalf("second test response = %s, %v", failedQueuedResponse.Body.String(), err)
	}
	failedClaim, err := st.Claim(ownerContext, "draft-test-api-runner", time.Minute)
	if err != nil || failedClaim.ID != failedQueued.ID {
		t.Fatalf("claim failed script test: %#v, %v", failedClaim, err)
	}
	one := 1
	if err := st.Complete(ownerContext, failedClaim.ID, failedClaim.RunnerID, failedClaim.FencingToken, "failed", &one, "failed draft test", "synthetic failure", 64*1024); err != nil {
		t.Fatal(err)
	}
	failedDetailRequest := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+failedQueued.ID.String(), nil)
	failedDetailRequest.Header.Set("X-Intervalis-Workspace-ID", workspace.ID.String())
	failedDetailRequest.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSession})
	failedDetailResponse := httptest.NewRecorder()
	handler.ServeHTTP(failedDetailResponse, failedDetailRequest)
	var failedDetail map[string]json.RawMessage
	if failedDetailResponse.Code != http.StatusOK || json.Unmarshal(failedDetailResponse.Body.Bytes(), &failedDetail) != nil {
		t.Fatalf("failed run detail returned %d: %s", failedDetailResponse.Code, failedDetailResponse.Body.String())
	}
	if _, hasOutput := failedDetail["output"]; hasOutput {
		t.Fatalf("failed run detail exposed a structured output: %s", failedDetailResponse.Body.String())
	}
	foreign := request(otherSession, otherCSRF, otherWorkspace.ID.String(), path, `{"inputs":{"batch":"synthetic-api-42"}}`)
	if foreign.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace draft test returned %d: %s", foreign.Code, foreign.Body.String())
	}
	var publishedAt *time.Time
	var source string
	if err := pool.QueryRow(ctx, `SELECT source,published_at FROM script_versions WHERE script_id=$1`, script.ID).Scan(&source, &publishedAt); err != nil {
		t.Fatal(err)
	}
	if source != "print('api draft')" || publishedAt != nil {
		t.Fatalf("draft test changed or published the version: source=%q published_at=%v", source, publishedAt)
	}
}

func equalScriptTestJSON(left, right json.RawMessage) bool {
	var leftValue, rightValue any
	return json.Unmarshal(left, &leftValue) == nil && json.Unmarshal(right, &rightValue) == nil && reflect.DeepEqual(leftValue, rightValue)
}
