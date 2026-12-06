ALTER TABLE execution_attempts
    ADD COLUMN runtime_profile_version_id uuid REFERENCES runtime_profile_versions(id) ON DELETE RESTRICT;

CREATE INDEX execution_attempts_runtime_profile_version_idx
    ON execution_attempts(runtime_profile_version_id)
    WHERE runtime_profile_version_id IS NOT NULL;
