package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/workflow"
)

func TestScriptAndWorkflowVersionLifecyclePostgres(t *testing.T) {
	databaseURL := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st, err := Open(ctx, databaseURL, 4)
	if err != nil {
		t.Fatalf("open integration database: %v", err)
	}
	defer st.Pool.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	image := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	allowedImages := []string{image}

	script, err := st.CreateScript(ctx, ScriptInput{
		Name:       "integration-script-" + suffix,
		Runtime:    "python",
		Image:      image,
		Source:     "print('version one')",
		Parameters: json.RawMessage(`{"region":{"type":"string"}}`),
		Outputs:    json.RawMessage(`{"count":{"type":"integer"}}`),
	})
	if err != nil {
		t.Fatalf("create script: %v", err)
	}
	if len(script.Versions) != 1 || script.Versions[0].Version != 1 || script.Versions[0].PublishedAt != nil {
		t.Fatalf("new script should have one unpublished version 1, got %#v", script.Versions)
	}

	scriptV1, err := st.PublishScript(ctx, script.ID, allowedImages)
	if err != nil {
		t.Fatalf("publish script v1: %v", err)
	}
	if scriptV1.PublishedAt == nil || scriptV1.SourceSHA256 == "" {
		t.Fatalf("published version is missing publication time or source hash: %#v", scriptV1)
	}

	if _, err := st.Pool.Exec(ctx, `UPDATE script_versions SET source='mutated' WHERE id=$1`, scriptV1.ID); err == nil {
		t.Fatal("database accepted mutation of a published script version")
	}

	// A valid graph that points to a draft script must not publish.
	draftScript, err := st.CreateScript(ctx, ScriptInput{
		Name:    "integration-draft-reference-" + suffix,
		Runtime: "python",
		Image:   image,
		Source:  "print('draft')",
	})
	if err != nil {
		t.Fatalf("create unpublished reference script: %v", err)
	}

	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "integration-workflow-" + suffix,
		Definition: workflow.Definition{Tasks: []workflow.Task{
			{ID: "extract", Name: "Extract", ScriptVersionID: draftScript.Versions[0].ID.String()},
			{ID: "load", Name: "Load", ScriptVersionID: scriptV1.ID.String(), DependsOn: []string{"extract"}},
		}},
	})
	if err != nil {
		t.Fatalf("create workflow draft: %v", err)
	}
	if _, err := st.PublishWorkflow(ctx, workflowRecord.ID); err == nil {
		t.Fatal("workflow published while referencing an unpublished script version")
	} else {
		var validation *WorkflowValidationError
		if !isWorkflowValidationError(err, &validation) {
			t.Fatalf("expected workflow validation error, got %T: %v", err, err)
		}
	}

	// Cycle validation is also enforced at publication time and leaves the draft editable.
	cyclic := workflow.Definition{Tasks: []workflow.Task{
		{ID: "extract", Name: "Extract", ScriptVersionID: scriptV1.ID.String(), DependsOn: []string{"load"}},
		{ID: "load", Name: "Load", ScriptVersionID: scriptV1.ID.String(), DependsOn: []string{"extract"}},
	}}
	if _, err := st.UpdateWorkflowDraft(ctx, workflowRecord.ID, cyclic); err != nil {
		t.Fatalf("update draft with cycle for validation: %v", err)
	}
	if _, err := st.PublishWorkflow(ctx, workflowRecord.ID); err == nil {
		t.Fatal("workflow with a dependency cycle was published")
	} else {
		var validation *WorkflowValidationError
		if !isWorkflowValidationError(err, &validation) || len(validation.Issues) == 0 {
			t.Fatalf("expected cycle validation issue, got %T: %v", err, err)
		}
	}

	validDefinition := workflow.Definition{Tasks: []workflow.Task{
		{ID: "extract", Name: "Extract", ScriptVersionID: scriptV1.ID.String()},
		{ID: "load", Name: "Load", ScriptVersionID: scriptV1.ID.String(), DependsOn: []string{"extract"}},
	}}
	if _, err := st.UpdateWorkflowDraft(ctx, workflowRecord.ID, validDefinition); err != nil {
		t.Fatalf("update workflow to valid DAG: %v", err)
	}
	workflowV1, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatalf("publish valid workflow v1: %v", err)
	}
	if workflowV1.PublishedAt == nil || workflowV1.Version != 1 {
		t.Fatalf("unexpected published workflow version: %#v", workflowV1)
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE workflow_versions SET definition='{"tasks":[]}'::jsonb WHERE id=$1`, workflowV1.ID); err == nil {
		t.Fatal("database accepted mutation of a published workflow version")
	}

	workflowDraftV2, err := st.CreateWorkflowDraft(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatalf("create workflow draft v2: %v", err)
	}
	updatedDefinition := workflow.Definition{Tasks: []workflow.Task{
		{ID: "extract", Name: "Extract source", ScriptVersionID: scriptV1.ID.String()},
		{ID: "load", Name: "Load", ScriptVersionID: scriptV1.ID.String(), DependsOn: []string{"extract"}},
	}}
	if _, err := st.UpdateWorkflowDraft(ctx, workflowRecord.ID, updatedDefinition); err != nil {
		t.Fatalf("edit workflow draft v2: %v", err)
	}
	workflowV2, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatalf("publish workflow v2: %v", err)
	}
	if workflowV2.Version != 2 || workflowDraftV2.Version != 2 {
		t.Fatalf("expected workflow version 2, got draft=%d published=%d", workflowDraftV2.Version, workflowV2.Version)
	}
	lastRunAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	if _, err := st.Pool.Exec(ctx, `INSERT INTO workflow_runs(workspace_id,workflow_version_id,state,created_at)
		SELECT workspace_id,id,'succeeded',$2 FROM workflow_versions WHERE id=$1`, workflowV2.ID, lastRunAt); err != nil {
		t.Fatalf("insert workflow history summary fixture: %v", err)
	}
	nextRunAt := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if _, err := st.Pool.Exec(ctx, `INSERT INTO schedules(workspace_id,name,workflow_version_id,kind,timezone,starts_at,once_at,misfire_policy,catchup_limit,overlap_policy,max_concurrent,next_run_at)
		SELECT workspace_id,$2,id,'once','UTC',$3,$3,'skip',1,'allow',1,$3 FROM workflow_versions WHERE id=$1`, workflowV2.ID, "summary-"+suffix, nextRunAt); err != nil {
		t.Fatalf("insert schedule summary fixture: %v", err)
	}
	var workflowWorkspaceID uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT workspace_id FROM workflow_definitions WHERE id=$1`, workflowRecord.ID).Scan(&workflowWorkspaceID); err != nil {
		t.Fatalf("read workflow workspace for scoped list: %v", err)
	}
	listedWorkflows, err := st.ListWorkflows(WithWorkspace(ctx, Workspace{ID: workflowWorkspaceID, Role: "owner"}), 100)
	if err != nil {
		t.Fatalf("list workflows with summary data: %v", err)
	}
	var listedWorkflow *Workflow
	for i := range listedWorkflows {
		if listedWorkflows[i].ID == workflowRecord.ID {
			listedWorkflow = &listedWorkflows[i]
			break
		}
	}
	if listedWorkflow == nil || listedWorkflow.Version == nil || *listedWorkflow.Version != 2 || listedWorkflow.PublishedVersion == nil || *listedWorkflow.PublishedVersion != 2 || listedWorkflow.TaskCount != 2 || listedWorkflow.LastRunAt == nil || !listedWorkflow.LastRunAt.Equal(lastRunAt) || listedWorkflow.LastRunState == nil || *listedWorkflow.LastRunState != "succeeded" || listedWorkflow.NextRunAt == nil || !listedWorkflow.NextRunAt.Equal(nextRunAt) {
		t.Fatalf("workflow list summary did not reflect the latest published version: %#v", listedWorkflow)
	}

	scriptDraftV2, err := st.CreateScriptDraft(ctx, script.ID)
	if err != nil {
		t.Fatalf("create script draft v2: %v", err)
	}
	if scriptDraftV2.Version != 2 {
		t.Fatalf("expected script draft version 2, got %d", scriptDraftV2.Version)
	}
	if _, err := st.UpdateScriptDraft(ctx, script.ID, ScriptInput{
		Name:        script.Name,
		Description: script.Description,
		Runtime:     "python",
		Image:       image,
		Source:      "print('version two')",
		Parameters:  json.RawMessage(`{"region":{"type":"string"}}`),
		Outputs:     json.RawMessage(`{"count":{"type":"integer"}}`),
	}); err != nil {
		t.Fatalf("edit script draft v2: %v", err)
	}
	scriptV2, err := st.PublishScript(ctx, script.ID, allowedImages)
	if err != nil {
		t.Fatalf("publish script v2: %v", err)
	}
	if scriptV2.Version != 2 || scriptV2.Source != "print('version two')" {
		t.Fatalf("unexpected script v2: %#v", scriptV2)
	}

	gotScript, err := st.GetScript(ctx, script.ID)
	if err != nil {
		t.Fatalf("get script history: %v", err)
	}
	if len(gotScript.Versions) != 2 || gotScript.Versions[1].Source != "print('version one')" || gotScript.Versions[0].Source != "print('version two')" {
		t.Fatalf("script history was not preserved: %#v", gotScript.Versions)
	}

	gotWorkflow, err := st.GetWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatalf("get workflow history: %v", err)
	}
	if len(gotWorkflow.Versions) != 2 || gotWorkflow.Versions[0].Definition.Tasks[0].Name != "Extract source" || gotWorkflow.Versions[1].Definition.Tasks[0].Name != "Extract" {
		t.Fatalf("workflow history was not preserved: %#v", gotWorkflow.Versions)
	}
}

