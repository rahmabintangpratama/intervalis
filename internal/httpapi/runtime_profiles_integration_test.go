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

func TestRuntimeProfileRoutesAdminAndScriptSelectionPostgres(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootConfig, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "runtime_profile_api_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var admin, viewer uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','viewer') RETURNING id`, uuid.NewString()+"@example.test").Scan(&viewer); err != nil {
		t.Fatal(err)
	}
	workspace, err := st.CreateWorkspace(ctx, admin, "Runtime profiles")
	if err != nil {
		t.Fatal(err)
	}
	const adminSession, adminCSRF = "profile-admin-session", "profile-admin-csrf"
	const viewerSession, viewerCSRF = "profile-viewer-session", "profile-viewer-csrf"
	if err := st.CreateSession(ctx, admin, auth.HashToken(adminSession), auth.HashToken(adminCSRF), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, viewer, auth.HashToken(viewerSession), auth.HashToken(viewerCSRF), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	imageV1 := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	imageV2 := "node:22-alpine@sha256:" + strings.Repeat("b", 64)
	srv := &Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}, AllowedImages: []string{imageV1, imageV2}, TrustedRegistries: []string{"docker.io"}}}
	handler := srv.Handler()
	request := func(method, path, body, session, csrf, workspaceID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		if workspaceID != "" {
			req.Header.Set("X-Intervalis-Workspace-ID", workspaceID)
		}
		if method != http.MethodGet {
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrf})
			req.Header.Set(csrfHeaderName, csrf)
			req.Header.Set("Origin", "https://intervalis.example")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	create := request(http.MethodPost, "/api/v1/runtime-profiles", `{"name":"Python base","runtime":"python","image":"`+imageV1+`"}`, adminSession, adminCSRF, "")
	if create.Code != http.StatusCreated {
		t.Fatalf("create profile status=%d body=%s", create.Code, create.Body.String())
	}
	var profile store.RuntimeProfile
	if err := json.Unmarshal(create.Body.Bytes(), &profile); err != nil {
		t.Fatal(err)
	}
	if profile.CurrentVersion.Runtime != "python" || profile.CurrentVersion.Image != imageV1 {
		t.Fatalf("profile version response %#v", profile)
	}
	viewerCreate := request(http.MethodPost, "/api/v1/runtime-profiles", `{"name":"Denied","runtime":"python","image":"`+imageV1+`"}`, viewerSession, viewerCSRF, "")
	if viewerCreate.Code != http.StatusForbidden {
		t.Fatalf("viewer created profile: status=%d body=%s", viewerCreate.Code, viewerCreate.Body.String())
	}
	customRuntime := request(http.MethodPost, "/api/v1/runtime-profiles", `{"name":"Ruby","runtime":"ruby","image":"`+imageV1+`","source_filename":"task.rb","executable":"ruby","arguments":["/tmp/task.rb"]}`, adminSession, adminCSRF, "")
	if customRuntime.Code != http.StatusCreated || !strings.Contains(customRuntime.Body.String(), `"runtime":"ruby"`) || !strings.Contains(customRuntime.Body.String(), `"executable":"ruby"`) {
		t.Fatalf("declarative runtime create status=%d body=%s", customRuntime.Code, customRuntime.Body.String())
	}
	badRuntime := request(http.MethodPost, "/api/v1/runtime-profiles", `{"name":"Invalid","runtime":"ruby;run","image":"`+imageV1+`"}`, adminSession, adminCSRF, "")
	if badRuntime.Code != http.StatusBadRequest {
		t.Fatalf("invalid runtime key status=%d body=%s", badRuntime.Code, badRuntime.Body.String())
	}
	newRegistryImage := "python:3.11-alpine@sha256:" + strings.Repeat("c", 64)
	newRuntimeImage := request(http.MethodPost, "/api/v1/runtime-profiles", `{"name":"Python 3.11","runtime":"python311","image":"`+newRegistryImage+`","source_filename":"task.py","executable":"python","arguments":[]}`, adminSession, adminCSRF, "")
	if newRuntimeImage.Code != http.StatusCreated || !strings.Contains(newRuntimeImage.Body.String(), newRegistryImage) {
		t.Fatalf("administrator could not publish an additional trusted-registry image: %d %s", newRuntimeImage.Code, newRuntimeImage.Body.String())
	}
	badImage := request(http.MethodPost, "/api/v1/runtime-profiles", `{"name":"Untrusted image","runtime":"python","image":"quay.io/library/python:3.12-alpine@sha256:`+strings.Repeat("c", 64)+`"}`, adminSession, adminCSRF, "")
	if badImage.Code != http.StatusBadRequest {
		t.Fatalf("untrusted registry image status=%d body=%s", badImage.Code, badImage.Body.String())
	}
	registries := request(http.MethodGet, "/api/v1/runtime-registries", "", adminSession, "", "")
	if registries.Code != http.StatusOK || !strings.Contains(registries.Body.String(), "docker.io") {
		t.Fatalf("administrator could not inspect registry policy: %d %s", registries.Code, registries.Body.String())
	}
	if denied := request(http.MethodGet, "/api/v1/runtime-registries", "", viewerSession, "", ""); denied.Code != http.StatusForbidden {
		t.Fatalf("non-administrator could inspect registry policy: %d %s", denied.Code, denied.Body.String())
	}

	createScript := request(http.MethodPost, "/api/v1/scripts", `{"name":"Pinned via profile","description":"","runtime_profile_version_id":"`+profile.CurrentVersion.ID.String()+`","source":"print('profile')"}`, adminSession, adminCSRF, workspace.ID.String())
	if createScript.Code != http.StatusCreated || !strings.Contains(createScript.Body.String(), `"runtime":"python"`) || !strings.Contains(createScript.Body.String(), `"image":"`+imageV1+`"`) || !strings.Contains(createScript.Body.String(), `"runtime_profile_version_id":"`+profile.CurrentVersion.ID.String()+`"`) {
		t.Fatalf("script did not resolve profile runtime/image: status=%d body=%s", createScript.Code, createScript.Body.String())
	}
	versionResponse := request(http.MethodPost, "/api/v1/runtime-profiles/"+profile.ID.String()+"/versions", `{"runtime":"node","image":"`+imageV2+`"}`, adminSession, adminCSRF, "")
	if versionResponse.Code != http.StatusCreated || !strings.Contains(versionResponse.Body.String(), `"version":2`) {
		t.Fatalf("profile version status=%d body=%s", versionResponse.Code, versionResponse.Body.String())
	}
	inactive := request(http.MethodPatch, "/api/v1/runtime-profiles/"+profile.ID.String(), `{"active":false}`, adminSession, adminCSRF, "")
	if inactive.Code != http.StatusOK || !strings.Contains(inactive.Body.String(), `"active":false`) {
		t.Fatalf("deactivate profile status=%d body=%s", inactive.Code, inactive.Body.String())
	}
	var createdScript store.Script
	if err := json.Unmarshal(createScript.Body.Bytes(), &createdScript); err != nil || len(createdScript.Versions) == 0 {
		t.Fatalf("decode created script: err=%v body=%s", err, createScript.Body.String())
	}
	updateInactiveDraft := request(http.MethodPatch, "/api/v1/scripts/"+createdScript.ID.String()+"/draft", `{"name":"Pinned via profile","description":"edited while inactive","runtime_profile_version_id":"`+profile.CurrentVersion.ID.String()+`","source":"print('retained')"}`, adminSession, adminCSRF, workspace.ID.String())
	if updateInactiveDraft.Code != http.StatusOK || !strings.Contains(updateInactiveDraft.Body.String(), `"image":"`+imageV1+`"`) {
		t.Fatalf("could not retain existing inactive profile pin while editing draft: status=%d body=%s", updateInactiveDraft.Code, updateInactiveDraft.Body.String())
	}
	inactivePublish := request(http.MethodPost, "/api/v1/scripts/"+createdScript.ID.String()+"/publish", "{}", adminSession, adminCSRF, workspace.ID.String())
	if inactivePublish.Code != http.StatusConflict {
		t.Fatalf("published draft with inactive profile: status=%d body=%s", inactivePublish.Code, inactivePublish.Body.String())
	}
	viewerList := request(http.MethodGet, "/api/v1/runtime-profiles", "", viewerSession, viewerCSRF, "")
	if viewerList.Code != http.StatusOK || strings.Contains(viewerList.Body.String(), profile.ID.String()) {
		t.Fatalf("viewer saw inactive profile: status=%d body=%s", viewerList.Code, viewerList.Body.String())
	}
	inactiveSelection := request(http.MethodPost, "/api/v1/scripts", `{"name":"Inactive profile","runtime_profile_version_id":"`+profile.CurrentVersion.ID.String()+`","source":"print('no')"}`, adminSession, adminCSRF, workspace.ID.String())
	if inactiveSelection.Code != http.StatusConflict {
		t.Fatalf("inactive profile selected for new script: status=%d body=%s", inactiveSelection.Code, inactiveSelection.Body.String())
	}
}
