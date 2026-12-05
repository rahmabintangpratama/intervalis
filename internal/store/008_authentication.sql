CREATE TABLE IF NOT EXISTS intervalis_users (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email text NOT NULL,
    password_hash text NOT NULL,
    role text NOT NULL CHECK (role = 'admin'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE UNIQUE INDEX IF NOT EXISTS intervalis_users_email_lower_idx
    ON intervalis_users (lower(email));

CREATE TABLE IF NOT EXISTS intervalis_sessions (
    token_hash char(64) PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES intervalis_users(id) ON DELETE CASCADE,
    csrf_hash char(64) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS intervalis_sessions_expiry_idx
    ON intervalis_sessions (expires_at);