func TestRestorePublishedDefinitionVersionCreatesNewDraftPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("e", 64)
	script, err := st.CreateScript(ctx, ScriptInput{
		Name: "restore-script-" + integrationSuffix(), Runtime: "python", Image: image,
		Source: "print('version one')", Parameters: json.RawMessage(`{"region":{"type":"string"}}`),
		Outputs: json.RawMessage(`{"count":{"type":"integer"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	scriptV1, err := st.PublishScript(ctx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateScriptDraft(ctx, script.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateScriptDraft(ctx, script.ID, ScriptInput{
		Name: script.Name, Runtime: "python", Image: image, Source: "print('version two')",
		Parameters: json.RawMessage(`{"region":{"type":"string"},"limit":{"type":"integer"}}`),
		Outputs:    json.RawMessage(`{"count":{"type":"integer"},"rows":{"type":"integer"}}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishScript(ctx, script.ID, []string{image}); err != nil {
		t.Fatal(err)
	}
	scriptRestored, err := st.CreateScriptDraftFromVersion(ctx, script.ID, scriptV1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if scriptRestored.Version != 3 || scriptRestored.PublishedAt != nil || scriptRestored.Source != scriptV1.Source ||
		scriptRestored.Runtime != scriptV1.Runtime || scriptRestored.Image != scriptV1.Image ||
		!jsonEqual(scriptRestored.Parameters, scriptV1.Parameters) || !jsonEqual(scriptRestored.Outputs, scriptV1.Outputs) {
		t.Fatalf("restored script draft does not match immutable v1 payload: %#v", scriptRestored)
	}
	if _, err := st.CreateScriptDraftFromVersion(ctx, script.ID, scriptV1.ID); err == nil {
		t.Fatal("restoring over an existing unpublished script draft should fail")
	}
	foreignScript, err := st.CreateScript(ctx, ScriptInput{Name: "restore-foreign-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('foreign')"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateScriptDraftFromVersion(ctx, foreignScript.ID, scriptV1.ID); !IsNoRows(err) {
		t.Fatalf("script version from a different definition returned %v, want not found", err)
	}
	if _, err := st.CreateScriptDraftFromVersion(ctx, foreignScript.ID, foreignScript.Versions[0].ID); !IsNoRows(err) {
		t.Fatalf("unpublished script version returned %v, want not found", err)
	}
	var foreignActor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, "restore-scope-"+integrationSuffix()+"@example.test").Scan(&foreignActor); err != nil {
		t.Fatal(err)
	}
	foreignWorkspace, err := st.CreateWorkspace(ctx, foreignActor, "Version restore scoped workspace")
	if err != nil {
		t.Fatal(err)
	}
	scopedContext := WithWorkspace(ctx, foreignWorkspace)
	scopedScript, err := st.CreateScript(scopedContext, ScriptInput{Name: "restore-scoped-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('scoped')"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateScriptDraftFromVersion(scopedContext, script.ID, scriptV1.ID); !IsNoRows(err) {
		t.Fatalf("cross-workspace script restore returned %v, want not found", err)
	}
	if _, err := st.CreateScriptDraftFromVersion(scopedContext, scopedScript.ID, scriptV1.ID); !IsNoRows(err) {
		t.Fatalf("cross-workspace script version restore returned %v, want not found", err)
	}

	workflowV1Definition := workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Original task", ScriptVersionID: scriptV1.ID.String()}}}
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "restore-workflow-" + integrationSuffix(), Definition: workflowV1Definition})
	if err != nil {
		t.Fatal(err)
	}
	workflowV1, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkflowDraft(ctx, workflowRecord.ID); err != nil {
		t.Fatal(err)
	}
	workflowV2Definition := workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Edited task", ScriptVersionID: scriptV1.ID.String()}}}
	if _, err := st.UpdateWorkflowDraft(ctx, workflowRecord.ID, workflowV2Definition); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishWorkflow(ctx, workflowRecord.ID); err != nil {
		t.Fatal(err)
	}
	workflowRestored, err := st.CreateWorkflowDraftFromVersion(ctx, workflowRecord.ID, workflowV1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if workflowRestored.Version != 3 || workflowRestored.PublishedAt != nil || len(workflowRestored.Definition.Tasks) != 1 ||
		workflowRestored.Definition.Tasks[0].Name != "Original task" {
		t.Fatalf("restored workflow draft does not match immutable v1 definition: %#v", workflowRestored)
	}
	if _, err := st.CreateWorkflowDraftFromVersion(ctx, workflowRecord.ID, workflowV1.ID); err == nil {
		t.Fatal("restoring over an existing unpublished workflow draft should fail")
	}
	foreignWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "restore-foreign-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkflowDraftFromVersion(ctx, foreignWorkflow.ID, workflowV1.ID); !IsNoRows(err) {
		t.Fatalf("workflow version from a different definition returned %v, want not found", err)
	}
	scopedWorkflow, err := st.CreateWorkflow(scopedContext, WorkflowInput{Name: "restore-scoped-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkflowDraftFromVersion(scopedContext, workflowRecord.ID, workflowV1.ID); !IsNoRows(err) {
		t.Fatalf("cross-workspace workflow restore returned %v, want not found", err)
	}
	if _, err := st.CreateWorkflowDraftFromVersion(scopedContext, scopedWorkflow.ID, workflowV1.ID); !IsNoRows(err) {
		t.Fatalf("cross-workspace workflow version restore returned %v, want not found", err)
	}
}

func TestWorkflowExecutionAdvancesAtomicallyPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("b", 64)
	scriptVersion := createPublishedScript(t, st, ctx, "workflow-exec-script", image)

	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "workflow-exec-success-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{
			{ID: "root-a", Name: "Root A", ScriptVersionID: scriptVersion.ID.String()},
			{ID: "root-b", Name: "Root B", ScriptVersionID: scriptVersion.ID.String()},
			{ID: "merge", Name: "Merge", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"root-a", "root-b"}},
			{ID: "finish", Name: "Finish", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"merge"}},
		}},
	})
	if err != nil {
		t.Fatalf("create success workflow: %v", err)
	}
	workflowVersion, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatalf("publish success workflow: %v", err)
	}
	run, err := st.StartWorkflow(ctx, workflowVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("start workflow: %v", err)
	}
	if run.State != "queued" || len(run.Tasks) != 4 || !jsonEqual(run.InputSnapshot, json.RawMessage(`{}`)) {
		t.Fatalf("unexpected initial workflow run: %#v", run)
	}
	wantNames := map[string]string{"root-a": "Root A", "root-b": "Root B", "merge": "Merge", "finish": "Finish"}
	for _, task := range run.Tasks {
		if task.TimeoutSeconds != workflowTaskTimeoutSeconds {
			t.Fatalf("task timeout = %d, want %d", task.TimeoutSeconds, workflowTaskTimeoutSeconds)
		}
		if task.TaskName != wantNames[task.TaskKey] {
			t.Fatalf("task %q display name = %q, want %q", task.TaskKey, task.TaskName, wantNames[task.TaskKey])
		}
		if task.TaskKey == "root-a" || task.TaskKey == "root-b" {
			if task.ExecutionAttemptID == nil || *task.ExecutionAttemptID == uuid.Nil {
				t.Fatalf("queued root task %q has no execution attempt identity", task.TaskKey)
			}
		} else if task.ExecutionAttemptID != nil {
			t.Fatalf("blocked task %q unexpectedly has an execution attempt identity", task.TaskKey)
		}
	}

	first, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute)
	if err != nil {
		t.Fatalf("claim first root task: %v", err)
	}
	second, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute)
	if err != nil {
		t.Fatalf("claim second root task: %v", err)
	}
	if first.WorkflowTaskRunID == uuid.Nil || second.WorkflowTaskRunID == uuid.Nil || first.WorkflowTaskRunID == second.WorkflowTaskRunID {
		t.Fatalf("root tasks did not get distinct task-run identities: %s %s", first.WorkflowTaskRunID, second.WorkflowTaskRunID)
	}
	observed, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("get workflow run with queued attempts: %v", err)
	}
	for _, task := range observed.Tasks {
		if task.ID == first.WorkflowTaskRunID && (task.ExecutionAttemptID == nil || *task.ExecutionAttemptID != first.ID) {
			t.Fatalf("first task returned the wrong execution attempt: %#v", task.ExecutionAttemptID)
		}
		if task.ID == first.WorkflowTaskRunID && (task.EffectiveLimits == nil || *task.EffectiveLimits != resource.DefaultTaskLimits()) {
			t.Fatalf("first task returned incorrect attempt limits: %#v", task.EffectiveLimits)
		}
		if task.ID == second.WorkflowTaskRunID && (task.ExecutionAttemptID == nil || *task.ExecutionAttemptID != second.ID) {
			t.Fatalf("second task returned the wrong execution attempt: %#v", task.ExecutionAttemptID)
		}
		if task.ID == second.WorkflowTaskRunID && (task.EffectiveLimits == nil || *task.EffectiveLimits != resource.DefaultTaskLimits()) {
			t.Fatalf("second task returned incorrect attempt limits: %#v", task.EffectiveLimits)
		}
	}
	if first.Script != "print('workflow')" || second.Script != "print('workflow')" || first.Image != image || second.Image != image {
		t.Fatalf("claim did not resolve pinned script-version payload: first=%#v second=%#v", first, second)
	}
	if first.TimeoutSeconds != workflowTaskTimeoutSeconds || second.TimeoutSeconds != workflowTaskTimeoutSeconds {
		t.Fatalf("claim did not apply workflow timeout default: %d, %d", first.TimeoutSeconds, second.TimeoutSeconds)
	}
	if err := st.Complete(ctx, first.ID, first.RunnerID, first.FencingToken, "succeeded", intPointer(0), "root a", "", 64*1024); err != nil {
		t.Fatalf("complete first root task: %v", err)
	}
	if _, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute); !IsNoRows(err) {
		t.Fatalf("dependent task queued before all prerequisites succeeded; claim error = %v", err)
	}
	if err := st.Complete(ctx, second.ID, second.RunnerID, second.FencingToken, "succeeded", intPointer(0), "root b", "", 64*1024); err != nil {
		t.Fatalf("complete second root task: %v", err)
	}
	merge, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute)
	if err != nil {
		t.Fatalf("claim newly-ready merge task: %v", err)
	}
	if merge.Script != scriptVersion.Source || merge.WorkflowTaskRunID == uuid.Nil {
		t.Fatalf("merge task claim did not resolve pinned source: %#v", merge)
	}
	if err := st.Complete(ctx, merge.ID, merge.RunnerID, merge.FencingToken, "succeeded", intPointer(0), "merged", "", 64*1024); err != nil {
		t.Fatalf("complete merge task: %v", err)
	}
	finish, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute)
	if err != nil {
		t.Fatalf("claim final task: %v", err)
	}
	if err := st.Complete(ctx, finish.ID, finish.RunnerID, finish.FencingToken, "succeeded", intPointer(0), "done", "", 64*1024); err != nil {
		t.Fatalf("complete final task: %v", err)
	}
	// A duplicate completion must not enqueue another dependent attempt or change run state.
	if err := st.Complete(ctx, finish.ID, finish.RunnerID, finish.FencingToken, "succeeded", intPointer(0), "done", "", 64*1024); err != nil {
		t.Fatalf("idempotent duplicate completion: %v", err)
	}
	completed, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("get completed workflow run: %v", err)
	}
	if completed.State != "succeeded" || len(completed.Tasks) != 4 {
		t.Fatalf("unexpected completed workflow run: %#v", completed)
	}
	for _, task := range completed.Tasks {
		if task.TaskName == "" {
			t.Fatalf("persisted task %q is missing its published display name", task.TaskKey)
		}
		if task.ExecutionAttemptID == nil || *task.ExecutionAttemptID == uuid.Nil {
			t.Fatalf("completed task %q is missing its execution attempt identity", task.TaskKey)
		}
	}
	var attempts int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM execution_attempts e JOIN workflow_task_runs t ON t.id=e.workflow_task_run_id WHERE t.workflow_run_id=$1`, run.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 4 {
		t.Fatalf("workflow run has %d execution rows, want one distinct row per node (4)", attempts)
	}
}

func TestWorkflowExecutionFailureSkipsDependentsAndUnknownStaysUnknownPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("c", 64)
	scriptVersion := createPublishedScript(t, st, ctx, "workflow-failure-script", image)

	definition := workflow.Definition{Tasks: []workflow.Task{
		{ID: "root", Name: "Root", ScriptVersionID: scriptVersion.ID.String()},
		{ID: "child", Name: "Child", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"root"}},
		{ID: "leaf", Name: "Leaf", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"child"}},
	}}
	failedWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "workflow-failure-" + integrationSuffix(), Definition: definition})
	if err != nil {
		t.Fatalf("create failed workflow: %v", err)
	}
	failedVersion, err := st.PublishWorkflow(ctx, failedWorkflow.ID)
	if err != nil {
		t.Fatalf("publish failed workflow: %v", err)
	}
	failedRun, err := st.StartWorkflow(ctx, failedVersion.ID, nil)
	if err != nil {
		t.Fatalf("start failed workflow: %v", err)
	}
	root, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute)
	if err != nil {
		t.Fatalf("claim failing root: %v", err)
	}
	if err := st.Complete(ctx, root.ID, root.RunnerID, root.FencingToken, "failed", intPointer(1), "failed", "synthetic failure", 64*1024); err != nil {
		t.Fatalf("complete failing root: %v", err)
	}
	failedResult, err := st.GetWorkflowRun(ctx, failedRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failedResult.State != "failed" || workflowTaskState(failedResult.Tasks, "child") != "skipped" || workflowTaskState(failedResult.Tasks, "leaf") != "skipped" {
		t.Fatalf("failure did not recursively skip downstream tasks: %#v", failedResult)
	}
	if _, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute); !IsNoRows(err) {
		t.Fatalf("skipped tasks entered the queue; claim error = %v", err)
	}

	unknownWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "workflow-unknown-" + integrationSuffix(), Definition: definition})
	if err != nil {
		t.Fatalf("create unknown workflow: %v", err)
	}
	unknownVersion, err := st.PublishWorkflow(ctx, unknownWorkflow.ID)
	if err != nil {
		t.Fatalf("publish unknown workflow: %v", err)
	}
	unknownRun, err := st.StartWorkflow(ctx, unknownVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("start unknown workflow: %v", err)
	}
	unknownRoot, err := st.Claim(ctx, "runner-workflow-test", 5*time.Minute)
	if err != nil {
		t.Fatalf("claim unknown root: %v", err)
	}
	if err := st.Complete(ctx, unknownRoot.ID, unknownRoot.RunnerID, unknownRoot.FencingToken, "unknown", nil, "last observed output", "container termination could not be verified", 64*1024); err != nil {
		t.Fatalf("complete unknown root: %v", err)
	}
	unknownResult, err := st.GetWorkflowRun(ctx, unknownRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unknownResult.State != "unknown" || workflowTaskState(unknownResult.Tasks, "child") != "skipped" || workflowTaskState(unknownResult.Tasks, "leaf") != "skipped" {
		t.Fatalf("unknown outcome was treated as success or retried: %#v", unknownResult)
	}
}

func TestWorkflowParallelPrerequisiteCompletionQueuesJoinPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("e", 64)
	scriptVersion := createPublishedScript(t, st, ctx, "workflow-race-script", image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "workflow-race-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{
		{ID: "left", Name: "Left", ScriptVersionID: scriptVersion.ID.String()},
		{ID: "right", Name: "Right", ScriptVersionID: scriptVersion.ID.String()},
		{ID: "join", Name: "Join", ScriptVersionID: scriptVersion.ID.String(), DependsOn: []string{"left", "right"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.StartWorkflow(ctx, wfv.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	left, err := st.Claim(ctx, "race-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	right, err := st.Claim(ctx, "race-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errCh := make(chan error, 2)
	for _, attempt := range []Attempt{left, right} {
		attempt := attempt
		go func() {
			<-start
			errCh <- st.Complete(ctx, attempt.ID, attempt.RunnerID, attempt.FencingToken, "succeeded", intPointer(0), "done", "", 64*1024)
		}()
	}
	close(start)
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}
	result, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if workflowTaskState(result.Tasks, "join") != "queued" {
		t.Fatalf("parallel completions left join in %q", workflowTaskState(result.Tasks, "join"))
	}
	var queued int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM execution_attempts e JOIN workflow_task_runs t ON t.id=e.workflow_task_run_id WHERE t.workflow_run_id=$1 AND t.task_key='join' AND e.state='queued'`, run.ID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("join has %d queued attempts, want exactly one", queued)
	}
}

