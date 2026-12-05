package store

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAdHocScriptDraftTestValidatesAndSnapshotsInputsAndOutputsPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("f", 64)
	parameters := json.RawMessage(`{"required":["batch"],"batch":{"type":"string"},"limit":{"type":"integer"}}`)
	outputs := json.RawMessage(`{"required":["count"],"count":{"type":"integer"}}`)
	script, err := st.CreateScript(ctx, ScriptInput{Name: "draft-test-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('draft source')", Parameters: parameters, Outputs: outputs})
	if err != nil {
		t.Fatal(err)
	}
	draft := script.Versions[0]
	if _, err := st.CreateScriptDraftTest(ctx, script.ID, json.RawMessage(`{"limit":2}`), []string{image}); !errors.Is(err, ErrInvalidScriptTestInput) {
		t.Fatalf("missing required input returned %v", err)
	}
	if _, err := st.CreateScriptDraftTest(ctx, script.ID, json.RawMessage(`{"batch":4}`), []string{image}); !errors.Is(err, ErrInvalidScriptTestInput) {
		t.Fatalf("wrong input type returned %v", err)
	}
	if _, err := st.CreateScriptDraftTest(ctx, script.ID, json.RawMessage(`{"batch":"x"}`), []string{"python:3.12-alpine"}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("non-allowlisted draft image returned %v", err)
	}
	if _, err := st.CreateScriptDraftTest(ctx, script.ID, json.RawMessage(`{"batch":"`+strings.Repeat("x", 33*1024)+`"}`), []string{image}); !errors.Is(err, ErrInvalidScriptTestInput) {
		t.Fatalf("oversized inputs returned %v", err)
	}
	attempt, err := st.CreateScriptDraftTest(ctx, script.ID, json.RawMessage(`{"batch":"synthetic-42","limit":2}`), []string{image})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.State != "queued" || attempt.Image != image || attempt.Runtime != "python" || attempt.Script != "print('draft source')" || !jsonEqual(attempt.InputSnapshot, json.RawMessage(`{"batch":"synthetic-42","limit":2}`)) || !jsonEqual(attempt.OutputSchema, outputs) {
		t.Fatalf("queued draft test did not snapshot its execution contract: %#v", attempt)
	}
	version, err := st.GetScript(ctx, script.ID)
	if err != nil || len(version.Versions) != 1 || version.Versions[0].PublishedAt != nil || version.Versions[0].Source != draft.Source || !jsonEqual(version.Versions[0].Parameters, parameters) {
		t.Fatalf("draft test published or mutated its draft: %#v, %v", version, err)
	}
	_, err = st.UpdateScriptDraft(ctx, script.ID, ScriptInput{
		Name: script.Name, Runtime: "python", Image: image, Source: "print('later draft edit')",
		Parameters: json.RawMessage(`{"batch":{"type":"integer"}}`),
		Outputs:    json.RawMessage(`{"other":{"type":"string"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := st.Claim(ctx, "draft-test-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ID != attempt.ID || !jsonEqual(claimed.InputSnapshot, attempt.InputSnapshot) || !jsonEqual(claimed.OutputSchema, outputs) || claimed.Script != draft.Source {
		t.Fatalf("Runner claim did not receive the saved draft snapshot: %#v", claimed)
	}
	if err := st.CompleteWithOutputs(ctx, claimed.ID, claimed.RunnerID, claimed.FencingToken, "succeeded", intPointer(0), "test completed", "", json.RawMessage(`{"count":"bad"}`), 64*1024); !errors.Is(err, ErrInvalidTaskOutput) {
		t.Fatalf("ad-hoc output violating saved schema returned %v", err)
	}
	if err := st.CompleteWithOutputs(ctx, claimed.ID, claimed.RunnerID, claimed.FencingToken, "succeeded", intPointer(0), "test completed", "", json.RawMessage(`{"count":3}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	detail, err := st.Get(ctx, claimed.ID)
	if err != nil || !jsonEqual(detail.OutputSnapshot, json.RawMessage(`{"count":3}`)) {
		t.Fatalf("successful draft test output was not persisted: %#v, %v", detail, err)
	}
	listed, err := st.List(ctx, 20, nil)
	if err != nil || len(listed) != 1 || len(listed[0].OutputSnapshot) != 0 || len(listed[0].InputSnapshot) != 0 || len(listed[0].OutputSchema) != 0 {
		t.Fatalf("attempt list exposed draft test inputs/schemas or failed to omit detail output: %#v, %v", listed, err)
	}
	failedAttempt, err := st.CreateScriptDraftTest(ctx, script.ID, json.RawMessage(`{"batch":1}`), []string{image})
	if err != nil {
		t.Fatal(err)
	}
	failedClaim, err := st.Claim(ctx, "draft-test-runner", time.Minute)
	if err != nil || failedClaim.ID != failedAttempt.ID {
		t.Fatalf("claim failed draft test: %#v, %v", failedClaim, err)
	}
	if err := st.Complete(ctx, failedClaim.ID, failedClaim.RunnerID, failedClaim.FencingToken, "failed", intPointer(1), "failed test", "synthetic failure", 64*1024); err != nil {
		t.Fatal(err)
	}
	failedDetail, err := st.Get(ctx, failedAttempt.ID)
	if err != nil || len(failedDetail.OutputSnapshot) != 0 {
		t.Fatalf("failed attempt exposed an output snapshot: %#v, %v", failedDetail.OutputSnapshot, err)
	}

	var owner uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','operator') RETURNING id`, "draft-test-scope-"+integrationSuffix()+"@example.test").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateWorkspace(ctx, owner, "Foreign draft-test workspace")
	if err != nil {
		t.Fatal(err)
	}
	foreignCtx := WithWorkspace(ctx, foreign)
	if _, err := st.CreateScriptDraftTest(foreignCtx, script.ID, json.RawMessage(`{"batch":"synthetic"}`), []string{image}); !IsNoRows(err) {
		t.Fatalf("cross-workspace draft test returned %v", err)
	}
}

func TestAttemptOutputSnapshotMigrationBackfillsWorkflowOutputPostgres(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootConfig, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "output_snapshot_upgrade_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaConfig := rootConfig.Copy()
	schemaConfig.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE TABLE intervalis_schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT clock_timestamp())`); err != nil {
		t.Fatal(err)
	}
	migrations, err := fs.Glob(migrationFiles, "[0-9][0-9][0-9]_*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(migrations)
	for _, migration := range migrations {
		if strings.HasPrefix(migration, "027_") {
			continue
		}
		sql, err := migrationFiles.ReadFile(migration)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, string(sql)); err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO intervalis_schema_migrations(version) VALUES($1)`, migration)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply baseline migration %s: %v", migration, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit baseline migration %s: %v", migration, err)
		}
	}
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	image := "python:3.12-alpine@sha256:" + strings.Repeat("b", 64)
	script := createPublishedScript(t, st, ctx, "output-upgrade-script", image)
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "output-upgrade-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.StartWorkflow(ctx, workflowVersion.ID, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	attemptID := *run.Tasks[0].ExecutionAttemptID
	output := json.RawMessage(`{"legacy":7}`)
	if _, err := pool.Exec(ctx, `UPDATE workflow_task_runs SET state='succeeded',output_snapshot=$2::jsonb,finished_at=clock_timestamp() WHERE id=$1`, run.Tasks[0].ID, output); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET state='succeeded',exit_code=0,finished_at=clock_timestamp() WHERE id=$1`, attemptID); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var migrated json.RawMessage
	if err := pool.QueryRow(ctx, `SELECT output_snapshot FROM execution_attempts WHERE id=$1`, attemptID).Scan(&migrated); err != nil || !jsonEqual(migrated, output) {
		t.Fatalf("migration did not backfill historical workflow output: %s, %v", migrated, err)
	}
}
