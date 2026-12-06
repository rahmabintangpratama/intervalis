package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed [0-9][0-9][0-9]_*.sql
var migrationFiles embed.FS

var ErrNotOwned = errors.New("attempt ownership lost")
var ErrNotCancelable = errors.New("attempt is already terminal")
var ErrInvalidTaskOutput = errors.New("invalid task output")
var ErrInvalidObservedUsage = errors.New("invalid observed resource usage")
var ErrInvalidScriptTestInput = errors.New("invalid script test inputs")

type Attempt struct {
	ID                    uuid.UUID               `json:"id"`
	Image                 string                  `json:"image"`
	Runtime               string                  `json:"runtime"`
	RuntimeSourceFilename string                  `json:"runtime_source_filename,omitempty"`
	RuntimeExecutable     string                  `json:"runtime_executable,omitempty"`
	RuntimeArguments      []string                `json:"runtime_arguments,omitempty"`
	RuntimeContract       string                  `json:"runtime_contract,omitempty"`
	Script                string                  `json:"script"`
	TimeoutSeconds        int                     `json:"timeout_seconds"`
	State                 string                  `json:"state"`
	CreatedAt             time.Time               `json:"created_at"`
	StartedAt             *time.Time              `json:"started_at,omitempty"`
	FinishedAt            *time.Time              `json:"finished_at,omitempty"`
	RunnerID              string                  `json:"runner_id,omitempty"`
	FencingToken          int64                   `json:"fencing_token"`
	AttemptNumber         int                     `json:"attempt_number"`
	ExitCode              *int                    `json:"exit_code,omitempty"`
	Logs                  string                  `json:"logs"`
	Error                 string                  `json:"error,omitempty"`
	WorkflowTaskRunID     uuid.UUID               `json:"-"`
	InputSnapshot         json.RawMessage         `json:"input_snapshot,omitempty"`
	OutputSchema          json.RawMessage         `json:"output_schema,omitempty"`
	OutputSnapshot        json.RawMessage         `json:"output_snapshot,omitempty"`
	EffectiveLimits       *resource.TaskLimits    `json:"effective_limits,omitempty"`
	ObservedUsage         *resource.ObservedUsage `json:"observed_usage,omitempty"`
	SecretValues          map[string]string       `json:"-"`
}

type Store struct {
	Pool                  *pgxpool.Pool
	MaxConcurrentTasks    int
	SecretEncryptionKeyID string
	queueMu               sync.Mutex
	queueWaiters          map[chan struct{}]struct{}
}

type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

func Open(ctx context.Context, url string, maxConns int32) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if maxConns < 1 {
		maxConns = 1
	}
	if maxConns > 32 {
		maxConns = 32
	}
	cfg.MaxConns = maxConns
	cfg.MinConns = 0
	cfg.MaxConnLifetime = 30 * time.Minute
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	return &Store{Pool: p, MaxConcurrentTasks: 1, SecretEncryptionKeyID: secretEncryptionKeyID}, nil
}

func (s *Store) secretEncryptionKeyID() string {
	if s.SecretEncryptionKeyID == "" {
		return secretEncryptionKeyID
	}
	return s.SecretEncryptionKeyID
}

func (s *Store) Migrate(ctx context.Context) error {
	// Hold the session advisory lock on one connection for the full migration.
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(734218310)`); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock(734218310)`)
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS intervalis_schema_migrations (
		version text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`); err != nil {
		return err
	}
	migrations, err := fs.Glob(migrationFiles, "[0-9][0-9][0-9]_*.sql")
	if err != nil {
		return err
	}
	sort.Strings(migrations)
	for _, version := range migrations {
		var applied bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM intervalis_schema_migrations WHERE version=$1)`, version).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		sql, err := migrationFiles.ReadFile(version)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, string(sql)); err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO intervalis_schema_migrations(version) VALUES($1)`, version)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply migration %s: %w", version, err)
		}
		if err = tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", version, err)
		}
	}
	return nil
}

func (s *Store) Create(ctx context.Context, image, script string, timeout int) (Attempt, error) {
	var a Attempt
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return a, err
	}
	defer tx.Rollback(ctx)
	workspace, err := resolveWorkspaceID(ctx, tx)
	if err != nil {
		return a, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO execution_attempts(workspace_id,image,script,timeout_seconds,state) VALUES($1,$2,$3,$4,'queued') RETURNING id,image,script,timeout_seconds,state,created_at,fencing_token,attempt_number,logs`, workspace, image, script, timeout).
		Scan(&a.ID, &a.Image, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.FencingToken, &a.AttemptNumber, &a.Logs)
	if err == nil {
		err = tx.Commit(ctx)
	}
	return a, err
}

