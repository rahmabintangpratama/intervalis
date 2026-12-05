package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrInvalidRetentionPolicy = errors.New("retention days must be between 1 and 3650")

type RetentionPolicy struct {
	ExecutionHistoryDays int        `json:"execution_history_days"`
	ArtifactDays         int        `json:"artifact_days"`
	UpdatedBy            *uuid.UUID `json:"updated_by,omitempty"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// RetentionPreview reports terminal records older than the configured policy.
// It is informational only: preview never removes data. Unknown outcomes and
// active attempts are intentionally excluded from the candidate counts.
type RetentionPreview struct {
	AsOf                   time.Time `json:"as_of"`
	ExecutionHistoryBefore time.Time `json:"execution_history_before"`
	ArtifactBefore         time.Time `json:"artifact_before"`
	Attempts               int64     `json:"terminal_attempts"`
	WorkflowRuns           int64     `json:"terminal_workflow_runs"`
	WorkflowTasks          int64     `json:"terminal_workflow_tasks"`
	ScheduledOccurrences   int64     `json:"scheduled_occurrences"`
	Artifacts              int64     `json:"artifacts"`
	ArtifactBytes          int64     `json:"artifact_bytes"`
}

func (s *Store) GetRetentionPolicy(ctx context.Context) (RetentionPolicy, error) {
	var policy RetentionPolicy
	err := s.Pool.QueryRow(ctx, `SELECT execution_history_days,artifact_days,updated_by,updated_at
		FROM intervalis_retention_policy WHERE singleton`).Scan(&policy.ExecutionHistoryDays, &policy.ArtifactDays, &policy.UpdatedBy, &policy.UpdatedAt)
	return policy, err
}

func (s *Store) SetRetentionPolicy(ctx context.Context, actor uuid.UUID, executionHistoryDays, artifactDays int) (RetentionPolicy, error) {
	if executionHistoryDays < 1 || executionHistoryDays > 3650 || artifactDays < 1 || artifactDays > 3650 {
		return RetentionPolicy{}, ErrInvalidRetentionPolicy
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RetentionPolicy{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927105101)`); err != nil {
		return RetentionPolicy{}, err
	}
	var before RetentionPolicy
	if err = tx.QueryRow(ctx, `SELECT execution_history_days,artifact_days,updated_at
		FROM intervalis_retention_policy WHERE singleton FOR UPDATE`).Scan(&before.ExecutionHistoryDays, &before.ArtifactDays, &before.UpdatedAt); err != nil {
		return RetentionPolicy{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE intervalis_retention_policy SET execution_history_days=$1,artifact_days=$2,updated_by=$3,updated_at=clock_timestamp() WHERE singleton`, executionHistoryDays, artifactDays, actor); err != nil {
		return RetentionPolicy{}, err
	}
	if err = insertAudit(ctx, tx, actor, "retention.policy_updated", "retention_policy", "instance", map[string]int{
		"previous_execution_history_days": before.ExecutionHistoryDays,
		"execution_history_days":          executionHistoryDays,
		"previous_artifact_days":          before.ArtifactDays,
		"artifact_days":                   artifactDays,
	}); err != nil {
		return RetentionPolicy{}, err
	}
	var after RetentionPolicy
	if err = tx.QueryRow(ctx, `SELECT execution_history_days,updated_at FROM intervalis_retention_policy WHERE singleton`).Scan(&after.ExecutionHistoryDays, &after.UpdatedAt); err != nil {
		return RetentionPolicy{}, err
	}
	after.ArtifactDays = artifactDays
	after.UpdatedBy = &actor
	if err = tx.Commit(ctx); err != nil {
		return RetentionPolicy{}, err
	}
	return after, nil
}

func (s *Store) PreviewRetention(ctx context.Context, now time.Time) (RetentionPreview, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return RetentionPreview{}, err
	}
	defer tx.Rollback(ctx)
	var policy RetentionPolicy
	err = tx.QueryRow(ctx, `SELECT execution_history_days,artifact_days,updated_at FROM intervalis_retention_policy WHERE singleton`).Scan(&policy.ExecutionHistoryDays, &policy.ArtifactDays, &policy.UpdatedAt)
	if err != nil {
		return RetentionPreview{}, err
	}
	cutoff := now.UTC().Add(-time.Duration(policy.ExecutionHistoryDays) * 24 * time.Hour)
	artifactCutoff := now.UTC().Add(-time.Duration(policy.ArtifactDays) * 24 * time.Hour)
	preview := RetentionPreview{AsOf: now.UTC(), ExecutionHistoryBefore: cutoff, ArtifactBefore: artifactCutoff}
	err = tx.QueryRow(ctx, `WITH eligible_runs AS (
		SELECT r.id,r.workspace_id FROM workflow_runs r
		WHERE r.finished_at<$1 AND r.state IN ('succeeded','failed','cancelled')
		AND NOT EXISTS (SELECT 1 FROM workflow_runs c WHERE c.workspace_id=r.workspace_id AND c.rerun_of_id=r.id)
		AND NOT EXISTS (SELECT 1 FROM workflow_task_runs t WHERE t.workspace_id=r.workspace_id AND t.workflow_run_id=r.id AND
			(t.state NOT IN ('succeeded','failed','timed_out','cancelled','skipped') OR t.finished_at IS NULL OR t.finished_at >= $1 OR
			 EXISTS (SELECT 1 FROM execution_attempts e WHERE e.workspace_id=t.workspace_id AND e.workflow_task_run_id=t.id
				AND (e.state NOT IN ('succeeded','failed','timed_out','cancelled') OR e.finished_at IS NULL OR e.finished_at >= $1))))
		AND NOT EXISTS (SELECT 1 FROM execution_artifacts a JOIN execution_attempts e ON e.workspace_id=a.workspace_id AND e.id=a.attempt_id
			JOIN workflow_task_runs t ON t.workspace_id=e.workspace_id AND t.id=e.workflow_task_run_id
			WHERE t.workspace_id=r.workspace_id AND t.workflow_run_id=r.id AND a.created_at >= $2)
	), eligible_standalone AS (
		SELECT e.id FROM execution_attempts e WHERE e.workflow_task_run_id IS NULL AND e.finished_at<$1
		AND e.state IN ('succeeded','failed','timed_out','cancelled')
		AND NOT EXISTS (SELECT 1 FROM execution_artifacts a WHERE a.workspace_id=e.workspace_id AND a.attempt_id=e.id AND a.created_at >= $2)
	), artifact_candidates AS (
		SELECT a.id,a.size_bytes FROM execution_artifacts a JOIN execution_attempts e ON e.workspace_id=a.workspace_id AND e.id=a.attempt_id
		WHERE a.created_at<$2 AND e.state IN ('succeeded','failed','timed_out','cancelled')
	)
	SELECT
		(SELECT count(*) FROM eligible_standalone) +
		(SELECT count(*) FROM execution_attempts e JOIN workflow_task_runs t ON t.workspace_id=e.workspace_id AND t.id=e.workflow_task_run_id JOIN eligible_runs r ON r.workspace_id=t.workspace_id AND r.id=t.workflow_run_id),
		(SELECT count(*) FROM eligible_runs),
		(SELECT count(*) FROM workflow_task_runs t JOIN eligible_runs r ON r.workspace_id=t.workspace_id AND r.id=t.workflow_run_id),
		(SELECT count(*) FROM scheduled_occurrences o WHERE (o.workflow_run_id IS NULL AND o.created_at<$1 AND o.state='skipped') OR EXISTS (SELECT 1 FROM eligible_runs r WHERE r.workspace_id=o.workspace_id AND r.id=o.workflow_run_id)),
		(SELECT count(*) FROM artifact_candidates),
		(SELECT COALESCE(sum(size_bytes),0) FROM artifact_candidates)`, cutoff, artifactCutoff).Scan(
		&preview.Attempts, &preview.WorkflowRuns, &preview.WorkflowTasks, &preview.ScheduledOccurrences, &preview.Artifacts, &preview.ArtifactBytes)
	if err != nil {
		return RetentionPreview{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RetentionPreview{}, err
	}
	return preview, nil
}
