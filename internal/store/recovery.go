package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrRecoveryConflict      = errors.New("workflow task is not eligible for recovery")
	ErrInvalidReconciliation = errors.New("invalid workflow task reconciliation")
)

// RetryWorkflowTask creates a new execution attempt for a failed task while
// retaining its original workflow/script versions and materialized inputs.
// Unknown outcomes must first be reconciled by an operator.
func (s *Store) RetryWorkflowTask(ctx context.Context, workflowRunID uuid.UUID, taskKey string, actor uuid.UUID) (uuid.UUID, error) {
	if strings.TrimSpace(taskKey) == "" || len(taskKey) > 120 {
		return uuid.Nil, ErrRecoveryConflict
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927104884)`); err != nil {
		return uuid.Nil, err
	}

	runQuery, runArgs := `SELECT state FROM workflow_runs WHERE id=$1`, []any{workflowRunID}
	if workspace, scoped := workspaceID(ctx); scoped {
		runQuery += ` AND workspace_id=$2`
		runArgs = append(runArgs, workspace)
	}
	var runState string
	if err := tx.QueryRow(ctx, runQuery+` FOR UPDATE`, runArgs...).Scan(&runState); err != nil {
		return uuid.Nil, err
	}
	if runState != "failed" {
		return uuid.Nil, ErrRecoveryConflict
	}

	var taskID uuid.UUID
	var taskState string
	taskQuery := `SELECT id,state FROM workflow_task_runs WHERE workflow_run_id=$1 AND task_key=$2`
	if workspace, scoped := workspaceID(ctx); scoped {
		taskQuery += ` AND workspace_id=$3`
		if err := tx.QueryRow(ctx, taskQuery+` FOR UPDATE`, workflowRunID, taskKey, workspace).Scan(&taskID, &taskState); err != nil {
			return uuid.Nil, err
		}
	} else if err := tx.QueryRow(ctx, taskQuery+` FOR UPDATE`, workflowRunID, taskKey).Scan(&taskID, &taskState); err != nil {
		return uuid.Nil, err
	}
	if taskState != "failed" && taskState != "timed_out" {
		return uuid.Nil, ErrRecoveryConflict
	}
	var latestState string
	err = tx.QueryRow(ctx, `SELECT state FROM execution_attempts WHERE workflow_task_run_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1 FOR UPDATE`, taskID).Scan(&latestState)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && latestState != "failed" && latestState != "timed_out") {
		return uuid.Nil, ErrRecoveryConflict
	}
	if err != nil {
		return uuid.Nil, err
	}
	var unsatisfied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM workflow_task_runs task
		WHERE task.id=$1 AND EXISTS (
			SELECT 1 FROM unnest(task.depends_on) AS dep(task_key)
			LEFT JOIN workflow_task_runs prerequisite ON prerequisite.workflow_run_id=task.workflow_run_id AND prerequisite.task_key=dep.task_key
			WHERE prerequisite.id IS NULL OR prerequisite.state <> 'succeeded'
		)
	)`, taskID).Scan(&unsatisfied); err != nil {
		return uuid.Nil, err
	}
	if unsatisfied {
		return uuid.Nil, ErrRecoveryConflict
	}

	// Descendants skipped by the original failure become waiting again. Their
	// immutable mappings and pinned script versions remain intact.
	if _, err := tx.Exec(ctx, `WITH RECURSIVE descendants(task_key) AS (
		SELECT task_key FROM workflow_task_runs WHERE id=$1
		UNION
		SELECT child.task_key FROM workflow_task_runs child
		JOIN descendants parent ON parent.task_key=ANY(child.depends_on)
		WHERE child.workflow_run_id=$2
	)
	UPDATE workflow_task_runs task SET state='waiting',started_at=NULL,finished_at=NULL,exit_code=NULL,
		logs='',error='',output_snapshot='{}'::jsonb
	WHERE task.workflow_run_id=$2 AND task.task_key IN (SELECT task_key FROM descendants)
		AND task.id<>$1 AND task.state='skipped'`, taskID, workflowRunID); err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='queued',started_at=NULL,finished_at=NULL,
		exit_code=NULL,logs='',error='',output_snapshot='{}'::jsonb WHERE id=$1`, taskID); err != nil {
		return uuid.Nil, err
	}
	var attemptID uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO execution_attempts(workspace_id,image,script,timeout_seconds,state,workflow_task_run_id,attempt_number)
		SELECT task.workspace_id,'','',task.timeout_seconds,'queued',task.id,COALESCE(MAX(previous.attempt_number),0)
		FROM workflow_task_runs task LEFT JOIN execution_attempts previous ON previous.workflow_task_run_id=task.id
		WHERE task.id=$1 GROUP BY task.id,task.workspace_id,task.timeout_seconds RETURNING id`, taskID).Scan(&attemptID)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_runs SET state='queued',finished_at=NULL,error='' WHERE id=$1`, workflowRunID); err != nil {
		return uuid.Nil, err
	}
	if err := insertAudit(ctx, tx, actor, "workflow_task.retry_requested", "workflow_task_run", taskID.String(), map[string]any{
		"workflow_run_id": workflowRunID.String(), "task_key": taskKey, "attempt_id": attemptID.String(),
		"pinned_version_preserved": true,
	}); err != nil {
		return uuid.Nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, err
	}
	return attemptID, nil
}

// ReconcileUnknownWorkflowTask records an operator's explicit decision about
// an uncertain task outcome. A controlled evidence code is audited; arbitrary
// free-form text is not accepted to prevent accidental secret disclosure.
func (s *Store) ReconcileUnknownWorkflowTask(ctx context.Context, workflowRunID uuid.UUID, taskKey string, actor uuid.UUID, decision, reasonCode string, outputs json.RawMessage) error {
	decision = strings.TrimSpace(decision)
	reasonCode = strings.TrimSpace(reasonCode)
	if (decision != "succeeded" && decision != "failed") || !validReconciliationReason(decision, reasonCode) {
		return ErrInvalidReconciliation
	}
	if len(outputs) == 0 {
		outputs = json.RawMessage(`{}`)
	}
	if len(outputs) > 64*1024 || !json.Valid(outputs) {
		return ErrInvalidReconciliation
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927104884)`); err != nil {
		return err
	}
	runQuery, runArgs := `SELECT state FROM workflow_runs WHERE id=$1`, []any{workflowRunID}
	if workspace, scoped := workspaceID(ctx); scoped {
		runQuery += ` AND workspace_id=$2`
		runArgs = append(runArgs, workspace)
	}
	var runState string
	if err := tx.QueryRow(ctx, runQuery+` FOR UPDATE`, runArgs...).Scan(&runState); err != nil {
		return err
	}
	if runState != "unknown" {
		return ErrRecoveryConflict
	}
	var taskID, attemptID uuid.UUID
	var unknownCause string
	taskQuery := `SELECT task.id,attempt.id,task.error FROM workflow_task_runs task
		JOIN LATERAL (SELECT id,state FROM execution_attempts WHERE workflow_task_run_id=task.id ORDER BY created_at DESC,id DESC LIMIT 1) attempt ON true
		WHERE task.workflow_run_id=$1 AND task.task_key=$2 AND task.state='unknown' AND attempt.state='unknown'`
	args := []any{workflowRunID, taskKey}
	if workspace, scoped := workspaceID(ctx); scoped {
		taskQuery += ` AND task.workspace_id=$3`
		args = append(args, workspace)
	}
	if err := tx.QueryRow(ctx, taskQuery+` FOR UPDATE OF task`, args...).Scan(&taskID, &attemptID, &unknownCause); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRecoveryConflict
		}
		return err
	}
	if decision == "succeeded" {
		if err := validateTaskOutputsTx(ctx, tx, attemptID, outputs); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidReconciliation, err)
		}
		if err := restoreSkippedDependentsTx(ctx, tx, taskID, workflowRunID, unknownCause); err != nil {
			return err
		}
	} else {
		outputs = json.RawMessage(`{}`)
	}
	state := decision
	var exitCode *int
	if decision == "succeeded" {
		code := 0
		exitCode = &code
	}
	message := "operator reconciled unknown outcome as " + decision
	if _, err := tx.Exec(ctx, `UPDATE execution_attempts SET state=$2,exit_code=$3,error=$4,finished_at=COALESCE(finished_at,clock_timestamp()),lease_until=NULL WHERE id=$1 AND state='unknown'`, attemptID, state, exitCode, message); err != nil {
		return err
	}
	if err := completeWorkflowTaskWithOutputsTx(ctx, tx, taskID, state, exitCode, "", message, outputs); err != nil {
		return err
	}
	if err := insertAudit(ctx, tx, actor, "workflow_task.reconciled", "workflow_task_run", taskID.String(), map[string]any{
		"workflow_run_id": workflowRunID.String(), "task_key": taskKey, "attempt_id": attemptID.String(),
		"decision": decision, "reason_code": reasonCode,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func validReconciliationReason(decision, reasonCode string) bool {
	switch reasonCode {
	case "external_state_verified":
		return true
	case "no_external_effects", "compensation_completed":
		return decision == "failed"
	default:
		return false
	}
}

// restoreSkippedDependentsTx returns tasks skipped specifically because the
// reconciled unknown task failed to produce a confirmed outcome. Their
// prerequisites are rechecked before any execution attempt is created.
func restoreSkippedDependentsTx(ctx context.Context, tx pgx.Tx, taskID, runID uuid.UUID, cause string) error {
	if strings.TrimSpace(cause) == "" {
		cause = "a prerequisite did not succeed"
	}
	_, err := tx.Exec(ctx, `WITH RECURSIVE descendants(task_key) AS (
		SELECT task_key FROM workflow_task_runs WHERE id=$1
		UNION
		SELECT child.task_key FROM workflow_task_runs child
		JOIN descendants parent ON parent.task_key=ANY(child.depends_on)
		WHERE child.workflow_run_id=$2
	)
	UPDATE workflow_task_runs task SET state='waiting',started_at=NULL,finished_at=NULL,exit_code=NULL,
		logs='',error='',output_snapshot='{}'::jsonb
	WHERE task.workflow_run_id=$2 AND task.task_key IN (SELECT task_key FROM descendants)
		AND task.id<>$1 AND task.state='skipped' AND task.error=$3`, taskID, runID, cause)
	return err
}
