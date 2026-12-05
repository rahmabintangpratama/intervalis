ALTER TABLE intervalis_users DROP CONSTRAINT IF EXISTS intervalis_users_role_check;
ALTER TABLE intervalis_users ADD CONSTRAINT intervalis_users_role_check
    CHECK (role IN ('admin', 'operator', 'viewer'));
ALTER TABLE intervalis_users ADD COLUMN IF NOT EXISTS is_active boolean NOT NULL DEFAULT true;
ALTER TABLE intervalis_users ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT clock_timestamp();

CREATE TABLE IF NOT EXISTS intervalis_audit_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    actor_user_id uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    action text NOT NULL CHECK (length(btrim(action)) BETWEEN 1 AND 120),
    target_type text NOT NULL CHECK (length(btrim(target_type)) BETWEEN 1 AND 80),
    target_id text NOT NULL DEFAULT '',
    details jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(details) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS intervalis_audit_events_created_idx
    ON intervalis_audit_events (created_at DESC, id DESC);
