ALTER TABLE execution_attempts
    ADD COLUMN input_snapshot jsonb NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(input_snapshot) = 'object'),
    ADD COLUMN output_schema jsonb NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(output_schema) = 'object'),
    ADD COLUMN output_snapshot jsonb NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(output_snapshot) = 'object');

UPDATE execution_attempts AS attempt
SET output_snapshot = task.output_snapshot
FROM workflow_task_runs AS task
WHERE attempt.workflow_task_run_id = task.id
  AND attempt.state = 'succeeded'
  AND task.state = 'succeeded'
  AND task.output_snapshot <> '{}'::jsonb;
