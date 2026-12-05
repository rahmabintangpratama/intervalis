ALTER TABLE execution_attempts DROP CONSTRAINT IF EXISTS execution_attempts_state_check;
ALTER TABLE execution_attempts ADD CONSTRAINT execution_attempts_state_check
    CHECK (state IN ('queued', 'running', 'cancel_requested', 'succeeded', 'failed', 'timed_out', 'unknown', 'cancelled'));

ALTER TABLE workflow_task_runs DROP CONSTRAINT IF EXISTS workflow_task_runs_state_check;
ALTER TABLE workflow_task_runs ADD CONSTRAINT workflow_task_runs_state_check
    CHECK (state IN ('waiting', 'queued', 'running', 'cancel_requested', 'succeeded', 'failed', 'timed_out', 'unknown', 'cancelled', 'skipped'));

ALTER TABLE workflow_runs DROP CONSTRAINT IF EXISTS workflow_runs_state_check;
ALTER TABLE workflow_runs ADD CONSTRAINT workflow_runs_state_check
    CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'unknown', 'cancelled'));

DROP INDEX IF EXISTS execution_attempts_expired_lease_idx;
CREATE INDEX execution_attempts_expired_lease_idx
    ON execution_attempts (lease_until)
    WHERE state IN ('running', 'cancel_requested');