func (s *Store) Get(ctx context.Context, id uuid.UUID) (Attempt, error) {
	query, args := `SELECT id,image,runtime,script,timeout_seconds,state,created_at,started_at,finished_at,COALESCE(runner_id,''),fencing_token,attempt_number,exit_code,logs,error,output_snapshot,effective_limits,observed_usage FROM execution_attempts WHERE id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	var attempt Attempt
	err := s.Pool.QueryRow(ctx, query, args...).Scan(&attempt.ID, &attempt.Image, &attempt.Runtime, &attempt.Script, &attempt.TimeoutSeconds, &attempt.State, &attempt.CreatedAt, &attempt.StartedAt, &attempt.FinishedAt, &attempt.RunnerID, &attempt.FencingToken, &attempt.AttemptNumber, &attempt.ExitCode, &attempt.Logs, &attempt.Error, &attempt.OutputSnapshot, &attempt.EffectiveLimits, &attempt.ObservedUsage)
	if err == nil && (attempt.State != "succeeded" || len(attempt.OutputSnapshot) == 0 || jsonRawEqual(attempt.OutputSnapshot, json.RawMessage(`{}`))) {
		attempt.OutputSnapshot = nil
	}
	return attempt, err
}

func (s *Store) List(ctx context.Context, limit int, before *Cursor) ([]Attempt, error) {
	query := selectAttempt + ` WHERE TRUE`
	args := make([]any, 0, 4)
	if workspace, scoped := workspaceID(ctx); scoped {
		args = append(args, workspace)
		query += fmt.Sprintf(` AND workspace_id=$%d`, len(args))
	}
	if before != nil {
		args = append(args, before.CreatedAt, before.ID)
		query += fmt.Sprintf(` AND (created_at,id)<($%d,$%d)`, len(args)-1, len(args))
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC,id DESC LIMIT $%d`, len(args))
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Attempt, 0)
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const selectAttempt = `SELECT id,image,runtime,script,timeout_seconds,state,created_at,started_at,finished_at,COALESCE(runner_id,''),fencing_token,attempt_number,exit_code,logs,error,effective_limits,observed_usage FROM execution_attempts`

func scanAttempt(row pgx.Row) (Attempt, error) {
	var a Attempt
	err := row.Scan(&a.ID, &a.Image, &a.Runtime, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.StartedAt, &a.FinishedAt, &a.RunnerID, &a.FencingToken, &a.AttemptNumber, &a.ExitCode, &a.Logs, &a.Error, &a.EffectiveLimits, &a.ObservedUsage)
	return a, err
}

func (s *Store) Claim(ctx context.Context, runner string, lease time.Duration) (Attempt, error) {
	return s.ClaimSecure(ctx, runner, lease, nil, false)
}

