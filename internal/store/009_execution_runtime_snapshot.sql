ALTER TABLE execution_attempts
    ADD COLUMN IF NOT EXISTS runtime text NOT NULL DEFAULT 'python';

UPDATE execution_attempts e
SET runtime = sv.runtime
FROM workflow_task_runs task_run
JOIN script_versions sv ON sv.id = task_run.script_version_id
WHERE e.workflow_task_run_id = task_run.id
  AND e.runtime = 'python'
  AND sv.runtime <> 'python';
