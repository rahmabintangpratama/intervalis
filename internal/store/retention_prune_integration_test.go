package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPruneRetentionBatchPostgres(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	rootCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	root, err := pgxpool.NewWithConfig(ctx, rootCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema := "retention_prune_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = root.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	cfg := rootCfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &Store{Pool: pool, MaxConcurrentTasks: 4}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	image := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	script, err := st.CreateScript(ctx, ScriptInput{Name: "retention-prune", Runtime: "python", Image: image, Source: "print('ok')"})
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.PublishScript(ctx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "retention-prune", Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: sv.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetRetentionPolicy(ctx, actor, 1, 1); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	makeOldTerminal := func(state string) WorkflowRun {
		t.Helper()
		run, e := st.StartWorkflow(ctx, wv.ID, nil)
		if e != nil {
			t.Fatal(e)
		}
		_, e = pool.Exec(ctx, `UPDATE workflow_runs SET state=$2,finished_at=$3 WHERE id=$1`, run.ID, state, now.Add(-48*time.Hour))
		if e != nil {
			t.Fatal(e)
		}
		_, e = pool.Exec(ctx, `UPDATE workflow_task_runs SET state='succeeded',finished_at=$2 WHERE workflow_run_id=$1`, run.ID, now.Add(-48*time.Hour))
		if e != nil {
			t.Fatal(e)
		}
		_, e = pool.Exec(ctx, `UPDATE execution_attempts SET state='succeeded',finished_at=$2 WHERE workflow_task_run_id IN (SELECT id FROM workflow_task_runs WHERE workflow_run_id=$1)`, run.ID, now.Add(-48*time.Hour))
		if e != nil {
			t.Fatal(e)
		}
		return run
	}
	base := makeOldTerminal("succeeded")
	child, e := st.RerunWorkflow(ctx, base.ID, wv.ID, actor)
	if e != nil {
		t.Fatal(e)
	}
	_, e = pool.Exec(ctx, `UPDATE workflow_runs SET state='succeeded',finished_at=$2 WHERE id=$1`, child.ID, now.Add(-48*time.Hour))
	if e != nil {
		t.Fatal(e)
	}
	_, e = pool.Exec(ctx, `UPDATE workflow_task_runs SET state='succeeded',finished_at=$2 WHERE workflow_run_id=$1`, child.ID, now.Add(-48*time.Hour))
	if e != nil {
		t.Fatal(e)
	}
	_, e = pool.Exec(ctx, `UPDATE execution_attempts SET state='succeeded',finished_at=$2 WHERE workflow_task_run_id IN (SELECT id FROM workflow_task_runs WHERE workflow_run_id=$1)`, child.ID, now.Add(-48*time.Hour))
	if e != nil {
		t.Fatal(e)
	}
	var workspace uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT workspace_id FROM workflow_versions WHERE id=$1`, wv.ID).Scan(&workspace); err != nil {
		t.Fatal(err)
	}
	var schedule uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO schedules(workspace_id,name,workflow_version_id,kind,timezone,starts_at,once_at,misfire_policy,catchup_limit,overlap_policy,max_concurrent) VALUES($1,'retention', $2,'once','UTC',$3,$3,'skip',1,'allow',1) RETURNING id`, workspace, wv.ID, now.Add(-48*time.Hour)).Scan(&schedule); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO scheduled_occurrences(workspace_id,schedule_id,occurrence_at,state,workflow_run_id,created_at) VALUES($1,$2,$3,'queued',$4,$3)`, workspace, schedule, now.Add(-48*time.Hour), child.ID); err != nil {
		t.Fatal(err)
	}
	unknown := makeOldTerminal("unknown")
	_, err = pool.Exec(ctx, `UPDATE workflow_task_runs SET state='unknown' WHERE workflow_run_id=$1`, unknown.ID)
	if err != nil {
		t.Fatal(err)
	}
	active := makeOldTerminal("running")
	_, err = pool.Exec(ctx, `UPDATE workflow_task_runs SET state='running',finished_at=NULL WHERE workflow_run_id=$1`, active.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.PruneRetentionBatch(ctx, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.WorkflowRuns != 1 || first.WorkflowTasks != 1 || first.Attempts != 1 || first.ScheduledOccurrences != 1 {
		t.Fatalf("first batch = %#v", first)
	}
	var baseExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_runs WHERE id=$1)`, base.ID).Scan(&baseExists); err != nil {
		t.Fatal(err)
	}
	if !baseExists {
		t.Fatal("rerun parent was deleted in same batch as its child")
	}
	second, err := st.PruneRetentionBatch(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if second.WorkflowRuns != 1 {
		t.Fatalf("second batch should remove now-leaf parent: %#v", second)
	}
	third, err := st.PruneRetentionBatch(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if third.WorkflowRuns != 0 {
		t.Fatalf("expected idempotent empty batch, got %#v", third)
	}
	for _, id := range []uuid.UUID{unknown.ID, active.ID} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_runs WHERE id=$1)`, id).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("unresolved run %s was pruned", id)
		}
	}
	var schedules, audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schedules WHERE id=$1`, schedule).Scan(&schedules); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE action='retention.pruned'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if schedules != 1 || audits != 2 {
		t.Fatalf("schedules=%d pruning audits=%d; want 1 and 2", schedules, audits)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO scheduled_occurrences(workspace_id,schedule_id,occurrence_at,state,created_at)
		VALUES($1,$2,$3,'skipped',$3)`, workspace, schedule, now.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}

	artifactRun := makeOldTerminal("succeeded")
	artifactID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO execution_artifacts(id,workspace_id,attempt_id,filename,media_type,size_bytes,sha256,created_at)
		SELECT $1,workspace_id,id,'result.json','application/json',2,$2,$3 FROM execution_attempts
		WHERE workflow_task_run_id IN (SELECT id FROM workflow_task_runs WHERE workflow_run_id=$4)`, artifactID, strings.Repeat("b", 64), now.Add(-48*time.Hour), artifactRun.ID); err != nil {
		t.Fatal(err)
	}
	preview, err := st.PreviewRetention(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Artifacts != 1 || preview.ArtifactBytes != 2 {
		t.Fatalf("artifact-only preview = %#v; want one independently eligible old artifact", preview)
	}
	artifactBatch, err := st.PruneRetentionBatch(ctx, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	if artifactBatch.Artifacts != 1 || len(artifactBatch.ArtifactIDs) != 1 || artifactBatch.ArtifactIDs[0] != artifactID || artifactBatch.WorkflowRuns != 0 {
		t.Fatalf("artifact-only batch = %#v", artifactBatch)
	}
	var artifactExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM execution_artifacts WHERE id=$1)`, artifactID).Scan(&artifactExists); err != nil {
		t.Fatal(err)
	}
	if artifactExists {
		t.Fatal("expired artifact metadata was not removed")
	}
	if next, err := st.PruneRetentionBatch(ctx, now, 1); err != nil {
		t.Fatal(err)
	} else if next.WorkflowRuns != 1 {
		t.Fatalf("history should become prunable after its artifact metadata: %#v", next)
	}
	skipped, err := st.PruneRetentionBatch(ctx, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	if skipped.ScheduledOccurrences != 1 {
		t.Fatalf("old skipped occurrence should be pruned independently: %#v", skipped)
	}
	standalone, err := st.Create(ctx, image, "print('standalone')", 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET state='succeeded',finished_at=$2 WHERE id=$1`, standalone.ID, now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	standaloneBatch, err := st.PruneRetentionBatch(ctx, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	if standaloneBatch.Attempts != 1 {
		t.Fatalf("old standalone attempt should be pruned: %#v", standaloneBatch)
	}
}
