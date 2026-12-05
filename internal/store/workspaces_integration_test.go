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

func TestWorkspaceResourceIsolationPostgres(t *testing.T) {
	databaseURL := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "workspace_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var owner, other uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('owner@example.test','unused','admin') RETURNING id`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('other@example.test','unused','operator') RETURNING id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	workspaceA, err := st.CreateWorkspace(ctx, owner, "Workspace A")
	if err != nil {
		t.Fatal(err)
	}
	workspaceB, err := st.CreateWorkspace(ctx, other, "Workspace B")
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx := WithWorkspace(ctx, workspaceA)
	otherCtx := WithWorkspace(ctx, workspaceB)
	script, err := st.CreateScript(ownerCtx, ScriptInput{
		Name: "isolated-script", Runtime: "python", Image: "python@sha256:" + strings.Repeat("a", 64), Source: "print('synthetic')",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetScript(otherCtx, script.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace script lookup returned %v, want not found", err)
	}
	otherScripts, err := st.ListScripts(otherCtx, 50)
	if err != nil || len(otherScripts) != 0 {
		t.Fatalf("workspace B listed workspace A scripts: count=%d err=%v", len(otherScripts), err)
	}
	attempt, err := st.Create(ownerCtx, "python@sha256:"+strings.Repeat("b", 64), "synthetic", 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(otherCtx, attempt.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace attempt lookup returned %v, want not found", err)
	}
	if _, err := st.RequestCancel(otherCtx, attempt.ID, other); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace cancellation returned %v, want not found", err)
	}
	if _, err := st.WorkspaceAccess(ctx, workspaceA.ID, other, false); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("non-member workspace access returned %v, want not found", err)
	}
	eventsA, err := st.ListWorkspaceAuditEvents(ownerCtx, 100)
	if err != nil || len(eventsA) == 0 {
		t.Fatalf("workspace audit history missing: count=%d err=%v", len(eventsA), err)
	}
	for _, event := range eventsA {
		if event.WorkspaceID == nil || *event.WorkspaceID != workspaceA.ID {
			t.Fatalf("workspace A audit query returned event from another scope: %#v", event)
		}
	}
}