func TestWorkflowStructuredInputsAndDependencyOutputsPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("d", 64)
	rootScript, err := st.CreateScript(ctx, ScriptInput{
		Name: "workflow-input-root-" + integrationSuffix(), Runtime: "python", Image: image,
		Source: "print('root')", Parameters: json.RawMessage(`{"required":["region"],"region":{"type":"string"}}`),
		Outputs: json.RawMessage(`{"required":["count"],"count":{"type":"integer"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	rootVersion, err := st.PublishScript(ctx, rootScript.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	childScript, err := st.CreateScript(ctx, ScriptInput{
		Name: "workflow-input-child-" + integrationSuffix(), Runtime: "python", Image: image,
		Source: "print('child')", Parameters: json.RawMessage(`{"required":["count"],"count":{"type":"integer"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	childVersion, err := st.PublishScript(ctx, childScript.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "workflow-input-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{
			{ID: "root", Name: "Root", ScriptVersionID: rootVersion.ID.String(), Inputs: map[string]json.RawMessage{
				"region": json.RawMessage(`{"$ref":{"scope":"workflow","path":"region"}}`),
			}},
			{ID: "child", Name: "Child", ScriptVersionID: childVersion.ID.String(), DependsOn: []string{"root"}, Inputs: map[string]json.RawMessage{
				"count": json.RawMessage(`{"$ref":{"scope":"task","task":"root","path":"count"}}`),
			}},
		}},
	})
	if err != nil {
		t.Fatalf("create input workflow: %v", err)
	}
	workflowVersion, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatalf("publish input workflow: %v", err)
	}
	run, err := st.StartWorkflow(ctx, workflowVersion.ID, json.RawMessage(`{"region":"us-east"}`))
	if err != nil {
		t.Fatalf("start mapped workflow: %v", err)
	}
	if run.WorkflowID != workflowRecord.ID {
		t.Fatalf("started workflow run returned workflow ID %s, want %s", run.WorkflowID, workflowRecord.ID)
	}
	if compactJSON(run.Tasks[0].InputSnapshot) != `{"region":"us-east"}` {
		t.Fatalf("root inputs = %s", run.Tasks[0].InputSnapshot)
	}
	root, err := st.Claim(ctx, "io-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if compactJSON(root.InputSnapshot) != `{"region":"us-east"}` {
		t.Fatalf("claimed root input = %s", root.InputSnapshot)
	}
	if err := st.CompleteWithOutputs(ctx, root.ID, root.RunnerID, root.FencingToken, "succeeded", intPointer(0), "root complete", "", json.RawMessage(`{"count":"invalid"}`), 64*1024); err == nil {
		t.Fatal("Core accepted an output that violated the pinned script schema")
	}
	observed := &resource.ObservedUsage{PeakCPUMillicores: 80, PeakMemoryBytes: 4 * resource.MiB, Samples: 2}
	if err := st.CompleteWithUsage(ctx, root.ID, root.RunnerID, root.FencingToken, "succeeded", intPointer(0), "root complete", "", json.RawMessage(`{"count":7}`), observed, 64*1024); err != nil {
		t.Fatal(err)
	}
	child, err := st.Claim(ctx, "io-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if compactJSON(child.InputSnapshot) != `{"count":7}` {
		t.Fatalf("claimed child input = %s", child.InputSnapshot)
	}
	if err := st.CompleteWithOutputs(ctx, child.ID, child.RunnerID, child.FencingToken, "succeeded", intPointer(0), "child complete", "", json.RawMessage(`{}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteWithUsage(ctx, root.ID, root.RunnerID, root.FencingToken, "succeeded", intPointer(0), "root complete", "", json.RawMessage(`{"count":8}`), observed, 64*1024); !errors.Is(err, ErrInvalidTaskOutput) {
		t.Fatalf("idempotent completion changed persisted outputs: %v", err)
	}
	finished, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.State != "succeeded" || compactJSON(finished.Tasks[0].OutputSnapshot) != `{"count":7}` {
		t.Fatalf("unexpected completed run: %#v", finished)
	}
	if finished.Tasks[0].ObservedUsage == nil || *finished.Tasks[0].ObservedUsage != *observed {
		t.Fatalf("workflow task detail lost observed usage: %#v", finished.Tasks[0].ObservedUsage)
	}
	if _, err := st.StartWorkflow(ctx, workflowVersion.ID, json.RawMessage(`{"region":4}`)); err == nil {
		t.Fatal("workflow accepted input with invalid mapped parameter type")
	}
	largeInputWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "workflow-oversized-input-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "large", Name: "Large input", ScriptVersionID: rootVersion.ID.String(), Inputs: map[string]json.RawMessage{
			"region": json.RawMessage(`"` + strings.Repeat("x", 40*1024) + `"`),
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	largeInputVersion, err := st.PublishWorkflow(ctx, largeInputWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartWorkflow(ctx, largeInputVersion.ID, json.RawMessage(`{}`)); err == nil {
		t.Fatal("workflow queued task input larger than the Runner limit")
	}

	optionalRoot, err := st.CreateScript(ctx, ScriptInput{
		Name: "workflow-optional-output-" + integrationSuffix(), Runtime: "python", Image: image,
		Source: "print('optional')", Parameters: json.RawMessage(`{"region":{"type":"string"}}`),
		Outputs: json.RawMessage(`{"count":{"type":"integer"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	optionalVersion, err := st.PublishScript(ctx, optionalRoot.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	optionalWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name: "workflow-missing-output-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{
			{ID: "source", Name: "Source", ScriptVersionID: optionalVersion.ID.String()},
			{ID: "consumer", Name: "Consumer", ScriptVersionID: childVersion.ID.String(), DependsOn: []string{"source"}, Inputs: map[string]json.RawMessage{
				"count": json.RawMessage(`{"$ref":{"scope":"task","task":"source","path":"count"}}`),
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	optionalWorkflowVersion, err := st.PublishWorkflow(ctx, optionalWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	optionalRun, err := st.StartWorkflow(ctx, optionalWorkflowVersion.ID, json.RawMessage(`{"region":"us-east"}`))
	if err != nil {
		t.Fatal(err)
	}
	optionalClaim, err := st.Claim(ctx, "io-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteWithOutputs(ctx, optionalClaim.ID, optionalClaim.RunnerID, optionalClaim.FencingToken, "succeeded", intPointer(0), "source complete", "", json.RawMessage(`{}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	optionalFinished, err := st.GetWorkflowRun(ctx, optionalRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if optionalFinished.State != "failed" || workflowTaskState(optionalFinished.Tasks, "source") != "succeeded" || workflowTaskState(optionalFinished.Tasks, "consumer") != "failed" {
		t.Fatalf("missing mapped output erased source success or failed to close workflow: %#v", optionalFinished)
	}
}

func compactJSON(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(encoded)
}

func TestWorkflowClaimCarriesImmutableRuntimePostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "node:22-alpine@sha256:" + strings.Repeat("e", 64)
	script, err := st.CreateScript(ctx, ScriptInput{
		Name: "node-runtime-" + integrationSuffix(), Runtime: "node", Image: image,
		Source: "console.log('runtime pinned')",
	})
	if err != nil {
		t.Fatalf("create node script: %v", err)
	}
	version, err := st.PublishScript(ctx, script.ID, []string{image})
	if err != nil {
		t.Fatalf("publish node script: %v", err)
	}
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{
		Name:       "node-workflow-" + integrationSuffix(),
		Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "node-task", Name: "Node task", ScriptVersionID: version.ID.String()}}},
	})
	if err != nil {
		t.Fatalf("create node workflow: %v", err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatalf("publish node workflow: %v", err)
	}
	if _, err := st.StartWorkflow(ctx, wfv.ID, nil); err != nil {
		t.Fatalf("start node workflow: %v", err)
	}
	attempt, err := st.Claim(ctx, "node-runner", time.Minute)
	if err != nil {
		t.Fatalf("claim node workflow task: %v", err)
	}
	if attempt.Runtime != "node" || attempt.Image != image || attempt.Script != "console.log('runtime pinned')" {
		t.Fatalf("claim did not preserve pinned runtime payload: runtime=%q image=%q script=%q", attempt.Runtime, attempt.Image, attempt.Script)
	}
}

func openWorkflowIntegrationStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	databaseURL := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	st, err := Open(ctx, databaseURL, 4)
	if err != nil {
		t.Fatalf("open integration database: %v", err)
	}
	st.MaxConcurrentTasks = 8
	t.Cleanup(st.Pool.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	// These integration tests share an explicitly disposable database. Reset
	// their domain rows per test so Claim cannot pick work left by an earlier
	// fixture and assertions remain independent of test ordering.
	if _, err := st.Pool.Exec(ctx, `TRUNCATE execution_attempts, script_definitions, workflow_definitions CASCADE`); err != nil {
		t.Fatalf("reset workflow integration database: %v", err)
	}
	return st, ctx
}

func createPublishedScript(t *testing.T, st *Store, ctx context.Context, namePrefix, image string) ScriptVersion {
	t.Helper()
	script, err := st.CreateScript(ctx, ScriptInput{Name: namePrefix + "-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('workflow')"})
	if err != nil {
		t.Fatalf("create script for workflow execution: %v", err)
	}
	version, err := st.PublishScript(ctx, script.ID, []string{image})
	if err != nil {
		t.Fatalf("publish script for workflow execution: %v", err)
	}
	return version
}

func integrationSuffix() string { return strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }

func intPointer(value int) *int { return &value }

func jsonEqual(a, b json.RawMessage) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	return reflect.DeepEqual(left, right)
}

func workflowTaskState(tasks []WorkflowTaskRun, key string) string {
	for _, task := range tasks {
		if task.TaskKey == key {
			return task.State
		}
	}
	return ""
}

func isWorkflowValidationError(err error, target **WorkflowValidationError) bool {
	return errors.As(err, target)
}
