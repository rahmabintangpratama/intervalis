package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/scheduler"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5"
)

var ErrInvalidSchedule = errors.New("invalid schedule")
var ErrScheduleExhausted = errors.New("schedule has no future occurrence")
var ErrScheduleDue = errors.New("schedule has an occurrence awaiting scheduler processing")
var ErrInvalidBackfill = errors.New("invalid schedule backfill")
var ErrBackfillLimitExceeded = errors.New("backfill occurrence limit exceeded")

type Schedule struct {
	ID                  uuid.UUID       `json:"id"`
	Name                string          `json:"name"`
	WorkflowVersionID   uuid.UUID       `json:"workflow_version_id"`
	Inputs              json.RawMessage `json:"inputs"`
	Kind                string          `json:"kind"`
	CronExpression      string          `json:"cron_expression,omitempty"`
	IntervalSeconds     *int            `json:"interval_seconds,omitempty"`
	Timezone            string          `json:"timezone"`
	ExcludedDates       []string        `json:"excluded_dates"`
	StartsAt            time.Time       `json:"starts_at"`
	OnceAt              *time.Time      `json:"once_at,omitempty"`
	MisfirePolicy       string          `json:"misfire_policy"`
	MisfireGraceSeconds int             `json:"misfire_grace_seconds"`
	CatchupLimit        int             `json:"catchup_limit"`
	OverlapPolicy       string          `json:"overlap_policy"`
	MaxConcurrent       int             `json:"max_concurrent"`
	CatchupProgress     int             `json:"-"`
	NextRunAt           *time.Time      `json:"next_run_at,omitempty"`
	Enabled             bool            `json:"enabled"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
}

type ScheduleInput struct {
	Name                string          `json:"name"`
	WorkflowVersionID   uuid.UUID       `json:"workflow_version_id"`
	Inputs              json.RawMessage `json:"inputs,omitempty"`
	Kind                string          `json:"kind"`
	CronExpression      string          `json:"cron_expression,omitempty"`
	IntervalSeconds     int             `json:"interval_seconds,omitempty"`
	Timezone            string          `json:"timezone"`
	ExcludedDates       []string        `json:"excluded_dates"`
	StartsAt            time.Time       `json:"starts_at"`
	OnceAt              *time.Time      `json:"once_at,omitempty"`
	MisfirePolicy       string          `json:"misfire_policy,omitempty"`
	MisfireGraceSeconds int             `json:"misfire_grace_seconds,omitempty"`
	CatchupLimit        int             `json:"catchup_limit,omitempty"`
	OverlapPolicy       string          `json:"overlap_policy,omitempty"`
	MaxConcurrent       int             `json:"max_concurrent,omitempty"`
}

type ScheduleRevision struct {
	ScheduleID uuid.UUID       `json:"schedule_id"`
	Revision   int64           `json:"revision"`
	ActorID    *uuid.UUID      `json:"actor_id,omitempty"`
	Config     json.RawMessage `json:"config"`
	CreatedAt  time.Time       `json:"created_at"`
}

type ScheduledOccurrence struct {
	ID                         uuid.UUID  `json:"id"`
	ScheduleID                 uuid.UUID  `json:"schedule_id"`
	OccurrenceAt               time.Time  `json:"occurrence_at"`
	State                      string     `json:"state"`
	WorkflowRunID              *uuid.UUID `json:"workflow_run_id,omitempty"`
	Reason                     string     `json:"reason,omitempty"`
	CoalescedCount             int64      `json:"coalesced_count"`
	CoalescedCountIsLowerBound bool       `json:"coalesced_count_is_lower_bound,omitempty"`
	CreatedAt                  time.Time  `json:"created_at"`
}

type BackfillResult struct {
	ScheduleID      uuid.UUID `json:"schedule_id"`
	From            time.Time `json:"from"`
	Through         time.Time `json:"through"`
	Queued          int       `json:"queued"`
	SkippedOverlap  int       `json:"skipped_overlap"`
	AlreadyRecorded int       `json:"already_recorded"`
	SkippedCalendar int       `json:"skipped_calendar"`
}

// BackfillSchedule materializes nominal occurrences in the half-open range
// [from, through). It is idempotent by (schedule_id, occurrence_at).
func (s *Store) BackfillSchedule(ctx context.Context, id, actor uuid.UUID, from, through time.Time, limit int) (BackfillResult, error) {
	result := BackfillResult{ScheduleID: id, From: from.UTC(), Through: through.UTC()}
	if from.IsZero() || through.IsZero() || !through.After(from) || through.Sub(from) > 31*24*time.Hour || limit < 1 || limit > 100 {
		return result, fmt.Errorf("%w: use a range no longer than 31 days and a limit from 1 to 100", ErrInvalidBackfill)
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	query, args := `SELECT id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates FROM schedules WHERE id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	item, err := scanSchedule(tx.QueryRow(ctx, query+` FOR UPDATE`, args...))
	if err != nil {
		return result, err
	}
	spec := scheduleSpec(item)
	first, exists, err := firstBackfillOccurrence(spec, from)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrInvalidBackfill, err)
	}
	occurrences := make([]time.Time, 0, limit)
	for exists && first.Before(through) {
		if len(occurrences) == limit {
			return result, ErrBackfillLimitExceeded
		}
		occurrences = append(occurrences, first.UTC())
		first, exists, err = scheduler.NextOccurrence(spec, first)
		if err != nil {
			return result, fmt.Errorf("%w: %v", ErrInvalidBackfill, err)
		}
	}
	active := 0
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM scheduled_occurrences o JOIN workflow_runs r ON r.id=o.workflow_run_id WHERE o.schedule_id=$1 AND r.state IN ('queued','running')`, id).Scan(&active); err != nil {
		return result, err
	}
	maxActive := item.MaxConcurrent
	if item.OverlapPolicy == string(scheduler.OverlapForbid) {
		maxActive = 1
	}
	for _, occurrenceAt := range occurrences {
		excluded, err := scheduler.IsExcludedDate(occurrenceAt, spec.Timezone, item.ExcludedDates)
		if err != nil {
			return result, err
		}
		if excluded {
			tag, err := tx.Exec(ctx, `INSERT INTO scheduled_occurrences(workspace_id,schedule_id,occurrence_at,state,reason) SELECT workspace_id,id,$2,'skipped','calendar_exception' FROM schedules WHERE id=$1 ON CONFLICT(schedule_id,occurrence_at) DO NOTHING`, id, occurrenceAt)
			if err != nil {
				return result, err
			}
			if tag.RowsAffected() == 0 {
				result.AlreadyRecorded++
			} else {
				result.SkippedCalendar++
			}
			continue
		}
		state, reason := "queued", "historical backfill"
		if active >= maxActive {
			state, reason = "skipped", "historical backfill skipped by overlap limit"
		}
		var occurrenceID uuid.UUID
		err = tx.QueryRow(ctx, `INSERT INTO scheduled_occurrences(workspace_id,schedule_id,occurrence_at,state,reason) SELECT workspace_id,id,$2,'skipped',$3 FROM schedules WHERE id=$1 ON CONFLICT(schedule_id,occurrence_at) DO NOTHING RETURNING id`, id, occurrenceAt, reason).Scan(&occurrenceID)
		if IsNoRows(err) {
			result.AlreadyRecorded++
			continue
		}
		if err != nil {
			return result, err
		}
		if state == "skipped" {
			result.SkippedOverlap++
			continue
		}
		intervalStart, intervalEnd, err := scheduler.DataInterval(spec, occurrenceAt)
		if err != nil {
			return result, err
		}
		runID, err := createScheduledWorkflowRunTx(ctx, tx, item.WorkflowVersionID, item.Inputs, occurrenceAt, intervalStart, intervalEnd, time.Now().UTC())
		if err != nil {
			return result, err
		}
		if _, err := tx.Exec(ctx, `UPDATE scheduled_occurrences SET state='queued',workflow_run_id=$2,reason=$3 WHERE id=$1`, occurrenceID, runID, reason); err != nil {
			return result, err
		}
		active++
		result.Queued++
	}
	if err := insertAudit(ctx, tx, actor, "schedule.backfilled", "schedule", id.String(), map[string]any{"from": result.From, "through": result.Through, "queued": result.Queued, "skipped_overlap": result.SkippedOverlap, "skipped_calendar": result.SkippedCalendar, "already_recorded": result.AlreadyRecorded}); err != nil {
		return result, err
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	return result, nil
}

func firstBackfillOccurrence(spec scheduler.Spec, from time.Time) (time.Time, bool, error) {
	if err := scheduler.Validate(spec); err != nil {
		return time.Time{}, false, err
	}
	loc, err := time.LoadLocation(spec.Timezone)
	if err != nil {
		return time.Time{}, false, err
	}
	switch spec.Kind {
	case scheduler.KindOnce:
		at := spec.OnceAt.UTC()
		return at, !at.Before(from), nil
	case scheduler.KindCron:
		cursor := from.Add(-time.Nanosecond)
		start := spec.StartsAt.In(loc)
		if cursor.Before(start) {
			cursor = start
		}
		return scheduler.NextOccurrence(spec, cursor)
	case scheduler.KindInterval:
		start := spec.StartsAt.UTC()
		if !start.Before(from) {
			return start, true, nil
		}
		elapsed := from.Sub(start)
		maxDuration := time.Duration(1<<63 - 1)
		if elapsed > maxDuration-spec.Interval {
			return time.Time{}, false, errors.New("schedule interval is too old for safe backfill calculation")
		}
		steps := elapsed / spec.Interval
		if elapsed%spec.Interval != 0 {
			steps++
		}
		return start.Add(steps * spec.Interval), true, nil
	default:
		return time.Time{}, false, fmt.Errorf("unsupported schedule kind %q", spec.Kind)
	}
}

func (s *Store) CreateSchedule(ctx context.Context, input ScheduleInput) (Schedule, error) {
	return s.createSchedule(ctx, uuid.Nil, input)
}

// CreateScheduleWithActor records the authenticated creator in revision history.
func (s *Store) CreateScheduleWithActor(ctx context.Context, actor uuid.UUID, input ScheduleInput) (Schedule, error) {
	return s.createSchedule(ctx, actor, input)
}

func (s *Store) createSchedule(ctx context.Context, actor uuid.UUID, input ScheduleInput) (Schedule, error) {
	normalizedDates, dateErr := scheduler.NormalizeExcludedDates(input.ExcludedDates)
	if dateErr != nil {
		return Schedule{}, fmt.Errorf("%w: %v", ErrInvalidSchedule, dateErr)
	}
	input.ExcludedDates = normalizedDates
	if len(input.Inputs) == 0 {
		input.Inputs = json.RawMessage(`{}`)
	}
	var scheduleInputs map[string]json.RawMessage
	if len(input.Inputs) > 32*1024 || json.Unmarshal(input.Inputs, &scheduleInputs) != nil || scheduleInputs == nil {
		return Schedule{}, fmt.Errorf("%w: inputs must be a JSON object no larger than 32 KiB", ErrInvalidSchedule)
	}
	if input.MisfirePolicy == "" {
		input.MisfirePolicy = string(scheduler.MisfireCatchUp)
	}
	if input.Kind == string(scheduler.KindOnce) && input.StartsAt.IsZero() && input.OnceAt != nil {
		input.StartsAt = *input.OnceAt
	}
	if input.MisfireGraceSeconds == 0 {
		input.MisfireGraceSeconds = 60
	}
	if input.CatchupLimit == 0 {
		input.CatchupLimit = 3
	}
	if input.OverlapPolicy == "" {
		input.OverlapPolicy = string(scheduler.OverlapForbid)
	}
	if input.MaxConcurrent == 0 {
		input.MaxConcurrent = 1
	}
	if input.Timezone == "" {
		return Schedule{}, fmt.Errorf("%w: timezone is required", ErrInvalidSchedule)
	}
	if strings.TrimSpace(input.Name) == "" || len(input.Name) > 120 {
		return Schedule{}, fmt.Errorf("%w: name must be 1 to 120 characters", ErrInvalidSchedule)
	}
	if input.Kind == string(scheduler.KindInterval) && (input.IntervalSeconds < 1 || input.IntervalSeconds > 365*24*60*60) {
		return Schedule{}, fmt.Errorf("%w: interval_seconds must be between 1 and 31536000", ErrInvalidSchedule)
	}
	if input.Kind != string(scheduler.KindInterval) && input.IntervalSeconds != 0 {
		return Schedule{}, fmt.Errorf("%w: interval_seconds is only valid for interval schedules", ErrInvalidSchedule)
	}
	if input.MisfireGraceSeconds < 0 || input.MisfireGraceSeconds > 86400 {
		return Schedule{}, fmt.Errorf("%w: misfire_grace_seconds must be between 0 and 86400", ErrInvalidSchedule)
	}
	var interval time.Duration
	if input.IntervalSeconds != 0 {
		interval = time.Duration(input.IntervalSeconds) * time.Second
	}
	spec := scheduler.Spec{
		Kind: scheduler.Kind(input.Kind), CronExpression: input.CronExpression, Interval: interval,
		Timezone: input.Timezone, ExcludedDates: input.ExcludedDates, StartsAt: input.StartsAt, OnceAt: input.OnceAt,
		MisfirePolicy: scheduler.MisfirePolicy(input.MisfirePolicy), MisfireGrace: time.Duration(input.MisfireGraceSeconds) * time.Second,
		CatchupLimit: input.CatchupLimit, OverlapPolicy: scheduler.OverlapPolicy(input.OverlapPolicy), MaxConcurrent: input.MaxConcurrent,
	}
	if err := scheduler.Validate(spec); err != nil {
		return Schedule{}, fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
	}
	next, err := scheduler.FirstOccurrence(spec)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
	}
	if spec.Kind == scheduler.KindOnce && !next.After(input.StartsAt) {
		// Past one-time schedules are materialized immediately and remain catchup eligible.
	}
	if spec.Kind == scheduler.KindInterval {
		input.IntervalSeconds = int(interval / time.Second)
	}
	if spec.Kind != scheduler.KindInterval {
		input.IntervalSeconds = 0
	}
	if spec.Kind != scheduler.KindCron {
		input.CronExpression = ""
	}

	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Schedule{}, err
	}
	defer tx.Rollback(ctx)
	var definitionJSON []byte
	query := `SELECT v.definition FROM workflow_versions v WHERE v.id=$1 AND v.published_at IS NOT NULL`
	args := []any{input.WorkflowVersionID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query = `SELECT v.definition FROM workflow_versions v JOIN workflow_definitions d ON d.id=v.workflow_id WHERE v.id=$1 AND v.published_at IS NOT NULL AND d.workspace_id=$2`
		args = append(args, workspace)
	}
	err = tx.QueryRow(ctx, query+` FOR SHARE`, args...).Scan(&definitionJSON)
	if err != nil {
		return Schedule{}, err
	}
	var definition workflow.Definition
	if err := json.Unmarshal(definitionJSON, &definition); err != nil {
		return Schedule{}, err
	}
	if issues := workflow.Validate(definition); len(issues) > 0 {
		return Schedule{}, &WorkflowValidationError{Issues: issues}
	}
	if issues := workflow.ValidateWorkflowReferences(definition, scheduleInputs); len(issues) > 0 {
		return Schedule{}, fmt.Errorf("%w: %s", ErrInvalidSchedule, issues[0].Error())
	}
	for _, task := range definition.Tasks {
		if len(task.DependsOn) > 0 {
			continue
		}
		values, err := workflow.ResolveInputs(task, scheduleInputs, nil)
		if err != nil {
			return Schedule{}, fmt.Errorf("%w: %s", ErrInvalidSchedule, err.Error())
		}
		versionID, err := uuid.Parse(task.ScriptVersionID)
		if err != nil {
			return Schedule{}, &WorkflowValidationError{Issues: []workflow.Issue{{TaskID: task.ID, Field: "script_version_id", Message: "must be a UUID"}}}
		}
		if err := validateTaskInputValues(ctx, tx, versionID, values); err != nil {
			return Schedule{}, fmt.Errorf("%w: task %q: %v", ErrInvalidSchedule, task.ID, err)
		}
	}
	versionIDs := make([]uuid.UUID, 0, len(definition.Tasks))
	seen := make(map[uuid.UUID]bool, len(definition.Tasks))
	for _, task := range definition.Tasks {
		id, err := uuid.Parse(task.ScriptVersionID)
		if err != nil {
			return Schedule{}, &WorkflowValidationError{Issues: []workflow.Issue{{TaskID: task.ID, Field: "script_version_id", Message: "must be a UUID"}}}
		}
		if !seen[id] {
			seen[id] = true
			versionIDs = append(versionIDs, id)
		}
	}
	var validVersions int
	if workspace, scoped := workspaceID(ctx); scoped {
		err = tx.QueryRow(ctx, `SELECT count(*) FROM script_versions sv JOIN script_definitions sd ON sd.id=sv.script_id WHERE sv.id=ANY($1::uuid[]) AND sv.published_at IS NOT NULL AND sd.workspace_id=$2`, versionIDs, workspace).Scan(&validVersions)
	} else {
		err = tx.QueryRow(ctx, `SELECT count(*) FROM script_versions WHERE id=ANY($1::uuid[]) AND published_at IS NOT NULL`, versionIDs).Scan(&validVersions)
	}
	if err != nil {
		return Schedule{}, err
	}
	if validVersions != len(versionIDs) {
		return Schedule{}, &WorkflowValidationError{Issues: []workflow.Issue{{Field: "tasks", Message: "every task must reference an existing published script version"}}}
	}
	workspace, err := resolveWorkspaceID(ctx, tx)
	if err != nil {
		return Schedule{}, err
	}
	query = `INSERT INTO schedules(workspace_id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,excluded_dates) VALUES($1,$2,$3,$4::jsonb,$5,$6,NULLIF($7,0),$8,$9,$10,$11,$12,$13,$14,$15,$16,$17::jsonb)`
	args = []any{workspace, input.Name, input.WorkflowVersionID, input.Inputs, input.Kind, input.CronExpression, input.IntervalSeconds, input.Timezone, input.StartsAt, input.OnceAt, input.MisfirePolicy, input.MisfireGraceSeconds, input.CatchupLimit, input.OverlapPolicy, input.MaxConcurrent, next, mustJSON(input.ExcludedDates)}
	result, err := scanSchedule(tx.QueryRow(ctx, query+` RETURNING id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates`, args...))
	if err != nil {
		return Schedule{}, err
	}
	if err := insertScheduleRevision(ctx, tx, result.ID, workspace, 1, actor, input); err != nil {
		return Schedule{}, err
	}
	if actor != uuid.Nil {
		if err := insertAudit(ctx, tx, actor, "schedule.created", "schedule", result.ID.String(), map[string]any{"revision": 1}); err != nil {
			return Schedule{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Schedule{}, err
	}
	return result, nil
}

func (s *Store) ListSchedules(ctx context.Context, limit int) ([]Schedule, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	query, args := `SELECT id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates FROM schedules ORDER BY created_at DESC,id LIMIT $1`, []any{limit}
	if workspace, scoped := workspaceID(ctx); scoped {
		query, args = `SELECT id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates FROM schedules WHERE workspace_id=$1 ORDER BY created_at DESC,id LIMIT $2`, []any{workspace, limit}
	}
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Schedule, 0)
	for rows.Next() {
		item, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// UpdateSchedule replaces editable configuration as one transaction. Existing
// occurrences and runs retain the configuration with which they were created.
func (s *Store) UpdateSchedule(ctx context.Context, id, actor uuid.UUID, input ScheduleInput) (Schedule, error) {
	normalizedDates, dateErr := scheduler.NormalizeExcludedDates(input.ExcludedDates)
	if dateErr != nil {
		return Schedule{}, fmt.Errorf("%w: %v", ErrInvalidSchedule, dateErr)
	}
	input.ExcludedDates = normalizedDates
	input, spec, _, scheduleInputs, err := prepareScheduleInput(input)
	if err != nil {
		return Schedule{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Schedule{}, err
	}
	defer tx.Rollback(ctx)
	query, args := `SELECT id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates FROM schedules WHERE id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	current, err := scanSchedule(tx.QueryRow(ctx, query+` FOR UPDATE`, args...))
	if err != nil {
		return Schedule{}, err
	}
	if current.NextRunAt != nil && !current.NextRunAt.After(time.Now().UTC()) {
		return Schedule{}, ErrScheduleDue
	}
	if err := validateScheduleDefinitionTx(ctx, tx, input, scheduleInputs); err != nil {
		return Schedule{}, err
	}
	next, exists, err := nextScheduleOccurrenceAfter(spec, time.Now().UTC())
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
	}
	if current.Enabled && !exists {
		return Schedule{}, ErrScheduleExhausted
	}
	var nextRunAt *time.Time
	if exists {
		nextRunAt = &next
	}
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		if err := tx.QueryRow(ctx, `SELECT workspace_id FROM schedules WHERE id=$1`, id).Scan(&workspace); err != nil {
			return Schedule{}, err
		}
	}
	query = `UPDATE schedules SET name=$2,workflow_version_id=$3,inputs=$4::jsonb,kind=$5,cron_expression=$6,interval_seconds=NULLIF($7,0),timezone=$8,starts_at=$9,once_at=$10,misfire_policy=$11,misfire_grace_seconds=$12,catchup_limit=$13,overlap_policy=$14,max_concurrent=$15,next_run_at=$16,excluded_dates=$17::jsonb,revision=revision+1,updated_at=clock_timestamp(),catchup_progress=0 WHERE id=$1`
	args = []any{id, input.Name, input.WorkflowVersionID, input.Inputs, input.Kind, input.CronExpression, input.IntervalSeconds, input.Timezone, input.StartsAt, input.OnceAt, input.MisfirePolicy, input.MisfireGraceSeconds, input.CatchupLimit, input.OverlapPolicy, input.MaxConcurrent, nextRunAt, mustJSON(input.ExcludedDates)}
	if scoped {
		query += ` AND workspace_id=$18`
		args = append(args, workspace)
	}
	query += ` AND (next_run_at IS NULL OR next_run_at > clock_timestamp())`
	result, err := scanSchedule(tx.QueryRow(ctx, query+` RETURNING id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates`, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Schedule{}, ErrScheduleDue
		}
		return Schedule{}, err
	}
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM schedules WHERE id=$1`, id).Scan(&revision); err != nil {
		return Schedule{}, err
	}
	if err := insertScheduleRevision(ctx, tx, id, workspace, revision, actor, input); err != nil {
		return Schedule{}, err
	}
	if err := insertAudit(ctx, tx, actor, "schedule.updated", "schedule", id.String(), map[string]any{"revision": revision}); err != nil {
		return Schedule{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Schedule{}, err
	}
	return result, nil
}

func (s *Store) ListScheduleRevisions(ctx context.Context, id uuid.UUID, limit int) ([]ScheduleRevision, error) {
	query, args := `SELECT workspace_id FROM schedules WHERE id=$1`, []any{id}
	workspace, scoped := workspaceID(ctx)
	if scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	if err := s.Pool.QueryRow(ctx, query, args...).Scan(&workspace); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 100 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT schedule_id,revision,actor_id,config,created_at FROM schedule_revisions WHERE schedule_id=$1 AND workspace_id=$2 ORDER BY revision DESC LIMIT $3`, id, workspace, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ScheduleRevision, 0)
	for rows.Next() {
		var item ScheduleRevision
		if err := rows.Scan(&item.ScheduleID, &item.Revision, &item.ActorID, &item.Config, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func insertScheduleRevision(ctx context.Context, tx pgx.Tx, scheduleID, workspaceID uuid.UUID, revision int64, actor uuid.UUID, input ScheduleInput) error {
	config, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var actorID any
	if actor != uuid.Nil {
		actorID = actor
	}
	_, err = tx.Exec(ctx, `INSERT INTO schedule_revisions(schedule_id,workspace_id,revision,actor_id,config) VALUES($1,$2,$3,$4,$5::jsonb)`, scheduleID, workspaceID, revision, actorID, config)
	return err
}

func prepareScheduleInput(input ScheduleInput) (ScheduleInput, scheduler.Spec, time.Time, map[string]json.RawMessage, error) {
	if len(input.Inputs) == 0 {
		input.Inputs = json.RawMessage(`{}`)
	}
	var values map[string]json.RawMessage
	if len(input.Inputs) > 32*1024 || json.Unmarshal(input.Inputs, &values) != nil || values == nil {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: inputs must be a JSON object no larger than 32 KiB", ErrInvalidSchedule)
	}
	if input.MisfirePolicy == "" {
		input.MisfirePolicy = string(scheduler.MisfireCatchUp)
	}
	if input.Kind == string(scheduler.KindOnce) && input.StartsAt.IsZero() && input.OnceAt != nil {
		input.StartsAt = *input.OnceAt
	}
	if input.MisfireGraceSeconds == 0 {
		input.MisfireGraceSeconds = 60
	}
	if input.CatchupLimit == 0 {
		input.CatchupLimit = 3
	}
	if input.OverlapPolicy == "" {
		input.OverlapPolicy = string(scheduler.OverlapForbid)
	}
	if input.MaxConcurrent == 0 {
		input.MaxConcurrent = 1
	}
	if input.Timezone == "" || strings.TrimSpace(input.Name) == "" || len(input.Name) > 120 {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: name and timezone are required; name must be no longer than 120 characters", ErrInvalidSchedule)
	}
	if input.Kind == string(scheduler.KindInterval) && (input.IntervalSeconds < 1 || input.IntervalSeconds > 365*24*60*60) {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: interval_seconds must be between 1 and 31536000", ErrInvalidSchedule)
	}
	if input.Kind != string(scheduler.KindInterval) && input.IntervalSeconds != 0 {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: interval_seconds is only valid for interval schedules", ErrInvalidSchedule)
	}
	if input.MisfireGraceSeconds < 0 || input.MisfireGraceSeconds > 86400 {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: misfire_grace_seconds must be between 0 and 86400", ErrInvalidSchedule)
	}
	spec := scheduler.Spec{Kind: scheduler.Kind(input.Kind), CronExpression: input.CronExpression, Interval: time.Duration(input.IntervalSeconds) * time.Second, Timezone: input.Timezone, ExcludedDates: input.ExcludedDates, StartsAt: input.StartsAt, OnceAt: input.OnceAt, MisfirePolicy: scheduler.MisfirePolicy(input.MisfirePolicy), MisfireGrace: time.Duration(input.MisfireGraceSeconds) * time.Second, CatchupLimit: input.CatchupLimit, OverlapPolicy: scheduler.OverlapPolicy(input.OverlapPolicy), MaxConcurrent: input.MaxConcurrent}
	if err := scheduler.Validate(spec); err != nil {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
	}
	next, err := scheduler.FirstOccurrence(spec)
	if err != nil {
		return input, scheduler.Spec{}, time.Time{}, nil, fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
	}
	if spec.Kind != scheduler.KindInterval {
		input.IntervalSeconds = 0
	}
	if spec.Kind != scheduler.KindCron {
		input.CronExpression = ""
	}
	return input, spec, next, values, nil
}

func nextScheduleOccurrenceAfter(spec scheduler.Spec, now time.Time) (time.Time, bool, error) {
	first, err := scheduler.FirstOccurrence(spec)
	if err != nil {
		return time.Time{}, false, err
	}
	if first.After(now) {
		return first, true, nil
	}
	switch spec.Kind {
	case scheduler.KindOnce:
		return time.Time{}, false, nil
	case scheduler.KindCron:
		return scheduler.NextOccurrence(spec, now)
	case scheduler.KindInterval:
		elapsed := now.Sub(first)
		maxDuration := time.Duration(1<<63 - 1)
		if elapsed >= maxDuration-spec.Interval {
			return time.Time{}, false, errors.New("schedule interval is too old for safe cursor calculation")
		}
		steps := elapsed/spec.Interval + 1
		return first.Add(steps * spec.Interval), true, nil
	default:
		return time.Time{}, false, fmt.Errorf("unsupported schedule kind %q", spec.Kind)
	}
}

func validateScheduleDefinitionTx(ctx context.Context, tx pgx.Tx, input ScheduleInput, scheduleInputs map[string]json.RawMessage) error {
	query, args := `SELECT v.definition FROM workflow_versions v WHERE v.id=$1 AND v.published_at IS NOT NULL`, []any{input.WorkflowVersionID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query = `SELECT v.definition FROM workflow_versions v JOIN workflow_definitions d ON d.id=v.workflow_id WHERE v.id=$1 AND v.published_at IS NOT NULL AND d.workspace_id=$2`
		args = append(args, workspace)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, query+` FOR SHARE`, args...).Scan(&raw); err != nil {
		return err
	}
	var definition workflow.Definition
	if err := json.Unmarshal(raw, &definition); err != nil {
		return err
	}
	if issues := workflow.Validate(definition); len(issues) > 0 {
		return &WorkflowValidationError{Issues: issues}
	}
	if issues := workflow.ValidateWorkflowReferences(definition, scheduleInputs); len(issues) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalidSchedule, issues[0].Error())
	}
	versionIDs := make([]uuid.UUID, 0, len(definition.Tasks))
	seen := make(map[uuid.UUID]bool, len(definition.Tasks))
	for _, task := range definition.Tasks {
		if len(task.DependsOn) == 0 {
			values, err := workflow.ResolveInputs(task, scheduleInputs, nil)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrInvalidSchedule, err.Error())
			}
			versionID, err := uuid.Parse(task.ScriptVersionID)
			if err != nil {
				return &WorkflowValidationError{Issues: []workflow.Issue{{TaskID: task.ID, Field: "script_version_id", Message: "must be a UUID"}}}
			}
			if err := validateTaskInputValues(ctx, tx, versionID, values); err != nil {
				return fmt.Errorf("%w: task %q: %v", ErrInvalidSchedule, task.ID, err)
			}
		}
		versionID, err := uuid.Parse(task.ScriptVersionID)
		if err != nil {
			return &WorkflowValidationError{Issues: []workflow.Issue{{TaskID: task.ID, Field: "script_version_id", Message: "must be a UUID"}}}
		}
		if !seen[versionID] {
			seen[versionID] = true
			versionIDs = append(versionIDs, versionID)
		}
	}
	var count int
	if workspace, scoped := workspaceID(ctx); scoped {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM script_versions sv JOIN script_definitions sd ON sd.id=sv.script_id WHERE sv.id=ANY($1::uuid[]) AND sv.published_at IS NOT NULL AND sd.workspace_id=$2`, versionIDs, workspace).Scan(&count); err != nil {
			return err
		}
	} else if err := tx.QueryRow(ctx, `SELECT count(*) FROM script_versions WHERE id=ANY($1::uuid[]) AND published_at IS NOT NULL`, versionIDs).Scan(&count); err != nil {
		return err
	}
	if count != len(versionIDs) {
		return &WorkflowValidationError{Issues: []workflow.Issue{{Field: "tasks", Message: "every task must reference an existing published script version"}}}
	}
	return nil
}

func (s *Store) SetScheduleEnabled(ctx context.Context, id uuid.UUID, enabled bool) (Schedule, error) {
	return s.setScheduleEnabled(ctx, id, uuid.Nil, enabled)
}

// SetScheduleEnabledByActor updates schedule availability and records the
// authenticated workspace editor who made the change.
func (s *Store) SetScheduleEnabledByActor(ctx context.Context, id, actor uuid.UUID, enabled bool) (Schedule, error) {
	return s.setScheduleEnabled(ctx, id, actor, enabled)
}

func (s *Store) setScheduleEnabled(ctx context.Context, id, actor uuid.UUID, enabled bool) (Schedule, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Schedule{}, err
	}
	defer tx.Rollback(ctx)
	query := `UPDATE schedules SET enabled=$2,updated_at=clock_timestamp() WHERE id=$1 AND (NOT $2 OR next_run_at IS NOT NULL)`
	args := []any{id, enabled}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$3`
		args = append(args, workspace)
	}
	result, err := scanSchedule(tx.QueryRow(ctx, query+` RETURNING id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates`, args...))
	if err == nil {
		if actor != uuid.Nil {
			action := "schedule.paused"
			if enabled {
				action = "schedule.enabled"
			}
			if err := insertAudit(ctx, tx, actor, action, "schedule", id.String(), map[string]any{"enabled": enabled}); err != nil {
				return Schedule{}, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return Schedule{}, err
		}
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) || !enabled {
		return Schedule{}, err
	}
	var exists bool
	query = `SELECT EXISTS(SELECT 1 FROM schedules WHERE id=$1)`
	args = []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	if err := tx.QueryRow(ctx, query, args...).Scan(&exists); err != nil {
		return Schedule{}, err
	}
	if !exists {
		return Schedule{}, pgx.ErrNoRows
	}
	return Schedule{}, ErrScheduleExhausted
}

