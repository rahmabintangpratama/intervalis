package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestWorkflowRunHistoryWorkspaceSearchStateAndCursorPostgres(t *testing.T) {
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
	schema := "workflow_history_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	workspaceA, err := st.CreateWorkspace(ctx, actor, "History A")
	if err != nil {
		t.Fatal(err)
	}
	workspaceB, err := st.CreateWorkspace(ctx, actor, "History B")
	if err != nil {
		t.Fatal(err)
	}
	insertWorkflow := func(workspace Workspace, name string) (uuid.UUID, uuid.UUID) {
		t.Helper()
		var workflowID, versionID uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions(workspace_id,name) VALUES($1,$2) RETURNING id`, workspace.ID, name).Scan(&workflowID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO workflow_versions(workspace_id,workflow_id,version,definition,published_at)
			VALUES($1,$2,1,'{"tasks":[]}'::jsonb,clock_timestamp()) RETURNING id`, workspace.ID, workflowID).Scan(&versionID); err != nil {
			t.Fatal(err)
		}
		return workflowID, versionID
	}
	workflowA, versionA := insertWorkflow(workspaceA, "Alpha%_workflow")
	_, versionB := insertWorkflow(workspaceB, "Beta workflow")
	_, standardVersion := insertWorkflow(workspaceA, "Alpha standard workflow")
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertRun := func(workspace Workspace, version uuid.UUID, state string, createdAt time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO workflow_runs(workspace_id,workflow_version_id,state,input_snapshot,created_at)
			VALUES($1,$2,$3,'{}'::jsonb,$4)`, workspace.ID, version, state, createdAt); err != nil {
			t.Fatal(err)
		}
	}
	insertRun(workspaceA, versionA, "queued", now)
	insertRun(workspaceA, standardVersion, "succeeded", now.Add(-time.Second))
	insertRun(workspaceA, versionA, "failed", now.Add(-2*time.Second))
	insertRun(workspaceB, versionB, "succeeded", now.Add(time.Second))

	if _, err := st.ListWorkflowRuns(ctx, 10, nil, "", ""); err != ErrWorkflowHistoryUnscoped {
		t.Fatalf("unscoped history query error=%v, want workspace-scope error", err)
	}
	workspaceCtx := WithWorkspace(ctx, workspaceA)
	first, err := st.ListWorkflowRuns(workspaceCtx, 2, nil, "", "")
	if err != nil || len(first) != 2 {
		t.Fatalf("first history page=%#v err=%v", first, err)
	}
	if first[0].State != "queued" || first[1].State != "succeeded" || first[0].WorkflowID != workflowA && first[1].WorkflowID != workflowA {
		t.Fatalf("unexpected newest-first page or foreign workspace item: %#v", first)
	}
	second, err := st.ListWorkflowRuns(workspaceCtx, 2, &Cursor{CreatedAt: first[1].CreatedAt, ID: first[1].ID}, "", "")
	if err != nil || len(second) != 1 || second[0].State != "failed" {
		t.Fatalf("second history page=%#v err=%v", second, err)
	}
	if second[0].WorkflowID != workflowA {
		t.Fatalf("foreign workspace workflow leaked into page: %#v", second[0])
	}
	literal, err := st.ListWorkflowRuns(workspaceCtx, 10, nil, "%_", "")
	if err != nil || len(literal) != 2 {
		t.Fatalf("literal substring results=%#v err=%v, want the two runs of Alpha%%_workflow", literal, err)
	}
	for _, item := range literal {
		if item.WorkflowName != "Alpha%_workflow" {
			t.Fatalf("search treated %% or _ as wildcard: %#v", item)
		}
	}
	filtered, err := st.ListWorkflowRuns(workspaceCtx, 10, nil, "Alpha", "succeeded")
	if err != nil || len(filtered) != 1 || filtered[0].State != "succeeded" || filtered[0].WorkflowName != "Alpha standard workflow" {
		t.Fatalf("combined query and state filter=%#v err=%v", filtered, err)
	}
}
