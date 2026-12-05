ALTER TABLE workflow_task_runs
    ADD COLUMN condition jsonb
    CHECK (condition IS NULL OR jsonb_typeof(condition) = 'object');
