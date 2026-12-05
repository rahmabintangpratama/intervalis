ALTER TABLE schedules
    ADD COLUMN revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1);

CREATE TABLE schedule_revisions (
    schedule_id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    revision bigint NOT NULL CHECK (revision >= 1),
    actor_id uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    config jsonb NOT NULL CHECK (jsonb_typeof(config) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (schedule_id, revision),
    FOREIGN KEY (workspace_id, schedule_id) REFERENCES schedules(workspace_id, id) ON DELETE CASCADE
);

CREATE INDEX schedule_revisions_workspace_history_idx
    ON schedule_revisions (workspace_id, schedule_id, revision DESC);

INSERT INTO schedule_revisions (schedule_id, workspace_id, revision, config, created_at)
SELECT id, workspace_id, revision,
       jsonb_build_object(
           'name', name,
           'workflow_version_id', workflow_version_id,
           'inputs', inputs,
           'kind', kind,
           'cron_expression', cron_expression,
           'interval_seconds', interval_seconds,
           'timezone', timezone,
           'starts_at', starts_at,
           'once_at', once_at,
           'misfire_policy', misfire_policy,
           'misfire_grace_seconds', misfire_grace_seconds,
           'catchup_limit', catchup_limit,
           'overlap_policy', overlap_policy,
           'max_concurrent', max_concurrent
       ), updated_at
FROM schedules;
