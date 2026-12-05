CREATE TABLE IF NOT EXISTS schedules (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    workflow_version_id uuid NOT NULL REFERENCES workflow_versions(id) ON DELETE RESTRICT,
    kind text NOT NULL CHECK (kind IN ('cron', 'interval', 'once')),
    cron_expression text NOT NULL DEFAULT '',
    interval_seconds integer,
    timezone text NOT NULL,
    starts_at timestamptz NOT NULL,
    once_at timestamptz,
    misfire_policy text NOT NULL CHECK (misfire_policy IN ('catch_up', 'skip')),
    misfire_grace_seconds integer NOT NULL DEFAULT 60 CHECK (misfire_grace_seconds BETWEEN 0 AND 86400),
    catchup_limit integer NOT NULL CHECK (catchup_limit BETWEEN 1 AND 100),
    overlap_policy text NOT NULL CHECK (overlap_policy IN ('allow', 'forbid')),
    max_concurrent integer NOT NULL CHECK (max_concurrent BETWEEN 1 AND 100),
    next_run_at timestamptz,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((kind = 'cron' AND cron_expression <> '' AND interval_seconds IS NULL AND once_at IS NULL)
        OR (kind = 'interval' AND interval_seconds BETWEEN 1 AND 31536000 AND cron_expression = '' AND once_at IS NULL)
        OR (kind = 'once' AND interval_seconds IS NULL AND cron_expression = '' AND once_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS schedules_due_idx ON schedules(next_run_at, id) WHERE enabled AND next_run_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS scheduled_occurrences (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    schedule_id uuid NOT NULL REFERENCES schedules(id) ON DELETE RESTRICT,
    occurrence_at timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('queued', 'skipped')),
    workflow_run_id uuid REFERENCES workflow_runs(id) ON DELETE RESTRICT,
    reason text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (schedule_id, occurrence_at),
    CHECK ((state = 'queued' AND workflow_run_id IS NOT NULL) OR state = 'skipped')
);
CREATE INDEX IF NOT EXISTS scheduled_occurrences_history_idx ON scheduled_occurrences(schedule_id, occurrence_at DESC);
