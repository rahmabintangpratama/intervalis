package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRetentionPolicyPreviewPostgres(t *testing.T) {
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
	schema := "retention_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var admin uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	policy, err := st.GetRetentionPolicy(ctx)
	if err != nil || policy.ExecutionHistoryDays != 90 || policy.ArtifactDays != 30 {
		t.Fatalf("default retention policy %#v err=%v", policy, err)
	}
	if _, err := st.SetRetentionPolicy(ctx, admin, 0, 30); !errors.Is(err, ErrInvalidRetentionPolicy) {
		t.Fatalf("invalid policy accepted: %v", err)
	}
	policy, err = st.SetRetentionPolicy(ctx, admin, 7, 3)
	if err != nil || policy.ExecutionHistoryDays != 7 || policy.ArtifactDays != 3 || policy.UpdatedBy == nil || *policy.UpdatedBy != admin {
		t.Fatalf("updated policy %#v err=%v", policy, err)
	}

	workspaceID, err := st.ListWorkspaces(ctx, admin, true)
	if err != nil || len(workspaceID) == 0 {
		t.Fatalf("default workspace missing: %#v err=%v", workspaceID, err)
	}
	ownerCtx := WithWorkspace(ctx, workspaceID[0])
	old, err := st.Create(ownerCtx, "python@sha256:"+strings.Repeat("a", 64), "print('old')", 30)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := st.Create(ownerCtx, "python@sha256:"+strings.Repeat("a", 64), "print('unknown')", 30)
	if err != nil {
		t.Fatal(err)
	}
	active, err := st.Create(ownerCtx, "python@sha256:"+strings.Repeat("a", 64), "print('active')", 30)
	if err != nil {
		t.Fatal(err)
	}
	recent, err := st.Create(ownerCtx, "python@sha256:"+strings.Repeat("a", 64), "print('recent')", 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET state='succeeded',finished_at=clock_timestamp()-interval '10 days' WHERE id=$1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET state='unknown',finished_at=clock_timestamp()-interval '10 days' WHERE id=$1`, unknown.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET state='running',started_at=clock_timestamp(),lease_until=clock_timestamp()+interval '1 hour',runner_id='synthetic-runner',fencing_token=1 WHERE id=$1`, active.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE execution_attempts SET state='succeeded',finished_at=clock_timestamp()-interval '1 day' WHERE id=$1`, recent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO execution_artifacts(id,workspace_id,attempt_id,filename,media_type,size_bytes,sha256,created_at) VALUES($1,$2,$3,'synthetic.txt','text/plain',6,$4,clock_timestamp()-interval '9 days')`, uuid.New(), workspaceID[0].ID, old.ID, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	preview, err := st.PreviewRetention(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if preview.Attempts != 1 || preview.Artifacts != 1 || preview.ArtifactBytes != 6 {
		t.Fatalf("preview counts do not exclude active/unknown/recent attempts: %#v", preview)
	}
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE actor_user_id=$1 AND action='retention.policy_updated'`, admin).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("retention policy update audit count=%d err=%v", auditCount, err)
	}
	var preserved int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM execution_attempts WHERE id IN ($1,$2,$3,$4)`, old.ID, unknown.ID, active.ID, recent.ID).Scan(&preserved); err != nil || preserved != 4 {
		t.Fatalf("preview unexpectedly deleted execution data: count=%d err=%v", preserved, err)
	}
}
