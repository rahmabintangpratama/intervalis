package httpapi

import (
	"context"
	"encoding/json"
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

func TestRegisteredRunnerAuthBindsIdentityAndFencingPostgres(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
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
	schema := "runner_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var admin uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	const session, csrf = "registered-runner-admin-session", "registered-runner-admin-csrf"
	if err := st.CreateSession(ctx, admin, auth.HashToken(session), auth.HashToken(csrf), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var viewer uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','viewer') RETURNING id`, uuid.NewString()+"@example.test").Scan(&viewer); err != nil {
		t.Fatal(err)
	}
	const viewerSession, viewerCSRF = "registered-runner-viewer-session", "registered-runner-viewer-csrf"
	if err := st.CreateSession(ctx, viewer, auth.HashToken(viewerSession), auth.HashToken(viewerCSRF), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: st, Config: config.Config{RunnerToken: "bootstrap-secret", RunnerID: "runner-bootstrap", ExecutionEnabled: true, LeaseDuration: time.Minute, MaxLogBytes: 4096, AllowedOrigins: []string{"https://intervalis.example"}}}
	handler := srv.Handler()
	adminRequest := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		if method != http.MethodGet {
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
			req.Header.Set(csrfHeaderName, csrf)
			req.Header.Set("Origin", "https://intervalis.example")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	viewerRequest := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: viewerSession})
		if method != http.MethodGet {
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: viewerCSRF})
			req.Header.Set(csrfHeaderName, viewerCSRF)
			req.Header.Set("Origin", "https://intervalis.example")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	if denied := viewerRequest(http.MethodGet, "/api/v1/system/runners", ""); denied.Code != http.StatusForbidden {
		t.Fatalf("non-admin runner list status=%d body=%s", denied.Code, denied.Body.String())
	}
	register := func(id string) string {
		t.Helper()
		response := adminRequest(http.MethodPost, "/api/v1/system/runners", `{"id":"`+id+`","name":"`+id+` test runner"}`)
		if response.Code != http.StatusCreated {
			t.Fatalf("register %s status=%d body=%s", id, response.Code, response.Body.String())
		}
		var payload struct {
			Runner struct {
				ID string `json:"id"`
			} `json:"runner"`
			Token string `json:"token"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Runner.ID != id || payload.Token == "" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("credential response incomplete or cacheable: %#v headers=%v", payload, response.Header())
		}
		return payload.Token
	}
	alphaToken := register("runner-alpha")
	betaToken := register("runner-beta")
	if dup := adminRequest(http.MethodPost, "/api/v1/system/runners", `{"id":"runner-alpha","name":"duplicate"}`); dup.Code != http.StatusConflict {
		t.Fatalf("duplicate runner status=%d body=%s", dup.Code, dup.Body.String())
	}
	if reserved := adminRequest(http.MethodPost, "/api/v1/system/runners", `{"id":"runner-bootstrap","name":"reserved"}`); reserved.Code != http.StatusConflict {
		t.Fatalf("bootstrap id reservation status=%d body=%s", reserved.Code, reserved.Body.String())
	}
	internal := func(token, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	if got := internal(alphaToken, http.MethodGet, "/internal/v1/status", ""); got.Code != http.StatusOK {
		t.Fatalf("registered token status=%d body=%s", got.Code, got.Body.String())
	}
	if got := internal("wrong-token", http.MethodGet, "/internal/v1/status", ""); got.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status=%d", got.Code)
	}
	if got := internal("bootstrap-secret", http.MethodGet, "/internal/v1/status", ""); got.Code != http.StatusOK {
		t.Fatalf("bootstrap token compatibility status=%d", got.Code)
	}

	attempt, err := st.Create(ctx, "python.invalid/task@sha256:"+strings.Repeat("a", 64), "print('synthetic')", 30)
	if err != nil {
		t.Fatal(err)
	}
	claim := internal(alphaToken, http.MethodPost, "/internal/v1/claim", "")
	if claim.Code != http.StatusOK {
		t.Fatalf("registered runner claim status=%d body=%s", claim.Code, claim.Body.String())
	}
	var claimed store.Attempt
	if err := json.Unmarshal(claim.Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.ID != attempt.ID || claimed.RunnerID != "runner-alpha" || claimed.FencingToken == 0 {
		t.Fatalf("claim was not bound to authenticated runner: %#v", claimed)
	}
	fenceBody := func(runnerID string) string {
		body, _ := json.Marshal(map[string]any{"runner_id": runnerID, "fencing_token": claimed.FencingToken})
		return string(body)
	}
	if spoofed := internal(alphaToken, http.MethodPost, "/internal/v1/attempts/"+claimed.ID.String()+"/heartbeat", fenceBody("runner-beta")); spoofed.Code != http.StatusForbidden {
		t.Fatalf("spoofed heartbeat identity status=%d body=%s", spoofed.Code, spoofed.Body.String())
	}
	if wrongOwner := internal(betaToken, http.MethodPost, "/internal/v1/attempts/"+claimed.ID.String()+"/ownership", fenceBody("runner-beta")); wrongOwner.Code != http.StatusConflict {
		t.Fatalf("other runner ownership status=%d body=%s", wrongOwner.Code, wrongOwner.Body.String())
	}
	completeBody, _ := json.Marshal(map[string]any{"runner_id": "runner-beta", "fencing_token": claimed.FencingToken, "state": "succeeded", "exit_code": 0, "logs": "", "error": ""})
	if wrongCompletion := internal(betaToken, http.MethodPost, "/internal/v1/attempts/"+claimed.ID.String()+"/complete", string(completeBody)); wrongCompletion.Code != http.StatusConflict {
		t.Fatalf("other runner completion status=%d body=%s", wrongCompletion.Code, wrongCompletion.Body.String())
	}
	invalidUsageBody := `{"runner_id":"runner-alpha","fencing_token":` + strconv.FormatInt(claimed.FencingToken, 10) + `,"state":"succeeded","exit_code":0,"observed_usage":{"peak_cpu_millicores":-1,"peak_memory_bytes":10,"samples":1}}`
	if invalidUsage := internal(alphaToken, http.MethodPost, "/internal/v1/attempts/"+claimed.ID.String()+"/complete", invalidUsageBody); invalidUsage.Code != http.StatusBadRequest {
		t.Fatalf("invalid observed usage status=%d body=%s", invalidUsage.Code, invalidUsage.Body.String())
	}
	validUsageBody := `{"runner_id":"runner-alpha","fencing_token":` + strconv.FormatInt(claimed.FencingToken, 10) + `,"state":"succeeded","exit_code":0,"observed_usage":{"peak_cpu_millicores":325,"peak_memory_bytes":8192,"samples":4}}`
	if completed := internal(alphaToken, http.MethodPost, "/internal/v1/attempts/"+claimed.ID.String()+"/complete", validUsageBody); completed.Code != http.StatusNoContent {
		t.Fatalf("attempt completion status=%d body=%s", completed.Code, completed.Body.String())
	}
	var attemptWorkspace uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT workspace_id FROM execution_attempts WHERE id=$1`, claimed.ID).Scan(&attemptWorkspace); err != nil {
		t.Fatal(err)
	}
	detailRequest := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+claimed.ID.String(), nil)
	detailRequest.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
	detailRequest.Header.Set("X-Intervalis-Workspace-ID", attemptWorkspace.String())
	completedDetail := httptest.NewRecorder()
	handler.ServeHTTP(completedDetail, detailRequest)
	if completedDetail.Code != http.StatusOK || !strings.Contains(completedDetail.Body.String(), `"observed_usage":{"peak_cpu_millicores":325,"peak_memory_bytes":8192,"samples":4}`) {
		t.Fatalf("authorized attempt detail lost observed usage: status=%d body=%s", completedDetail.Code, completedDetail.Body.String())
	}
	if !strings.Contains(completedDetail.Body.String(), `"effective_limits":{"memory_bytes":`) {
		t.Fatalf("authorized attempt detail lost enforced limits: %s", completedDetail.Body.String())
	}
	resourceBody := `{"runner_id":"runner-beta","profile":"development","telemetry":"healthy","storage_telemetry":"available","wait_reason":"","effective_memory_free_bytes":8192,"effective_cpu_cores":1,"docker_root_free_bytes":987654321,"minimum_docker_free_bytes":100000}`
	if report := internal(betaToken, http.MethodPost, "/internal/v1/resource-status", resourceBody); report.Code != http.StatusNoContent {
		t.Fatalf("runner status report=%d body=%s", report.Code, report.Body.String())
	}
	for _, body := range []string{
		`{"runner_id":"runner-beta","profile":"development","telemetry":"healthy","storage_telemetry":"bogus","docker_root_free_bytes":0,"minimum_docker_free_bytes":0}`,
		`{"runner_id":"runner-beta","profile":"development","telemetry":"healthy","storage_telemetry":"available","docker_root_free_bytes":-1,"minimum_docker_free_bytes":0}`,
		`{"runner_id":"runner-beta","profile":"development","telemetry":"healthy","storage_telemetry":"available","docker_root_free_bytes":1,"minimum_docker_free_bytes":-1}`,
		`{"runner_id":"runner-beta","profile":"development","telemetry":"healthy","storage_telemetry":"unavailable","docker_root_free_bytes":1,"minimum_docker_free_bytes":0}`,
	} {
		if invalid := internal(betaToken, http.MethodPost, "/internal/v1/resource-status", body); invalid.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid storage status accepted: status=%d body=%s", invalid.Code, invalid.Body.String())
		}
	}
	srv.resourceStatusMu.Lock()
	srv.resourceStatus = nil
	srv.resourceStatusMu.Unlock()
	persistedStatus := adminRequest(http.MethodGet, "/api/v1/system/resources", "")
	if persistedStatus.Code != http.StatusOK || !strings.Contains(persistedStatus.Body.String(), `"runner_id":"runner-beta"`) ||
		!strings.Contains(persistedStatus.Body.String(), `"storage_telemetry":"available"`) || !strings.Contains(persistedStatus.Body.String(), `"docker_root_free_bytes":987654321`) ||
		!strings.Contains(persistedStatus.Body.String(), `"minimum_docker_free_bytes":100000`) {
		t.Fatalf("persisted latest runner status=%d body=%s", persistedStatus.Code, persistedStatus.Body.String())
	}
	viewerResources := viewerRequest(http.MethodGet, "/api/v1/system/resources", "")
	if viewerResources.Code != http.StatusOK || strings.Contains(viewerResources.Body.String(), `"docker_root_free_bytes"`) || strings.Contains(viewerResources.Body.String(), `"storage_telemetry"`) {
		t.Fatalf("non-admin resource summary disclosed Docker storage: status=%d body=%s", viewerResources.Code, viewerResources.Body.String())
	}
	legacyResourceBody := `{"runner_id":"runner-alpha","profile":"development","telemetry":"degraded","wait_reason":"legacy runner","effective_memory_free_bytes":4096,"effective_cpu_cores":0.5}`
	if legacyReport := internal(alphaToken, http.MethodPost, "/internal/v1/resource-status", legacyResourceBody); legacyReport.Code != http.StatusNoContent {
		t.Fatalf("legacy Runner report was rejected: status=%d body=%s", legacyReport.Code, legacyReport.Body.String())
	}
	list := adminRequest(http.MethodGet, "/api/v1/system/runners", "")
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), alphaToken) || strings.Contains(list.Body.String(), betaToken) ||
		!strings.Contains(list.Body.String(), `"runner-beta"`) || !strings.Contains(list.Body.String(), `"resource_status"`) ||
		!strings.Contains(list.Body.String(), `"storage_telemetry":"unavailable"`) || !strings.Contains(list.Body.String(), `"docker_root_free_bytes":0`) {
		t.Fatalf("runner list exposed credentials or lost status: status=%d body=%s", list.Code, list.Body.String())
	}
	rotation := adminRequest(http.MethodPost, "/api/v1/system/runners/runner-beta/rotate-token", `{}`)
	if rotation.Code != http.StatusOK || rotation.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("rotate status=%d headers=%v body=%s", rotation.Code, rotation.Header(), rotation.Body.String())
	}
	var rotated struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rotation.Body.Bytes(), &rotated); err != nil || rotated.Token == "" {
		t.Fatalf("rotated token absent: %#v err=%v", rotated, err)
	}
	if got := internal(betaToken, http.MethodGet, "/internal/v1/status", ""); got.Code != http.StatusUnauthorized {
		t.Fatalf("old token remained valid after rotation: %d", got.Code)
	}
	if got := internal(rotated.Token, http.MethodGet, "/internal/v1/status", ""); got.Code != http.StatusOK {
		t.Fatalf("rotated token failed: %d %s", got.Code, got.Body.String())
	}
	revoke := adminRequest(http.MethodPost, "/api/v1/system/runners/runner-beta/revoke", `{}`)
	if revoke.Code != http.StatusOK {
		t.Fatalf("revoke status=%d body=%s", revoke.Code, revoke.Body.String())
	}
	if got := internal(rotated.Token, http.MethodGet, "/internal/v1/status", ""); got.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token remained valid: %d", got.Code)
	}
	if got := adminRequest(http.MethodPost, "/api/v1/system/runners/runner-beta/rotate-token", `{}`); got.Code != http.StatusConflict {
		t.Fatalf("disabled runner token rotation status=%d body=%s", got.Code, got.Body.String())
	}
}
