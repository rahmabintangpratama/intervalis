package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresRunnerRegistrationRotationRevocationAndStatus(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "runner_store_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaCfg := rootCfg.Copy()
	schemaCfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, uuid.NewString()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	runner, firstToken, err := st.CreateRunner(ctx, actor, "runner-east-1", "East runner")
	if err != nil {
		t.Fatal(err)
	}
	if runner.ID != "runner-east-1" || !runner.Enabled || len(firstToken) < 40 {
		t.Fatalf("unexpected runner registration: %#v", runner)
	}
	var storedHash string
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM intervalis_runners WHERE runner_id=$1`, runner.ID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == firstToken || storedHash != auth.HashToken(firstToken) {
		t.Fatal("runner credential was not persisted as a one-way token hash")
	}
	if got, err := st.AuthenticateRunner(ctx, auth.HashToken(firstToken)); err != nil || got != runner.ID {
		t.Fatalf("auth got id=%q err=%v", got, err)
	}
	if _, err := st.AuthenticateRunner(ctx, auth.HashToken("invalid-token")); !errors.Is(err, ErrRunnerNotFound) {
		t.Fatalf("invalid token error=%v", err)
	}
	status := RunnerResourceStatus{RunnerID: runner.ID, Profile: "development", Telemetry: "degraded", StorageTelemetry: "available", WaitReason: "pressure", EffectiveMemoryFreeBytes: 4096, EffectiveCPUCores: 1.25, DockerRootFreeBytes: 987654321, MinimumDockerFreeBytes: 100000, UpdatedAt: time.Now().UTC()}
	if err := st.RecordRunnerResourceStatus(ctx, status); err != nil {
		t.Fatal(err)
	}
	latest, err := st.LatestRunnerResourceStatus(ctx)
	if err != nil || latest.RunnerID != runner.ID || latest.Telemetry != status.Telemetry || latest.StorageTelemetry != status.StorageTelemetry || latest.DockerRootFreeBytes != status.DockerRootFreeBytes || latest.MinimumDockerFreeBytes != status.MinimumDockerFreeBytes {
		t.Fatalf("latest runner status=%#v err=%v", latest, err)
	}
	items, err := st.ListRunners(ctx)
	if err != nil || len(items) != 1 || items[0].ResourceStatus == nil || items[0].ResourceStatus.Profile != status.Profile || items[0].ResourceStatus.DockerRootFreeBytes != status.DockerRootFreeBytes || items[0].ResourceStatus.MinimumDockerFreeBytes != status.MinimumDockerFreeBytes || items[0].StatusStale {
		t.Fatalf("runner status list=%#v err=%v", items, err)
	}
	rotated, secondToken, err := st.RotateRunnerToken(ctx, actor, runner.ID)
	if err != nil || rotated.ID != runner.ID || secondToken == firstToken {
		t.Fatalf("rotate runner=%#v err=%v", rotated, err)
	}
	if _, err := st.AuthenticateRunner(ctx, auth.HashToken(firstToken)); !errors.Is(err, ErrRunnerNotFound) {
		t.Fatalf("old rotated token error=%v", err)
	}
	if got, err := st.AuthenticateRunner(ctx, auth.HashToken(secondToken)); err != nil || got != runner.ID {
		t.Fatalf("new rotated token got=%q err=%v", got, err)
	}
	revoked, err := st.RevokeRunner(ctx, actor, runner.ID)
	if err != nil || revoked.Enabled || revoked.RevokedAt == nil {
		t.Fatalf("revoke=%#v err=%v", revoked, err)
	}
	revokedAgain, err := st.RevokeRunner(ctx, actor, runner.ID)
	if err != nil || revokedAgain.Enabled || revokedAgain.RevokedAt == nil || !revokedAgain.RevokedAt.Equal(*revoked.RevokedAt) {
		t.Fatalf("idempotent revoke=%#v err=%v", revokedAgain, err)
	}
	if _, err := st.AuthenticateRunner(ctx, auth.HashToken(secondToken)); !errors.Is(err, ErrRunnerNotFound) {
		t.Fatalf("revoked token error=%v", err)
	}
	if _, _, err := st.RotateRunnerToken(ctx, actor, runner.ID); !errors.Is(err, ErrRunnerDisabled) {
		t.Fatalf("rotate disabled runner error=%v", err)
	}
	if _, err := st.RevokeRunner(ctx, actor, "not-registered"); !errors.Is(err, ErrRunnerNotFound) {
		t.Fatalf("unknown revoke error=%v", err)
	}
	var eventCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE actor_user_id=$1 AND target_type='runner'`, actor).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 3 {
		t.Fatalf("runner audit count=%d want 3", eventCount)
	}
	var secretInAudit bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intervalis_audit_events WHERE details::text LIKE '%'||$1||'%')`, secondToken).Scan(&secretInAudit); err != nil {
		t.Fatal(err)
	}
	if secretInAudit {
		t.Fatal("runner token was recorded in audit details")
	}
}