func (s *Store) ListScheduledOccurrences(ctx context.Context, scheduleID uuid.UUID, limit int) ([]ScheduledOccurrence, error) {
	var scheduleExists bool
	query, args := `SELECT EXISTS(SELECT 1 FROM schedules WHERE id=$1`, []any{scheduleID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	query += `)`
	if err := s.Pool.QueryRow(ctx, query, args...).Scan(&scheduleExists); err != nil {
		return nil, err
	}
	if !scheduleExists {
		return nil, pgx.ErrNoRows
	}
	if limit < 1 || limit > 100 {
		limit = 50
	}
	query, args = `SELECT id,schedule_id,occurrence_at,state,workflow_run_id,reason,coalesced_count,coalesced_count_is_lower_bound,created_at FROM scheduled_occurrences WHERE schedule_id=$1 ORDER BY occurrence_at DESC LIMIT $2`, []any{scheduleID, limit}
	if workspace, scoped := workspaceID(ctx); scoped {
		query = `SELECT id,schedule_id,occurrence_at,state,workflow_run_id,reason,coalesced_count,coalesced_count_is_lower_bound,created_at FROM scheduled_occurrences WHERE schedule_id=$1 AND workspace_id=$2 ORDER BY occurrence_at DESC LIMIT $3`
		args = []any{scheduleID, workspace, limit}
	}
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ScheduledOccurrence, 0)
	for rows.Next() {
		var item ScheduledOccurrence
		if err := rows.Scan(&item.ID, &item.ScheduleID, &item.OccurrenceAt, &item.State, &item.WorkflowRunID, &item.Reason, &item.CoalescedCount, &item.CoalescedCountIsLowerBound, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// TickSchedules processes at most one occurrence per schedule per tick and coalesces
// excess stale catch-up intervals into one summary row, bounding backlog work.
func (s *Store) TickSchedules(ctx context.Context, now time.Time, batchSize int) (int, error) {
	if batchSize < 1 {
		batchSize = 1
	}
	if batchSize > 500 {
		batchSize = 500
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,name,workflow_version_id,inputs,kind,cron_expression,interval_seconds,timezone,starts_at,once_at,misfire_policy,misfire_grace_seconds,catchup_limit,overlap_policy,max_concurrent,next_run_at,enabled,created_at,updated_at,catchup_progress,excluded_dates
		FROM schedules WHERE enabled AND next_run_at <= $1 ORDER BY updated_at,next_run_at,id FOR UPDATE SKIP LOCKED LIMIT $2`, now, batchSize)
	if err != nil {
		return 0, err
	}
	schedules := make([]Schedule, 0)
	for rows.Next() {
		item, err := scanSchedule(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		schedules = append(schedules, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	processed := 0
	for _, item := range schedules {
		catchupProgress := item.CatchupProgress
		for item.NextRunAt != nil && !item.NextRunAt.After(now) && processed < batchSize {
			occurrenceAt := *item.NextRunAt
			stale := now.Sub(occurrenceAt) > time.Duration(item.MisfireGraceSeconds)*time.Second
			state, reason := "queued", ""
			excluded, err := scheduler.IsExcludedDate(occurrenceAt, item.Timezone, item.ExcludedDates)
			if err != nil {
				return 0, err
			}
			var excludedCount int64
			var excludedNext time.Time
			if excluded {
				excludedCount, excludedNext, err = coalescedCalendarExceptions(item, occurrenceAt)
				if err != nil {
					return 0, err
				}
			}
			occurrenceCount := int64(1)
			if excluded {
				occurrenceCount = excludedCount
			}
			coalesce := !excluded && stale && (item.MisfirePolicy == string(scheduler.MisfireSkip) || (item.MisfirePolicy == string(scheduler.MisfireCatchUp) && catchupProgress >= item.CatchupLimit))
			if coalesce {
				cutoff := now.Add(-time.Duration(item.MisfireGraceSeconds) * time.Second)
				count, next, lowerBound, err := coalescedMisfires(item, occurrenceAt, cutoff)
				if err != nil {
					return 0, err
				}
				reason = "misfire policy skipped overdue occurrences; summary coalesced"
				if item.MisfirePolicy == string(scheduler.MisfireCatchUp) {
					reason = "catchup limit exceeded; overdue occurrences coalesced"
				}
				if _, err := tx.Exec(ctx, `INSERT INTO scheduled_occurrences(workspace_id,schedule_id,occurrence_at,state,reason,coalesced_count,coalesced_count_is_lower_bound) SELECT workspace_id,id,$2,'skipped',$3,$4,$5 FROM schedules WHERE id=$1`, item.ID, occurrenceAt, reason, count, lowerBound); err != nil {
					return 0, err
				}
				processed++
				if item.Kind == string(scheduler.KindOnce) {
					if _, err := tx.Exec(ctx, `UPDATE schedules SET enabled=false,next_run_at=NULL,catchup_progress=0,updated_at=clock_timestamp() WHERE id=$1`, item.ID); err != nil {
						return 0, err
					}
					item.NextRunAt = nil
				} else {
					if _, err := tx.Exec(ctx, `UPDATE schedules SET next_run_at=$2,catchup_progress=0,updated_at=clock_timestamp() WHERE id=$1`, item.ID, next); err != nil {
						return 0, err
					}
					item.NextRunAt = &next
				}
				item.CatchupProgress = 0
				break
			}
			if excluded {
				state, reason = "skipped", "calendar_exception"
			} else if stale && item.MisfirePolicy == string(scheduler.MisfireCatchUp) {
				catchupProgress++
			} else if !stale {
				catchupProgress = 0
			} else if item.MisfirePolicy == string(scheduler.MisfireSkip) {
				catchupProgress = 0
			}
			if state == "queued" {
				var active int
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM scheduled_occurrences o JOIN workflow_runs r ON r.id=o.workflow_run_id WHERE o.schedule_id=$1 AND r.state IN ('queued','running')`, item.ID).Scan(&active); err != nil {
					return 0, err
				}
				maxActive := item.MaxConcurrent
				if item.OverlapPolicy == string(scheduler.OverlapForbid) {
					maxActive = 1
				}
				if active >= maxActive {
					state, reason = "skipped", "overlap limit reached"
				}
			}
			occurrence := ScheduledOccurrence{ScheduleID: item.ID, OccurrenceAt: occurrenceAt, State: state, Reason: reason}
			if state == "queued" {
				intervalStart, intervalEnd, err := scheduler.DataInterval(scheduleSpec(item), occurrenceAt)
				if err != nil {
					return 0, err
				}
				workflowRun, err := createScheduledWorkflowRunTx(ctx, tx, item.WorkflowVersionID, item.Inputs, occurrenceAt, intervalStart, intervalEnd, now)
				if err != nil {
					return 0, err
				}
				occurrence.WorkflowRunID = &workflowRun
			}
			if err := tx.QueryRow(ctx, `INSERT INTO scheduled_occurrences(workspace_id,schedule_id,occurrence_at,state,workflow_run_id,reason,coalesced_count) SELECT workspace_id,id,$2,$3,$4,$5,$6 FROM schedules WHERE id=$1 RETURNING id`, item.ID, occurrenceAt, state, occurrence.WorkflowRunID, reason, occurrenceCount).Scan(&occurrence.ID); err != nil {
				return 0, err
			}
			processed++
			spec := scheduleSpec(item)
			next, exists, err := scheduler.NextOccurrence(spec, occurrenceAt)
			if err != nil {
				return 0, err
			}
			if excluded {
				if item.Kind == string(scheduler.KindOnce) {
					if _, err := tx.Exec(ctx, `UPDATE schedules SET enabled=false,next_run_at=NULL,catchup_progress=$2,updated_at=clock_timestamp() WHERE id=$1`, item.ID, item.CatchupProgress); err != nil {
						return 0, err
					}
					item.NextRunAt = nil
				} else {
					if _, err := tx.Exec(ctx, `UPDATE schedules SET next_run_at=$2,catchup_progress=$3,updated_at=clock_timestamp() WHERE id=$1`, item.ID, excludedNext, item.CatchupProgress); err != nil {
						return 0, err
					}
					item.NextRunAt = &excludedNext
				}
				break
			}
			if !exists {
				if _, err := tx.Exec(ctx, `UPDATE schedules SET enabled=false,next_run_at=NULL,catchup_progress=$2,updated_at=clock_timestamp() WHERE id=$1`, item.ID, catchupProgress); err != nil {
					return 0, err
				}
				item.NextRunAt = nil
			} else {
				if _, err := tx.Exec(ctx, `UPDATE schedules SET next_run_at=$2,catchup_progress=$3,updated_at=clock_timestamp() WHERE id=$1`, item.ID, next, catchupProgress); err != nil {
					return 0, err
				}
				item.NextRunAt = &next
			}
			item.CatchupProgress = catchupProgress
			// Rotate due schedules on subsequent ticks so one old schedule cannot
			// consume the complete batch every time.
			break
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return processed, nil
}

func coalescedMisfires(item Schedule, first, now time.Time) (int64, time.Time, bool, error) {
	if item.Kind == string(scheduler.KindInterval) && item.IntervalSeconds != nil {
		step := time.Duration(*item.IntervalSeconds) * time.Second
		count := int64(now.Sub(first)/step) + 1
		return count, first.Add(time.Duration(count) * step), false, nil
	}
	// Cron has minute-level granularity. Bound the walk for very long outages;
	// in that case retain a lower-bound count and fast-forward to the next future slot.
	spec := scheduleSpec(item)
	count := int64(1)
	next, exists, err := scheduler.NextOccurrence(spec, first)
	if err != nil {
		return 0, time.Time{}, false, err
	}
	for exists && !next.After(now) && count < 100000 {
		count++
		next, exists, err = scheduler.NextOccurrence(spec, next)
		if err != nil {
			return 0, time.Time{}, false, err
		}
	}
	if exists && !next.After(now) {
		next, exists, err = scheduler.NextOccurrence(spec, now)
		if err != nil {
			return 0, time.Time{}, false, err
		}
		return count, next, true, nil
	}
	if !exists {
		return count, now, false, nil
	}
	return count, next, false, nil
}

// coalescedCalendarExceptions bounds a scheduler tick to one summary occurrence
// per excluded local date, even for per-second interval schedules.
func coalescedCalendarExceptions(item Schedule, first time.Time) (int64, time.Time, error) {
	if item.Kind == string(scheduler.KindOnce) {
		return 1, time.Time{}, nil
	}
	loc, err := time.LoadLocation(item.Timezone)
	if err != nil {
		return 0, time.Time{}, err
	}
	local := first.In(loc)
	boundary := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	if item.Kind == string(scheduler.KindInterval) && item.IntervalSeconds != nil {
		step := time.Duration(*item.IntervalSeconds) * time.Second
		remaining := boundary.Sub(first)
		count := int64((remaining + step - 1) / step)
		if count < 1 {
			count = 1
		}
		return count, first.Add(time.Duration(count) * step), nil
	}
	spec := scheduleSpec(item)
	count := int64(1)
	next, exists, err := scheduler.NextOccurrence(spec, first)
	if err != nil {
		return 0, time.Time{}, err
	}
	for exists && next.In(loc).Format("2006-01-02") == local.Format("2006-01-02") {
		count++
		next, exists, err = scheduler.NextOccurrence(spec, next)
		if err != nil {
			return 0, time.Time{}, err
		}
	}
	if !exists {
		return count, boundary, nil
	}
	if next.Before(boundary) {
		return count, next, nil
	}
	return count, next, nil
}

func createScheduledWorkflowRunTx(ctx context.Context, tx pgx.Tx, workflowVersionID uuid.UUID, inputSnapshot json.RawMessage, scheduledAt, intervalStart, intervalEnd, now time.Time) (uuid.UUID, error) {
	var definitionJSON []byte
	var workspace uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT v.definition,d.workspace_id FROM workflow_versions v JOIN workflow_definitions d ON d.id=v.workflow_id WHERE v.id=$1 AND v.published_at IS NOT NULL`, workflowVersionID).Scan(&definitionJSON, &workspace); err != nil {
		return uuid.Nil, err
	}
	var definition workflow.Definition
	if err := json.Unmarshal(definitionJSON, &definition); err != nil {
		return uuid.Nil, err
	}
	if issues := workflow.Validate(definition); len(issues) > 0 {
		return uuid.Nil, &WorkflowValidationError{Issues: issues}
	}
	if len(inputSnapshot) == 0 {
		inputSnapshot = json.RawMessage(`{}`)
	}
	workflowInputs := make(map[string]json.RawMessage)
	if err := json.Unmarshal(inputSnapshot, &workflowInputs); err != nil || workflowInputs == nil || len(inputSnapshot) > 32*1024 {
		return uuid.Nil, fmt.Errorf("scheduled workflow input snapshot must be a JSON object no larger than 32 KiB")
	}
	if issues := workflow.ValidateWorkflowReferences(definition, workflowInputs); len(issues) > 0 {
		return uuid.Nil, fmt.Errorf("scheduled workflow inputs are invalid: %s", issues[0].Error())
	}
	var runID uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO workflow_runs(workspace_id,workflow_version_id,state,input_snapshot,created_at,scheduled_at,data_interval_start,data_interval_end) VALUES($1,$2,'queued',$3::jsonb,$4,$5,$6,$7) RETURNING id`, workspace, workflowVersionID, inputSnapshot, now, scheduledAt.UTC(), intervalStart.UTC(), intervalEnd.UTC()).Scan(&runID); err != nil {
		return uuid.Nil, err
	}
	order, err := workflow.TopologicalOrder(definition)
	if err != nil {
		return uuid.Nil, err
	}
	byID := make(map[string]workflow.Task, len(definition.Tasks))
	for _, task := range definition.Tasks {
		byID[task.ID] = task
	}
	for _, key := range order {
		task := byID[key]
		versionID, err := uuid.Parse(task.ScriptVersionID)
		if err != nil {
			return uuid.Nil, err
		}
		dependencies := task.DependsOn
		if dependencies == nil {
			dependencies = []string{}
		}
		state := "waiting"
		if len(dependencies) == 0 {
			state = "queued"
		}
		inputMapping, err := json.Marshal(task.Inputs)
		if err != nil {
			return uuid.Nil, err
		}
		if len(task.Inputs) == 0 {
			inputMapping = json.RawMessage(`{}`)
		}
		var conditionJSON any
		if task.Condition != nil {
			conditionJSON, err = json.Marshal(task.Condition)
			if err != nil {
				return uuid.Nil, err
			}
		}
		inputValues := json.RawMessage(`{}`)
		if state == "queued" {
			inputValues, err = workflow.ResolveInputs(task, workflowInputs, nil)
			if err != nil {
				return uuid.Nil, err
			}
			if len(inputValues) > 32*1024 {
				return uuid.Nil, fmt.Errorf("scheduled task %q resolved inputs exceed 32 KiB", task.ID)
			}
			if err := validateTaskInputValues(ctx, tx, versionID, inputValues); err != nil {
				return uuid.Nil, fmt.Errorf("scheduled task %q: %w", task.ID, err)
			}
		}
		secretRefs, err := resolveWorkflowSecretReferencesTx(ctx, tx, workspace, task.Secrets)
		if err != nil {
			return uuid.Nil, fmt.Errorf("scheduled task %q has an unavailable secret binding", task.ID)
		}
		var taskRunID uuid.UUID
		if err := tx.QueryRow(ctx, `INSERT INTO workflow_task_runs(workspace_id,workflow_run_id,task_key,task_name,script_version_id,depends_on,input_snapshot,input_mapping,condition,timeout_seconds,state,secret_refs) VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8::jsonb,$9::jsonb,$10,$11,$12::jsonb) RETURNING id`, workspace, runID, task.ID, task.Name, versionID, dependencies, inputValues, inputMapping, conditionJSON, workflowTaskTimeoutSeconds, state, secretRefs).Scan(&taskRunID); err != nil {
			return uuid.Nil, err
		}
		if state == "queued" {
			if _, err := tx.Exec(ctx, `INSERT INTO execution_attempts(workspace_id,image,script,timeout_seconds,state,workflow_task_run_id) VALUES($1,'','',$3,'queued',$2)`, workspace, taskRunID, workflowTaskTimeoutSeconds); err != nil {
				return uuid.Nil, err
			}
		}
	}
	return runID, nil
}

func mustJSON(value any) []byte { encoded, _ := json.Marshal(value); return encoded }

func scheduleSpec(s Schedule) scheduler.Spec {
	spec := scheduler.Spec{Kind: scheduler.Kind(s.Kind), CronExpression: s.CronExpression, Timezone: s.Timezone, ExcludedDates: s.ExcludedDates, StartsAt: s.StartsAt, MisfirePolicy: scheduler.MisfirePolicy(s.MisfirePolicy), MisfireGrace: time.Duration(s.MisfireGraceSeconds) * time.Second, CatchupLimit: s.CatchupLimit, OverlapPolicy: scheduler.OverlapPolicy(s.OverlapPolicy), MaxConcurrent: s.MaxConcurrent, OnceAt: s.OnceAt}
	if s.IntervalSeconds != nil {
		spec.Interval = time.Duration(*s.IntervalSeconds) * time.Second
	}
	return spec
}

type rowScanner interface{ Scan(...any) error }

func scanSchedule(row rowScanner) (Schedule, error) {
	var s Schedule
	var excludedDates []byte
	err := row.Scan(&s.ID, &s.Name, &s.WorkflowVersionID, &s.Inputs, &s.Kind, &s.CronExpression, &s.IntervalSeconds, &s.Timezone, &s.StartsAt, &s.OnceAt, &s.MisfirePolicy, &s.MisfireGraceSeconds, &s.CatchupLimit, &s.OverlapPolicy, &s.MaxConcurrent, &s.NextRunAt, &s.Enabled, &s.CreatedAt, &s.UpdatedAt, &s.CatchupProgress, &excludedDates)
	if err == nil {
		err = json.Unmarshal(excludedDates, &s.ExcludedDates)
		if s.ExcludedDates == nil {
			s.ExcludedDates = []string{}
		}
	}
	return s, err
}
