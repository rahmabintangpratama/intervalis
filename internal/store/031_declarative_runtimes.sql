ALTER TABLE runtime_profile_versions
    DROP CONSTRAINT runtime_profile_versions_runtime_check;

DROP TRIGGER runtime_profile_versions_immutable ON runtime_profile_versions;

ALTER TABLE runtime_profile_versions
    ADD CONSTRAINT runtime_profile_versions_runtime_check
        CHECK (runtime ~ '^[a-z][a-z0-9_-]{0,39}$'),
    ADD COLUMN source_filename text NOT NULL DEFAULT 'task.py'
        CHECK (source_filename ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$'),
    ADD COLUMN executable text NOT NULL DEFAULT 'python'
        CHECK (executable ~ '^(/[A-Za-z0-9._-]+)+$|^[A-Za-z0-9._-]+$'),
    ADD COLUMN arguments jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(arguments) = 'array' AND octet_length(arguments::text) <= 16384),
    ADD COLUMN contract_version text NOT NULL DEFAULT 'intervalis-task-v1'
        CHECK (contract_version = 'intervalis-task-v1');

UPDATE runtime_profile_versions
SET executable = CASE runtime WHEN 'node' THEN 'node' ELSE 'python' END,
    source_filename = CASE runtime WHEN 'node' THEN 'task.js' ELSE 'task.py' END;

CREATE TRIGGER runtime_profile_versions_immutable
    BEFORE UPDATE OR DELETE ON runtime_profile_versions
    FOR EACH ROW EXECUTE FUNCTION prevent_runtime_profile_version_mutation();

ALTER TABLE script_versions
    ALTER COLUMN runtime TYPE text;

ALTER TABLE execution_attempts
    ALTER COLUMN runtime TYPE text;
