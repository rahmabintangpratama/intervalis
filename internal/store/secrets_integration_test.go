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

func TestWorkspaceSecretsAreEncryptedVersionedAndScopedPostgres(t *testing.T) {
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
	schema := "secrets_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('secret-owner@example.test','unused','operator') RETURNING id`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('secret-other@example.test','unused','operator') RETURNING id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	workspaceA, err := st.CreateWorkspace(ctx, owner, "Secrets A")
	if err != nil {
		t.Fatal(err)
	}
	workspaceB, err := st.CreateWorkspace(ctx, other, "Secrets B")
	if err != nil {
		t.Fatal(err)
	}
	ctxA, ctxB := WithWorkspace(ctx, workspaceA), WithWorkspace(ctx, workspaceB)
	connection, err := st.CreateWorkspaceConnection(ctxA, owner, ConnectionInput{Name: "Warehouse", Description: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("k", 32))
	first, err := st.PutWorkspaceSecret(ctxA, owner, connection.ID, "API_TOKEN", "first-value", key)
	if err != nil || first.CurrentVersion != 1 || !first.Enabled {
		t.Fatalf("first secret write failed: %#v err=%v", first, err)
	}
	second, err := st.PutWorkspaceSecret(ctxA, owner, connection.ID, "API_TOKEN", "rotated-value", key)
	if err != nil || second.CurrentVersion != 2 {
		t.Fatalf("secret rotation failed: %#v err=%v", second, err)
	}
	var nonce, ciphertext []byte
	if err := pool.QueryRow(ctx, `SELECT nonce,ciphertext FROM workspace_secret_versions WHERE workspace_id=$1 AND secret_id=$2 AND version=2`, workspaceA.ID, first.ID).Scan(&nonce, &ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), "rotated-value") {
		t.Fatal("plaintext secret persisted in ciphertext field")
	}
	decrypted, err := decryptSecretVersion(key, nonce, ciphertext, secretAAD(workspaceA.ID, first.ID, connection.ID, "API_TOKEN", 2))
	if err != nil || string(decrypted) != "rotated-value" {
		t.Fatalf("persisted secret did not decrypt under its context: value=%q err=%v", decrypted, err)
	}
	items, err := st.ListWorkspaceSecrets(ctxA, connection.ID)
	if err != nil || len(items) != 1 || items[0].CurrentVersion != 2 {
		t.Fatalf("secret metadata list failed: %#v err=%v", items, err)
	}
	if _, err := st.ListWorkspaceSecrets(ctxB, connection.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace secret list returned %v, want not found", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workspace_secrets WHERE workspace_id=$1`, workspaceB.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign workspace has secret rows: count=%d err=%v", count, err)
	}
	if _, err := st.PutWorkspaceSecret(ctxB, other, connection.ID, "API_TOKEN", "foreign-write", key); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace write returned %v, want not found", err)
	}
	if _, err := st.PutWorkspaceSecret(ctxA, owner, connection.ID, "bad-name", "x", key); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("invalid secret name returned %v", err)
	}
	if _, err := st.PutWorkspaceSecret(ctxA, owner, connection.ID, "EMPTY", "", key); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("empty secret returned %v", err)
	}
	if _, err := st.PutWorkspaceSecret(ctxA, owner, connection.ID, "NO_KEY", "value", nil); !errors.Is(err, ErrSecretEncryptionKey) {
		t.Fatalf("missing encryption key returned %v", err)
	}
	if _, err := st.SetWorkspaceSecretEnabled(ctxA, owner, connection.ID, "API_TOKEN", false); err != nil {
		t.Fatal(err)
	}
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE workspace_id=$1 AND action='secret.version_created'`, workspaceA.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("secret audit events count=%d err=%v", auditCount, err)
	}
	var auditText string
	if err := pool.QueryRow(ctx, `SELECT details::text FROM intervalis_audit_events WHERE workspace_id=$1 AND action='secret.version_created' LIMIT 1`, workspaceA.ID).Scan(&auditText); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditText, "first-value") || strings.Contains(auditText, "rotated-value") {
		t.Fatalf("plaintext appeared in secret audit data: %s", auditText)
	}
}
