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

func TestScheduleOccurrenceListIsWorkspaceScopedPostgres(t *testing.T) {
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
	schema := "schedule_api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var workspaceID, actorID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, "schedule-api-"+strings.ReplaceAll(uuid.NewString(), "-", "")+"@example.test").Scan(&actorID); err != nil {
		t.Fatal(err)
	}
	workspaceCtx := store.WithWorkspace(ctx, store.Workspace{ID: workspaceID, Role: "owner"})
	image := "python@sha256:" + strings.Repeat("a", 64)
	script, err := st.CreateScript(workspaceCtx, store.ScriptInput{Name: "schedule-api-script", Runtime: "python", Image: image, Source: "print('schedule')"})
	if err != nil {
		t.Fatal(err)
	}
	scriptVersion, err := st.PublishScript(workspaceCtx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	workflowRecord, err := st.CreateWorkflow(workspaceCtx, store.WorkflowInput{Name: "schedule-api-workflow", Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: scriptVersion.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(workspaceCtx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	onceAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	schedule, err := st.CreateSchedule(workspaceCtx, store.ScheduleInput{Name: "schedule-api-once", WorkflowVersionID: workflowVersion.ID, Kind: "once", Timezone: "UTC", StartsAt: onceAt, OnceAt: &onceAt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.BackfillSchedule(workspaceCtx, schedule.ID, actorID, onceAt.Add(-time.Minute), onceAt.Add(time.Minute), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ListScheduledOccurrences(workspaceCtx, schedule.ID, 50); err != nil {
		t.Fatalf("direct schedule occurrence query failed: %v", err)
	}
	const sessionToken, csrfToken = "schedule-api-session-token", "schedule-api-csrf-token"
	if err := st.CreateSession(ctx, actorID, auth.HashToken(sessionToken), auth.HashToken(csrfToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	handler := (&Server{Store: st, Config: config.Config{AllowedOrigins: []string{"https://intervalis.example"}}}).Handler()
	request := func(workspace string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/schedules/"+schedule.ID.String()+"/occurrences", nil)
		req.Header.Set("X-Intervalis-Workspace-ID", workspace)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	response := request(workspaceID.String())
	if response.Code != http.StatusOK {
		t.Fatalf("scoped schedule occurrence request returned %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Items []store.ScheduledOccurrence `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || len(payload.Items) != 1 || payload.Items[0].ScheduleID != schedule.ID {
		t.Fatalf("schedule occurrence response=%s err=%v", response.Body.String(), err)
	}
	requestRoute := func(method, path, workspace, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Intervalis-Workspace-ID", workspace)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://intervalis.example")
			req.Header.Set(csrfHeaderName, csrfToken)
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: csrfToken})
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	createdAt := onceAt.Add(48 * time.Hour)
	createInput := store.ScheduleInput{Name: "schedule-api-created", WorkflowVersionID: workflowVersion.ID, Kind: "once", Timezone: "UTC", StartsAt: createdAt, OnceAt: &createdAt, MisfirePolicy: "catch_up", MisfireGraceSeconds: 60, CatchupLimit: 3, OverlapPolicy: "forbid", MaxConcurrent: 1}
	createBody, err := json.Marshal(createInput)
	if err != nil {
		t.Fatal(err)
	}
	createResponse := requestRoute(http.MethodPost, "/api/v1/schedules", workspaceID.String(), string(createBody))
	if createResponse.Code != http.StatusCreated {
		t.Fatalf("schedule create returned %d: %s", createResponse.Code, createResponse.Body.String())
	}
	var createdSchedule store.Schedule
	if err := json.Unmarshal(createResponse.Body.Bytes(), &createdSchedule); err != nil {
		t.Fatal(err)
	}
	createdRevisions, err := st.ListScheduleRevisions(workspaceCtx, createdSchedule.ID, 10)
	if err != nil || len(createdRevisions) != 1 || createdRevisions[0].ActorID == nil || *createdRevisions[0].ActorID != actorID {
		t.Fatalf("created schedule revisions=%#v err=%v, want authenticated creator", createdRevisions, err)
	}
	var createdAuditActor uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT actor_user_id FROM intervalis_audit_events WHERE action='schedule.created' AND target_id=$1`, createdSchedule.ID.String()).Scan(&createdAuditActor); err != nil || createdAuditActor != actorID {
		t.Fatalf("schedule creation audit actor=%s err=%v, want %s", createdAuditActor, err, actorID)
	}
	pauseResponse := requestRoute(http.MethodPost, "/api/v1/schedules/"+createdSchedule.ID.String()+"/enabled", workspaceID.String(), `{"enabled":false}`)
	var pausedSchedule store.Schedule
	if pauseResponse.Code != http.StatusOK || json.Unmarshal(pauseResponse.Body.Bytes(), &pausedSchedule) != nil || pausedSchedule.Enabled {
		t.Fatalf("schedule pause returned %d: %s", pauseResponse.Code, pauseResponse.Body.String())
	}
	var pauseAuditActor uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT actor_user_id FROM intervalis_audit_events WHERE action='schedule.paused' AND target_id=$1`, createdSchedule.ID.String()).Scan(&pauseAuditActor); err != nil || pauseAuditActor != actorID {
		t.Fatalf("schedule pause audit actor=%s err=%v, want %s", pauseAuditActor, err, actorID)
	}
	updatedAt := onceAt.Add(24 * time.Hour)
	updateInput := store.ScheduleInput{
		Name: "schedule-api-once-updated", WorkflowVersionID: workflowVersion.ID, Kind: "once",
		Timezone: "UTC", StartsAt: updatedAt, OnceAt: &updatedAt, MisfirePolicy: "catch_up",
		MisfireGraceSeconds: 60, CatchupLimit: 3, OverlapPolicy: "forbid", MaxConcurrent: 1,
	}
	updateBody, err := json.Marshal(updateInput)
	if err != nil {
		t.Fatal(err)
	}
	updatedResponse := requestRoute(http.MethodPut, "/api/v1/schedules/"+schedule.ID.String(), workspaceID.String(), string(updateBody))
	if updatedResponse.Code != http.StatusOK {
		t.Fatalf("schedule update returned %d: %s", updatedResponse.Code, updatedResponse.Body.String())
	}
	var updatedSchedule store.Schedule
	if err := json.Unmarshal(updatedResponse.Body.Bytes(), &updatedSchedule); err != nil || updatedSchedule.Name != updateInput.Name {
		t.Fatalf("updated schedule=%s err=%v", updatedResponse.Body.String(), err)
	}
	revisionsResponse := requestRoute(http.MethodGet, "/api/v1/schedules/"+schedule.ID.String()+"/revisions", workspaceID.String(), "")
	if revisionsResponse.Code != http.StatusOK {
		t.Fatalf("schedule revisions returned %d: %s", revisionsResponse.Code, revisionsResponse.Body.String())
	}
	var revisionsPayload struct {
		Items []store.ScheduleRevision `json:"items"`
	}
	if err := json.Unmarshal(revisionsResponse.Body.Bytes(), &revisionsPayload); err != nil || len(revisionsPayload.Items) < 2 {
		t.Fatalf("schedule revisions=%s err=%v, want creation and edit revisions", revisionsResponse.Body.String(), err)
	}
	var revisionConfig struct {
		Name string `json:"name"`
	}
	if revisionsPayload.Items[0].ActorID == nil || *revisionsPayload.Items[0].ActorID != actorID || json.Unmarshal(revisionsPayload.Items[0].Config, &revisionConfig) != nil || revisionConfig.Name != updateInput.Name {
		t.Fatalf("latest revision=%#v, want current actor and updated configuration", revisionsPayload.Items[0])
	}
	if _, err := pool.Exec(ctx, `UPDATE schedules SET next_run_at=clock_timestamp()-interval '1 second' WHERE id=$1`, schedule.ID); err != nil {
		t.Fatal(err)
	}
	dueResponse := requestRoute(http.MethodPut, "/api/v1/schedules/"+schedule.ID.String(), workspaceID.String(), string(updateBody))
	if dueResponse.Code != http.StatusConflict || !strings.Contains(dueResponse.Body.String(), "due occurrence") {
		t.Fatalf("editing a schedule with a due occurrence returned %d: %s", dueResponse.Code, dueResponse.Body.String())
	}
	otherWorkspace, err := st.CreateWorkspace(ctx, actorID, "Other schedule workspace")
	if err != nil {
		t.Fatal(err)
	}
	denied := request(otherWorkspace.ID.String())
	if denied.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace schedule occurrence request returned %d: %s", denied.Code, denied.Body.String())
	}
	deniedRevisions := requestRoute(http.MethodGet, "/api/v1/schedules/"+schedule.ID.String()+"/revisions", otherWorkspace.ID.String(), "")
	if deniedRevisions.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace schedule revisions returned %d: %s", deniedRevisions.Code, deniedRevisions.Body.String())
	}
	deniedUpdate := requestRoute(http.MethodPut, "/api/v1/schedules/"+schedule.ID.String(), otherWorkspace.ID.String(), string(updateBody))
	if deniedUpdate.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace schedule update returned %d: %s", deniedUpdate.Code, deniedUpdate.Body.String())
	}
}
