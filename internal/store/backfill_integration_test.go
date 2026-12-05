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
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresScheduleBackfillIsBoundedAndIdempotent(t *testing.T) {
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
	root, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema := "backfill_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = root.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	config := rootConfig.Copy()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := &Store{Pool: pool, MaxConcurrentTasks: 1}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var actor uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES('backfill@example.test','test-hash','operator') RETURNING id`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	image := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	script, err := st.CreateScript(ctx, ScriptInput{Name: "backfill-fixture", Runtime: "python", Image: image, Source: "print('backfill')"})
	if err != nil {
		t.Fatal(err)
	}
	scriptVersion, err := st.PublishScript(ctx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	workflowRecord, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "backfill-fixture", Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: scriptVersion.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	workflowVersion, err := st.PublishWorkflow(ctx, workflowRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "bounded-backfill", WorkflowVersionID: workflowVersion.ID, Kind: "interval", IntervalSeconds: 3600, Timezone: "UTC", StartsAt: base, OverlapPolicy: "allow", MaxConcurrent: 3})
	if err != nil {
		t.Fatal(err)
	}
	through := base.Add(3 * time.Hour)
	first, err := st.BackfillSchedule(ctx, schedule.ID, actor, base, through, 3)
	if err != nil || first.Queued != 3 || first.SkippedOverlap != 0 {
		t.Fatalf("first backfill result %#v, %v", first, err)
	}
	second, err := st.BackfillSchedule(ctx, schedule.ID, actor, base, through, 3)
	if err != nil || second.Queued != 0 || second.AlreadyRecorded != 3 {
		t.Fatalf("repeat backfill was not idempotent: %#v, %v", second, err)
	}
	tooMany, err := st.BackfillSchedule(ctx, schedule.ID, actor, base.Add(3*time.Hour), base.Add(7*time.Hour), 2)
	if !errors.Is(err, ErrBackfillLimitExceeded) || tooMany.Queued != 0 {
		t.Fatalf("oversized backfill was not rejected atomically: %#v, %v", tooMany, err)
	}
	var excess int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM scheduled_occurrences WHERE schedule_id=$1 AND occurrence_at>$2`, schedule.ID, through).Scan(&excess); err != nil || excess != 0 {
		t.Fatalf("limit rejection partially created occurrences (%d): %v", excess, err)
	}
	var endBoundary int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM scheduled_occurrences WHERE schedule_id=$1 AND occurrence_at=$2`, schedule.ID, through).Scan(&endBoundary); err != nil || endBoundary != 0 {
		t.Fatalf("exclusive end boundary was materialized (%d): %v", endBoundary, err)
	}
	occurrences, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil || len(occurrences) != 3 {
		t.Fatalf("unexpected backfill history: %d, %v", len(occurrences), err)
	}
	for _, occurrence := range occurrences {
		if occurrence.WorkflowRunID == nil {
			t.Fatalf("backfilled occurrence has no run: %#v", occurrence)
		}
		run, err := st.GetWorkflowRun(ctx, *occurrence.WorkflowRunID)
		if err != nil {
			t.Fatal(err)
		}
		if run.ScheduledAt == nil || run.DataIntervalStart == nil || run.DataIntervalEnd == nil || !run.ScheduledAt.Equal(occurrence.OccurrenceAt) || !run.DataIntervalStart.Equal(occurrence.OccurrenceAt.Add(-time.Hour)) || !run.DataIntervalEnd.Equal(occurrence.OccurrenceAt) {
			t.Fatalf("fixed interval backfill run boundaries = scheduled %v [%v,%v), occurrence %s", run.ScheduledAt, run.DataIntervalStart, run.DataIntervalEnd, occurrence.OccurrenceAt)
		}
	}
	var queuedRuns int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE workflow_version_id=$1 AND state='queued'`, workflowVersion.ID).Scan(&queuedRuns); err != nil || queuedRuns != 3 {
		t.Fatalf("backfill produced %d workflow runs, want 3: %v", queuedRuns, err)
	}
	var auditDetails json.RawMessage
	if err := pool.QueryRow(ctx, `SELECT details FROM intervalis_audit_events WHERE action='schedule.backfilled' ORDER BY created_at DESC LIMIT 1`).Scan(&auditDetails); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(auditDetails), `"queued": 0`) {
		t.Fatalf("repeat backfill audit missing result: %s", auditDetails)
	}

	forbid, err := st.CreateSchedule(ctx, ScheduleInput{Name: "overlap-limited-backfill", WorkflowVersionID: workflowVersion.ID, Kind: "interval", IntervalSeconds: 3600, Timezone: "UTC", StartsAt: base.Add(10 * time.Hour), OverlapPolicy: "forbid"})
	if err != nil {
		t.Fatal(err)
	}
	overlap, err := st.BackfillSchedule(ctx, forbid.ID, actor, base.Add(10*time.Hour), base.Add(13*time.Hour), 3)
	if err != nil || overlap.Queued != 1 || overlap.SkippedOverlap != 2 {
		t.Fatalf("backfill ignored overlap policy: %#v, %v", overlap, err)
	}
}
