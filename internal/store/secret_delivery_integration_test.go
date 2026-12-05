package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
)

func TestWorkflowSecretDeliveryPinsVersionAndRequiresSecureClaimPostgres(t *testing.T) {
	st, ctx := openWorkflowIntegrationStore(t)
	var workspaceID uuid.UUID
	if err := st.Pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, Workspace{ID: workspaceID, Role: "owner"})
	var actor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'unused','admin') RETURNING id`, "secret-delivery-"+integrationSuffix()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("k", 32))
	const secretV1 = "synthetic-secret-v1-do-not-leak"
	const secretV2 = "synthetic-secret-v2-do-not-leak"
	connection, err := st.CreateWorkspaceConnection(ctx, actor, ConnectionInput{Name: "delivery-test-" + integrationSuffix()})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := st.PutWorkspaceSecret(ctx, actor, connection.ID, "API_TOKEN", secretV1, key)
	if err != nil {
		t.Fatal(err)
	}
	version := createPublishedScript(t, st, ctx, "secret-delivery", "python@sha256:"+repeatHex('a', 64))
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "secret-delivery-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: version.ID.String(), Secrets: map[string]workflow.SecretBinding{"API_TOKEN": {ConnectionID: connection.ID.String(), SecretName: "API_TOKEN"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.StartWorkflow(ctx, wfv.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	var refsRaw []byte
	if err := st.Pool.QueryRow(ctx, `SELECT secret_refs FROM workflow_task_runs WHERE workflow_run_id=$1`, run.ID).Scan(&refsRaw); err != nil {
		t.Fatal(err)
	}
	var refs map[string]SecretReference
	if err := json.Unmarshal(refsRaw, &refs); err != nil {
		t.Fatal(err)
	}
	if refs["API_TOKEN"].SecretID != secret.ID || refs["API_TOKEN"].Version != 1 || strings.Contains(string(refsRaw), secretV1) {
		t.Fatalf("task run did not store only the pinned secret reference: %s", refsRaw)
	}
	if _, err := st.PutWorkspaceSecret(ctx, actor, connection.ID, "API_TOKEN", secretV2, key); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Claim(ctx, "plain-runner", time.Minute); !errors.Is(err, ErrSecretTransport) {
		t.Fatalf("plaintext claim error = %v, want ErrSecretTransport", err)
	}
	if _, err := st.ClaimSecure(ctx, "tls-runner", time.Minute, nil, true); !errors.Is(err, ErrSecretEncryptionKey) {
		t.Fatalf("claim without encryption key error = %v, want ErrSecretEncryptionKey", err)
	}
	if _, err := st.ClaimSecure(ctx, "tls-runner", time.Minute, []byte(strings.Repeat("x", 32)), true); !errors.Is(err, ErrSecretEncryptionKey) {
		t.Fatalf("claim with wrong encryption key error = %v, want ErrSecretEncryptionKey", err)
	}
	var stillQueued string
	if err := st.Pool.QueryRow(ctx, `SELECT state FROM workflow_task_runs WHERE workflow_run_id=$1`, run.ID).Scan(&stillQueued); err != nil || stillQueued != "queued" {
		t.Fatalf("failed decrypt changed queued task state to %q: %v", stillQueued, err)
	}
	attempt, err := st.ClaimSecure(ctx, "tls-runner", time.Minute, key, true)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.SecretValues["API_TOKEN"] != secretV1 {
		t.Fatalf("delivered secret did not use the pinned version: %#v", attempt.SecretValues)
	}
	attemptJSON, err := json.Marshal(attempt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(attemptJSON), secretV1) || strings.Contains(string(attemptJSON), secretV2) {
		t.Fatalf("public attempt JSON leaked a secret: %s", attemptJSON)
	}
	publicRun, err := st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	publicJSON, err := json.Marshal(publicRun)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicJSON), secretV1) || strings.Contains(string(publicJSON), string(refsRaw)) {
		t.Fatalf("public run JSON exposed secret material or pinned refs: %s", publicJSON)
	}
	secondRun, err := st.StartWorkflow(ctx, wfv.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetWorkspaceConnectionEnabled(ctx, actor, connection.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimSecure(ctx, "tls-runner", time.Minute, key, true); !errors.Is(err, ErrSecretDisabled) {
		t.Fatalf("claim with disabled connection error = %v, want ErrSecretDisabled", err)
	}
	if err := st.Pool.QueryRow(ctx, `SELECT state FROM workflow_task_runs WHERE workflow_run_id=$1`, secondRun.ID).Scan(&stillQueued); err != nil || stillQueued != "queued" {
		t.Fatalf("disabled binding changed queued task state to %q: %v", stillQueued, err)
	}
	invalidWorkflow, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "missing-secret-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: version.ID.String(), Secrets: map[string]workflow.SecretBinding{"MISSING": {ConnectionID: connection.ID.String(), SecretName: "MISSING"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	invalidVersion, err := st.PublishWorkflow(ctx, invalidWorkflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartWorkflow(ctx, invalidVersion.ID, nil); err == nil {
		t.Fatal("workflow run accepted a missing secret binding")
	}
}
