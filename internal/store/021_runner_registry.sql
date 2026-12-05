CREATE TABLE intervalis_runners (
    runner_id text PRIMARY KEY CHECK (runner_id ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    token_hash char(64) NOT NULL UNIQUE CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    enabled boolean NOT NULL DEFAULT true,
    created_by uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    last_seen_at timestamptz,
    revoked_at timestamptz
);

CREATE INDEX intervalis_runners_enabled_idx ON intervalis_runners(enabled, runner_id);

CREATE TABLE intervalis_runner_resource_status (
    runner_id text PRIMARY KEY,
    profile text NOT NULL CHECK (profile IN ('development','dedicated','shared')),
    telemetry text NOT NULL CHECK (telemetry IN ('healthy','degraded','unavailable','invalid','stale')),
    wait_reason text NOT NULL DEFAULT '' CHECK (length(wait_reason) <= 128),
    effective_memory_free_bytes bigint NOT NULL CHECK (effective_memory_free_bytes >= 0),
    effective_cpu_cores double precision NOT NULL CHECK (effective_cpu_cores >= 0 AND effective_cpu_cores < 'Infinity'::double precision),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
