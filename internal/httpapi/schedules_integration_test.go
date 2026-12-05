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
	otherWorkspace, err := st.CreateWorkspace(ctx, actorID, "Other schedule workspace")
	if err != nil {
		t.Fatal(err)
	}
	denied := request(otherWorkspace.ID.String())
	if denied.Code != http.StatusNotFound {
		t.Fatalf("cross-workspace schedule occurrence request returned %d: %s", denied.Code, denied.Body.String())
	}
}
