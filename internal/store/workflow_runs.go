package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5"
)

var ErrWorkflowRunNotTerminal = fmt.Errorf("workflow run must be terminal before rerun")

const workflowTaskTimeoutSeconds = 300

type WorkflowRunInputError struct{ Message string }

func (e *WorkflowRunInputError) Error() string { return e.Message }

type WorkflowRun struct {
	ID                uuid.UUID         `json:"id"`
	WorkflowID        uuid.UUID         `json:"workflow_id"`
	RerunOfID         *uuid.UUID        `json:"rerun_of_id,omitempty"`
	WorkflowVersionID uuid.UUID         `json:"workflow_version_id"`
	State             string            `json:"state"`
	InputSnapshot     json.RawMessage   `json:"input_snapshot"`
	CreatedAt         time.Time         `json:"created_at"`
	StartedAt         *time.Time        `json:"started_at,omitempty"`
	FinishedAt        *time.Time        `json:"finished_at,omitempty"`
	ScheduledAt       *time.Time        `json:"scheduled_at"`
	DataIntervalStart *time.Time        `json:"data_interval_start"`
	DataIntervalEnd   *time.Time        `json:"data_interval_end"`
	Error             string            `json:"error,omitempty"`
	Tasks             []WorkflowTaskRun `json:"tasks,omitempty"`
}

type WorkflowTaskRun struct {
	ID                 uuid.UUID               `json:"id"`
	WorkflowRunID      uuid.UUID               `json:"workflow_run_id"`
	ExecutionAttemptID *uuid.UUID              `json:"execution_attempt_id,omitempty"`
	TaskKey            string                  `json:"task_key"`
	TaskName           string                  `json:"task_name"`
	ScriptVersionID    uuid.UUID               `json:"script_version_id"`
	DependsOn          []string                `json:"depends_on"`
	InputSnapshot      json.RawMessage         `json:"input_snapshot"`
	InputMapping       json.RawMessage         `json:"input_mapping"`
	Condition          json.RawMessage         `json:"condition,omitempty"`
	OutputSnapshot     json.RawMessage         `json:"output_snapshot"`
	TimeoutSeconds     int                     `json:"timeout_seconds"`
	State              string                  `json:"state"`
	CreatedAt          time.Time               `json:"created_at"`
	StartedAt          *time.Time              `json:"started_at,omitempty"`
	FinishedAt         *time.Time              `json:"finished_at,omitempty"`
	ExitCode           *int                    `json:"exit_code,omitempty"`
	Logs               string                  `json:"logs"`
	Error              string                  `json:"error,omitempty"`
	EffectiveLimits    *resource.TaskLimits    `json:"effective_limits,omitempty"`
	ObservedUsage      *resource.ObservedUsage `json:"observed_usage,omitempty"`
}

// StartWorkflow creates a run pinned to one published version, snapshots its
// input values and queues root tasks with their resolved input mappings.
func (s *Store) StartWorkflow(ctx context.Context, workflowVersionID uuid.UUID, inputSnapshot json.RawMessage) (WorkflowRun, error) {
	return s.startWorkflow(ctx, workflowVersionID, inputSnapshot, nil, nil, uuid.Nil, uuid.Nil)
}