// ClaimSecure claims work and decrypts only its pinned task secrets when the
// caller has an authenticated TLS transport. Secret values stay out of the
// Attempt's JSON representation.
func (s *Store) ClaimSecure(ctx context.Context, runner string, lease time.Duration, secretKey []byte, allowSecretDelivery bool) (Attempt, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Attempt{}, err
	}
	defer tx.Rollback(ctx)
	// Serialize claims in PostgreSQL so concurrent Runner processes cannot pass
	// host admission checks against the same stale observation.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927104884)`); err != nil {
		return Attempt{}, err
	}
	maxConcurrent := s.MaxConcurrentTasks
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	if maxConcurrent > 128 {
		maxConcurrent = 128
	}
	// An expired lease cannot prove whether external side effects occurred. Mark
	// it unknown for explicit reconciliation instead of silently replaying it.
	candidateRows, err := tx.Query(ctx, `SELECT e.id,task.workflow_run_id FROM execution_attempts e
		LEFT JOIN workflow_task_runs task ON task.id=e.workflow_task_run_id
		WHERE e.state IN ('running','cancel_requested') AND e.lease_until < clock_timestamp()
		ORDER BY e.lease_until,e.id LIMIT 32`)
	if err != nil {
		return Attempt{}, err
	}
	type staleCandidate struct {
		id    uuid.UUID
		runID uuid.NullUUID
	}
	candidates := make([]staleCandidate, 0)
	for candidateRows.Next() {
		var item staleCandidate
		if err := candidateRows.Scan(&item.id, &item.runID); err != nil {
			candidateRows.Close()
			return Attempt{}, err
		}
		candidates = append(candidates, item)
	}
	if err := candidateRows.Err(); err != nil {
		candidateRows.Close()
		return Attempt{}, err
	}
	candidateRows.Close()
	// Completion locks the workflow row before its attempt. Lock candidate
	// parents in stable order before stale attempts to keep recovery consistent.
	runIDs := make([]uuid.UUID, 0)
	seenRuns := make(map[uuid.UUID]struct{})
	for _, item := range candidates {
		if item.runID.Valid {
			if _, ok := seenRuns[item.runID.UUID]; !ok {
				seenRuns[item.runID.UUID] = struct{}{}
				runIDs = append(runIDs, item.runID.UUID)
			}
		}
	}
	sort.Slice(runIDs, func(i, j int) bool { return runIDs[i].String() < runIDs[j].String() })
	for _, runID := range runIDs {
		var lockedID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT id FROM workflow_runs WHERE id=$1 FOR UPDATE`, runID).Scan(&lockedID); err != nil {
			return Attempt{}, err
		}
	}
	staleIDs := make([]uuid.UUID, len(candidates))
	for i, item := range candidates {
		staleIDs[i] = item.id
	}
	type staleAttempt struct {
		id     uuid.UUID
		taskID uuid.NullUUID
		state  string
	}
	stale := make([]staleAttempt, 0)
	if len(staleIDs) > 0 {
		staleRows, err := tx.Query(ctx, `SELECT id,workflow_task_run_id,state FROM execution_attempts
			WHERE id=ANY($1::uuid[]) AND state IN ('running','cancel_requested') AND lease_until < clock_timestamp()
			ORDER BY lease_until,id FOR UPDATE SKIP LOCKED`, staleIDs)
		if err != nil {
			return Attempt{}, err
		}
		for staleRows.Next() {
			var item staleAttempt
			if err := staleRows.Scan(&item.id, &item.taskID, &item.state); err != nil {
				staleRows.Close()
				return Attempt{}, err
			}
			stale = append(stale, item)
		}
		if err := staleRows.Err(); err != nil {
			staleRows.Close()
			return Attempt{}, err
		}
		staleRows.Close()
	}
	for _, item := range stale {
		message := "lease expired; outcome requires reconciliation"
		if item.state == "cancel_requested" {
			message = "cancellation was requested but the Runner lease expired before termination was confirmed; outcome requires reconciliation"
		}
		if _, err := tx.Exec(ctx, `UPDATE execution_attempts SET state='unknown',error=$2,finished_at=clock_timestamp(),lease_until=NULL WHERE id=$1 AND state IN ('running','cancel_requested')`, item.id, message); err != nil {
			return Attempt{}, err
		}
		if item.taskID.Valid {
			if err := completeWorkflowTaskTx(ctx, tx, item.taskID.UUID, "unknown", nil, "", message); err != nil {
				return Attempt{}, err
			}
		}
	}
	var a Attempt
	limits := resource.DefaultTaskLimits()
	limitsJSON, err := json.Marshal(limits)
	if err != nil {
		return Attempt{}, err
	}
	err = tx.QueryRow(ctx, `WITH candidate AS (
		SELECT id FROM execution_attempts
		WHERE state='queued'
		AND ($4 OR workflow_task_run_id IS NULL OR NOT EXISTS (SELECT 1 FROM workflow_task_runs st WHERE st.id=execution_attempts.workflow_task_run_id AND st.secret_refs <> '{}'::jsonb))
		AND (SELECT count(*) FROM execution_attempts WHERE state IN ('running','cancel_requested')) < $3
		ORDER BY created_at,id FOR UPDATE SKIP LOCKED LIMIT 1
	), claimed AS (
		UPDATE execution_attempts AS e SET state='running',runner_id=$1,
			lease_until=clock_timestamp()+$2::interval,fencing_token=fencing_token+1,
			attempt_number=attempt_number+1,started_at=COALESCE(started_at,clock_timestamp()),effective_limits=$5::jsonb,
			runtime=COALESCE((SELECT sv.runtime FROM workflow_task_runs task_run JOIN script_versions sv ON sv.id=task_run.script_version_id WHERE task_run.id=e.workflow_task_run_id),e.runtime)
		FROM candidate c WHERE e.id=c.id
		RETURNING e.*
	)
	SELECT c.id,COALESCE(sv.image,c.image),c.runtime,COALESCE(sv.source,c.script),COALESCE(wtr.timeout_seconds,c.timeout_seconds),
		c.state,c.created_at,c.started_at,c.finished_at,c.runner_id,c.fencing_token,c.attempt_number,c.exit_code,c.logs,c.error,
		COALESCE(wtr.id,'00000000-0000-0000-0000-000000000000'::uuid),COALESCE(wtr.input_snapshot,c.input_snapshot),COALESCE(sv.outputs,c.output_schema),c.effective_limits,
		COALESCE(rpv.source_filename,''),COALESCE(rpv.executable,''),COALESCE(rpv.arguments,'[]'::jsonb),COALESCE(rpv.contract_version,'')
	FROM claimed c
	LEFT JOIN workflow_task_runs wtr ON wtr.id=c.workflow_task_run_id
		LEFT JOIN script_versions sv ON sv.id=wtr.script_version_id
		LEFT JOIN runtime_profile_versions rpv ON rpv.id=COALESCE(sv.runtime_profile_version_id,c.runtime_profile_version_id)`, runner, lease.String(), maxConcurrent, allowSecretDelivery, limitsJSON).
		Scan(&a.ID, &a.Image, &a.Runtime, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.StartedAt, &a.FinishedAt, &a.RunnerID, &a.FencingToken, &a.AttemptNumber, &a.ExitCode, &a.Logs, &a.Error, &a.WorkflowTaskRunID, &a.InputSnapshot, &a.OutputSchema, &a.EffectiveLimits, &a.RuntimeSourceFilename, &a.RuntimeExecutable, &a.RuntimeArguments, &a.RuntimeContract)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			var hasQueuedSecretWork bool
			if !allowSecretDelivery {
				if checkErr := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM execution_attempts e JOIN workflow_task_runs t ON t.id=e.workflow_task_run_id WHERE e.state='queued' AND t.secret_refs <> '{}'::jsonb AND (SELECT count(*) FROM execution_attempts WHERE state IN ('running','cancel_requested')) < $1)`, maxConcurrent).Scan(&hasQueuedSecretWork); checkErr != nil {
					return Attempt{}, checkErr
				}
			}
			if len(stale) > 0 {
				if commitErr := tx.Commit(ctx); commitErr != nil {
					return Attempt{}, commitErr
				}
			} else if !hasQueuedSecretWork {
				return Attempt{}, err
			}
			if hasQueuedSecretWork {
				return Attempt{}, ErrSecretTransport
			}
		}
		return Attempt{}, err
	}
	if a.WorkflowTaskRunID != uuid.Nil {
		var workspace uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT workspace_id FROM workflow_task_runs WHERE id=$1`, a.WorkflowTaskRunID).Scan(&workspace); err != nil {
			return Attempt{}, err
		}
		a.SecretValues, err = s.resolveAttemptSecretValuesTx(ctx, tx, workspace, a.WorkflowTaskRunID, secretKey)
		if err != nil {
			return Attempt{}, err
		}
		tag, err := tx.Exec(ctx, `UPDATE workflow_task_runs SET state='running',started_at=COALESCE(started_at,clock_timestamp()) WHERE id=$1 AND state IN ('queued','running')`, a.WorkflowTaskRunID)
		if err != nil {
			return Attempt{}, err
		}
		if tag.RowsAffected() != 1 {
			return Attempt{}, fmt.Errorf("workflow task run is not eligible for claim: %s", a.WorkflowTaskRunID)
		}
		if _, err := tx.Exec(ctx, `UPDATE workflow_runs SET state='running',started_at=COALESCE(started_at,clock_timestamp()) WHERE id=(SELECT workflow_run_id FROM workflow_task_runs WHERE id=$1) AND state IN ('queued','running')`, a.WorkflowTaskRunID); err != nil {
			return Attempt{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Attempt{}, err
	}
	return a, nil
}

func (s *Store) Heartbeat(ctx context.Context, id uuid.UUID, runner string, fence int64, lease time.Duration) (bool, error) {
	var cancelRequested bool
	err := s.Pool.QueryRow(ctx, `UPDATE execution_attempts SET lease_until=clock_timestamp()+$4::interval WHERE id=$1 AND state IN ('running','cancel_requested') AND runner_id=$2 AND fencing_token=$3 AND lease_until >= clock_timestamp() RETURNING state='cancel_requested'`, id, runner, fence, lease.String()).Scan(&cancelRequested)
	if IsNoRows(err) {
		return false, ErrNotOwned
	}
	return cancelRequested, err
}

// RequestCancel makes queued work terminal immediately and asks a running
// Runner to terminate at its next ownership heartbeat. It never treats a
// request as evidence that a running container has stopped.
func (s *Store) RequestCancel(ctx context.Context, id, actor uuid.UUID) (string, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(716927104884)`); err != nil {
		return "", err
	}
	var workflowRunID uuid.NullUUID
	lookup := `SELECT task.workflow_run_id FROM execution_attempts attempt LEFT JOIN workflow_task_runs task ON task.id=attempt.workflow_task_run_id WHERE attempt.id=$1`
	lookupArgs := []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		lookup += ` AND attempt.workspace_id=$2`
		lookupArgs = append(lookupArgs, workspace)
	}
	if err := tx.QueryRow(ctx, lookup, lookupArgs...).Scan(&workflowRunID); err != nil {
		return "", err
	}
	if workflowRunID.Valid {
		if err := tx.QueryRow(ctx, `SELECT id FROM workflow_runs WHERE id=$1 FOR UPDATE`, workflowRunID.UUID).Scan(&workflowRunID.UUID); err != nil {
			return "", err
		}
	}
	var state string
	var taskID uuid.NullUUID
	lock := `SELECT state,workflow_task_run_id FROM execution_attempts WHERE id=$1`
	lockArgs := []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		lock += ` AND workspace_id=$2`
		lockArgs = append(lockArgs, workspace)
	}
	err = tx.QueryRow(ctx, lock+` FOR UPDATE`, lockArgs...).Scan(&state, &taskID)
	if err != nil {
		return "", err
	}
	switch state {
	case "queued":
		if _, err = tx.Exec(ctx, `UPDATE execution_attempts SET state='cancelled',error='cancelled before execution',finished_at=clock_timestamp() WHERE id=$1 AND state='queued'`, id); err != nil {
			return "", err
		}
		if err = insertAudit(ctx, tx, actor, "execution.cancelled", "execution_attempt", id.String(), map[string]string{"state": "queued"}); err != nil {
			return "", err
		}
		if taskID.Valid {
			if err = completeWorkflowTaskTx(ctx, tx, taskID.UUID, "cancelled", nil, "", "cancelled before execution"); err != nil {
				return "", err
			}
		}
		state = "cancelled"
	case "running":
		if _, err = tx.Exec(ctx, `UPDATE execution_attempts SET state='cancel_requested' WHERE id=$1 AND state='running'`, id); err != nil {
			return "", err
		}
		if err = insertAudit(ctx, tx, actor, "execution.cancel_requested", "execution_attempt", id.String(), map[string]string{"state": "running"}); err != nil {
			return "", err
		}
		if taskID.Valid {
			if _, err = tx.Exec(ctx, `UPDATE workflow_task_runs SET state='cancel_requested' WHERE id=$1 AND state='running'`, taskID.UUID); err != nil {
				return "", err
			}
		}
		state = "cancel_requested"
	case "cancel_requested":
		// Idempotent request while Runner is still working through termination.
	default:
		return state, ErrNotCancelable
	}
	if err = tx.Commit(ctx); err != nil {
		return "", err
	}
	return state, nil
}

