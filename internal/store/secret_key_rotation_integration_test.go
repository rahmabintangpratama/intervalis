package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run only against a newly created disposable database: rotation intentionally
// changes every encrypted secret version in that database.
func TestSecretEncryptionKeyRotationPostgres(t *testing.T) {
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
	schema := "secret_rotation_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	ctx = WithWorkspace(ctx, Workspace{ID: workspaceID, Role: "owner"})
	var actor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, "key-rotation-"+integrationSuffix()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	oldKey, newKey := []byte(strings.Repeat("o", 32)), []byte(strings.Repeat("n", 32))
	connection, err := st.CreateWorkspaceConnection(ctx, actor, ConnectionInput{Name: "rotation-" + integrationSuffix()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutWorkspaceSecret(ctx, actor, connection.ID, "API_TOKEN", "synthetic-rotation-value", oldKey); err != nil {
		t.Fatal(err)
	}
	count, err := st.RotateSecretEncryptionKey(ctx, "v1", "v2", oldKey, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if count < 1 {
		t.Fatalf("rotated version count = %d", count)
	}
	var keyID string
	if err := st.Pool.QueryRow(ctx, `SELECT encryption_key_id FROM workspace_secret_versions WHERE workspace_id=$1 AND secret_id=(SELECT id FROM workspace_secrets WHERE workspace_id=$1 AND connection_id=$2 AND secret_key='API_TOKEN')`, workspaceID, connection.ID).Scan(&keyID); err != nil {
		t.Fatal(err)
	}
	if keyID != "v2" {
		t.Fatalf("stored key ID = %q", keyID)
	}
	st.SecretEncryptionKeyID = "v2"
	versionInfo := createPublishedScript(t, st, ctx, "secret-rotation", "python@sha256:"+strings.Repeat("a", 64))
	definition, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "secret-rotation-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: versionInfo.ID.String(), Secrets: map[string]workflow.SecretBinding{"API_TOKEN": {ConnectionID: connection.ID.String(), SecretName: "API_TOKEN"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	published, err := st.PublishWorkflow(ctx, definition.ID)
	if err != nil {
		t.Fatal(err)
	}
	workflowRun, err := st.StartWorkflow(ctx, published.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := st.ClaimSecure(ctx, "rotation-runner", time.Minute, newKey, true)
	if err != nil {
		t.Fatal(err)
	}
	if claim.SecretValues["API_TOKEN"] != "synthetic-rotation-value" {
		t.Fatalf("rotated key ID failed to deliver pinned secret for run %s: %#v", workflowRun.ID, claim.SecretValues)
	}
	var workspace, secret, conn uuid.UUID
	var name string
	var version int
	var nonce, ciphertext []byte
	if err := st.Pool.QueryRow(ctx, `SELECT v.workspace_id,v.secret_id,v.version,v.nonce,v.ciphertext,s.connection_id,s.secret_key FROM workspace_secret_versions v JOIN workspace_secrets s ON s.workspace_id=v.workspace_id AND s.id=v.secret_id WHERE v.workspace_id=$1 AND s.connection_id=$2`, workspaceID, connection.ID).Scan(&workspace, &secret, &version, &nonce, &ciphertext, &conn, &name); err != nil {
		t.Fatal(err)
	}
	if _, err := decryptSecretVersion(oldKey, nonce, ciphertext, secretAAD(workspace, secret, conn, name, version)); err == nil {
		t.Fatalf("old key decrypt error = %v", err)
	}
	plain, err := decryptSecretVersion(newKey, nonce, ciphertext, secretAAD(workspace, secret, conn, name, version))
	if err != nil || string(plain) != "synthetic-rotation-value" {
		t.Fatalf("new key decrypt = %q, err=%v", plain, err)
	}
	clear(plain)
	if _, err := st.RotateSecretEncryptionKey(ctx, "v2", "v3", oldKey, []byte(strings.Repeat("3", 32))); !errors.Is(err, ErrSecretEncryptionKey) {
		t.Fatalf("wrong source key rotation error = %v", err)
	}
	var triggerEnabled bool
	if err := st.Pool.QueryRow(ctx, `SELECT t.tgenabled <> 'D' FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid WHERE c.relname='workspace_secret_versions' AND t.tgname='workspace_secret_versions_immutable'`).Scan(&triggerEnabled); err != nil || !triggerEnabled {
		t.Fatalf("immutability trigger enabled=%v err=%v", triggerEnabled, err)
	}
}
