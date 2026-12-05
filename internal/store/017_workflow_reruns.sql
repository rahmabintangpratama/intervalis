ALTER TABLE workflow_runs ADD COLUMN rerun_of_id uuid;
ALTER TABLE workflow_runs
    ADD CONSTRAINT workflow_runs_rerun_parent_fk
    FOREIGN KEY (workspace_id, rerun_of_id)
    REFERENCES workflow_runs(workspace_id, id) ON DELETE RESTRICT;
CREATE INDEX workflow_runs_rerun_parent_idx ON workflow_runs(workspace_id, rerun_of_id) WHERE rerun_of_id IS NOT NULL;
