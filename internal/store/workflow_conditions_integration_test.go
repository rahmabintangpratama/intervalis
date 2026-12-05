package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/intervalis/intervalis/internal/workflow"
)

func TestWorkflowConditionsSkipWithoutAttemptAndPropagatePostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + repeatHex('e', 64)
	source, err := st.CreateScript(ctx, ScriptInput{
		Name: "condition-source-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('source')",
		Outputs: json.RawMessage(`{"ready":{"type":"boolean"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceVersion, err := st.PublishScript(ctx, source.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	other := createPublishedScript(t, st, ctx, "condition-dependent", image)
	condition := &workflow.Condition{
		Ref:      workflow.Reference{Scope: "task", Task: "source", Path: "ready"},
		Operator: "equals", Value: json.RawMessage(`true`),
	}
	definition := workflow.Definition{Tasks: []workflow.Task{
		{ID: "source", Name: "Source", ScriptVersionID: sourceVersion.ID.String()},
		{ID: "conditional", Name: "Conditional", ScriptVersionID: other.ID.String(), DependsOn: []string{"source"}, Condition: condition},
		{ID: "leaf", Name: "Leaf", ScriptVersionID: other.ID.String(), DependsOn: []string{"conditional"}},
	}}
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "condition-workflow-" + integrationSuffix(), Definition: definition})
	if err != nil {
		t.Fatal(err)
	}
	version, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	falseRun, err := st.StartWorkflow(ctx, version.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	root, err := st.Claim(ctx, "condition-runner", time.Minute)
	if err != nil || root.WorkflowTaskRunID != falseRun.Tasks[0].ID {
		t.Fatalf("claim condition source: attempt=%#v err=%v", root, err)
	}
	if err := st.CompleteWithOutputs(ctx, root.ID, root.RunnerID, root.FencingToken, "succeeded", intPointer(0), "source done", "", json.RawMessage(`{"ready":false}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	falseResult, err := st.GetWorkflowRun(ctx, falseRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if falseResult.State != "succeeded" || workflowTaskState(falseResult.Tasks, "conditional") != "skipped" || workflowTaskState(falseResult.Tasks, "leaf") != "skipped" {
		t.Fatalf("false condition did not produce successful skip propagation: %#v", falseResult)
	}
	var storedCondition json.RawMessage
	if err := st.Pool.QueryRow(ctx, `SELECT condition FROM workflow_task_runs WHERE id=$1`, falseRun.Tasks[1].ID).Scan(&storedCondition); err != nil || len(storedCondition) == 0 {
		t.Fatalf("condition was not snapshotted on the task run: %s, %v", storedCondition, err)
	}
	var attemptCount int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM execution_attempts e JOIN workflow_task_runs t ON t.id=e.workflow_task_run_id WHERE t.workflow_run_id=$1`, falseRun.ID).Scan(&attemptCount); err != nil || attemptCount != 1 {
		t.Fatalf("condition false created %d attempts, want only source attempt: %v", attemptCount, err)
	}
	if _, err := st.Claim(ctx, "condition-runner", time.Minute); !IsNoRows(err) {
		t.Fatalf("condition-skipped task entered queue: %v", err)
	}

	trueRun, err := st.StartWorkflow(ctx, version.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	root, err = st.Claim(ctx, "condition-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteWithOutputs(ctx, root.ID, root.RunnerID, root.FencingToken, "succeeded", intPointer(0), "source done", "", json.RawMessage(`{"ready":true}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	conditional, err := st.Claim(ctx, "condition-runner", time.Minute)
	if err != nil || conditional.WorkflowTaskRunID != trueRun.Tasks[1].ID {
		t.Fatalf("true condition did not queue dependent task: attempt=%#v err=%v", conditional, err)
	}
	if err := st.Complete(ctx, conditional.ID, conditional.RunnerID, conditional.FencingToken, "succeeded", intPointer(0), "conditional done", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	leaf, err := st.Claim(ctx, "condition-runner", time.Minute)
	if err != nil || leaf.WorkflowTaskRunID != trueRun.Tasks[2].ID {
		t.Fatalf("condition success did not release descendant: attempt=%#v err=%v", leaf, err)
	}
	if err := st.Complete(ctx, leaf.ID, leaf.RunnerID, leaf.FencingToken, "succeeded", intPointer(0), "leaf done", "", 64*1024); err != nil {
		t.Fatal(err)
	}
	result, err := st.GetWorkflowRun(ctx, trueRun.ID)
	if err != nil || result.State != "succeeded" {
		t.Fatalf("condition-matched run state=%q err=%v", result.State, err)
	}
}
