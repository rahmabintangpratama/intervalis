package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
)

func TestWorkflowRerunPreservesInputsAndPinsSelectedVersionPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	var workspaceID uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, Workspace{ID: workspaceID, Role: "owner"})
	var actor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, "rerun-"+integrationSuffix()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	version := createPublishedScript(t, st, ctx, "rerun-valid", "python@sha256:"+repeatHex('a', 64))
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "rerun-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: version.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	firstVersion, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := json.RawMessage(`{"batch":"synthetic-42"}`)
	source, err := st.StartWorkflow(ctx, firstVersion.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if source.ScheduledAt != nil || source.DataIntervalStart != nil || source.DataIntervalEnd != nil {
		t.Fatalf("manual run unexpectedly has schedule metadata: scheduled=%v start=%v end=%v", source.ScheduledAt, source.DataIntervalStart, source.DataIntervalEnd)
	}
	if _, err := st.RerunWorkflow(ctx, source.ID, firstVersion.ID, actor); !errors.Is(err, ErrWorkflowRunNotTerminal) {
		t.Fatalf("rerun of active run returned %v", err)
	}
	scheduledAt := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	intervalStart := scheduledAt.Add(-time.Hour)
	if _, err := st.Pool.Exec(ctx, `UPDATE workflow_runs SET state='succeeded',finished_at=clock_timestamp(),scheduled_at=$2,data_interval_start=$3,data_interval_end=$2 WHERE id=$1`, source.ID, scheduledAt, intervalStart); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkflowDraft(ctx, wf.ID); err != nil {
		t.Fatal(err)
	}
	secondVersion, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.RerunWorkflow(ctx, source.ID, secondVersion.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	if run.ScheduledAt == nil || run.DataIntervalStart == nil || run.DataIntervalEnd == nil || !run.ScheduledAt.Equal(scheduledAt) || !run.DataIntervalStart.Equal(intervalStart) || !run.DataIntervalEnd.Equal(scheduledAt) {
		t.Fatalf("rerun did not preserve schedule context: scheduled=%v start=%v end=%v", run.ScheduledAt, run.DataIntervalStart, run.DataIntervalEnd)
	}
	storedRun, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedRun.ScheduledAt == nil || storedRun.DataIntervalStart == nil || storedRun.DataIntervalEnd == nil || !storedRun.ScheduledAt.Equal(scheduledAt) || !storedRun.DataIntervalStart.Equal(intervalStart) || !storedRun.DataIntervalEnd.Equal(scheduledAt) {
		t.Fatalf("stored rerun did not preserve schedule context: scheduled=%v start=%v end=%v", storedRun.ScheduledAt, storedRun.DataIntervalStart, storedRun.DataIntervalEnd)
	}
	if run.WorkflowVersionID != secondVersion.ID || !jsonEqual(run.InputSnapshot, input) || run.RerunOfID == nil || *run.RerunOfID != source.ID {
		t.Fatalf("rerun did not preserve input, selected version, and lineage: %#v", run)
	}
	var auditCount int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE workspace_id=$1 AND action='workflow_run.rerun_requested' AND details->>'source_workflow_run_id'=$2`, workspaceID, source.ID.String()).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("rerun audit count=%d err=%v", auditCount, err)
	}
	otherWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "different-rerun-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: version.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	otherVersion, err := st.PublishWorkflow(ctx, otherWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RerunWorkflow(ctx, source.ID, otherVersion.ID, actor); !IsNoRows(err) {
		t.Fatalf("rerun accepted a version from another workflow: %v", err)
	}
	otherWorkspace := createWorkspaceForRerunTest(t, st, ctx)
	if _, err := st.RerunWorkflow(WithWorkspace(context.Background(), Workspace{ID: otherWorkspace.ID, Role: "owner"}), source.ID, secondVersion.ID, actor); !IsNoRows(err) {
		t.Fatalf("cross-workspace rerun source was visible: %v", err)
	}
}

func repeatHex(c byte, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

func createWorkspaceForRerunTest(t *testing.T, st *Store, ctx context.Context) Workspace {
	t.Helper()
	var id uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO workspaces(name,slug) VALUES($1,$2) RETURNING id`, "Rerun Isolation "+integrationSuffix(), "rerun-isolation-"+integrationSuffix()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return Workspace{ID: id, Role: "owner"}
}
