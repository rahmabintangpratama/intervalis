ALTER TABLE workflow_runs
    ADD COLUMN scheduled_at timestamptz,
    ADD COLUMN data_interval_start timestamptz,
    ADD COLUMN data_interval_end timestamptz,
    ADD CONSTRAINT workflow_runs_data_interval_consistent CHECK (
        (scheduled_at IS NULL AND data_interval_start IS NULL AND data_interval_end IS NULL)
        OR (scheduled_at IS NOT NULL AND data_interval_start IS NOT NULL AND data_interval_end IS NOT NULL
            AND data_interval_start <= data_interval_end AND data_interval_end = scheduled_at)
    );
