package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRuntimeProfileVersionsAreImmutableAndPinnedByScriptsPostgres(t *testing.T) {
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
	schema := "runtime_profile_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	workspaces, err := st.ListWorkspaces(ctx, admin, true)
	if err != nil || len(workspaces) == 0 {
		t.Fatalf("default workspace: %#v, %v", workspaces, err)
	}
	workspaceCtx := WithWorkspace(ctx, workspaces[0])
	imageV1 := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	imageV2 := "node:22-alpine@sha256:" + strings.Repeat("b", 64)
	if _, err := st.CreateRuntimeProfile(ctx, admin, RuntimeProfileInput{Name: "untrusted", Runtime: "python", Image: "python:latest"}); !errors.Is(err, ErrInvalidRuntimeProfile) {
		t.Fatalf("unpinned image accepted: %v", err)
	}
	if _, err := st.CreateRuntimeProfile(ctx, admin, RuntimeProfileInput{Name: "invalid key", Runtime: "ruby;run", Image: imageV1}); !errors.Is(err, ErrInvalidRuntimeProfile) {
		t.Fatalf("invalid runtime key accepted: %v", err)
	}
	custom, err := st.CreateRuntimeProfile(ctx, admin, RuntimeProfileInput{Name: "Ruby", Runtime: "ruby", Image: imageV1, SourceFilename: "task.rb", Executable: "ruby", Arguments: []string{"/tmp/task.rb"}})
	if err != nil {
		t.Fatalf("create declarative runtime: %v", err)
	}
	if custom.CurrentVersion.Runtime != "ruby" || custom.CurrentVersion.Executable != "ruby" || custom.CurrentVersion.SourceFilename != "task.rb" || len(custom.CurrentVersion.Arguments) != 1 {
		t.Fatalf("declarative runtime configuration was not persisted: %#v", custom.CurrentVersion)
	}
	if _, err := st.CreateRuntimeProfile(ctx, admin, RuntimeProfileInput{Name: "Ruby Adapter", Runtime: "ruby", Image: imageV1, SourceFilename: "task.rb", Executable: "ruby"}); err != nil {
		t.Fatalf("runtime profile with an argument-free launcher: %v", err)
	}
	script, err := st.CreateScript(workspaceCtx, ScriptInput{Name: "ruby-profile-script", RuntimeProfileVersionID: custom.CurrentVersion.ID.String(), Source: "puts 'ok'"})
	if err != nil {
		t.Fatalf("script could not pin additional runtime: %v", err)
	}
	draftTest, err := st.CreateScriptDraftTest(workspaceCtx, script.ID, json.RawMessage(`{}`), nil)
	if err != nil || draftTest.Image != imageV1 || draftTest.Runtime != "ruby" || draftTest.RuntimeExecutable != "ruby" {
		t.Fatalf("draft test did not use the selected runtime image and launcher: %#v err=%v", draftTest, err)
	}
	claimedDraftTest, err := st.Claim(workspaceCtx, "runtime-profile-test-runner", time.Minute)
	if err != nil || claimedDraftTest.ID != draftTest.ID || claimedDraftTest.RuntimeSourceFilename != "task.rb" || claimedDraftTest.RuntimeExecutable != "ruby" || len(claimedDraftTest.RuntimeArguments) != 1 || claimedDraftTest.RuntimeArguments[0] != "/tmp/task.rb" || claimedDraftTest.RuntimeContract != "intervalis-task-v1" {
		t.Fatalf("Runner claim did not retain the draft's pinned runtime contract: %#v err=%v", claimedDraftTest, err)
	}
	if err := st.CompleteWithOutputs(workspaceCtx, claimedDraftTest.ID, claimedDraftTest.RunnerID, claimedDraftTest.FencingToken, "succeeded", intPointer(0), "synthetic runtime profile test complete", "", json.RawMessage(`{}`), 64*1024); err != nil {
		t.Fatalf("complete synthetic runtime profile test: %v", err)
	}
	if _, err := st.PublishScript(workspaceCtx, script.ID, nil); err != nil {
		t.Fatalf("profile-approved image could not be published independently of the legacy image list: %v", err)
	}
	profile, err := st.CreateRuntimeProfile(ctx, admin, RuntimeProfileInput{Name: "Primary", Runtime: "python", Image: imageV1})
	if err != nil {
		t.Fatal(err)
	}
	v1 := profile.CurrentVersion
	profileScript, err := st.CreateScript(workspaceCtx, ScriptInput{Name: "profile-pinned-script", RuntimeProfileVersionID: v1.ID.String(), Source: "print('v1')"})
	if err != nil {
		t.Fatal(err)
	}
	publishedV1, err := st.PublishScript(workspaceCtx, profileScript.ID, []string{imageV1, imageV2})
	if err != nil {
		t.Fatal(err)
	}
	if publishedV1.RuntimeProfileVersionID != v1.ID.String() || publishedV1.Runtime != "python" || publishedV1.Image != imageV1 {
		t.Fatalf("script did not pin selected profile version: %#v", publishedV1)
	}

	v2, err := st.AddRuntimeProfileVersion(ctx, admin, profile.ID, RuntimeProfileInput{Runtime: "node", Image: imageV2})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Version != 2 || v2.ID == v1.ID {
		t.Fatalf("profile edit did not create immutable version 2: %#v", v2)
	}
	if _, err := pool.Exec(ctx, `UPDATE runtime_profile_versions SET image=$2 WHERE id=$1`, v1.ID, imageV2); err == nil {
		t.Fatal("runtime profile version mutation was accepted")
	}

	nextScript, err := st.CreateScript(workspaceCtx, ScriptInput{Name: "profile-v2-script", RuntimeProfileVersionID: v2.ID.String(), Source: "console.log('v2')"})
	if err != nil {
		t.Fatal(err)
	}
	publishedV2, err := st.PublishScript(workspaceCtx, nextScript.ID, []string{imageV1, imageV2})
	if err != nil {
		t.Fatal(err)
	}
	if publishedV2.RuntimeProfileVersionID != v2.ID.String() || publishedV2.Runtime != "node" || publishedV2.Image != imageV2 {
		t.Fatalf("second script did not pin profile version 2: %#v", publishedV2)
	}

	if _, err := st.CreateScript(workspaceCtx, ScriptInput{Name: "profile-bad-image", RuntimeProfileVersionID: v2.ID.String(), Runtime: "python", Image: "spoofed", Source: "print('ignored spoof')"}); err != nil {
		t.Fatalf("profile-backed script should resolve its immutable fields from the profile, got %v", err)
	}
	inactive, err := st.SetRuntimeProfileActive(ctx, admin, profile.ID, false)
	if err != nil || inactive.Active {
		t.Fatalf("profile deactivation %#v: %v", inactive, err)
	}
	if _, err := st.AddRuntimeProfileVersion(ctx, admin, profile.ID, RuntimeProfileInput{Runtime: "python", Image: imageV1}); !errors.Is(err, ErrInactiveRuntimeProfile) {
		t.Fatalf("inactive profile accepted a new version: %v", err)
	}
	cloned, err := st.CreateScriptDraft(workspaceCtx, profileScript.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cloned.RuntimeProfileVersionID != v1.ID.String() || cloned.Runtime != "python" || cloned.Image != imageV1 {
		t.Fatalf("draft did not preserve its prior runtime pin: %#v", cloned)
	}
	if _, err := st.PublishScript(workspaceCtx, profileScript.ID, []string{imageV1}); !errors.Is(err, ErrInactiveRuntimeProfile) {
		t.Fatalf("published a new script from an inactive profile: %v", err)
	}
	if _, err := st.CreateScriptDraft(workspaceCtx, nextScript.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PublishScript(workspaceCtx, nextScript.ID, []string{imageV1, imageV2}); !errors.Is(err, ErrInactiveRuntimeProfile) {
		t.Fatalf("published new script from inactive profile: %v", err)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM intervalis_audit_events WHERE actor_user_id=$1 AND action LIKE 'runtime_profile.%'`, admin).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount < 2 {
		t.Fatalf("runtime profile management was not audited: %d events", auditCount)
	}

	// Existing published definitions retain their selected image/runtime snapshot.
	var pinnedRuntime, pinnedImage, pinnedProfile string
	if err := pool.QueryRow(ctx, `SELECT runtime,image,runtime_profile_version_id::text FROM script_versions WHERE id=$1`, publishedV1.ID).Scan(&pinnedRuntime, &pinnedImage, &pinnedProfile); err != nil {
		t.Fatal(err)
	}
	if pinnedRuntime != "python" || pinnedImage != imageV1 || pinnedProfile != v1.ID.String() {
		t.Fatalf("profile change altered published script snapshot: %s %s %s", pinnedRuntime, pinnedImage, pinnedProfile)
	}
	if _, err := st.GetScript(workspaceCtx, uuid.Nil); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing script lookup returned %v", err)
	}
}