func (s *Store) OwnsLiveLease(ctx context.Context, id uuid.UUID, runner string, fence int64) (bool, error) {
	var valid bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM execution_attempts WHERE id=$1 AND state IN ('running','cancel_requested') AND runner_id=$2 AND fencing_token=$3 AND lease_until >= clock_timestamp())`, id, runner, fence).Scan(&valid)
	return valid, err
}

func (s *Store) Complete(ctx context.Context, id uuid.UUID, runner string, fence int64, state string, exitCode *int, logs, msg string, maxLog int) error {
	return s.CompleteWithOutputs(ctx, id, runner, fence, state, exitCode, logs, msg, json.RawMessage(`{}`), maxLog)
}

func (s *Store) CompleteWithOutputs(ctx context.Context, id uuid.UUID, runner string, fence int64, state string, exitCode *int, logs, msg string, outputs json.RawMessage, maxLog int) error {
	return s.CompleteWithUsage(ctx, id, runner, fence, state, exitCode, logs, msg, outputs, nil, maxLog)
}

func (s *Store) CompleteWithUsage(ctx context.Context, id uuid.UUID, runner string, fence int64, state string, exitCode *int, logs, msg string, outputs json.RawMessage, usage *resource.ObservedUsage, maxLog int) error {
	logs = sanitizeText(logs, maxLog)
	msg = sanitizeText(msg, 2048)
	if usage != nil && !usage.Validate() {
		return ErrInvalidObservedUsage
	}
	var usageJSON any
	if usage != nil {
		usageJSON = usage
	}
	var expectedUsage json.RawMessage
	if usage != nil {
		expectedUsage, _ = json.Marshal(usage)
	}
	if len(outputs) == 0 {
		outputs = json.RawMessage(`{}`)
	}
	if len(outputs) > 64*1024 || !json.Valid(outputs) {
		return fmt.Errorf("%w: JSON must be valid and within 64 KiB", ErrInvalidTaskOutput)
	}
	if state != "succeeded" {
		outputs = json.RawMessage(`{}`)
	}
	if !ValidateTerminal(state) {
		return fmt.Errorf("invalid terminal attempt state %q", state)
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var workflowRunID uuid.NullUUID
	if err := tx.QueryRow(ctx, `SELECT task.workflow_run_id FROM execution_attempts attempt LEFT JOIN workflow_task_runs task ON task.id=attempt.workflow_task_run_id WHERE attempt.id=$1`, id).Scan(&workflowRunID); err != nil {
		return err
	}
	if workflowRunID.Valid {
		if err := tx.QueryRow(ctx, `SELECT id FROM workflow_runs WHERE id=$1 FOR UPDATE`, workflowRunID.UUID).Scan(&workflowRunID.UUID); err != nil {
			return err
		}
	}
	var a Attempt
	var taskID uuid.NullUUID
	var leaseValid bool
	err = tx.QueryRow(ctx, `SELECT id,image,script,timeout_seconds,state,created_at,started_at,finished_at,COALESCE(runner_id,''),fencing_token,attempt_number,exit_code,logs,error,
		workflow_task_run_id,COALESCE(lease_until >= clock_timestamp(),false)
		FROM execution_attempts WHERE id=$1 FOR UPDATE`, id).
		Scan(&a.ID, &a.Image, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.StartedAt, &a.FinishedAt, &a.RunnerID, &a.FencingToken, &a.AttemptNumber, &a.ExitCode, &a.Logs, &a.Error, &taskID, &leaseValid)
	if err != nil {
		return err
	}
	sameExit := a.ExitCode == nil && exitCode == nil || a.ExitCode != nil && exitCode != nil && *a.ExitCode == *exitCode
	if a.State == state && a.RunnerID == runner && a.FencingToken == fence && sameExit && a.Logs == logs && a.Error == msg {
		var existingUsage json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT observed_usage FROM execution_attempts WHERE id=$1`, id).Scan(&existingUsage); err != nil {
			return err
		}
		if usage == nil && len(existingUsage) > 0 || usage != nil && !jsonRawEqual(existingUsage, expectedUsage) {
			return ErrInvalidObservedUsage
		}
		if state == "succeeded" {
			if err := validateTaskOutputsTx(ctx, tx, id, outputs); err != nil {
				return err
			}
			var existing json.RawMessage
			if err := tx.QueryRow(ctx, `SELECT output_snapshot FROM execution_attempts WHERE id=$1`, id).Scan(&existing); err != nil {
				return err
			}
			if !jsonRawEqual(existing, outputs) {
				return fmt.Errorf("%w: idempotent completion changed output values", ErrInvalidTaskOutput)
			}
			if taskID.Valid {
				if err := tx.QueryRow(ctx, `SELECT output_snapshot FROM workflow_task_runs WHERE id=$1`, taskID.UUID).Scan(&existing); err != nil {
					return err
				}
				if !jsonRawEqual(existing, outputs) {
					return fmt.Errorf("%w: idempotent completion changed output values", ErrInvalidTaskOutput)
				}
			}
		}
		return tx.Commit(ctx)
	}
	validState := a.State == "running" || a.State == "cancel_requested"
	if !validState || (state == "cancelled" && a.State != "cancel_requested") || a.RunnerID != runner || a.FencingToken != fence || (!leaseValid && state != "unknown") {
		return ErrNotOwned
	}
	if state == "succeeded" {
		if err := validateTaskOutputsTx(ctx, tx, id, outputs); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE execution_attempts SET state=$4,exit_code=$5,logs=$6,error=$7,finished_at=clock_timestamp(),lease_until=NULL,output_snapshot=$8::jsonb,observed_usage=$9::jsonb
		WHERE id=$1 AND state IN ('running','cancel_requested') AND runner_id=$2 AND fencing_token=$3`, id, runner, fence, state, exitCode, logs, msg, outputs, usageJSON)
	if err != nil {
		return err
	}
	if taskID.Valid {
		if err := completeWorkflowTaskWithOutputsTx(ctx, tx, taskID.UUID, state, exitCode, logs, msg, outputs); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func validateTaskOutputsTx(ctx context.Context, tx pgx.Tx, attemptID uuid.UUID, outputs json.RawMessage) error {
	var schema json.RawMessage
	err := tx.QueryRow(ctx, `SELECT COALESCE(sv.outputs,e.output_schema) FROM execution_attempts e
		LEFT JOIN workflow_task_runs task ON task.id=e.workflow_task_run_id
		LEFT JOIN script_versions sv ON sv.id=task.script_version_id WHERE e.id=$1`, attemptID).Scan(&schema)
	if errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err != nil {
		return err
	}
	if err := workflow.ValidateValues(outputs, schema); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidTaskOutput, err)
	}
	return nil
}

func jsonRawEqual(left, right json.RawMessage) bool {
	var a, b any
	if json.Unmarshal(left, &a) != nil || json.Unmarshal(right, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

func ValidateTerminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "timed_out" || state == "unknown" || state == "cancelled"
}
func (a Attempt) String() string { return fmt.Sprintf("%s (%s)", a.ID, a.State) }

func sanitizeText(v string, max int) string {
	v = strings.ToValidUTF8(v, "�")
	v = strings.ReplaceAll(v, "\x00", "�")
	if max > 0 && len(v) > max {
		v = v[:max]
		for !utf8.ValidString(v) {
			v = v[:len(v)-1]
		}
	}
	return v
}
