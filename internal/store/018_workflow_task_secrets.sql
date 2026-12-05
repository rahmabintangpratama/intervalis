ALTER TABLE workflow_task_runs
    ADD COLUMN secret_refs jsonb NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(secret_refs) = 'object' AND octet_length(secret_refs::text) <= 16384);

CREATE INDEX workflow_task_runs_secrets_queue_idx
    ON workflow_task_runs(workspace_id,workflow_run_id,id)
    WHERE secret_refs <> '{}'::jsonb;
