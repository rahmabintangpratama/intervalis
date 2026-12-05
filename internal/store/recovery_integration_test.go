package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
)

func TestUnknownReconciliationAndPinnedTaskRetryPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	var workspaceID uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, "recovery-"+integrationSuffix()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, Workspace{ID: workspaceID, Role: "owner"})
	image := "python@sha256:" + strings.Repeat("f", 64)
	version := createPublishedScript(t, st, ctx, "recovery", image)
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "recovery-workflow-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{
			{ID: "source", Name: "Source", ScriptVersionID: version.ID.String()},
			{ID: "consumer", Name: "Consumer", ScriptVersionID: version.ID.String(), DependsOn: []string{"source"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.StartWorkflow(ctx, workflowVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.Claim(ctx, "recovery-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if first.Runtime != version.Runtime || first.Script != version.Source {
		t.Fatalf("initial attempt did not use the published script version: %#v", first)
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE execution_attempts SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Claim(ctx, "recovery-sweeper", time.Minute); !IsNoRows(err) {
		t.Fatalf("stale work was automatically replayed: %v", err)
	}
	uncertain, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil || uncertain.State != "unknown" || workflowTaskState(uncertain.Tasks, "source") != "unknown" {
		t.Fatalf("expired attempt was not preserved as unknown: run=%#v err=%v", uncertain, err)
	}
	if err := st.ReconcileUnknownWorkflowTask(ctx, run.ID, "source", actor, "succeeded", "external_state_verified", json.RawMessage(`{"undeclared":true}`)); !errors.Is(err, ErrInvalidReconciliation) {
		t.Fatalf("accepted outputs outside the pinned schema: %v", err)
	}
	if err := st.ReconcileUnknownWorkflowTask(ctx, run.ID, "source", actor, "failed", "external_state_verified", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("reconcile unknown outcome: %v", err)
	}
	failed, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil || failed.State != "failed" || workflowTaskState(failed.Tasks, "source") != "failed" || workflowTaskState(failed.Tasks, "consumer") != "skipped" {
		t.Fatalf("failed reconciliation did not close safely: run=%#v err=%v", failed, err)
	}
	if err := st.ReconcileUnknownWorkflowTask(ctx, run.ID, "source", actor, "succeeded", "external_state_verified", json.RawMessage(`{}`)); !errors.Is(err, ErrRecoveryConflict) {
		t.Fatalf("reconciled task accepted a second operator decision: %v", err)
	}

	retryID, err := st.RetryWorkflowTask(ctx, run.ID, "source", actor)
	if err != nil {
		t.Fatalf("retry failed pinned task: %v", err)
	}
	retried, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil || retried.State != "queued" || workflowTaskState(retried.Tasks, "source") != "queued" || workflowTaskState(retried.Tasks, "consumer") != "waiting" {
		t.Fatalf("retry did not restore task graph: run=%#v err=%v", retried, err)
	}
	var retryAttemptNumbers int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM execution_attempts WHERE workflow_task_run_id=$1`, taskRunID(t, st, ctx, run.ID, "source")).Scan(&retryAttemptNumbers); err != nil || retryAttemptNumbers != 2 {
		t.Fatalf("attempt history count=%d err=%v, want initial and retry attempts", retryAttemptNumbers, err)
	}
	second, err := st.Claim(ctx, "recovery-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != retryID || second.AttemptNumber != 2 || second.Runtime != version.Runtime || second.Script != version.Source {
		t.Fatalf("retry did not preserve a new identity and pinned definition: %#v", second)
	}
	if err := st.Complete(ctx, second.ID, second.RunnerID, second.FencingToken, "succeeded", intPointer(0), "ok", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	third, err := st.Claim(ctx, "recovery-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if third.WorkflowTaskRunID == uuid.Nil || third.WorkflowTaskRunID == second.WorkflowTaskRunID {
		t.Fatalf("retry completion did not queue the skipped dependent: %#v", third)
	}
	if err := st.Complete(ctx, third.ID, third.RunnerID, third.FencingToken, "succeeded", intPointer(0), "ok", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	completed, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil || completed.State != "succeeded" {
		t.Fatalf("retried workflow did not complete: run=%#v err=%v", completed, err)
	}
	var auditCount int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE workspace_id=(SELECT workspace_id FROM workflow_runs WHERE id=$1) AND details->>'workflow_run_id'=$1::text AND action IN ('workflow_task.retry_requested','workflow_task.reconciled')`, run.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("recovery audit events=%d err=%v", auditCount, err)
	}
	var auditDetails string
	if err := st.Pool.QueryRow(ctx, `SELECT details::text FROM intervalis_audit_events WHERE action='workflow_task.reconciled' AND details->>'workflow_run_id'=$1::text ORDER BY created_at DESC LIMIT 1`, run.ID).Scan(&auditDetails); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(auditDetails, `"reason_code": "external_state_verified"`) || strings.Contains(auditDetails, "operator confirmed failure") {
		t.Fatalf("audit did not retain a controlled evidence code only: %s", auditDetails)
	}

	parallelWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "parallel-recovery-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{
			{ID: "a-unknown", Name: "Uncertain root", ScriptVersionID: version.ID.String()},
			{ID: "b-independent", Name: "Independent root", ScriptVersionID: version.ID.String()},
			{ID: "z-child", Name: "Child", ScriptVersionID: version.ID.String(), DependsOn: []string{"a-unknown"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	parallelVersion, err := st.PublishWorkflow(ctx, parallelWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	parallelRun, err := st.StartWorkflow(ctx, parallelVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	uncertainRoot, err := st.Claim(ctx, "recovery-runner", time.Minute)
	if err != nil || uncertainRoot.WorkflowTaskRunID == uuid.Nil {
		t.Fatalf("claim uncertain root: attempt=%#v err=%v", uncertainRoot, err)
	}
	if err := st.Complete(ctx, uncertainRoot.ID, uncertainRoot.RunnerID, uncertainRoot.FencingToken, "unknown", nil, "last observed", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	independentRoot, err := st.Claim(ctx, "recovery-runner", time.Minute)
	if err != nil || independentRoot.WorkflowTaskRunID == uuid.Nil || independentRoot.WorkflowTaskRunID == uncertainRoot.WorkflowTaskRunID {
		t.Fatalf("claim independent root while workflow is unknown: attempt=%#v err=%v", independentRoot, err)
	}
	if err := st.Complete(ctx, independentRoot.ID, independentRoot.RunnerID, independentRoot.FencingToken, "succeeded", intPointer(0), "done", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	stillUncertain, err := st.GetWorkflowRun(ctx, parallelRun.ID)
	if err != nil || stillUncertain.State != "unknown" || workflowTaskState(stillUncertain.Tasks, "z-child") != "skipped" {
		t.Fatalf("parallel unknown state changed before operator decision: run=%#v err=%v", stillUncertain, err)
	}
	if err := st.ReconcileUnknownWorkflowTask(ctx, parallelRun.ID, "a-unknown", actor, "succeeded", "external_state_verified", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	readyChild, err := st.GetWorkflowRun(ctx, parallelRun.ID)
	if err != nil || readyChild.State != "unknown" || workflowTaskState(readyChild.Tasks, "z-child") != "queued" {
		t.Fatalf("reconciled success did not queue its dependent while sibling history is unknown: run=%#v err=%v", readyChild, err)
	}
	childAttempt, err := st.Claim(ctx, "recovery-runner", time.Minute)
	if err != nil || childAttempt.WorkflowTaskRunID == uuid.Nil || childAttempt.WorkflowTaskRunID == independentRoot.WorkflowTaskRunID {
		t.Fatalf("claim reconciled dependent: attempt=%#v err=%v", childAttempt, err)
	}
	if err := st.Complete(ctx, childAttempt.ID, childAttempt.RunnerID, childAttempt.FencingToken, "succeeded", intPointer(0), "done", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	resolved, err := st.GetWorkflowRun(ctx, parallelRun.ID)
	if err != nil || resolved.State != "succeeded" || resolved.Error != "" {
		t.Fatalf("last unknown reconciliation did not clear terminal error: run=%#v err=%v", resolved, err)
	}
}

func taskRunID(t *testing.T, st *Store, ctx context.Context, runID uuid.UUID, key string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT id FROM workflow_task_runs WHERE workflow_run_id=$1 AND task_key=$2`, runID, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
