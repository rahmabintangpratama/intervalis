package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAttemptArtifactsAreFencedAndWorkspaceScopedPostgres(t *testing.T) {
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
	schema := "artifacts_store_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var workspaceID uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	owner := WithWorkspace(ctx, Workspace{ID: workspaceID, Role: "owner"})
	attempt, err := st.Create(owner, "python@sha256:"+strings.Repeat("a", 64), "print('synthetic')", 30)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := st.Claim(owner, "artifact-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ID != attempt.ID {
		t.Fatalf("claimed attempt %s, want %s", claimed.ID, attempt.ID)
	}
	if _, err := st.RegisterArtifact(owner, claimed.ID, claimed.RunnerID, claimed.FencingToken+1, Artifact{Filename: "result.json", MediaType: "application/json", SizeBytes: 2, SHA256: strings.Repeat("a", 64)}); !errors.Is(err, ErrArtifactAttemptUnavailable) {
		t.Fatalf("stale fencing accepted: %v", err)
	}
	created, err := st.RegisterArtifact(owner, claimed.ID, claimed.RunnerID, claimed.FencingToken, Artifact{Filename: "result.json", MediaType: "application/json", SizeBytes: 2, SHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	items, err := st.ListAttemptArtifacts(owner, claimed.ID)
	if err != nil || len(items) != 1 || items[0].ID != created.ID {
		t.Fatalf("artifact listing: %#v err=%v", items, err)
	}
	otherWorkspace := uuid.New()
	other := WithWorkspace(ctx, Workspace{ID: otherWorkspace, Role: "owner"})
	if _, err := st.GetAttemptArtifact(other, claimed.ID, created.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace download metadata lookup returned %v", err)
	}
	if _, err := st.RegisterArtifact(other, claimed.ID, claimed.RunnerID, claimed.FencingToken, Artifact{Filename: "leak", MediaType: "text/plain", SizeBytes: 1, SHA256: strings.Repeat("b", 64)}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace artifact registration returned %v", err)
	}
}
