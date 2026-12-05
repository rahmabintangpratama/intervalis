CREATE TABLE workspace_connections (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE RESTRICT,
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    description text NOT NULL DEFAULT '' CHECK (length(description) <= 1000),
    enabled boolean NOT NULL DEFAULT true,
    created_by_user_id uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (workspace_id,id)
);

CREATE TABLE workspace_secrets (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    connection_id uuid NOT NULL,
    secret_key text NOT NULL CHECK (secret_key ~ '^[A-Z][A-Z0-9_]{0,127}$'),
    current_version integer NOT NULL DEFAULT 1 CHECK (current_version > 0),
    enabled boolean NOT NULL DEFAULT true,
    created_by_user_id uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (workspace_id,id),
    UNIQUE (workspace_id,connection_id,secret_key),
    FOREIGN KEY (workspace_id,connection_id) REFERENCES workspace_connections(workspace_id,id) ON DELETE RESTRICT
);

CREATE TABLE workspace_secret_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL,
    secret_id uuid NOT NULL,
    version integer NOT NULL CHECK (version > 0),
    encryption_key_id text NOT NULL CHECK (length(btrim(encryption_key_id)) BETWEEN 1 AND 32),
    nonce bytea NOT NULL CHECK (octet_length(nonce) = 12),
    ciphertext bytea NOT NULL CHECK (octet_length(ciphertext) BETWEEN 17 AND 32784),
    created_by_user_id uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (workspace_id,secret_id,version),
    UNIQUE (workspace_id,secret_id,id),
    FOREIGN KEY (workspace_id,secret_id) REFERENCES workspace_secrets(workspace_id,id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX workspace_connections_name_idx ON workspace_connections(workspace_id,lower(name));
CREATE INDEX workspace_connections_list_idx ON workspace_connections(workspace_id,lower(name),id);
CREATE INDEX workspace_secrets_connection_idx ON workspace_secrets(workspace_id,connection_id,secret_key);
CREATE INDEX workspace_secret_versions_history_idx ON workspace_secret_versions(workspace_id,secret_id,version DESC);

ALTER TABLE workspace_secrets
    ADD CONSTRAINT workspace_secrets_current_version_fk
    FOREIGN KEY (workspace_id,id,current_version)
    REFERENCES workspace_secret_versions(workspace_id,secret_id,version)
    DEFERRABLE INITIALLY DEFERRED;

CREATE FUNCTION prevent_secret_version_mutation() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'secret versions are immutable';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER workspace_secret_versions_immutable
    BEFORE UPDATE OR DELETE ON workspace_secret_versions
    FOR EACH ROW EXECUTE FUNCTION prevent_secret_version_mutation();
