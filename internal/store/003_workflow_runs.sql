CREATE TABLE IF NOT EXISTS workflow_runs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workflow_version_id uuid NOT NULL REFERENCES workflow_versions(id) ON DELETE RESTRICT,
    state text NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'unknown')),
    input_snapshot jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(input_snapshot) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at timestamptz,
    finished_at timestamptz,
    error text NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS workflow_runs_history_idx
    ON workflow_runs (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS workflow_runs_state_idx
    ON workflow_runs (state, created_at);

CREATE TABLE IF NOT EXISTS workflow_task_runs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workflow_run_id uuid NOT NULL REFERENCES workflow_runs(id) ON DELETE RESTRICT,
    task_key text NOT NULL CHECK (length(btrim(task_key)) BETWEEN 1 AND 120),
    task_name text NOT NULL DEFAULT '',
    script_version_id uuid NOT NULL REFERENCES script_versions(id) ON DELETE RESTRICT,
    depends_on text[] NOT NULL DEFAULT '{}',
    input_snapshot jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(input_snapshot) = 'object'),
    timeout_seconds integer NOT NULL DEFAULT 300 CHECK (timeout_seconds BETWEEN 1 AND 3600),
    state text NOT NULL CHECK (state IN ('waiting', 'queued', 'running', 'succeeded', 'failed', 'timed_out', 'unknown', 'skipped')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at timestamptz,
    finished_at timestamptz,
    exit_code integer,
    logs text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT '',
    UNIQUE (workflow_run_id, task_key)
);

CREATE INDEX IF NOT EXISTS workflow_task_runs_ready_idx
    ON workflow_task_runs (workflow_run_id, state);
CREATE INDEX IF NOT EXISTS workflow_task_runs_script_version_idx
    ON workflow_task_runs (script_version_id);

ALTER TABLE execution_attempts
    ADD COLUMN IF NOT EXISTS workflow_task_run_id uuid;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'execution_attempts_workflow_task_run_fk'
    ) THEN
        ALTER TABLE execution_attempts
            ADD CONSTRAINT execution_attempts_workflow_task_run_fk
            FOREIGN KEY (workflow_task_run_id) REFERENCES workflow_task_runs(id) ON DELETE RESTRICT;
    END IF;
END;
$$;

CREATE UNIQUE INDEX IF NOT EXISTS execution_attempts_workflow_task_run_idx
    ON execution_attempts (workflow_task_run_id) WHERE workflow_task_run_id IS NOT NULL;
