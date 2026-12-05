CREATE TABLE IF NOT EXISTS execution_attempts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    image text NOT NULL,
    runtime text NOT NULL DEFAULT 'python',
    script text NOT NULL,
    timeout_seconds integer NOT NULL CHECK (timeout_seconds BETWEEN 1 AND 3600),
    state text NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'timed_out', 'unknown', 'cancelled')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at timestamptz,
    finished_at timestamptz,
    runner_id text,
    lease_until timestamptz,
    fencing_token bigint NOT NULL DEFAULT 0,
    attempt_number integer NOT NULL DEFAULT 0,
    exit_code integer,
    logs text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT ''
);

ALTER TABLE execution_attempts DROP CONSTRAINT IF EXISTS execution_attempts_state_check;
ALTER TABLE execution_attempts ADD CONSTRAINT execution_attempts_state_check
    CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'timed_out', 'unknown', 'cancelled'));

CREATE INDEX IF NOT EXISTS execution_attempts_claim_idx
    ON execution_attempts (created_at, id)
    WHERE state = 'queued';
CREATE INDEX IF NOT EXISTS execution_attempts_expired_lease_idx
    ON execution_attempts (lease_until)
    WHERE state = 'running';
CREATE INDEX IF NOT EXISTS execution_attempts_created_id_idx
    ON execution_attempts (created_at DESC, id DESC);
