CREATE TABLE intervalis_retention_policy (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    execution_history_days integer NOT NULL DEFAULT 90 CHECK (execution_history_days BETWEEN 1 AND 3650),
    artifact_days integer NOT NULL DEFAULT 30 CHECK (artifact_days BETWEEN 1 AND 3650),
    updated_by uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

INSERT INTO intervalis_retention_policy(singleton) VALUES (true);
