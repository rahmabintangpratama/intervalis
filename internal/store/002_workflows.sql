CREATE TABLE IF NOT EXISTS script_definitions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL UNIQUE CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    description text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS script_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    script_id uuid NOT NULL REFERENCES script_definitions(id) ON DELETE CASCADE,
    version integer NOT NULL CHECK (version > 0),
    runtime text NOT NULL CHECK (length(btrim(runtime)) BETWEEN 1 AND 80),
    image text NOT NULL CHECK (length(btrim(image)) BETWEEN 1 AND 512),
    source text NOT NULL CHECK (length(source) BETWEEN 1 AND 131072),
    source_sha256 char(64) NOT NULL,
    parameters jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(parameters) = 'object'),
    outputs jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(outputs) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    published_at timestamptz,
    UNIQUE (script_id, version)
);

CREATE UNIQUE INDEX IF NOT EXISTS script_versions_single_draft_idx
    ON script_versions (script_id) WHERE published_at IS NULL;
CREATE INDEX IF NOT EXISTS script_versions_history_idx
    ON script_versions (script_id, version DESC);

CREATE OR REPLACE FUNCTION prevent_published_script_version_mutation() RETURNS trigger AS $$
BEGIN
    IF OLD.published_at IS NOT NULL THEN
        RAISE EXCEPTION 'published script versions are immutable';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS script_versions_immutable ON script_versions;
CREATE TRIGGER script_versions_immutable
    BEFORE UPDATE OR DELETE ON script_versions
    FOR EACH ROW EXECUTE FUNCTION prevent_published_script_version_mutation();

CREATE TABLE IF NOT EXISTS workflow_definitions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL UNIQUE CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    description text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS workflow_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workflow_id uuid NOT NULL REFERENCES workflow_definitions(id) ON DELETE CASCADE,
    version integer NOT NULL CHECK (version > 0),
    definition jsonb NOT NULL DEFAULT '{"tasks":[]}'::jsonb CHECK (jsonb_typeof(definition) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    published_at timestamptz,
    UNIQUE (workflow_id, version)
);

CREATE UNIQUE INDEX IF NOT EXISTS workflow_versions_single_draft_idx
    ON workflow_versions (workflow_id) WHERE published_at IS NULL;
CREATE INDEX IF NOT EXISTS workflow_versions_history_idx
    ON workflow_versions (workflow_id, version DESC);

CREATE OR REPLACE FUNCTION prevent_published_workflow_version_mutation() RETURNS trigger AS $$
BEGIN
    IF OLD.published_at IS NOT NULL THEN
        RAISE EXCEPTION 'published workflow versions are immutable';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS workflow_versions_immutable ON workflow_versions;
CREATE TRIGGER workflow_versions_immutable
    BEFORE UPDATE OR DELETE ON workflow_versions
    FOR EACH ROW EXECUTE FUNCTION prevent_published_workflow_version_mutation();
