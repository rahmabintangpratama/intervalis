package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
)

func TestScheduleTickRecoveryAndDuplicateSafetyPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	disableScheduleTestResidue(t, st, ctx)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("b", 64)
	script := createPublishedScript(t, st, ctx, "schedule-script-"+integrationSuffix(), image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "schedule-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfVersion, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	start := now.Add(-4 * time.Minute)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "recovery", WorkflowVersionID: wfVersion.ID, Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: start, MisfireGraceSeconds: 30, CatchupLimit: 2, OverlapPolicy: "allow", MaxConcurrent: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	if schedule.NextRunAt == nil || !schedule.NextRunAt.Equal(start) {
		t.Fatalf("first cursor=%v want %v", schedule.NextRunAt, start)
	}
	type tickResult struct {
		count int
		err   error
	}
	ticks := make(chan tickResult, 2)
	var tickWG sync.WaitGroup
	for i := 0; i < 2; i++ {
		tickWG.Add(1)
		go func() { defer tickWG.Done(); n, err := st.TickSchedules(ctx, now, 20); ticks <- tickResult{n, err} }()
	}
	tickWG.Wait()
	close(ticks)
	created := 0
	for result := range ticks {
		if result.err != nil {
			t.Fatal(result.err)
		}
		created += result.count
	}
	for i := 0; i < 10; i++ {
		n, err := st.TickSchedules(ctx, now, 20)
		if err != nil {
			t.Fatal(err)
		}
		created += n
		if n == 0 {
			break
		}
	}
	if created != 4 {
		t.Fatalf("bounded ticks processed %d occurrence records, want 4 including a coalesced summary", created)
	}
	items, err := st.ListScheduledOccurrences(ctx, schedule.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 {
		t.Fatalf("occurrence count=%d want 4 (three runs and one summary)", len(items))
	}
	seen := map[time.Time]bool{}
	queued, skipped := 0, 0
	for _, item := range items {
		if seen[item.OccurrenceAt] {
			t.Fatalf("duplicate occurrence instant %s", item.OccurrenceAt)
		}
		seen[item.OccurrenceAt] = true
		if item.State == "queued" {
			queued++
		} else if item.State == "skipped" {
			skipped++
		}
	}
	if queued != 3 || skipped != 1 {
		t.Fatalf("queued=%d skipped=%d, want catchup cap 2 plus current occurrence and one coalesced overflow summary", queued, skipped)
	}
	for _, item := range items {
		if item.State == "skipped" && item.CoalescedCount != 2 {
			t.Fatalf("coalesced count=%d want2", item.CoalescedCount)
		}
	}
	var runs, attempts int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE workflow_version_id=$1`, wfVersion.ID).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM execution_attempts e JOIN workflow_task_runs t ON t.id=e.workflow_task_run_id JOIN workflow_runs r ON r.id=t.workflow_run_id WHERE r.workflow_version_id=$1`, wfVersion.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if runs != queued || attempts != queued {
		t.Fatalf("runs=%d attempts=%d queued occurrences=%d", runs, attempts, queued)
	}
	// Restart/recovery is just another bounded tick: cursor state was committed with all rows.
	future := now.Add(time.Minute)
	created, err = st.TickSchedules(ctx, future, 20)
	if err != nil {
		t.Fatal(err)
	}
	if created != 1 {
		t.Fatalf("recovery tick processed %d, want 1", created)
	}
	items, err = st.ListScheduledOccurrences(ctx, schedule.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 5 {
		t.Fatalf("after recovery occurrence count=%d want 5", len(items))
	}
	if _, err := st.SetScheduleEnabled(ctx, schedule.ID, false); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleCalendarExceptionsBackfillEditAndOneTimePostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	disableScheduleTestResidue(t, st, ctx)
	var actor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'test-hash','admin') RETURNING id`, "calendar-owner-"+integrationSuffix()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	image := "python:3.12-alpine@sha256:" + strings.Repeat("c", 64)
	script := createPublishedScript(t, st, ctx, "calendar-script-"+integrationSuffix(), image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "calendar-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Minute)
	localDate := start.In(loc).Format("2006-01-02")
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "calendar-backfill", WorkflowVersionID: wv.ID, Kind: "interval", IntervalSeconds: 3600, Timezone: loc.String(), StartsAt: start, ExcludedDates: []string{localDate}, OverlapPolicy: "allow", MaxConcurrent: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	if len(schedule.ExcludedDates) != 1 || schedule.ExcludedDates[0] != localDate {
		t.Fatalf("excluded dates not persisted: %v", schedule.ExcludedDates)
	}
	from, through := start, start.Add(3*time.Hour)
	result, err := st.BackfillSchedule(ctx, schedule.ID, actor, from, through, 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedCalendar != 3 || result.Queued != 0 || result.SkippedOverlap != 0 || result.AlreadyRecorded != 0 {
		t.Fatalf("unexpected backfill result: %+v", result)
	}
	rows, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("materialized rows=%d, want 3", len(rows))
	}
	for _, row := range rows {
		if row.State != "skipped" || row.Reason != "calendar_exception" || row.WorkflowRunID != nil {
			t.Fatalf("excluded row created execution or wrong state: %+v", row)
		}
	}
	input := ScheduleInput{Name: schedule.Name, WorkflowVersionID: wv.ID, Kind: "interval", IntervalSeconds: 3600, Timezone: loc.String(), StartsAt: start, ExcludedDates: []string{localDate}, OverlapPolicy: "allow", MaxConcurrent: 10}
	input.ExcludedDates = []string{start.In(loc).AddDate(0, 0, 1).Format("2006-01-02")}
	updated, err := st.UpdateSchedule(ctx, schedule.ID, actor, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.ExcludedDates) != 1 || updated.ExcludedDates[0] != input.ExcludedDates[0] {
		t.Fatalf("edited exclusions not returned: %v", updated.ExcludedDates)
	}
	rowsAfter, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsAfter) != len(rows) {
		t.Fatalf("editing changed occurrence count: before=%d after=%d", len(rows), len(rowsAfter))
	}
	for i := range rows {
		if rowsAfter[i].ID != rows[i].ID || rowsAfter[i].Reason != "calendar_exception" {
			t.Fatalf("edit mutated recorded occurrence: before=%+v after=%+v", rows[i], rowsAfter[i])
		}
	}

	onceAt := time.Now().UTC().Add(-time.Minute)
	onceDate := onceAt.In(loc).Format("2006-01-02")
	once, err := st.CreateSchedule(ctx, ScheduleInput{Name: "calendar-once", WorkflowVersionID: wv.ID, Kind: "once", Timezone: loc.String(), StartsAt: onceAt, OnceAt: &onceAt, ExcludedDates: []string{onceDate}, OverlapPolicy: "allow", MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, once.ID) })
	if _, err := st.TickSchedules(ctx, time.Now().UTC(), 10); err != nil {
		t.Fatal(err)
	}
	onceRows, err := st.ListScheduledOccurrences(ctx, once.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(onceRows) != 1 || onceRows[0].State != "skipped" || onceRows[0].Reason != "calendar_exception" || onceRows[0].WorkflowRunID != nil {
		t.Fatalf("one-time exception not materialized safely: %+v", onceRows)
	}
}

func TestExcludedSecondIntervalCoalescesDSTDateWithoutConsumingCatchupPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	disableScheduleTestResidue(t, st, ctx)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("d", 64)
	script := createPublishedScript(t, st, ctx, "excluded-second-"+integrationSuffix(), image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "excluded-second-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("America/Los_Angeles")
	start := time.Date(2025, 3, 9, 0, 0, 0, 0, loc)
	now := time.Date(2025, 3, 10, 7, 0, 1, 0, time.UTC)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "dst-exclusion", WorkflowVersionID: wv.ID, Kind: "interval", IntervalSeconds: 1, Timezone: loc.String(), StartsAt: start, ExcludedDates: []string{"2025-03-09"}, MisfirePolicy: "catch_up", CatchupLimit: 1, OverlapPolicy: "allow", MaxConcurrent: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	processed, err := st.TickSchedules(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if processed != 1 {
		t.Fatalf("excluded date materialized %d rows, want one bounded summary", processed)
	}
	rows, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != "skipped" || rows[0].Reason != "calendar_exception" || rows[0].CoalescedCount != 82800 || rows[0].WorkflowRunID != nil {
		t.Fatalf("unexpected DST exception summary: %+v", rows)
	}
	processed, err = st.TickSchedules(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if processed != 1 {
		t.Fatalf("post-exclusion regular occurrence processed %d rows, want one", processed)
	}
	rows, err = st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("occurrence count=%d, want exception summary plus regular run", len(rows))
	}
	queued := 0
	for _, row := range rows {
		if row.State == "queued" && row.WorkflowRunID != nil {
			queued++
		}
	}
	if queued != 1 {
		t.Fatalf("calendar skip consumed catchup quota or skipped next date; queued=%d rows=%+v", queued, rows)
	}
}

func TestCronRunDataIntervalAcrossDSTPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("d", 64)
	script := createPublishedScript(t, st, ctx, "cron-interval-script-"+integrationSuffix(), image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "cron-interval-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	startsAt := time.Date(2026, 3, 7, 0, 0, 0, 0, location)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "cron-dst-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Kind: "cron", CronExpression: "0 9 * * *", Timezone: location.String(), StartsAt: startsAt, MisfireGraceSeconds: 86400, CatchupLimit: 3, OverlapPolicy: "allow", MaxConcurrent: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	firstAt := time.Date(2026, 3, 7, 9, 0, 0, 0, location)
	secondAt := time.Date(2026, 3, 8, 9, 0, 0, 0, location)
	if secondAt.Sub(firstAt) != 23*time.Hour {
		t.Fatalf("fixture must cross DST by 23 hours, got %s", secondAt.Sub(firstAt))
	}
	for _, at := range []time.Time{firstAt, secondAt} {
		processed, err := st.TickSchedules(ctx, at, 10)
		if err != nil || processed != 1 {
			t.Fatalf("tick at %s processed %d, err %v", at, processed, err)
		}
	}
	occurrences, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil || len(occurrences) != 2 {
		t.Fatalf("cron occurrences=%#v err=%v", occurrences, err)
	}
	// History is newest first, so the second nominal run is at index zero.
	run, err := st.GetWorkflowRun(ctx, *occurrences[0].WorkflowRunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.ScheduledAt == nil || run.DataIntervalStart == nil || run.DataIntervalEnd == nil || !run.ScheduledAt.Equal(secondAt) || !run.DataIntervalStart.Equal(firstAt.UTC()) || !run.DataIntervalEnd.Equal(secondAt.UTC()) {
		t.Fatalf("cron DST boundaries = scheduled %v [%v,%v), want %s [%s,%s)", run.ScheduledAt, run.DataIntervalStart, run.DataIntervalEnd, secondAt, firstAt, secondAt)
	}
}

func TestScheduleCatchupLimitPersistsAcrossSmallTicksPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	disableScheduleTestResidue(t, st, ctx)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("d", 64)
	script := createPublishedScript(t, st, ctx, "catchup-persistent-script", image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "catchup-persistent-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfVersion, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "catchup-progress-" + integrationSuffix(), WorkflowVersionID: wfVersion.ID, Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: now.Add(-4 * time.Minute), MisfireGraceSeconds: 30, CatchupLimit: 2, OverlapPolicy: "allow", MaxConcurrent: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	for i := 0; i < 4; i++ {
		processed, err := st.TickSchedules(ctx, now, 1)
		if err != nil {
			t.Fatalf("tick %d: %v", i+1, err)
		}
		if processed != 1 {
			t.Fatalf("tick %d processed %d occurrences, want 1", i+1, processed)
		}
		if i == 1 {
			var progress int
			if err := st.Pool.QueryRow(ctx, `SELECT catchup_progress FROM schedules WHERE id=$1`, schedule.ID).Scan(&progress); err != nil {
				t.Fatal(err)
			}
			if progress != 2 {
				t.Fatalf("catchup progress after two ticks=%d want 2", progress)
			}
		}
	}
	occurrences, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	queued, skipped := 0, 0
	for _, occurrence := range occurrences {
		if occurrence.State == "queued" {
			queued++
		} else {
			skipped++
		}
	}
	if queued != 3 || skipped != 1 {
		t.Fatalf("catch-up across repeated small ticks queued=%d skipped=%d, want 3/1 with a coalesced summary", queued, skipped)
	}
}

func TestScheduleOverlapPolicyAndOneTimeExhaustionPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	disableScheduleTestResidue(t, st, ctx)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("c", 64)
	script := createPublishedScript(t, st, ctx, "overlap-script-"+integrationSuffix(), image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "overlap-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfVersion, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	start := now.Add(-time.Minute)
	overlapSchedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "overlap", WorkflowVersionID: wfVersion.ID, Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: start, MisfireGraceSeconds: 120, CatchupLimit: 5, OverlapPolicy: "forbid", MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, overlapSchedule.ID) })
	for i := 0; i < 10; i++ {
		if _, err := st.TickSchedules(ctx, now, 10); err != nil {
			t.Fatal(err)
		}
		occurrences, err := st.ListScheduledOccurrences(ctx, overlapSchedule.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(occurrences) == 2 {
			break
		}
	}
	occurrences, err := st.ListScheduledOccurrences(ctx, overlapSchedule.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	queued, skipped := 0, 0
	for _, item := range occurrences {
		if item.State == "queued" {
			queued++
		} else {
			skipped++
		}
	}
	if queued != 1 || skipped != 1 {
		t.Fatalf("overlap queued=%d skipped=%d", queued, skipped)
	}
	if _, err := st.SetScheduleEnabled(ctx, overlapSchedule.ID, false); err != nil {
		t.Fatal(err)
	}

	bounded, err := st.CreateSchedule(ctx, ScheduleInput{Name: "bounded-overlap-" + integrationSuffix(), WorkflowVersionID: wfVersion.ID, Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: now.Add(-2 * time.Minute), MisfireGraceSeconds: 180, CatchupLimit: 5, OverlapPolicy: "allow", MaxConcurrent: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, bounded.ID) })
	processed := 0
	for i := 0; i < 10; i++ {
		n, err := st.TickSchedules(ctx, now, 10)
		if err != nil {
			t.Fatal(err)
		}
		processed += n
		occurrences, err := st.ListScheduledOccurrences(ctx, bounded.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(occurrences) == 3 {
			break
		}
	}
	if processed != 3 {
		t.Fatalf("bounded overlap processed=%d want 3", processed)
	}
	boundedOccurrences, err := st.ListScheduledOccurrences(ctx, bounded.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	queued, skipped = 0, 0
	for _, item := range boundedOccurrences {
		if item.State == "queued" {
			queued++
		} else {
			skipped++
		}
	}
	if queued != 2 || skipped != 1 {
		t.Fatalf("bounded overlap queued=%d skipped=%d want 2/1", queued, skipped)
	}

	onceAt := now.Add(-time.Second)
	once, err := st.CreateSchedule(ctx, ScheduleInput{Name: "one-time", WorkflowVersionID: wfVersion.ID, Kind: "once", Timezone: "UTC", StartsAt: now.Add(-time.Hour), OnceAt: &onceAt, OverlapPolicy: "allow", MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, once.ID) })
	processed, err = st.TickSchedules(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if processed != 1 {
		t.Fatalf("one-time processed=%d want 1", processed)
	}
	got, err := st.ListSchedules(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var found Schedule
	for _, item := range got {
		if item.ID == once.ID {
			found = item
		}
	}
	if found.Enabled || found.NextRunAt != nil {
		t.Fatalf("one-time schedule should exhaust after its only occurrence: %#v", found)
	}
	if _, err := st.SetScheduleEnabled(ctx, once.ID, true); !errors.Is(err, ErrScheduleExhausted) {
		t.Fatalf("enabling exhausted one-time schedule returned %v", err)
	}
	rows, err := st.ListScheduledOccurrences(ctx, once.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("one-time occurrences=%d want 1", len(rows))
	}
	var snapshot json.RawMessage
	if err := st.Pool.QueryRow(ctx, `SELECT input_snapshot FROM workflow_runs WHERE id=$1`, *rows[0].WorkflowRunID).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if string(snapshot) != "{}" {
		t.Fatalf("unexpected input snapshot %s", snapshot)
	}
}

func TestScheduledWorkflowInputsAndDependencyMappingsPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("e", 64)
	producerScript, err := st.CreateScript(ctx, ScriptInput{
		Name: "scheduled-input-producer-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('producer')",
		Parameters: json.RawMessage(`{"region":{"type":"string"},"required":["region"]}`),
		Outputs:    json.RawMessage(`{"item":{"type":"string"},"required":["item"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	producer, err := st.PublishScript(ctx, producerScript.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	consumerScript, err := st.CreateScript(ctx, ScriptInput{
		Name: "scheduled-input-consumer-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('consumer')",
		Parameters: json.RawMessage(`{"item":{"type":"string"},"required":["item"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := st.PublishScript(ctx, consumerScript.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	definition := workflow.Definition{Tasks: []workflow.Task{
		{ID: "producer", Name: "Producer", ScriptVersionID: producer.ID.String(), Inputs: map[string]json.RawMessage{"region": json.RawMessage(`{"$ref":{"scope":"workflow","path":"region"}}`)}},
		{ID: "consumer", Name: "Consumer", ScriptVersionID: consumer.ID.String(), DependsOn: []string{"producer"}, Inputs: map[string]json.RawMessage{"item": json.RawMessage(`{"$ref":{"scope":"task","task":"producer","path":"item"}}`)}},
	}}
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "scheduled-input-workflow-" + integrationSuffix(), Definition: definition})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	inputs := json.RawMessage(`{"region":"west"}`)
	now := time.Now().UTC().Truncate(time.Minute)
	missingInputAt := now.Add(time.Minute)
	if _, err := st.CreateSchedule(ctx, ScheduleInput{Name: "missing-input-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Inputs: json.RawMessage(`{}`), Kind: "once", Timezone: "UTC", StartsAt: missingInputAt, OnceAt: &missingInputAt}); !errors.Is(err, ErrInvalidSchedule) {
		t.Fatalf("schedule with a missing required workflow input returned %v, want ErrInvalidSchedule", err)
	}
	if _, err := st.CreateSchedule(ctx, ScheduleInput{Name: "invalid-input-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Inputs: json.RawMessage(`[]`), Kind: "once", Timezone: "UTC", StartsAt: missingInputAt, OnceAt: &missingInputAt}); !errors.Is(err, ErrInvalidSchedule) {
		t.Fatalf("schedule with a non-object input returned %v, want ErrInvalidSchedule", err)
	}

	occurrenceAt := now.Add(-time.Minute)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "scheduled-input-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Inputs: inputs, Kind: "once", Timezone: "UTC", StartsAt: occurrenceAt, OnceAt: &occurrenceAt})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	if !jsonEqual(schedule.Inputs, inputs) {
		t.Fatalf("schedule input snapshot=%s want %s", schedule.Inputs, inputs)
	}
	processed, err := st.TickSchedules(ctx, now, 10)
	if err != nil || processed != 1 {
		t.Fatalf("tick scheduled input workflow processed=%d err=%v, want one", processed, err)
	}
	occurrences, err := st.ListScheduledOccurrences(ctx, schedule.ID, 10)
	if err != nil || len(occurrences) != 1 || occurrences[0].WorkflowRunID == nil {
		t.Fatalf("scheduled occurrence=%#v err=%v", occurrences, err)
	}
	run, err := st.GetWorkflowRun(ctx, *occurrences[0].WorkflowRunID)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(run.InputSnapshot, inputs) {
		t.Fatalf("scheduled run input snapshot=%s want %s", run.InputSnapshot, inputs)
	}
	if run.ScheduledAt == nil || run.DataIntervalStart == nil || run.DataIntervalEnd == nil || !run.ScheduledAt.Equal(occurrenceAt) || !run.DataIntervalStart.Equal(occurrenceAt) || !run.DataIntervalEnd.Equal(occurrenceAt) {
		t.Fatalf("one-time run interval metadata = scheduled %v start %v end %v", run.ScheduledAt, run.DataIntervalStart, run.DataIntervalEnd)
	}
	if len(run.Tasks) != 2 || workflowTaskState(run.Tasks, "producer") != "queued" || workflowTaskState(run.Tasks, "consumer") != "waiting" {
		t.Fatalf("scheduled workflow tasks have unexpected states: %#v", run.Tasks)
	}
	var rootInput, childMapping json.RawMessage
	if err := st.Pool.QueryRow(ctx, `SELECT input_snapshot FROM workflow_task_runs WHERE workflow_run_id=$1 AND task_key='producer'`, run.ID).Scan(&rootInput); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `SELECT input_mapping FROM workflow_task_runs WHERE workflow_run_id=$1 AND task_key='consumer'`, run.ID).Scan(&childMapping); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(rootInput, json.RawMessage(`{"region":"west"}`)) || !jsonEqual(childMapping, json.RawMessage(`{"item":{"$ref":{"scope":"task","task":"producer","path":"item"}}}`)) {
		t.Fatalf("scheduled root input=%s child mapping=%s", rootInput, childMapping)
	}
	rootAttempt, err := st.Claim(ctx, "scheduled-dataflow-runner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteWithOutputs(ctx, rootAttempt.ID, rootAttempt.RunnerID, rootAttempt.FencingToken, "succeeded", intPointer(0), "done", "", json.RawMessage(`{"item":"record-1"}`), 64*1024); err != nil {
		t.Fatal(err)
	}
	run, err = st.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var childInput json.RawMessage
	if err := st.Pool.QueryRow(ctx, `SELECT input_snapshot FROM workflow_task_runs WHERE workflow_run_id=$1 AND task_key='consumer'`, run.ID).Scan(&childInput); err != nil {
		t.Fatal(err)
	}
	if workflowTaskState(run.Tasks, "consumer") != "queued" || !jsonEqual(childInput, json.RawMessage(`{"item":"record-1"}`)) {
		t.Fatalf("scheduled dependency mapping did not resolve: state=%q input=%s", workflowTaskState(run.Tasks, "consumer"), childInput)
	}

	backfillAt := now.Add(-3 * time.Minute)
	backfillSchedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "scheduled-backfill-input-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Inputs: inputs, Kind: "once", Timezone: "UTC", StartsAt: backfillAt, OnceAt: &backfillAt})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, backfillSchedule.ID) })
	var actor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'test-hash','operator') RETURNING id`, "scheduled-backfill-"+integrationSuffix()+"@example.test").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	result, err := st.BackfillSchedule(ctx, backfillSchedule.ID, actor, backfillAt.Add(-time.Minute), backfillAt.Add(time.Minute), 10)
	if err != nil || result.Queued != 1 {
		t.Fatalf("backfill result=%#v err=%v", result, err)
	}
	backfillOccurrences, err := st.ListScheduledOccurrences(ctx, backfillSchedule.ID, 10)
	if err != nil || len(backfillOccurrences) != 1 || backfillOccurrences[0].WorkflowRunID == nil {
		t.Fatalf("backfill occurrences=%#v err=%v", backfillOccurrences, err)
	}
	backfillRun, err := st.GetWorkflowRun(ctx, *backfillOccurrences[0].WorkflowRunID)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(backfillRun.InputSnapshot, inputs) || workflowTaskState(backfillRun.Tasks, "producer") != "queued" {
		t.Fatalf("backfill did not preserve schedule inputs/mapping: %#v", backfillRun)
	}
	if backfillRun.ScheduledAt == nil || backfillRun.DataIntervalStart == nil || backfillRun.DataIntervalEnd == nil || !backfillRun.ScheduledAt.Equal(backfillAt) || !backfillRun.DataIntervalStart.Equal(backfillAt) || !backfillRun.DataIntervalEnd.Equal(backfillAt) {
		t.Fatalf("one-time backfill interval metadata = scheduled %v start %v end %v", backfillRun.ScheduledAt, backfillRun.DataIntervalStart, backfillRun.DataIntervalEnd)
	}
}

func TestScheduledWorkflowPinsSecretVersionsPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	var owner uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'test-hash','operator') RETURNING id`, "scheduled-secret-"+integrationSuffix()+"@example.test").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	workspace, err := st.CreateWorkspace(ctx, owner, "Scheduled secret tests")
	if err != nil {
		t.Fatal(err)
	}
	workspaceCtx := WithWorkspace(ctx, workspace)
	connection, err := st.CreateWorkspaceConnection(workspaceCtx, owner, ConnectionInput{Name: "Scheduled source", Description: "Synthetic test"})
	if err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("s", 32))
	st.SecretEncryptionKeyID = "schedule-test-key"
	secret, err := st.PutWorkspaceSecret(workspaceCtx, owner, connection.ID, "API_TOKEN", "scheduled-secret-v1", key)
	if err != nil {
		t.Fatal(err)
	}
	image := "python:3.12-alpine@sha256:" + strings.Repeat("a", 64)
	script, err := st.CreateScript(workspaceCtx, ScriptInput{Name: "scheduled-secret-script-" + integrationSuffix(), Runtime: "python", Image: image, Source: "print('scheduled secret')"})
	if err != nil {
		t.Fatal(err)
	}
	version, err := st.PublishScript(workspaceCtx, script.ID, []string{image})
	if err != nil {
		t.Fatal(err)
	}
	definition := workflow.Definition{Tasks: []workflow.Task{{ID: "task", Name: "Task", ScriptVersionID: version.ID.String(), Secrets: map[string]workflow.SecretBinding{
		"API_TOKEN": {ConnectionID: connection.ID.String(), SecretName: "API_TOKEN"},
	}}}}
	wf, err := st.CreateWorkflow(workspaceCtx, WorkflowInput{Name: "scheduled-secret-workflow-" + integrationSuffix(), Definition: definition})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(workspaceCtx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	occurrenceAt := time.Now().UTC().Add(-time.Minute)
	schedule, err := st.CreateSchedule(workspaceCtx, ScheduleInput{Name: "scheduled-secret-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Kind: "once", Timezone: "UTC", StartsAt: occurrenceAt, OnceAt: &occurrenceAt})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	if _, err := st.TickSchedules(workspaceCtx, time.Now().UTC(), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutWorkspaceSecret(workspaceCtx, owner, connection.ID, "API_TOKEN", "scheduled-secret-v2", key); err != nil {
		t.Fatal(err)
	}
	attempt, err := st.ClaimSecure(workspaceCtx, "scheduled-secret-runner", time.Minute, key, true)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.SecretValues["API_TOKEN"] != "scheduled-secret-v1" {
		t.Fatalf("scheduled attempt resolved secret %q, want pinned v1", attempt.SecretValues["API_TOKEN"])
	}
	var rawRefs json.RawMessage
	if err := st.Pool.QueryRow(workspaceCtx, `SELECT secret_refs FROM workflow_task_runs WHERE id=$1`, attempt.WorkflowTaskRunID).Scan(&rawRefs); err != nil {
		t.Fatal(err)
	}
	var refs map[string]SecretReference
	if err := json.Unmarshal(rawRefs, &refs); err != nil || refs["API_TOKEN"].SecretID != secret.ID || refs["API_TOKEN"].Version != 1 {
		t.Fatalf("scheduled secret refs=%s err=%v, want version 1", rawRefs, err)
	}
}

func TestScheduleCoalescesLargeBacklogAndRotatesSchedulesPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("f", 64)
	script := createPublishedScript(t, st, ctx, "schedule-large-backlog", image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "schedule-large-backlog-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	backlog, err := st.CreateSchedule(ctx, ScheduleInput{Name: "large-backlog-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Kind: "interval", IntervalSeconds: 1, Timezone: "UTC", StartsAt: now.Add(-365 * 24 * time.Hour), MisfireGraceSeconds: 60, CatchupLimit: 1, OverlapPolicy: "forbid", MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, backlog.ID) })
	current, err := st.CreateSchedule(ctx, ScheduleInput{Name: "fair-current-" + integrationSuffix(), WorkflowVersionID: wfv.ID, Kind: "once", Timezone: "UTC", StartsAt: now, OnceAt: &now, OverlapPolicy: "forbid", MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, current.ID) })
	if _, err := st.TickSchedules(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TickSchedules(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	currentItems, err := st.ListScheduledOccurrences(ctx, current.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(currentItems) != 1 {
		t.Fatalf("new schedule starved behind old backlog; got %d occurrences", len(currentItems))
	}
	for i := 0; i < 4; i++ {
		if _, err := st.TickSchedules(ctx, now, 1); err != nil {
			t.Fatal(err)
		}
	}
	items, err := st.ListScheduledOccurrences(ctx, backlog.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var summary *ScheduledOccurrence
	for i := range items {
		if items[i].CoalescedCount > 1 {
			summary = &items[i]
		}
	}
	if summary == nil || summary.CoalescedCount < 30_000_000 {
		t.Fatalf("year-long one-second backlog was not summarized in bounded work: %#v", items)
	}
}

func TestScheduleRevisionsPreserveOccurrencesAndEnforceWorkspaceScopePostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	var owner, outsider uuid.UUID
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'test-hash','admin') RETURNING id`, "schedule-revision-owner-"+integrationSuffix()+"@example.test").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role) VALUES($1,'test-hash','operator') RETURNING id`, "schedule-revision-outsider-"+integrationSuffix()+"@example.test").Scan(&outsider); err != nil {
		t.Fatal(err)
	}
	workspace, err := st.CreateWorkspace(ctx, owner, "Schedule revision workspace")
	if err != nil {
		t.Fatal(err)
	}
	otherWorkspace, err := st.CreateWorkspace(ctx, outsider, "Other schedule workspace")
	if err != nil {
		t.Fatal(err)
	}
	workspaceCtx := WithWorkspace(ctx, workspace)
	otherCtx := WithWorkspace(ctx, otherWorkspace)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("c", 64)
	script := createPublishedScript(t, st, workspaceCtx, "schedule-revision-script", image)
	wf, err := st.CreateWorkflow(workspaceCtx, WorkflowInput{Name: "schedule-revision-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfVersion, err := st.PublishWorkflow(workspaceCtx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	oldOccurrenceAt := now.Add(-time.Minute)
	created, err := st.CreateScheduleWithActor(workspaceCtx, owner, ScheduleInput{Name: "revision before", WorkflowVersionID: wfVersion.ID, Inputs: json.RawMessage(`{"batch":"before"}`), Kind: "once", Timezone: "UTC", StartsAt: oldOccurrenceAt, OnceAt: &oldOccurrenceAt})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, created.ID) })
	if count, err := st.TickSchedules(workspaceCtx, now, 10); err != nil || count != 1 {
		t.Fatalf("materialize initial one-time occurrence count=%d err=%v", count, err)
	}
	beforeOccurrences, err := st.ListScheduledOccurrences(workspaceCtx, created.ID, 10)
	if err != nil || len(beforeOccurrences) != 1 || beforeOccurrences[0].WorkflowRunID == nil {
		t.Fatalf("initial occurrence history=%#v err=%v", beforeOccurrences, err)
	}
	oldRun, err := st.GetWorkflowRun(workspaceCtx, *beforeOccurrences[0].WorkflowRunID)
	if err != nil {
		t.Fatal(err)
	}
	initialHistory, err := st.ListScheduleRevisions(workspaceCtx, created.ID, 10)
	if err != nil || len(initialHistory) != 1 || initialHistory[0].Revision != 1 || initialHistory[0].ActorID == nil || *initialHistory[0].ActorID != owner {
		t.Fatalf("creation revision history=%#v err=%v", initialHistory, err)
	}

	newStart := now.Add(2 * time.Minute)
	updated, err := st.UpdateSchedule(workspaceCtx, created.ID, owner, ScheduleInput{Name: "revision after", WorkflowVersionID: wfVersion.ID, Inputs: json.RawMessage(`{"batch":"after"}`), Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: newStart})
	if err != nil {
		t.Fatal(err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(newStart) {
		t.Fatalf("edited interval cursor=%v want first future interval %v", updated.NextRunAt, newStart)
	}
	if updated.Enabled {
		t.Fatal("editing an exhausted one-time schedule unexpectedly re-enabled it")
	}
	afterOccurrences, err := st.ListScheduledOccurrences(workspaceCtx, created.ID, 10)
	if err != nil || len(afterOccurrences) != 1 || afterOccurrences[0].ID != beforeOccurrences[0].ID || !afterOccurrences[0].OccurrenceAt.Equal(oldOccurrenceAt) || afterOccurrences[0].WorkflowRunID == nil || *afterOccurrences[0].WorkflowRunID != *beforeOccurrences[0].WorkflowRunID {
		t.Fatalf("schedule edit changed prior occurrence history: before=%#v after=%#v err=%v", beforeOccurrences, afterOccurrences, err)
	}
	newRun, err := st.GetWorkflowRun(workspaceCtx, *afterOccurrences[0].WorkflowRunID)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(newRun.InputSnapshot, oldRun.InputSnapshot) || !jsonEqual(newRun.InputSnapshot, json.RawMessage(`{"batch":"before"}`)) {
		t.Fatalf("schedule edit changed prior workflow input snapshot from %s to %s", oldRun.InputSnapshot, newRun.InputSnapshot)
	}
	history, err := st.ListScheduleRevisions(workspaceCtx, created.ID, 10)
	if err != nil || len(history) != 2 || history[0].Revision != 2 || history[1].Revision != 1 {
		t.Fatalf("revision history order=%#v err=%v, want revisions [2,1]", history, err)
	}
	var config ScheduleInput
	if err := json.Unmarshal(history[0].Config, &config); err != nil || config.Name != "revision after" || history[0].ActorID == nil || *history[0].ActorID != owner {
		t.Fatalf("latest schedule revision=%#v decoded config=%#v err=%v", history[0], config, err)
	}
	if _, err := st.ListScheduleRevisions(otherCtx, created.ID, 10); !IsNoRows(err) {
		t.Fatalf("cross-workspace revision list returned %v, want not found", err)
	}
	if _, err := st.UpdateSchedule(otherCtx, created.ID, outsider, ScheduleInput{Name: "cross-scope", WorkflowVersionID: wfVersion.ID, Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: newStart}); !IsNoRows(err) {
		t.Fatalf("cross-workspace update returned %v, want not found", err)
	}
	if _, err := st.UpdateSchedule(workspaceCtx, created.ID, owner, ScheduleInput{Name: "invalid", WorkflowVersionID: wfVersion.ID, Inputs: json.RawMessage(`[]`), Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: newStart}); !errors.Is(err, ErrInvalidSchedule) {
		t.Fatalf("malformed edited inputs returned %v, want ErrInvalidSchedule", err)
	}
	unchanged, err := st.ListScheduleRevisions(workspaceCtx, created.ID, 10)
	if err != nil || len(unchanged) != 2 {
		t.Fatalf("invalid edit changed revision history: %#v err=%v", unchanged, err)
	}
}

func TestScheduleEditRejectsPastOneTimeWhenEnabledPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("f", 64)
	script := createPublishedScript(t, st, ctx, "schedule-edit-once-script", image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "schedule-edit-once-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Minute)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "future once", WorkflowVersionID: wfv.ID, Kind: "once", Timezone: "UTC", StartsAt: future, OnceAt: &future})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	past := time.Now().UTC().Add(-time.Minute)
	_, err = st.UpdateSchedule(ctx, schedule.ID, uuid.New(), ScheduleInput{Name: "past once", WorkflowVersionID: wfv.ID, Kind: "once", Timezone: "UTC", StartsAt: past, OnceAt: &past})
	if !errors.Is(err, ErrScheduleExhausted) {
		t.Fatalf("enabled one-time schedule edit returned %v, want ErrScheduleExhausted", err)
	}
	history, err := st.ListScheduleRevisions(ctx, schedule.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("rejected edit changed history: %#v err=%v", history, err)
	}
}

func TestScheduleEditPreservesUnmaterializedDueCursorPostgres(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_DATABASE_URL") == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	st, ctx := openWorkflowIntegrationStore(t)
	image := "python:3.12-alpine@sha256:" + strings.Repeat("9", 64)
	script := createPublishedScript(t, st, ctx, "schedule-edit-due-script", image)
	wf, err := st.CreateWorkflow(ctx, WorkflowInput{Name: "schedule-edit-due-workflow-" + integrationSuffix(), Definition: workflow.Definition{Tasks: []workflow.Task{{ID: "run", Name: "Run", ScriptVersionID: script.ID.String()}}}})
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PublishWorkflow(ctx, wf.ID)
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	schedule, err := st.CreateSchedule(ctx, ScheduleInput{Name: "due recurring", WorkflowVersionID: wfv.ID, Kind: "interval", IntervalSeconds: 60, Timezone: "UTC", StartsAt: due})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupScheduledTestData(t, st, schedule.ID) })
	if schedule.NextRunAt == nil || !schedule.NextRunAt.Equal(due) {
		t.Fatalf("initial due cursor=%v want %v", schedule.NextRunAt, due)
	}
	_, err = st.UpdateSchedule(ctx, schedule.ID, uuid.New(), ScheduleInput{Name: "new recurring", WorkflowVersionID: wfv.ID, Kind: "interval", IntervalSeconds: 120, Timezone: "UTC", StartsAt: time.Now().UTC().Add(time.Hour)})
	if !errors.Is(err, ErrScheduleDue) {
		t.Fatalf("edit with an unmaterialized due occurrence returned %v, want ErrScheduleDue", err)
	}
	var nextRun time.Time
	if err := st.Pool.QueryRow(ctx, `SELECT next_run_at FROM schedules WHERE id=$1`, schedule.ID).Scan(&nextRun); err != nil {
		t.Fatal(err)
	}
	if !nextRun.Equal(due) {
		t.Fatalf("rejected edit changed due cursor from %s to %s", due, nextRun)
	}
	history, err := st.ListScheduleRevisions(ctx, schedule.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("rejected due edit changed revision history: %#v err=%v", history, err)
	}
}

func disableScheduleTestResidue(t *testing.T, st *Store, ctx context.Context) {
	t.Helper()
	if _, err := st.Pool.Exec(ctx, `UPDATE schedules SET enabled=false,next_run_at=NULL WHERE name IN ('recovery','overlap','one-time')`); err != nil {
		t.Fatalf("disable old disposable schedule test rows: %v", err)
	}
}

func cleanupScheduledTestData(t *testing.T, st *Store, scheduleID uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Errorf("begin cleanup for schedule %s: %v", scheduleID, err)
		return
	}
	defer tx.Rollback(ctx)
	runRows, err := tx.Query(ctx, `SELECT workflow_run_id FROM scheduled_occurrences WHERE schedule_id=$1 AND workflow_run_id IS NOT NULL`, scheduleID)
	if err != nil {
		t.Errorf("read workflow runs for schedule cleanup: %v", err)
		return
	}
	runIDs := make([]uuid.UUID, 0)
	for runRows.Next() {
		var runID uuid.UUID
		if err := runRows.Scan(&runID); err != nil {
			runRows.Close()
			t.Errorf("scan workflow run for cleanup: %v", err)
			return
		}
		runIDs = append(runIDs, runID)
	}
	if err := runRows.Err(); err != nil {
		runRows.Close()
		t.Errorf("read workflow run cleanup rows: %v", err)
		return
	}
	runRows.Close()
	queries := []string{
		`DELETE FROM execution_attempts e USING workflow_task_runs t,workflow_runs r,scheduled_occurrences o WHERE e.workflow_task_run_id=t.id AND t.workflow_run_id=r.id AND o.workflow_run_id=r.id AND o.schedule_id=$1`,
		`DELETE FROM workflow_task_runs t USING workflow_runs r,scheduled_occurrences o WHERE t.workflow_run_id=r.id AND o.workflow_run_id=r.id AND o.schedule_id=$1`,
		`UPDATE scheduled_occurrences SET state='skipped',workflow_run_id=NULL,reason='integration test cleanup' WHERE schedule_id=$1`,
		`DELETE FROM scheduled_occurrences WHERE schedule_id=$1`,
	}
	for _, query := range queries {
		if _, err := tx.Exec(ctx, query, scheduleID); err != nil {
			t.Errorf("cleanup schedule %s: %v", scheduleID, err)
			return
		}
	}
	if len(runIDs) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM workflow_runs WHERE id=ANY($1::uuid[])`, runIDs); err != nil {
			t.Errorf("delete workflow runs for schedule cleanup: %v", err)
			return
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM schedules WHERE id=$1`, scheduleID); err != nil {
		t.Errorf("delete schedule %s: %v", scheduleID, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		t.Errorf("commit cleanup for schedule %s: %v", scheduleID, err)
	}
}
