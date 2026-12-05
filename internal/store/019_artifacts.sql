CREATE TABLE execution_artifacts (
    id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE RESTRICT,
    attempt_id uuid NOT NULL,
    filename text NOT NULL CHECK (length(filename) BETWEEN 1 AND 255),
    media_type text NOT NULL CHECK (length(media_type) BETWEEN 1 AND 255),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 1 AND 16777216),
    sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (workspace_id, attempt_id, id)
);

CREATE UNIQUE INDEX execution_attempts_workspace_id_idx ON execution_attempts(workspace_id,id);
ALTER TABLE execution_artifacts
    ADD CONSTRAINT execution_artifacts_workspace_attempt_fk
    FOREIGN KEY (workspace_id,attempt_id) REFERENCES execution_attempts(workspace_id,id) ON DELETE RESTRICT;

CREATE INDEX execution_artifacts_attempt_idx ON execution_artifacts(workspace_id, attempt_id, created_at, id);
