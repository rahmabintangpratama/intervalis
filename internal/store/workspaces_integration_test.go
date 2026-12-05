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

func TestDeleteEmptyWorkspacePreservesAuditAndProtectsResourcesPostgres(t *testing.T) {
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
	schema := "workspace_delete_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaConfig := rootConfig.Copy()
	schemaConfig.ConnConfig.RuntimeParams["search_path"] = schema
	applicationName := "iv_wsdel_" + strings.TrimPrefix(schema, "workspace_delete_test_")
	schemaConfig.ConnConfig.RuntimeParams["application_name"] = applicationName
	pool, err := pgxpool.NewWithConfig(ctx, schemaConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var owner, editor uuid.UUID
	for _, user := range []struct{ email, role string }{{"workspace-delete-owner@example.test", "operator"}, {"workspace-delete-editor@example.test", "operator"}} {
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused',$2) RETURNING id`, strings.ReplaceAll(uuid.NewString(), "-", "")+"-"+user.email, user.role).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if user.email == "workspace-delete-owner@example.test" {
			owner = id
		} else {
			editor = id
		}
	}
	workspace, err := st.CreateWorkspace(ctx, owner, "Deletable workspace")
	if err != nil {
		t.Fatal(err)
	}
	workspaceAccess, err := st.WorkspaceAccess(ctx, workspace.ID, owner, false)
	if err != nil || workspaceAccess.IsDefault {
		t.Fatalf("created workspace default flag=%v err=%v, want non-default", workspaceAccess.IsDefault, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,'editor')`, workspace.ID, editor); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWorkspace(ctx, workspace.ID, editor, false); !errors.Is(err, ErrWorkspaceOwnerRequired) {
		t.Fatalf("editor delete returned %v, want owner permission error", err)
	}
	ownerCtx := WithWorkspace(ctx, workspace)
	if _, err := st.CreateScript(ownerCtx, ScriptInput{Name: "blocks-delete", Runtime: "python", Image: "python@sha256:" + strings.Repeat("a", 64), Source: "pass"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWorkspace(ctx, workspace.ID, owner, false); !errors.Is(err, ErrWorkspaceNotEmpty) {
		t.Fatalf("delete with script returned %v, want nonempty error", err)
	}

	empty, err := st.CreateWorkspace(ctx, owner, "Empty workspace")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWorkspace(ctx, empty.ID, owner, false); err != nil {
		t.Fatalf("delete empty workspace: %v", err)
	}
	if _, err := st.WorkspaceAccess(ctx, empty.ID, owner, false); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("deleted workspace remains accessible: %v", err)
	}
	var preservedScope *uuid.UUID
	var details []byte
	if err := pool.QueryRow(ctx, `SELECT workspace_id,details FROM intervalis_audit_events WHERE action='workspace.deleted' AND target_id=$1`, empty.ID.String()).Scan(&preservedScope, &details); err != nil {
		t.Fatalf("delete audit event was not preserved: %v", err)
	}
	if preservedScope != nil || !strings.Contains(string(details), empty.Name) {
		t.Fatalf("delete audit record did not retain the deleted workspace context: scope=%v details=%s", preservedScope, details)
	}
	var defaultID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&defaultID); err != nil {
		t.Fatal(err)
	}
	defaultWorkspace, err := st.WorkspaceAccess(ctx, defaultID, owner, true)
	if err != nil || !defaultWorkspace.IsDefault {
		t.Fatalf("default workspace flag=%v err=%v, want default", defaultWorkspace.IsDefault, err)
	}
	if err := st.DeleteWorkspace(ctx, defaultID, owner, true); !errors.Is(err, ErrDefaultWorkspace) {
		t.Fatalf("default workspace delete returned %v, want protected-default error", err)
	}

	concurrent, err := st.CreateWorkspace(ctx, owner, "Concurrent resource workspace")
	if err != nil {
		t.Fatal(err)
	}
	resourceTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer resourceTx.Rollback(context.Background())
	if _, err := resourceTx.Exec(ctx, `INSERT INTO script_definitions(name,workspace_id) VALUES('workspace-delete-race-script',$1)`, concurrent.ID); err != nil {
		t.Fatal(err)
	}
	deleteResult := make(chan error, 1)
	go func() { deleteResult <- st.DeleteWorkspace(ctx, concurrent.ID, owner, false) }()
	deadline := time.Now().Add(5 * time.Second)
	waiting := false
	for time.Now().Before(deadline) {
		var count int
		if err := rootPool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock'`, applicationName).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			waiting = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting {
		_ = resourceTx.Rollback(ctx)
		select {
		case deleteErr := <-deleteResult:
			t.Fatalf("workspace deletion did not wait for an in-flight resource insert; it returned %v after rollback", deleteErr)
		case <-ctx.Done():
			t.Fatalf("workspace deletion did not wait for an in-flight resource insert; its goroutine did not settle before the database test deadline: %v", ctx.Err())
		}
	}
	if err := resourceTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-deleteResult; !errors.Is(err, ErrWorkspaceNotEmpty) {
		t.Fatalf("concurrent delete returned %v, want nonempty error", err)
	}
}
