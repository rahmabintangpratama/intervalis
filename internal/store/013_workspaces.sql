CREATE TABLE workspaces (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    slug text NOT NULL,
    created_by_user_id uuid REFERENCES intervalis_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX workspaces_slug_lower_idx ON workspaces (lower(slug));

CREATE TABLE workspace_memberships (
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES intervalis_users(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('owner', 'editor', 'viewer')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (workspace_id, user_id)
);
CREATE INDEX workspace_memberships_user_idx ON workspace_memberships (user_id, workspace_id);

INSERT INTO workspaces(name,slug)
VALUES ('Default workspace','default')
ON CONFLICT DO NOTHING;
INSERT INTO workspace_memberships(workspace_id,user_id,role)
SELECT w.id,u.id,CASE u.role WHEN 'admin' THEN 'owner' WHEN 'operator' THEN 'editor' ELSE 'viewer' END
FROM intervalis_users u CROSS JOIN workspaces w WHERE w.slug='default'
ON CONFLICT (workspace_id,user_id) DO NOTHING;

ALTER TABLE script_definitions ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE script_versions ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE workflow_definitions ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE workflow_versions ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE schedules ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE workflow_runs ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE workflow_task_runs ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE execution_attempts ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE scheduled_occurrences ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE RESTRICT;
ALTER TABLE intervalis_audit_events ADD COLUMN workspace_id uuid REFERENCES workspaces(id) ON DELETE SET NULL;

UPDATE script_definitions SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
DROP TRIGGER script_versions_immutable ON script_versions;
UPDATE script_versions versions SET workspace_id=definitions.workspace_id FROM script_definitions definitions WHERE definitions.id=versions.script_id;
CREATE TRIGGER script_versions_immutable BEFORE UPDATE OR DELETE ON script_versions FOR EACH ROW EXECUTE FUNCTION prevent_published_script_version_mutation();
UPDATE workflow_definitions SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
DROP TRIGGER workflow_versions_immutable ON workflow_versions;
UPDATE workflow_versions versions SET workspace_id=definitions.workspace_id FROM workflow_definitions definitions WHERE definitions.id=versions.workflow_id;
CREATE TRIGGER workflow_versions_immutable BEFORE UPDATE OR DELETE ON workflow_versions FOR EACH ROW EXECUTE FUNCTION prevent_published_workflow_version_mutation();
UPDATE schedules SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
UPDATE workflow_runs SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
UPDATE workflow_task_runs SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
UPDATE execution_attempts SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
UPDATE scheduled_occurrences SET workspace_id=(SELECT id FROM workspaces WHERE slug='default');
UPDATE intervalis_audit_events SET workspace_id=(SELECT id FROM workspaces WHERE slug='default') WHERE target_type <> 'user';

ALTER TABLE script_definitions ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE script_versions ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE workflow_definitions ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE workflow_versions ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE schedules ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE workflow_runs ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE workflow_task_runs ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE execution_attempts ALTER COLUMN workspace_id SET NOT NULL;
ALTER TABLE scheduled_occurrences ALTER COLUMN workspace_id SET NOT NULL;

ALTER TABLE script_definitions DROP CONSTRAINT IF EXISTS script_definitions_name_key;
ALTER TABLE workflow_definitions DROP CONSTRAINT IF EXISTS workflow_definitions_name_key;
CREATE UNIQUE INDEX script_definitions_workspace_name_idx ON script_definitions(workspace_id,lower(name));
CREATE UNIQUE INDEX workflow_definitions_workspace_name_idx ON workflow_definitions(workspace_id,lower(name));
CREATE UNIQUE INDEX script_definitions_workspace_id_idx ON script_definitions(workspace_id,id);
CREATE UNIQUE INDEX workflow_definitions_workspace_id_idx ON workflow_definitions(workspace_id,id);
CREATE UNIQUE INDEX script_versions_workspace_id_idx ON script_versions(workspace_id,id);
CREATE UNIQUE INDEX workflow_versions_workspace_id_idx ON workflow_versions(workspace_id,id);
CREATE INDEX script_definitions_workspace_updated_idx ON script_definitions(workspace_id,updated_at DESC,id);
CREATE INDEX workflow_definitions_workspace_updated_idx ON workflow_definitions(workspace_id,updated_at DESC,id);
CREATE INDEX schedules_workspace_due_idx ON schedules(workspace_id,next_run_at,id) WHERE enabled AND next_run_at IS NOT NULL;
CREATE INDEX workflow_runs_workspace_history_idx ON workflow_runs(workspace_id,created_at DESC,id DESC);
CREATE INDEX execution_attempts_workspace_history_idx ON execution_attempts(workspace_id,created_at DESC,id DESC);
CREATE INDEX intervalis_audit_events_workspace_created_idx ON intervalis_audit_events(workspace_id,created_at DESC,id DESC);

CREATE UNIQUE INDEX workflow_runs_workspace_id_idx ON workflow_runs(workspace_id,id);
CREATE UNIQUE INDEX workflow_task_runs_workspace_id_idx ON workflow_task_runs(workspace_id,id);
CREATE UNIQUE INDEX schedules_workspace_id_idx ON schedules(workspace_id,id);
ALTER TABLE workflow_task_runs
    ADD CONSTRAINT workflow_task_runs_workspace_run_fk
    FOREIGN KEY (workspace_id,workflow_run_id) REFERENCES workflow_runs(workspace_id,id) ON DELETE RESTRICT;
ALTER TABLE script_versions
    ADD CONSTRAINT script_versions_workspace_parent_fk
    FOREIGN KEY (workspace_id,script_id) REFERENCES script_definitions(workspace_id,id) ON DELETE CASCADE;
ALTER TABLE workflow_versions
    ADD CONSTRAINT workflow_versions_workspace_parent_fk
    FOREIGN KEY (workspace_id,workflow_id) REFERENCES workflow_definitions(workspace_id,id) ON DELETE CASCADE;
ALTER TABLE workflow_runs
    ADD CONSTRAINT workflow_runs_workspace_version_fk
    FOREIGN KEY (workspace_id,workflow_version_id) REFERENCES workflow_versions(workspace_id,id) ON DELETE RESTRICT;
ALTER TABLE workflow_task_runs
    ADD CONSTRAINT workflow_task_runs_workspace_script_fk
    FOREIGN KEY (workspace_id,script_version_id) REFERENCES script_versions(workspace_id,id) ON DELETE RESTRICT;
ALTER TABLE schedules
    ADD CONSTRAINT schedules_workspace_version_fk
    FOREIGN KEY (workspace_id,workflow_version_id) REFERENCES workflow_versions(workspace_id,id) ON DELETE RESTRICT;
ALTER TABLE execution_attempts
    ADD CONSTRAINT execution_attempts_workspace_task_fk
    FOREIGN KEY (workspace_id,workflow_task_run_id) REFERENCES workflow_task_runs(workspace_id,id) ON DELETE RESTRICT;
ALTER TABLE scheduled_occurrences
    ADD CONSTRAINT scheduled_occurrences_workspace_schedule_fk
    FOREIGN KEY (workspace_id,schedule_id) REFERENCES schedules(workspace_id,id) ON DELETE RESTRICT;
ALTER TABLE scheduled_occurrences
    ADD CONSTRAINT scheduled_occurrences_workspace_run_fk
    FOREIGN KEY (workspace_id,workflow_run_id) REFERENCES workflow_runs(workspace_id,id) ON DELETE RESTRICT;