// RerunWorkflow creates a new run from the original run's immutable input snapshot.
// The caller must select a published version explicitly; the run records its lineage.
func (s *Store) RerunWorkflow(ctx context.Context, sourceRunID, workflowVersionID, actor uuid.UUID) (WorkflowRun, error) {
	var input json.RawMessage
	var sourceState string
	var sourceWorkflowID uuid.UUID
	var scheduleContext *workflowScheduleContext
	var scheduledAt, intervalStart, intervalEnd *time.Time
	query, args := `SELECT r.input_snapshot,r.state,v.workflow_id,r.scheduled_at,r.data_interval_start,r.data_interval_end FROM workflow_runs r JOIN workflow_versions v ON v.id=r.workflow_version_id WHERE r.id=$1`, []any{sourceRunID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND r.workspace_id=$2`
		args = append(args, workspace)
	}
	if err := s.Pool.QueryRow(ctx, query, args...).Scan(&input, &sourceState, &sourceWorkflowID, &scheduledAt, &intervalStart, &intervalEnd); err != nil {
		return WorkflowRun{}, err
	}
	if sourceState == "queued" || sourceState == "running" || sourceState == "cancel_requested" {
		return WorkflowRun{}, ErrWorkflowRunNotTerminal
	}
	if scheduledAt != nil && intervalStart != nil && intervalEnd != nil {
		scheduleContext = &workflowScheduleContext{ScheduledAt: *scheduledAt, DataIntervalStart: *intervalStart, DataIntervalEnd: *intervalEnd}
	}
	return s.startWorkflow(ctx, workflowVersionID, input, &sourceRunID, scheduleContext, actor, sourceWorkflowID)
}

type workflowScheduleContext struct {
	ScheduledAt       time.Time
	DataIntervalStart time.Time
	DataIntervalEnd   time.Time
}

func (s *Store) startWorkflow(ctx context.Context, workflowVersionID uuid.UUID, inputSnapshot json.RawMessage, rerunOf *uuid.UUID, scheduleContext *workflowScheduleContext, actor, expectedWorkflowID uuid.UUID) (WorkflowRun, error) {
	if len(inputSnapshot) == 0 {
		inputSnapshot = json.RawMessage(`{}`)
	}
	var runInputs map[string]json.RawMessage
	if err := json.Unmarshal(inputSnapshot, &runInputs); err != nil || runInputs == nil {
		return WorkflowRun{}, &WorkflowRunInputError{Message: "workflow input snapshot must be a JSON object"}
	}
	if len(inputSnapshot) > 32*1024 {
		return WorkflowRun{}, &WorkflowRunInputError{Message: "workflow input snapshot exceeds 32 KiB"}
	}

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkflowRun{}, err
	}
	defer tx.Rollback(ctx)

	var workflowID uuid.UUID
	var workspace uuid.UUID
	var definitionJSON []byte
	query := `SELECT d.id,v.definition,d.workspace_id FROM workflow_versions v JOIN workflow_definitions d ON d.id=v.workflow_id WHERE v.id=$1 AND v.published_at IS NOT NULL`
	args := []any{workflowVersionID}
	if selected, scoped := workspaceID(ctx); scoped {
		query += ` AND d.workspace_id=$2`
		args = append(args, selected)
	}
	err = tx.QueryRow(ctx, query+` FOR SHARE OF v`, args...).Scan(&workflowID, &definitionJSON, &workspace)
	if err != nil {
		return WorkflowRun{}, err
	}
	if expectedWorkflowID != uuid.Nil && workflowID != expectedWorkflowID {
		return WorkflowRun{}, pgx.ErrNoRows
	}
	var definition workflow.Definition
	if err := json.Unmarshal(definitionJSON, &definition); err != nil {
		return WorkflowRun{}, err
	}
	if issues := workflow.Validate(definition); len(issues) > 0 {
		return WorkflowRun{}, &WorkflowValidationError{Issues: issues}
	}
	if issues := workflow.ValidateWorkflowReferences(definition, runInputs); len(issues) > 0 {
		return WorkflowRun{}, &WorkflowRunInputError{Message: issues[0].Error()}
	}

	versionIDs := make([]uuid.UUID, 0, len(definition.Tasks))
	seenVersions := make(map[uuid.UUID]struct{}, len(definition.Tasks))
	for _, task := range definition.Tasks {
		versionID, err := uuid.Parse(task.ScriptVersionID)
		if err != nil {
			return WorkflowRun{}, &WorkflowValidationError{Issues: []workflow.Issue{{TaskID: task.ID, Field: "script_version_id", Message: "must be a valid UUID"}}}
		}
		if _, seen := seenVersions[versionID]; !seen {
			seenVersions[versionID] = struct{}{}
			versionIDs = append(versionIDs, versionID)
		}
	}
	var publishedVersions int
	if selected, scoped := workspaceID(ctx); scoped {
		err = tx.QueryRow(ctx, `SELECT count(*) FROM script_versions sv JOIN script_definitions sd ON sd.id=sv.script_id WHERE sv.id=ANY($1::uuid[]) AND sv.published_at IS NOT NULL AND sd.workspace_id=$2`, versionIDs, selected).Scan(&publishedVersions)
	} else {
		err = tx.QueryRow(ctx, `SELECT count(*) FROM script_versions WHERE id=ANY($1::uuid[]) AND published_at IS NOT NULL`, versionIDs).Scan(&publishedVersions)
	}
	if err != nil {
		return WorkflowRun{}, err
	}
	if publishedVersions != len(versionIDs) {
		return WorkflowRun{}, &WorkflowValidationError{Issues: []workflow.Issue{{Field: "tasks", Message: "every task must reference an existing published script version"}}}
	}

	var result WorkflowRun
	result.WorkflowID = workflowID
	result.WorkflowVersionID = workflowVersionID
	result.State = "queued"
	result.InputSnapshot = append(json.RawMessage(nil), inputSnapshot...)
	var scheduledAt, intervalStart, intervalEnd any
	if scheduleContext != nil {
		scheduledAt = scheduleContext.ScheduledAt.UTC()
		intervalStart = scheduleContext.DataIntervalStart.UTC()
		intervalEnd = scheduleContext.DataIntervalEnd.UTC()
	}
	err = tx.QueryRow(ctx, `INSERT INTO workflow_runs(workspace_id,workflow_version_id,state,input_snapshot,rerun_of_id,scheduled_at,data_interval_start,data_interval_end) VALUES($1,$2,'queued',$3::jsonb,$4,$5,$6,$7)
		RETURNING id,state,input_snapshot,created_at,started_at,finished_at,error,rerun_of_id,scheduled_at,data_interval_start,data_interval_end`, workspace, workflowVersionID, inputSnapshot, rerunOf, scheduledAt, intervalStart, intervalEnd).Scan(&result.ID, &result.State, &result.InputSnapshot, &result.CreatedAt, &result.StartedAt, &result.FinishedAt, &result.Error, &result.RerunOfID, &result.ScheduledAt, &result.DataIntervalStart, &result.DataIntervalEnd)
	if err != nil {
		return WorkflowRun{}, err
	}
	if rerunOf != nil {
		if err := insertAudit(ctx, tx, actor, "workflow_run.rerun_requested", "workflow_run", result.ID.String(), map[string]any{
			"source_workflow_run_id": rerunOf.String(), "workflow_version_id": workflowVersionID.String(), "run_id": result.ID.String(),
		}); err != nil {
			return WorkflowRun{}, err
		}
	}

	order, err := workflow.TopologicalOrder(definition)
	if err != nil {
		return WorkflowRun{}, err
	}
	taskByKey := make(map[string]workflow.Task, len(definition.Tasks))
	for _, task := range definition.Tasks {
		taskByKey[task.ID] = task
	}
	result.Tasks = make([]WorkflowTaskRun, 0, len(definition.Tasks))
	for _, taskKey := range order {
		task := taskByKey[taskKey]
		dependencies := task.DependsOn
		if dependencies == nil {
			dependencies = []string{}
		}
		versionID, _ := uuid.Parse(task.ScriptVersionID)
		state := "waiting"
		if len(task.DependsOn) == 0 {
			state = "queued"
		}
		inputMapping, err := json.Marshal(task.Inputs)
		if err != nil {
			return WorkflowRun{}, err
		}
		if len(task.Inputs) == 0 {
			inputMapping = json.RawMessage(`{}`)
		}
		var conditionJSON any
		if task.Condition != nil {
			conditionJSON, err = json.Marshal(task.Condition)
			if err != nil {
				return WorkflowRun{}, err
			}
		}
		inputValues := json.RawMessage(`{}`)
		if state == "queued" {
			inputValues, err = workflow.ResolveInputs(task, runInputs, nil)
			if err != nil {
				return WorkflowRun{}, &WorkflowRunInputError{Message: err.Error()}
			}
			if len(inputValues) > 32*1024 {
				return WorkflowRun{}, &WorkflowRunInputError{Message: fmt.Sprintf("task %q resolved inputs exceed 32 KiB", task.ID)}
			}
			if err := validateTaskInputValues(ctx, tx, versionID, inputValues); err != nil {
				return WorkflowRun{}, &WorkflowRunInputError{Message: fmt.Sprintf("task %q: %v", task.ID, err)}
			}
		}
		secretRefs, err := resolveWorkflowSecretReferencesTx(ctx, tx, workspace, task.Secrets)
		if err != nil {
			return WorkflowRun{}, &WorkflowRunInputError{Message: fmt.Sprintf("task %q has an unavailable secret binding", task.ID)}
		}
		var taskRun WorkflowTaskRun
		err = tx.QueryRow(ctx, `INSERT INTO workflow_task_runs(workspace_id,workflow_run_id,task_key,task_name,script_version_id,depends_on,input_snapshot,input_mapping,condition,timeout_seconds,state,secret_refs)
			VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8::jsonb,$9::jsonb,$10,$11,$12::jsonb)
			RETURNING id,workflow_run_id,task_key,task_name,script_version_id,depends_on,input_snapshot,input_mapping,condition,output_snapshot,timeout_seconds,state,created_at,started_at,finished_at,exit_code,logs,error`,
			workspace, result.ID, task.ID, task.Name, versionID, dependencies, inputValues, inputMapping, conditionJSON, workflowTaskTimeoutSeconds, state, secretRefs).
			Scan(&taskRun.ID, &taskRun.WorkflowRunID, &taskRun.TaskKey, &taskRun.TaskName, &taskRun.ScriptVersionID, &taskRun.DependsOn, &taskRun.InputSnapshot, &taskRun.InputMapping, &taskRun.Condition, &taskRun.OutputSnapshot, &taskRun.TimeoutSeconds, &taskRun.State, &taskRun.CreatedAt, &taskRun.StartedAt, &taskRun.FinishedAt, &taskRun.ExitCode, &taskRun.Logs, &taskRun.Error)
		if err != nil {
			return WorkflowRun{}, err
		}
		result.Tasks = append(result.Tasks, taskRun)
		if state == "queued" {
			var attemptID uuid.UUID
			if err := tx.QueryRow(ctx, `INSERT INTO execution_attempts(workspace_id,image,script,timeout_seconds,state,workflow_task_run_id)
				VALUES($1,'', '', $3, 'queued', $2) RETURNING id`, workspace, taskRun.ID, workflowTaskTimeoutSeconds).Scan(&attemptID); err != nil {
				return WorkflowRun{}, err
			}
			taskRun.ExecutionAttemptID = &attemptID
			result.Tasks[len(result.Tasks)-1].ExecutionAttemptID = &attemptID
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkflowRun{}, err
	}
	return result, nil
}

func (s *Store) GetWorkflowRun(ctx context.Context, id uuid.UUID) (WorkflowRun, error) {
	var result WorkflowRun
	query, args := `SELECT r.id,r.workflow_version_id,r.state,r.input_snapshot,r.created_at,r.started_at,r.finished_at,r.error,r.rerun_of_id,d.id,r.scheduled_at,r.data_interval_start,r.data_interval_end FROM workflow_runs r JOIN workflow_versions v ON v.id=r.workflow_version_id JOIN workflow_definitions d ON d.id=v.workflow_id WHERE r.id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND r.workspace_id=$2`
		args = append(args, workspace)
	}
	err := s.Pool.QueryRow(ctx, query, args...).Scan(&result.ID, &result.WorkflowVersionID, &result.State, &result.InputSnapshot, &result.CreatedAt, &result.StartedAt, &result.FinishedAt, &result.Error, &result.RerunOfID, &result.WorkflowID, &result.ScheduledAt, &result.DataIntervalStart, &result.DataIntervalEnd)
	if err != nil {
		return WorkflowRun{}, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT task.id,task.workflow_run_id,attempt.id,task.task_key,task.task_name,task.script_version_id,task.depends_on,task.input_snapshot,task.input_mapping,task.condition,task.output_snapshot,task.timeout_seconds,task.state,task.created_at,task.started_at,task.finished_at,task.exit_code,task.logs,task.error,attempt.effective_limits,attempt.observed_usage
		FROM workflow_task_runs task
		LEFT JOIN LATERAL (
			SELECT id,effective_limits,observed_usage FROM execution_attempts WHERE workflow_task_run_id=task.id ORDER BY created_at DESC,id DESC LIMIT 1
		) attempt ON true
		WHERE task.workflow_run_id=$1 ORDER BY task.created_at,task.task_key`, id)
	if err != nil {
		return WorkflowRun{}, err
	}
	defer rows.Close()
	result.Tasks = make([]WorkflowTaskRun, 0)
	for rows.Next() {
		var task WorkflowTaskRun
		var executionAttemptID uuid.NullUUID
		if err := rows.Scan(&task.ID, &task.WorkflowRunID, &executionAttemptID, &task.TaskKey, &task.TaskName, &task.ScriptVersionID, &task.DependsOn, &task.InputSnapshot, &task.InputMapping, &task.Condition, &task.OutputSnapshot, &task.TimeoutSeconds, &task.State, &task.CreatedAt, &task.StartedAt, &task.FinishedAt, &task.ExitCode, &task.Logs, &task.Error, &task.EffectiveLimits, &task.ObservedUsage); err != nil {
			return WorkflowRun{}, err
		}
		if executionAttemptID.Valid {
			id := executionAttemptID.UUID
			task.ExecutionAttemptID = &id
		}
		result.Tasks = append(result.Tasks, task)
	}
	return result, rows.Err()
}

