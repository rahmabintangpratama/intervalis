CREATE TABLE runtime_profiles (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    active boolean NOT NULL DEFAULT true,
    current_version_id uuid,
    created_by uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE runtime_profile_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    profile_id uuid NOT NULL REFERENCES runtime_profiles(id) ON DELETE RESTRICT,
    version integer NOT NULL CHECK (version > 0),
    runtime text NOT NULL CHECK (runtime IN ('python','node')),
    image text NOT NULL CHECK (image ~ '@sha256:[0-9a-f]{64}$'),
    created_by uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (profile_id, version),
    UNIQUE (profile_id, id)
);

ALTER TABLE runtime_profiles
    ADD CONSTRAINT runtime_profiles_current_version_fk
    FOREIGN KEY (id, current_version_id) REFERENCES runtime_profile_versions(profile_id, id) ON DELETE RESTRICT;

ALTER TABLE script_versions
    ADD COLUMN runtime_profile_version_id uuid REFERENCES runtime_profile_versions(id) ON DELETE RESTRICT;

CREATE INDEX runtime_profiles_active_name_idx ON runtime_profiles(active, lower(name));
CREATE INDEX runtime_profile_versions_history_idx ON runtime_profile_versions(profile_id, version DESC);
CREATE INDEX script_versions_runtime_profile_idx ON script_versions(runtime_profile_version_id) WHERE runtime_profile_version_id IS NOT NULL;

CREATE UNIQUE INDEX runtime_profiles_name_lower_uq ON runtime_profiles(lower(name));

CREATE OR REPLACE FUNCTION prevent_runtime_profile_version_mutation() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'runtime profile versions are immutable';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER runtime_profile_versions_immutable
    BEFORE UPDATE OR DELETE ON runtime_profile_versions
    FOR EACH ROW EXECUTE FUNCTION prevent_runtime_profile_version_mutation();
