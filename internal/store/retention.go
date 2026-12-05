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
	queries := []struct {
		dst   *int64
		query string
		args  []any
	}{
		{&preview.Attempts, `SELECT count(*) FROM execution_attempts WHERE finished_at < $1 AND state IN ('succeeded','failed','timed_out','cancelled')`, []any{cutoff}},
		{&preview.WorkflowRuns, `SELECT count(*) FROM workflow_runs WHERE finished_at < $1 AND state IN ('succeeded','failed','cancelled')`, []any{cutoff}},
		{&preview.WorkflowTasks, `SELECT count(*) FROM workflow_task_runs WHERE finished_at < $1 AND state IN ('succeeded','failed','timed_out','skipped')`, []any{cutoff}},
		{&preview.ScheduledOccurrences, `SELECT count(*) FROM scheduled_occurrences WHERE created_at < $1 AND state='skipped'`, []any{cutoff}},
		{&preview.Artifacts, `SELECT count(*) FROM execution_artifacts a JOIN execution_attempts e ON e.workspace_id=a.workspace_id AND e.id=a.attempt_id WHERE a.created_at < $1 AND e.finished_at < $2 AND e.state IN ('succeeded','failed','timed_out','cancelled')`, []any{artifactCutoff, cutoff}},
		{&preview.ArtifactBytes, `SELECT COALESCE(sum(a.size_bytes),0) FROM execution_artifacts a JOIN execution_attempts e ON e.workspace_id=a.workspace_id AND e.id=a.attempt_id WHERE a.created_at < $1 AND e.finished_at < $2 AND e.state IN ('succeeded','failed','timed_out','cancelled')`, []any{artifactCutoff, cutoff}},
	}
	for _, item := range queries {
		if err := tx.QueryRow(ctx, item.query, item.args...).Scan(item.dst); err != nil {
			return RetentionPreview{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return RetentionPreview{}, err
	}
	return preview, nil
}
