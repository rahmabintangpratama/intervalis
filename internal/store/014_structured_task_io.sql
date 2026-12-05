ALTER TABLE workflow_task_runs
    ADD COLUMN IF NOT EXISTS output_snapshot jsonb NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(output_snapshot) = 'object');

ALTER TABLE workflow_task_runs
    ADD COLUMN IF NOT EXISTS input_mapping jsonb NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(input_mapping) = 'object');
