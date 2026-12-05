package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const maxRetentionPruneBundles = 20

// RetentionPruneResult reports rows removed in the committed batch. ArtifactIDs
// are UUID storage names and may be unlinked only after this method succeeds.
type RetentionPruneResult struct {
	WorkflowRuns         int64       `json:"workflow_runs"`
	WorkflowTasks        int64       `json:"workflow_tasks"`
	Attempts             int64       `json:"attempts"`
	ScheduledOccurrences int64       `json:"scheduled_occurrences"`
	Artifacts            int64       `json:"artifacts"`
	ArtifactIDs          []uuid.UUID `json:"artifact_ids"`
}

// PruneRetentionBatch removes at most batchLimit complete, expired workflow
// bundles. It preserves unresolved work, rerun parents with children, schedules,
// immutable versions, and audit events. ArtifactIDs are returned only after the
// transaction commits; callers remove those files afterward.
func (s *Store) PruneRetentionBatch(ctx context.Context, now time.Time, batchLimit int) (RetentionPruneResult, error) {
	var result RetentionPruneResult
	if batchLimit < 1 {
		return result, fmt.Errorf("retention batch limit must be positive")
	}
	if batchLimit > maxRetentionPruneBundles {
		batchLimit = maxRetentionPruneBundles
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927105102)`); err != nil {
		return result, err
	}
	var historyDays, artifactDays int
	if err = tx.QueryRow(ctx, `SELECT execution_history_days,artifact_days FROM intervalis_retention_policy WHERE singleton`).Scan(&historyDays, &artifactDays); err != nil {
		return result, err
	}
	historyCutoff := now.UTC().Add(-time.Duration(historyDays) * 24 * time.Hour)
	artifactCutoff := now.UTC().Add(-time.Duration(artifactDays) * 24 * time.Hour)

	processed := 0
	// Artifacts have an independent retention target. Remove only metadata whose
	// owning attempt has a known terminal outcome; unresolved execution evidence
	// remains available regardless of artifact age.
	artifactRows, err := tx.Query(ctx, `WITH eligible AS (
		SELECT a.id FROM execution_artifacts a
		JOIN execution_attempts e ON e.workspace_id=a.workspace_id AND e.id=a.attempt_id
		WHERE a.created_at < $1 AND e.state IN ('succeeded','failed','timed_out','cancelled')
		ORDER BY a.created_at,a.id LIMIT $2 FOR UPDATE OF a SKIP LOCKED
	) DELETE FROM execution_artifacts a USING eligible WHERE a.id=eligible.id RETURNING a.id`, artifactCutoff, batchLimit)
	if err != nil {
		return RetentionPruneResult{}, fmt.Errorf("delete expired artifact metadata: %w", err)
	}
	for artifactRows.Next() {
		var id uuid.UUID
		if err = artifactRows.Scan(&id); err != nil {
			artifactRows.Close()
			return RetentionPruneResult{}, err
		}
		result.ArtifactIDs = append(result.ArtifactIDs, id)
		result.Artifacts++
	}
	err = artifactRows.Err()
	artifactRows.Close()
	if err != nil {
		return RetentionPruneResult{}, err
	}
	processed = int(result.Artifacts)
	for processed < batchLimit {
		var runID uuid.UUID
		err = tx.QueryRow(ctx, `SELECT r.id FROM workflow_runs r
			WHERE r.finished_at < $1 AND r.state IN ('succeeded','failed','cancelled')
			  AND NOT EXISTS (SELECT 1 FROM workflow_runs child WHERE child.workspace_id=r.workspace_id AND child.rerun_of_id=r.id)
			  AND NOT EXISTS (
				SELECT 1 FROM workflow_task_runs t WHERE t.workspace_id=r.workspace_id AND t.workflow_run_id=r.id
				 AND (t.state NOT IN ('succeeded','failed','timed_out','cancelled','skipped') OR t.finished_at IS NULL OR t.finished_at >= $1
				 OR EXISTS (SELECT 1 FROM execution_attempts e WHERE e.workspace_id=t.workspace_id AND e.workflow_task_run_id=t.id
					AND (e.state NOT IN ('succeeded','failed','timed_out','cancelled') OR e.finished_at IS NULL OR e.finished_at >= $1)))
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM execution_artifacts a JOIN execution_attempts e ON e.workspace_id=a.workspace_id AND e.id=a.attempt_id
				JOIN workflow_task_runs t ON t.workspace_id=e.workspace_id AND t.id=e.workflow_task_run_id
				WHERE t.workspace_id=r.workspace_id AND t.workflow_run_id=r.id
				 AND (a.created_at >= $2 OR e.finished_at >= $1 OR e.state NOT IN ('succeeded','failed','timed_out','cancelled'))
			  )
			ORDER BY r.finished_at,r.id LIMIT 1 FOR UPDATE OF r SKIP LOCKED`, historyCutoff, artifactCutoff).Scan(&runID)
		if err == pgx.ErrNoRows {
			break
		}
		if err != nil {
			return RetentionPruneResult{}, fmt.Errorf("select expired workflow run: %w", err)
		}

		// Lock every child row before final validation. These locks serialize with
		// retries, runner completion, and artifact registration and make races fail closed.
		taskRows, e := tx.Query(ctx, `SELECT id FROM workflow_task_runs WHERE workflow_run_id=$1 FOR UPDATE`, runID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		taskIDs := make([]uuid.UUID, 0, 100)
		for taskRows.Next() {
			var id uuid.UUID
			if e = taskRows.Scan(&id); e != nil {
				taskRows.Close()
				return RetentionPruneResult{}, e
			}
			taskIDs = append(taskIDs, id)
		}
		e = taskRows.Err()
		taskRows.Close()
		if e != nil {
			return RetentionPruneResult{}, e
		}
		attemptIDs := make([]uuid.UUID, 0, len(taskIDs))
		if len(taskIDs) > 0 {
			rows, qe := tx.Query(ctx, `SELECT id FROM execution_attempts WHERE workflow_task_run_id=ANY($1::uuid[]) FOR UPDATE`, taskIDs)
			if qe != nil {
				return RetentionPruneResult{}, qe
			}
			for rows.Next() {
				var id uuid.UUID
				if qe = rows.Scan(&id); qe != nil {
					rows.Close()
					return RetentionPruneResult{}, qe
				}
				attemptIDs = append(attemptIDs, id)
			}
			qe = rows.Err()
			rows.Close()
			if qe != nil {
				return RetentionPruneResult{}, qe
			}
		}
		// Revalidate after locks. A concurrent transition or recently registered
		// artifact makes this candidate ineligible for this transaction.
		var safe bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_runs r WHERE r.id=$1 AND r.finished_at<$2 AND r.state IN ('succeeded','failed','cancelled')
			AND NOT EXISTS(SELECT 1 FROM workflow_runs c WHERE c.workspace_id=r.workspace_id AND c.rerun_of_id=r.id)
			AND NOT EXISTS(SELECT 1 FROM workflow_task_runs t WHERE t.workspace_id=r.workspace_id AND t.workflow_run_id=r.id AND
			 (t.state NOT IN ('succeeded','failed','timed_out','cancelled','skipped') OR t.finished_at IS NULL OR t.finished_at >= $2 OR
			 EXISTS(SELECT 1 FROM execution_attempts x WHERE x.workflow_task_run_id=t.id AND (x.state NOT IN ('succeeded','failed','timed_out','cancelled') OR x.finished_at IS NULL OR x.finished_at >= $2))))
			AND NOT EXISTS(SELECT 1 FROM execution_artifacts a JOIN execution_attempts x ON x.id=a.attempt_id JOIN workflow_task_runs t ON t.id=x.workflow_task_run_id
			 WHERE t.workflow_run_id=r.id AND (a.created_at >= $3 OR x.finished_at >= $2 OR x.state NOT IN ('succeeded','failed','timed_out','cancelled'))))`, runID, historyCutoff, artifactCutoff).Scan(&safe); e != nil {
			return RetentionPruneResult{}, fmt.Errorf("revalidate expired workflow run: %w", e)
		}
		if !safe {
			break
		}
		if len(attemptIDs) > 0 {
			rows, qe := tx.Query(ctx, `DELETE FROM execution_artifacts WHERE attempt_id=ANY($1::uuid[]) RETURNING id`, attemptIDs)
			if qe != nil {
				return RetentionPruneResult{}, qe
			}
			for rows.Next() {
				var id uuid.UUID
				if qe = rows.Scan(&id); qe != nil {
					rows.Close()
					return RetentionPruneResult{}, qe
				}
				result.ArtifactIDs = append(result.ArtifactIDs, id)
				result.Artifacts++
			}
			qe = rows.Err()
			rows.Close()
			if qe != nil {
				return RetentionPruneResult{}, qe
			}
			ct, qe := tx.Exec(ctx, `DELETE FROM execution_attempts WHERE workflow_task_run_id=ANY($1::uuid[])`, taskIDs)
			if qe != nil {
				return RetentionPruneResult{}, qe
			}
			result.Attempts += ct.RowsAffected()
		}
		ct, e := tx.Exec(ctx, `DELETE FROM scheduled_occurrences WHERE workflow_run_id=$1`, runID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		result.ScheduledOccurrences += ct.RowsAffected()
		ct, e = tx.Exec(ctx, `DELETE FROM workflow_task_runs WHERE workflow_run_id=$1`, runID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		result.WorkflowTasks += ct.RowsAffected()
		ct, e = tx.Exec(ctx, `DELETE FROM workflow_runs WHERE id=$1`, runID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		result.WorkflowRuns += ct.RowsAffected()
		processed++
	}
	// Ad-hoc executions and skipped schedule occurrences are independent roots.
	for processed < batchLimit {
		var attemptID uuid.UUID
		err = tx.QueryRow(ctx, `SELECT e.id FROM execution_attempts e
			WHERE e.workflow_task_run_id IS NULL AND e.finished_at<$1 AND e.state IN ('succeeded','failed','timed_out','cancelled')
			AND NOT EXISTS (SELECT 1 FROM execution_artifacts a WHERE a.workspace_id=e.workspace_id AND a.attempt_id=e.id AND (a.created_at >= $2 OR e.finished_at >= $1))
			ORDER BY e.finished_at,e.id LIMIT 1 FOR UPDATE OF e SKIP LOCKED`, historyCutoff, artifactCutoff).Scan(&attemptID)
		if err == pgx.ErrNoRows {
			break
		}
		if err != nil {
			return RetentionPruneResult{}, err
		}
		rows, e := tx.Query(ctx, `DELETE FROM execution_artifacts WHERE attempt_id=$1 RETURNING id`, attemptID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		for rows.Next() {
			var id uuid.UUID
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return RetentionPruneResult{}, e
			}
			result.ArtifactIDs = append(result.ArtifactIDs, id)
			result.Artifacts++
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return RetentionPruneResult{}, e
		}
		ct, e := tx.Exec(ctx, `DELETE FROM execution_attempts WHERE id=$1`, attemptID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		result.Attempts += ct.RowsAffected()
		processed++
	}
	for processed < batchLimit {
		var occurrenceID uuid.UUID
		err = tx.QueryRow(ctx, `SELECT id FROM scheduled_occurrences WHERE workflow_run_id IS NULL AND state='skipped' AND created_at<$1 ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, historyCutoff).Scan(&occurrenceID)
		if err == pgx.ErrNoRows {
			break
		}
		if err != nil {
			return RetentionPruneResult{}, err
		}
		ct, e := tx.Exec(ctx, `DELETE FROM scheduled_occurrences WHERE id=$1`, occurrenceID)
		if e != nil {
			return RetentionPruneResult{}, e
		}
		result.ScheduledOccurrences += ct.RowsAffected()
		processed++
	}
	if result.WorkflowRuns+result.WorkflowTasks+result.Attempts+result.ScheduledOccurrences+result.Artifacts > 0 {
		if _, err = tx.Exec(ctx, `INSERT INTO intervalis_audit_events(action,target_type,target_id,details)
			VALUES('retention.pruned','retention_policy','instance',jsonb_build_object(
			'execution_history_before',$1::timestamptz,'artifact_before',$2::timestamptz,
			'workflow_runs',$3::bigint,'workflow_tasks',$4::bigint,'attempts',$5::bigint,
			'scheduled_occurrences',$6::bigint,'artifacts',$7::bigint))`, historyCutoff, artifactCutoff, result.WorkflowRuns, result.WorkflowTasks, result.Attempts, result.ScheduledOccurrences, result.Artifacts); err != nil {
			return RetentionPruneResult{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return RetentionPruneResult{}, err
	}
	return result, nil
}
