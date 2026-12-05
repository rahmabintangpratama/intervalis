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
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRestorePublishedVersionsToDraftAPIWorkspaceScopePostgres(t *testing.T) {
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
	schema := "version_restore_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	}{{"restore-owner@example.test", &ownerID}, {"restore-other@example.test", &otherID}} {
		if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, account.email).Scan(account.id); err != nil {
			t.Fatal(err)
		}
	}
	ownerWorkspace, err := st.CreateWorkspace(ctx, ownerID, "Version restore owner")
	if err != nil {
		t.Fatal(err)
	}
	otherWorkspace, err := st.CreateWorkspace(ctx, otherID, "Version restore other")
	if err != nil {
		t.Fatal(err)
	}
	ownerContext := store.WithWorkspace(ctx, ownerWorkspace)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("f", 64)
	script, err := st.CreateScript(ownerContext, store.ScriptInput{Name: "restore-script", Runtime: "python", Image: image, Source: "print('old')"})
	if err != nil {
		t.Fatal(err)
	}
	scriptV1, err := st.PublishScript(ownerContext, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateScriptDraft(ownerContext, script.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateScriptDraft(ownerContext, script.ID, store.ScriptInput{Name: script.Name, Runtime: "python", Image: image, Source: "print('new')"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishScript(ownerContext, script.ID, []string{image}); err != nil {
		t.Fatal(err)
	}
	foreignScript, err := st.CreateScript(store.WithWorkspace(ctx, otherWorkspace), store.ScriptInput{Name: "foreign-script", Runtime: "python", Image: image, Source: "print('other')"})
	if err != nil {
		t.Fatal(err)
	}
	foreignScriptV1, err := st.PublishScript(store.WithWorkspace(ctx, otherWorkspace), foreignScript.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	sameWorkspaceForeignScript, err := st.CreateScript(ownerContext, store.ScriptInput{Name: "same-workspace-script", Runtime: "python", Image: image, Source: "print('same workspace')"})
	if err != nil {
		t.Fatal(err)
	}
	sameWorkspaceForeignScriptV1, err := st.PublishScript(ownerContext, sameWorkspaceForeignScript.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	unpublishedScript, err := st.CreateScript(ownerContext, store.ScriptInput{Name: "unpublished-script", Runtime: "python", Image: image, Source: "print('draft')"})
	if err != nil {
		t.Fatal(err)
	}

	workflowRecord, err := st.CreateWorkflow(ownerContext, store.WorkflowInput{Name: "restore-workflow", Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Old task", ScriptVersionID: scriptV1.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	workflowV1, err := st.PublishWorkflow(ownerContext, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkflowDraft(ownerContext, workflowRecord.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateWorkflowDraft(ownerContext, workflowRecord.ID, workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "New task", ScriptVersionID: scriptV1.ID.String()}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishWorkflow(ownerContext, workflowRecord.ID); err != nil {
		t.Fatal(err)
	}
	foreignWorkflow, err := st.CreateWorkflow(ownerContext, store.WorkflowInput{Name: "same-workspace-foreign-workflow", Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "other", Name: "Other", ScriptVersionID: scriptV1.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	foreignWorkflowV1, err := st.PublishWorkflow(ownerContext, foreignWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}

	const ownerSession, ownerCSRF = "restore-owner-session", "restore-owner-csrf"
	const otherSession, otherCSRF = "restore-other-session", "restore-other-csrf"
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
	handler := (&Server{Store: st, Config: config.Config{AllowedOrigins: []string{origin}}}).Handler()
	request := func(session, csrf, workspaceID, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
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
	scriptPath := "/api/v1/scripts/" + script.ID.String() + "/versions/" + scriptV1.ID.String() + "/draft"
	scriptRestored := request(ownerSession, ownerCSRF, ownerWorkspace.ID.String(), scriptPath)
	if scriptRestored.Code != http.StatusCreated {
		t.Fatalf("script restore returned %d: %s", scriptRestored.Code, scriptRestored.Body.String())
	}
	var scriptDraft store.ScriptVersion
	if err := json.Unmarshal(scriptRestored.Body.Bytes(), &scriptDraft); err != nil || scriptDraft.Source != scriptV1.Source || scriptDraft.PublishedAt != nil || scriptDraft.Version != 3 {
		t.Fatalf("script restore response = %s, decode error=%v", scriptRestored.Body.String(), err)
	}
	if duplicate := request(ownerSession, ownerCSRF, ownerWorkspace.ID.String(), scriptPath); duplicate.Code != http.StatusConflict {
		t.Fatalf("restore over current script draft returned %d: %s", duplicate.Code, duplicate.Body.String())
	}
	for _, path := range []string{
		"/api/v1/scripts/" + script.ID.String() + "/versions/" + sameWorkspaceForeignScriptV1.ID.String() + "/draft",
		"/api/v1/scripts/" + script.ID.String() + "/versions/" + foreignScriptV1.ID.String() + "/draft",
		"/api/v1/scripts/" + unpublishedScript.ID.String() + "/versions/" + unpublishedScript.Versions[0].ID.String() + "/draft",
	} {
		if response := request(ownerSession, ownerCSRF, ownerWorkspace.ID.String(), path); response.Code != http.StatusNotFound {
			t.Fatalf("invalid script restore target returned %d: %s", response.Code, response.Body.String())
		}
	}
	if response := request(otherSession, otherCSRF, otherWorkspace.ID.String(), scriptPath); response.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace script restore returned %d: %s", response.Code, response.Body.String())
	}

	workflowPath := "/api/v1/workflows/" + workflowRecord.ID.String() + "/versions/" + workflowV1.ID.String() + "/draft"
	workflowRestored := request(ownerSession, ownerCSRF, ownerWorkspace.ID.String(), workflowPath)
	if workflowRestored.Code != http.StatusCreated {
		t.Fatalf("workflow restore returned %d: %s", workflowRestored.Code, workflowRestored.Body.String())
	}
	var workflowDraft store.WorkflowVersion
	if err := json.Unmarshal(workflowRestored.Body.Bytes(), &workflowDraft); err != nil || workflowDraft.PublishedAt != nil || workflowDraft.Version != 3 || workflowDraft.Definition.Tasks[0].Name != "Old task" {
		t.Fatalf("workflow restore response = %s, decode error=%v", workflowRestored.Body.String(), err)
	}
	if duplicate := request(ownerSession, ownerCSRF, ownerWorkspace.ID.String(), workflowPath); duplicate.Code != http.StatusConflict {
		t.Fatalf("restore over current workflow draft returned %d: %s", duplicate.Code, duplicate.Body.String())
	}
	if response := request(ownerSession, ownerCSRF, ownerWorkspace.ID.String(), "/api/v1/workflows/"+workflowRecord.ID.String()+"/versions/"+foreignWorkflowV1.ID.String()+"/draft"); response.Code != http.StatusNotFound {
		t.Fatalf("cross-definition workflow version restore returned %d: %s", response.Code, response.Body.String())
	}
	if response := request(otherSession, otherCSRF, otherWorkspace.ID.String(), workflowPath); response.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace workflow restore returned %d: %s", response.Code, response.Body.String())
	}
}
