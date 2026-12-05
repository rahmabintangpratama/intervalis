ALTER TABLE workflow_task_runs
    ADD COLUMN IF NOT EXISTS task_name text NOT NULL DEFAULT '';

UPDATE workflow_task_runs
SET task_name = task_key
WHERE task_name = '';

ALTER TABLE workflow_task_runs
    ADD CONSTRAINT workflow_task_runs_task_name_length
    CHECK (length(btrim(task_name)) BETWEEN 1 AND 160);
