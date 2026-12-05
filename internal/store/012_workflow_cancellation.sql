ALTER TABLE workflow_runs DROP CONSTRAINT IF EXISTS workflow_runs_state_check;
ALTER TABLE workflow_runs ADD CONSTRAINT workflow_runs_state_check
    CHECK (state IN ('queued', 'running', 'cancel_requested', 'succeeded', 'failed', 'unknown', 'cancelled'));