// RequestWorkflowCancel prevents new dependency tasks from being queued and
// requests cancellation of every active attempt in the workflow run.
func (s *Store) RequestWorkflowCancel(ctx context.Context, id, actor uuid.UUID) (string, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	// Serialize with claims before locking the workflow row so no Runner can
	// claim queued work from this run while cancellation is being materialized.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927104884)`); err != nil {
		return "", err
	}
	var state string
	runQuery, runArgs := `SELECT state FROM workflow_runs WHERE id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		runQuery += ` AND workspace_id=$2`
		runArgs = append(runArgs, workspace)
	}
	if err := tx.QueryRow(ctx, runQuery+` FOR UPDATE`, runArgs...).Scan(&state); err != nil {
		return "", err
	}
	if state == "cancel_requested" {
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return state, nil
	}
	if state != "queued" && state != "running" {
		return state, ErrNotCancelable
	}
	rows, err := tx.Query(ctx, `SELECT e.id,e.state,e.workflow_task_run_id
		FROM execution_attempts e JOIN workflow_task_runs task ON task.id=e.workflow_task_run_id
		WHERE task.workflow_run_id=$1 AND e.state IN ('queued','running','cancel_requested')
		ORDER BY e.id FOR UPDATE OF e`, id)
	if err != nil {
		return "", err
	}
	type activeAttempt struct {
		id     uuid.UUID
		state  string
		taskID uuid.UUID
	}
	active := make([]activeAttempt, 0)
	for rows.Next() {
		var item activeAttempt
		if err := rows.Scan(&item.id, &item.state, &item.taskID); err != nil {
			rows.Close()
			return "", err
		}
		active = append(active, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	running := 0
	for _, item := range active {
		switch item.state {
		case "queued":
			if _, err := tx.Exec(ctx, `UPDATE execution_attempts SET state='cancelled',error='workflow cancellation requested before execution',finished_at=clock_timestamp() WHERE id=$1 AND state='queued'`, item.id); err != nil {
				return "", err
			}
			if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='cancelled',error='workflow cancellation requested before execution',finished_at=clock_timestamp() WHERE id=$1 AND state IN ('queued','waiting')`, item.taskID); err != nil {
				return "", err
			}
		case "running":
			running++
			if _, err := tx.Exec(ctx, `UPDATE execution_attempts SET state='cancel_requested' WHERE id=$1 AND state='running'`, item.id); err != nil {
				return "", err
			}
			if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='cancel_requested' WHERE id=$1 AND state='running'`, item.taskID); err != nil {
				return "", err
			}
		case "cancel_requested":
			running++
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='cancelled',error='workflow cancellation requested before execution',finished_at=clock_timestamp() WHERE workflow_run_id=$1 AND state='waiting'`, id); err != nil {
		return "", err
	}
	state = "cancelled"
	if running > 0 {
		state = "cancel_requested"
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_runs SET state=$2,error='workflow cancellation requested',finished_at=CASE WHEN $2='cancelled' THEN clock_timestamp() ELSE NULL END WHERE id=$1`, id, state); err != nil {
		return "", err
	}
	action := "workflow_run.cancel_requested"
	if state == "cancelled" {
		action = "workflow_run.cancelled"
	}
	if err := insertAudit(ctx, tx, actor, action, "workflow_run", id.String(), map[string]any{"state": state, "active_attempts": running}); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return state, nil
}

func completeWorkflowTaskTx(ctx context.Context, tx pgx.Tx, taskRunID uuid.UUID, state string, exitCode *int, logs, message string) error {
	return completeWorkflowTaskWithOutputsTx(ctx, tx, taskRunID, state, exitCode, logs, message, json.RawMessage(`{}`))
}

func completeWorkflowTaskWithOutputsTx(ctx context.Context, tx pgx.Tx, taskRunID uuid.UUID, state string, exitCode *int, logs, message string, outputs json.RawMessage) error {
	var runID uuid.UUID
	var taskKey string
	err := tx.QueryRow(ctx, `SELECT workflow_run_id,task_key FROM workflow_task_runs WHERE id=$1 FOR UPDATE`, taskRunID).Scan(&runID, &taskKey)
	if err != nil {
		return err
	}
	// Serialize completion decisions for sibling tasks. Without this parent lock,
	// two prerequisites can each observe the other as still running and leave a
	// dependent task waiting forever.
	if err := tx.QueryRow(ctx, `SELECT id FROM workflow_runs WHERE id=$1 FOR UPDATE`, runID).Scan(&runID); err != nil {
		return err
	}
	if state != "succeeded" && state != "failed" && state != "timed_out" && state != "unknown" && state != "cancelled" {
		return fmt.Errorf("invalid workflow task terminal state %q", state)
	}
	if state != "succeeded" {
		outputs = json.RawMessage(`{}`)
	}
	_, err = tx.Exec(ctx, `UPDATE workflow_task_runs SET state=$2,exit_code=$3,logs=$4,error=$5,output_snapshot=$6::jsonb,finished_at=clock_timestamp() WHERE id=$1`, taskRunID, state, exitCode, logs, message, outputs)
	if err != nil {
		return err
	}

	if state == "succeeded" {
		if err := queueReadyDependentsTx(ctx, tx, runID); err != nil {
			return err
		}
	} else {
		if err := skipBlockedDependentsTx(ctx, tx, runID, taskKey, message); err != nil {
			return err
		}
	}
	return closeWorkflowRunIfTerminalTx(ctx, tx, runID)
}

func queueReadyDependentsTx(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT t.id,t.task_key,t.script_version_id,t.depends_on,t.input_mapping,t.condition,t.timeout_seconds FROM workflow_task_runs t
		WHERE t.workflow_run_id=$1 AND t.state='waiting'
		AND EXISTS (SELECT 1 FROM workflow_runs r WHERE r.id=t.workflow_run_id AND r.state IN ('queued','running','unknown'))
		AND cardinality(t.depends_on)>0
		AND NOT EXISTS (
			SELECT 1 FROM unnest(t.depends_on) AS dependency(task_key)
			LEFT JOIN workflow_task_runs d ON d.workflow_run_id=t.workflow_run_id AND d.task_key=dependency.task_key
			WHERE d.id IS NULL OR d.state <> 'succeeded'
		) FOR UPDATE`, runID)
	if err != nil {
		return err
	}
	type readyTask struct {
		id        uuid.UUID
		key       string
		versionID uuid.UUID
		dependsOn []string
		mapping   json.RawMessage
		condition json.RawMessage
		timeout   int
	}
	ready := make([]readyTask, 0)
	for rows.Next() {
		var item readyTask
		if err := rows.Scan(&item.id, &item.key, &item.versionID, &item.dependsOn, &item.mapping, &item.condition, &item.timeout); err != nil {
			rows.Close()
			return err
		}
		ready = append(ready, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, task := range ready {
		var runInputJSON []byte
		if err := tx.QueryRow(ctx, `SELECT input_snapshot FROM workflow_runs WHERE id=$1`, runID).Scan(&runInputJSON); err != nil {
			return err
		}
		var workflowInputs map[string]json.RawMessage
		if err := json.Unmarshal(runInputJSON, &workflowInputs); err != nil {
			return err
		}
		outputs := make(map[string]json.RawMessage, len(task.dependsOn))
		for _, dependency := range task.dependsOn {
			var output json.RawMessage
			if err := tx.QueryRow(ctx, `SELECT output_snapshot FROM workflow_task_runs WHERE workflow_run_id=$1 AND task_key=$2 AND state='succeeded'`, runID, dependency).Scan(&output); err != nil {
				return err
			}
			outputs[dependency] = output
		}
		if len(task.condition) > 0 {
			var condition workflow.Condition
			if err := json.Unmarshal(task.condition, &condition); err != nil {
				return fmt.Errorf("stored condition for task %q is invalid: %w", task.key, err)
			}
			matches, err := workflow.EvaluateCondition(condition, outputs)
			if err != nil {
				if err := failWorkflowTaskInputTx(ctx, tx, task.id, runID, task.key, fmt.Errorf("condition could not be evaluated: %w", err)); err != nil {
					return err
				}
				continue
			}
			if !matches {
				const reason = "condition evaluated false"
				if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='skipped',error=$2,finished_at=clock_timestamp() WHERE id=$1 AND state='waiting'`, task.id, reason); err != nil {
					return err
				}
				if err := skipBlockedDependentsTx(ctx, tx, runID, task.key, "a prerequisite condition evaluated false"); err != nil {
					return err
				}
				continue
			}
		}
		var mapping map[string]json.RawMessage
		if err := json.Unmarshal(task.mapping, &mapping); err != nil {
			return err
		}
		inputValues, err := workflow.ResolveInputs(workflow.Task{ID: task.key, Inputs: mapping}, workflowInputs, outputs)
		if err == nil && len(inputValues) > 32*1024 {
			err = fmt.Errorf("resolved task inputs exceed 32 KiB")
		}
		if err != nil {
			if err := failWorkflowTaskInputTx(ctx, tx, task.id, runID, task.key, err); err != nil {
				return err
			}
			continue
		}
		if err := validateTaskInputValues(ctx, tx, task.versionID, inputValues); err != nil {
			if err := failWorkflowTaskInputTx(ctx, tx, task.id, runID, task.key, err); err != nil {
				return err
			}
			continue
		}
		result, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='queued',input_snapshot=$2::jsonb WHERE id=$1 AND state='waiting'`, task.id, inputValues)
		if err != nil {
			return err
		}
		if result.RowsAffected() == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_attempts(workspace_id,image,script,timeout_seconds,state,workflow_task_run_id)
			SELECT workspace_id,'','',$2,'queued',$1 FROM workflow_task_runs WHERE id=$1`, task.id, task.timeout); err != nil {
			return err
		}
	}
	return nil
}

func failWorkflowTaskInputTx(ctx context.Context, tx pgx.Tx, taskID, runID uuid.UUID, taskKey string, cause error) error {
	message := "task inputs could not be resolved: " + cause.Error()
	if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='failed',error=$2,finished_at=clock_timestamp() WHERE id=$1 AND state='waiting'`, taskID, message); err != nil {
		return err
	}
	return skipBlockedDependentsTx(ctx, tx, runID, taskKey, message)
}

func validateTaskInputValues(ctx context.Context, tx pgx.Tx, scriptVersionID uuid.UUID, values json.RawMessage) error {
	var schema json.RawMessage
	if err := tx.QueryRow(ctx, `SELECT parameters FROM script_versions WHERE id=$1 AND published_at IS NOT NULL`, scriptVersionID).Scan(&schema); err != nil {
		return err
	}
	if err := workflow.ValidateValues(values, schema); err != nil {
		return fmt.Errorf("invalid task inputs: %w", err)
	}
	return nil
}

func skipBlockedDependentsTx(ctx context.Context, tx pgx.Tx, runID uuid.UUID, failedTaskKey, cause string) error {
	frontier := []string{failedTaskKey}
	visited := make(map[string]struct{})
	for len(frontier) > 0 {
		dependencyKey := frontier[0]
		frontier = frontier[1:]
		if _, ok := visited[dependencyKey]; ok {
			continue
		}
		visited[dependencyKey] = struct{}{}
		rows, err := tx.Query(ctx, `SELECT t.id,t.task_key,t.depends_on FROM workflow_task_runs t
			WHERE t.workflow_run_id=$1 AND t.state='waiting' AND $2=ANY(t.depends_on) FOR UPDATE`, runID, dependencyKey)
		if err != nil {
			return err
		}
		type blockedTask struct {
			id        uuid.UUID
			key       string
			dependsOn []string
		}
		blocked := make([]blockedTask, 0)
		for rows.Next() {
			var item blockedTask
			if err := rows.Scan(&item.id, &item.key, &item.dependsOn); err != nil {
				rows.Close()
				return err
			}
			blocked = append(blocked, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, item := range blocked {
			var hasFailedDependency bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM unnest($2::text[]) AS dependency(task_key)
				JOIN workflow_task_runs d ON d.workflow_run_id=$1 AND d.task_key=dependency.task_key
				WHERE d.state IN ('failed','timed_out','unknown','cancelled','skipped')
			)`, runID, item.dependsOn).Scan(&hasFailedDependency)
			if err != nil {
				return err
			}
			if !hasFailedDependency {
				continue
			}
			reason := cause
			if reason == "" {
				reason = "a prerequisite did not succeed"
			}
			if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='skipped',error=$2,finished_at=clock_timestamp() WHERE id=$1 AND state='waiting'`, item.id, reason); err != nil {
				return err
			}
			frontier = append(frontier, item.key)
		}
	}
	return nil
}

func closeWorkflowRunIfTerminalTx(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	var pending, failures, unknown, cancelled int
	var runState string
	if err := tx.QueryRow(ctx, `SELECT state FROM workflow_runs WHERE id=$1`, runID).Scan(&runState); err != nil {
		return err
	}
	err := tx.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE state IN ('waiting','queued','running','cancel_requested')),
		count(*) FILTER (WHERE state IN ('failed','timed_out')),
		count(*) FILTER (WHERE state='unknown'),
		count(*) FILTER (WHERE state='cancelled')
		FROM workflow_task_runs WHERE workflow_run_id=$1`, runID).Scan(&pending, &failures, &unknown, &cancelled)
	if err != nil {
		return err
	}
	if pending != 0 {
		return nil
	}
	state := "succeeded"
	if unknown > 0 {
		state = "unknown"
	} else if runState == "cancel_requested" {
		state = "cancelled"
	} else if failures > 0 {
		state = "failed"
	} else if cancelled > 0 {
		state = "cancelled"
	}
	_, err = tx.Exec(ctx, `UPDATE workflow_runs SET state=$2,finished_at=COALESCE(finished_at,clock_timestamp()),error=CASE WHEN $2='succeeded' THEN '' WHEN $2='failed' THEN 'one or more tasks failed' WHEN $2='unknown' THEN 'one or more task outcomes are unknown' WHEN $2='cancelled' THEN 'workflow cancellation completed' ELSE error END WHERE id=$1 AND state IN ('queued','running','cancel_requested','unknown')`, runID, state)
	return err
}
