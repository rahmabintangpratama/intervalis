-- Keep every execution attempt for a task so retries do not overwrite history.
DROP INDEX IF EXISTS execution_attempts_workflow_task_run_idx;
CREATE INDEX IF NOT EXISTS execution_attempts_workflow_task_run_history_idx
    ON execution_attempts(workflow_task_run_id, created_at DESC, id DESC)
    WHERE workflow_task_run_id IS NOT NULL;
