package store

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresCancellationRequestAndRunnerAcknowledgement(t *testing.T) {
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
	root, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema := "cancel_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = root.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	config := rootConfig.Copy()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('operator@example.test','test-hash','operator') RETURNING id`).Scan(&actor); err != nil {
		t.Fatal(err)
	}

	queued, err := st.Create(ctx, "python@sha256:"+strings.Repeat("a", 64), "print('queued')", 30)
	if err != nil {
		t.Fatal(err)
	}
	state, err := st.RequestCancel(ctx, queued.ID, actor)
	if err != nil || state != "cancelled" {
		t.Fatalf("queued cancellation = %q, %v", state, err)
	}
	terminal, err := st.Get(ctx, queued.ID)
	if err != nil || terminal.State != "cancelled" || terminal.FinishedAt == nil {
		t.Fatalf("queued attempt not terminal: %#v, %v", terminal, err)
	}
	if _, err := st.RequestCancel(ctx, queued.ID, actor); err != ErrNotCancelable {
		t.Fatalf("second terminal cancel returned %v", err)
	}

	running, err := st.Create(ctx, "python@sha256:"+strings.Repeat("b", 64), "print('running')", 30)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := st.Claim(ctx, "runner-cancel-test", time.Minute)
	if err != nil || claimed.ID != running.ID {
		t.Fatalf("claim returned %#v, %v", claimed, err)
	}
	if err := st.Complete(ctx, running.ID, claimed.RunnerID, claimed.FencingToken, "cancelled", nil, "", "", 1024); err != ErrNotOwned {
		t.Fatalf("Runner completed cancelled without an operator request: %v", err)
	}
	state, err = st.RequestCancel(ctx, running.ID, actor)
	if err != nil || state != "cancel_requested" {
		t.Fatalf("running cancellation = %q, %v", state, err)
	}
	requested, err := st.RequestCancel(ctx, running.ID, actor)
	if err != nil || requested != "cancel_requested" {
		t.Fatalf("repeated request was not idempotent: %q, %v", requested, err)
	}
	stopRequested, err := st.Heartbeat(ctx, running.ID, claimed.RunnerID, claimed.FencingToken, time.Minute)
	if err != nil || !stopRequested {
		t.Fatalf("heartbeat cancellation = %t, %v", stopRequested, err)
	}
	owned, err := st.OwnsLiveLease(ctx, running.ID, claimed.RunnerID, claimed.FencingToken)
	if err != nil || !owned {
		t.Fatalf("cancellation request incorrectly invalidated live ownership: %t, %v", owned, err)
	}
	if err := st.Complete(ctx, running.ID, claimed.RunnerID, claimed.FencingToken, "cancelled", nil, "captured before termination", "execution cancelled by operator", 1024); err != nil {
		t.Fatalf("persist cancellation acknowledgement: %v", err)
	}
	completed, err := st.Get(ctx, running.ID)
	if err != nil || completed.State != "cancelled" || completed.Logs != "captured before termination" {
		t.Fatalf("cancellation result not persisted: %#v, %v", completed, err)
	}
	finishingQueued, err := st.Create(ctx, "python@sha256:"+strings.Repeat("f", 64), "print('finished before signal')", 30)
	if err != nil {
		t.Fatal(err)
	}
	finishing, err := st.Claim(ctx, "runner-cancel-test", time.Minute)
	if err != nil || finishing.ID != finishingQueued.ID {
		t.Fatalf("claim finishing attempt: %#v, %v", finishing, err)
	}
	if _, err := st.RequestCancel(ctx, finishing.ID, actor); err != nil {
		t.Fatal(err)
	}
	exitCode := 0
	if err := st.Complete(ctx, finishing.ID, finishing.RunnerID, finishing.FencingToken, "succeeded", &exitCode, "completed before heartbeat", "", 1024); err != nil {
		t.Fatalf("persist observed completion racing with cancellation: %v", err)
	}
	completed, err = st.Get(ctx, finishing.ID)
	if err != nil || completed.State != "succeeded" {
		t.Fatalf("cancellation race lost observed completion: %#v, %v", completed, err)
	}
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE actor_user_id=$1 AND target_id=$2`, actor, running.ID.String()).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("audit events for cancellation request = %d, want 1", auditCount)
	}

	uncertain, err := st.Create(ctx, "python@sha256:"+strings.Repeat("c", 64), "print('uncertain')", 30)
	if err != nil {
		t.Fatal(err)
	}
	uncertain, err = st.Claim(ctx, "runner-cancel-test", time.Minute)
	if err != nil || uncertain.State != "running" {
		t.Fatalf("claim uncertain attempt: %#v, %v", uncertain, err)
	}
	if _, err := st.RequestCancel(ctx, uncertain.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, uncertain.ID); err != nil {
		t.Fatal(err)
	}
	next, err := st.Create(ctx, "python@sha256:"+strings.Repeat("d", 64), "print('next')", 30)
	if err != nil {
		t.Fatal(err)
	}
	claimedNext, err := st.Claim(ctx, "runner-recovery-test", time.Minute)
	if err != nil || claimedNext.ID != next.ID {
		t.Fatalf("expired cancellation request blocked queued work: %#v, %v", claimedNext, err)
	}
	unknown, err := st.Get(ctx, uncertain.ID)
	if err != nil || unknown.State != "unknown" || !strings.Contains(unknown.Error, "termination was confirmed") {
		t.Fatalf("expired cancellation was not preserved as unknown: %#v, %v", unknown, err)
	}
	if err := st.Complete(ctx, claimedNext.ID, claimedNext.RunnerID, claimedNext.FencingToken, "succeeded", &exitCode, "done", "", 1024); err != nil {
		t.Fatalf("complete recovery fixture: %v", err)
	}

	image := "python:3.12-alpine@sha256:" + strings.Repeat("e", 64)
	script, err := st.CreateScript(ctx, ScriptInput{Name: "cancellation-fixture", Runtime: "python", Image: image, Source: "print('task')"})
	if err != nil {
		t.Fatal(err)
	}
	scriptVersion, err := st.PublishScript(ctx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "cancellation-fixture", Definition: workflow.Definition{Tasks: []workflow.Task{
		{ID: "first", Name: "First task", ScriptVersionID: scriptVersion.ID.String()},
		{ID: "dependent", Name: "Dependent task", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"first"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	workflowRun, err := st.StartWorkflow(ctx, workflowVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var rootAttemptID uuid.UUID
	for _, task := range workflowRun.Tasks {
		if task.TaskKey == "first" && task.ExecutionAttemptID != nil {
			rootAttemptID = *task.ExecutionAttemptID
		}
	}
	if rootAttemptID == uuid.Nil {
		t.Fatal("workflow root task has no queued attempt")
	}
	if state, err := st.RequestCancel(ctx, rootAttemptID, actor); err != nil || state != "cancelled" {
		t.Fatalf("workflow task cancellation = %q, %v", state, err)
	}
	updatedRun, err := st.GetWorkflowRun(ctx, workflowRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedRun.State != "cancelled" {
		t.Fatalf("workflow cancellation result = %q, want cancelled", updatedRun.State)
	}
	states := map[string]string{}
	for _, task := range updatedRun.Tasks {
		states[task.TaskKey] = task.State
	}
	if states["first"] != "cancelled" || states["dependent"] != "skipped" {
		t.Fatalf("cancelled task did not stop its dependency chain: %#v", states)
	}

	wideWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "workflow-cancel-fixture", Definition: workflow.Definition{Tasks: []workflow.Task{
		{ID: "active", Name: "Active task", ScriptVersionID: scriptVersion.ID.String()},
		{ID: "queued", Name: "Independent queued task", ScriptVersionID: scriptVersion.ID.String()},
		{ID: "waiting", Name: "Dependent waiting task", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"active"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	wideVersion, err := st.PublishWorkflow(ctx, wideWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	widesRun, err := st.StartWorkflow(ctx, wideVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	activeRun, err := st.Claim(ctx, "runner-workflow-cancel-test", time.Minute)
	if err != nil || activeRun.WorkflowTaskRunID == uuid.Nil {
		t.Fatalf("claim workflow task: %#v, %v", activeRun, err)
	}
	state, err = st.RequestWorkflowCancel(ctx, widesRun.ID, actor)
	if err != nil || state != "cancel_requested" {
		t.Fatalf("workflow cancellation state = %q, %v", state, err)
	}
	if repeat, repeatErr := st.RequestWorkflowCancel(ctx, widesRun.ID, actor); repeatErr != nil || repeat != "cancel_requested" {
		t.Fatalf("workflow cancellation request was not idempotent: %q, %v", repeat, repeatErr)
	}
	requestedRun, err := st.GetWorkflowRun(ctx, widesRun.ID)
	if err != nil || requestedRun.State != "cancel_requested" {
		t.Fatalf("workflow did not expose pending cancellation: %#v, %v", requestedRun, err)
	}
	wideStates := map[string]string{}
	for _, task := range requestedRun.Tasks {
		wideStates[task.TaskKey] = task.State
	}
	if wideStates["active"] != "cancel_requested" || wideStates["queued"] != "cancelled" || wideStates["waiting"] != "cancelled" {
		t.Fatalf("workflow cancellation did not cover active, queued, and waiting tasks: %#v", wideStates)
	}
	stopRequested, err = st.Heartbeat(ctx, activeRun.ID, activeRun.RunnerID, activeRun.FencingToken, time.Minute)
	if err != nil || !stopRequested {
		t.Fatalf("active workflow heartbeat did not receive cancellation: %t, %v", stopRequested, err)
	}
	if err := st.Complete(ctx, activeRun.ID, activeRun.RunnerID, activeRun.FencingToken, "succeeded", &exitCode, "finished before cancellation was observed", "", 1024); err != nil {
		t.Fatalf("persist observed workflow task completion: %v", err)
	}
	finishedRun, err := st.GetWorkflowRun(ctx, widesRun.ID)
	if err != nil || finishedRun.State != "cancelled" || finishedRun.FinishedAt == nil {
		t.Fatalf("workflow cancellation did not finish after the final active task: %#v, %v", finishedRun, err)
	}
	finishedStates := map[string]string{}
	for _, task := range finishedRun.Tasks {
		finishedStates[task.TaskKey] = task.State
	}
	if finishedStates["active"] != "succeeded" || finishedStates["waiting"] != "cancelled" {
		t.Fatalf("workflow cancellation lost the observed task outcome or started a dependent task: %#v", finishedStates)
	}

	uncertainRun, err := st.StartWorkflow(ctx, wideVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	uncertainActive, err := st.Claim(ctx, "runner-workflow-cancel-test", time.Minute)
	if err != nil || uncertainActive.WorkflowTaskRunID == uuid.Nil {
		t.Fatalf("claim uncertain workflow task: %#v, %v", uncertainActive, err)
	}
	if state, err := st.RequestWorkflowCancel(ctx, uncertainRun.ID, actor); err != nil || state != "cancel_requested" {
		t.Fatalf("request cancellation for uncertain workflow: %q, %v", state, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, uncertainActive.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Claim(ctx, "runner-workflow-cancel-recovery", time.Minute); !IsNoRows(err) {
		t.Fatalf("expected no new task after recovery, got %v", err)
	}
	uncertainWorkflow, err := st.GetWorkflowRun(ctx, uncertainRun.ID)
	if err != nil || uncertainWorkflow.State != "unknown" {
		t.Fatalf("workflow cancellation hid an uncertain active task: %#v, %v", uncertainWorkflow, err)
	}
}
