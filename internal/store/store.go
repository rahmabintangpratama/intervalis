package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed [0-9][0-9][0-9]_*.sql
var migrationFiles embed.FS

var ErrNotOwned = errors.New("attempt ownership lost")

type Attempt struct {
	ID                uuid.UUID  `json:"id"`
	Image             string     `json:"image"`
	Runtime           string     `json:"runtime"`
	Script            string     `json:"script"`
	TimeoutSeconds    int        `json:"timeout_seconds"`
	State             string     `json:"state"`
	CreatedAt         time.Time  `json:"created_at"`
	StartedAt         *time.Time `json:"started_at,omitempty"`
	FinishedAt        *time.Time `json:"finished_at,omitempty"`
	RunnerID          string     `json:"runner_id,omitempty"`
	FencingToken      int64      `json:"fencing_token"`
	AttemptNumber     int        `json:"attempt_number"`
	ExitCode          *int       `json:"exit_code,omitempty"`
	Logs              string     `json:"logs"`
	Error             string     `json:"error,omitempty"`
	WorkflowTaskRunID uuid.UUID  `json:"-"`
}

type Store struct {
	Pool               *pgxpool.Pool
	MaxConcurrentTasks int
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
	return &Store{Pool: p, MaxConcurrentTasks: 1}, nil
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
	err := s.Pool.QueryRow(ctx, `INSERT INTO execution_attempts(image,script,timeout_seconds,state) VALUES($1,$2,$3,'queued') RETURNING id,image,script,timeout_seconds,state,created_at,fencing_token,attempt_number,logs`, image, script, timeout).
		Scan(&a.ID, &a.Image, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.FencingToken, &a.AttemptNumber, &a.Logs)
	return a, err
}

func (s *Store) Get(ctx context.Context, id uuid.UUID) (Attempt, error) {
	return scanAttempt(s.Pool.QueryRow(ctx, selectAttempt+` WHERE id=$1`, id))
}

func (s *Store) List(ctx context.Context, limit int, before *Cursor) ([]Attempt, error) {
	query := selectAttempt + ` ORDER BY created_at DESC,id DESC LIMIT $1`
	args := []any{limit}
	if before != nil {
		query = selectAttempt + ` WHERE (created_at,id)<($2,$3) ORDER BY created_at DESC,id DESC LIMIT $1`
		args = append(args, before.CreatedAt, before.ID)
	}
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

const selectAttempt = `SELECT id,image,runtime,script,timeout_seconds,state,created_at,started_at,finished_at,COALESCE(runner_id,''),fencing_token,attempt_number,exit_code,logs,error FROM execution_attempts`

func scanAttempt(row pgx.Row) (Attempt, error) {
	var a Attempt
	err := row.Scan(&a.ID, &a.Image, &a.Runtime, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.StartedAt, &a.FinishedAt, &a.RunnerID, &a.FencingToken, &a.AttemptNumber, &a.ExitCode, &a.Logs, &a.Error)
	return a, err
}

func (s *Store) Claim(ctx context.Context, runner string, lease time.Duration) (Attempt, error) {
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
	staleRows, err := tx.Query(ctx, `SELECT id,workflow_task_run_id FROM execution_attempts
		WHERE state='running' AND lease_until < clock_timestamp()
		ORDER BY lease_until,id FOR UPDATE SKIP LOCKED LIMIT 32`)
	if err != nil {
		return Attempt{}, err
	}
	type staleAttempt struct {
		id     uuid.UUID
		taskID uuid.NullUUID
	}
	stale := make([]staleAttempt, 0)
	for staleRows.Next() {
		var item staleAttempt
		if err := staleRows.Scan(&item.id, &item.taskID); err != nil {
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
	for _, item := range stale {
		if _, err := tx.Exec(ctx, `UPDATE execution_attempts SET state='unknown',error='lease expired; outcome requires reconciliation',finished_at=clock_timestamp(),lease_until=NULL WHERE id=$1 AND state='running'`, item.id); err != nil {
			return Attempt{}, err
		}
		if item.taskID.Valid {
			if err := completeWorkflowTaskTx(ctx, tx, item.taskID.UUID, "unknown", nil, "", "lease expired; outcome requires reconciliation"); err != nil {
				return Attempt{}, err
			}
		}
	}
	var a Attempt
	err = tx.QueryRow(ctx, `WITH candidate AS (
		SELECT id FROM execution_attempts
		WHERE state='queued'
		AND (SELECT count(*) FROM execution_attempts WHERE state='running') < $3
		ORDER BY created_at,id FOR UPDATE SKIP LOCKED LIMIT 1
	), claimed AS (
		UPDATE execution_attempts AS e SET state='running',runner_id=$1,
			lease_until=clock_timestamp()+$2::interval,fencing_token=fencing_token+1,
			attempt_number=attempt_number+1,started_at=COALESCE(started_at,clock_timestamp()),
			runtime=COALESCE((SELECT sv.runtime FROM workflow_task_runs task_run JOIN script_versions sv ON sv.id=task_run.script_version_id WHERE task_run.id=e.workflow_task_run_id),e.runtime)
		FROM candidate c WHERE e.id=c.id
		RETURNING e.*
	)
	SELECT c.id,COALESCE(sv.image,c.image),c.runtime,COALESCE(sv.source,c.script),COALESCE(wtr.timeout_seconds,c.timeout_seconds),
		c.state,c.created_at,c.started_at,c.finished_at,c.runner_id,c.fencing_token,c.attempt_number,c.exit_code,c.logs,c.error,
		COALESCE(wtr.id,'00000000-0000-0000-0000-000000000000'::uuid)
	FROM claimed c
	LEFT JOIN workflow_task_runs wtr ON wtr.id=c.workflow_task_run_id
	LEFT JOIN script_versions sv ON sv.id=wtr.script_version_id`, runner, lease.String(), maxConcurrent).
		Scan(&a.ID, &a.Image, &a.Runtime, &a.Script, &a.TimeoutSeconds, &a.State, &a.CreatedAt, &a.StartedAt, &a.FinishedAt, &a.RunnerID, &a.FencingToken, &a.AttemptNumber, &a.ExitCode, &a.Logs, &a.Error, &a.WorkflowTaskRunID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) && len(stale) > 0 {
			if commitErr := tx.Commit(ctx); commitErr != nil {
				return Attempt{}, commitErr
			}
		}
		return Attempt{}, err
	}
	if a.WorkflowTaskRunID != uuid.Nil {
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

func (s *Store) Heartbeat(ctx context.Context, id uuid.UUID, runner string, fence int64, lease time.Duration) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE execution_attempts SET lease_until=clock_timestamp()+$4::interval WHERE id=$1 AND state='running' AND runner_id=$2 AND fencing_token=$3 AND lease_until >= clock_timestamp()`, id, runner, fence, lease.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotOwned
	}
	return nil
}

func (s *Store) OwnsLiveLease(ctx context.Context, id uuid.UUID, runner string, fence int64) (bool, error) {
	var valid bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM execution_attempts WHERE id=$1 AND state='running' AND runner_id=$2 AND fencing_token=$3 AND lease_until >= clock_timestamp())`, id, runner, fence).Scan(&valid)
	return valid, err
}

func (s *Store) Complete(ctx context.Context, id uuid.UUID, runner string, fence int64, state string, exitCode *int, logs, msg string, maxLog int) error {
	logs = sanitizeText(logs, maxLog)
	msg = sanitizeText(msg, 2048)
	if !ValidateTerminal(state) {
		return fmt.Errorf("invalid terminal attempt state %q", state)
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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
		return tx.Commit(ctx)
	}
	if a.State != "running" || a.RunnerID != runner || a.FencingToken != fence || (!leaseValid && state != "unknown") {
		return ErrNotOwned
	}
	_, err = tx.Exec(ctx, `UPDATE execution_attempts SET state=$4,exit_code=$5,logs=$6,error=$7,finished_at=clock_timestamp(),lease_until=NULL
		WHERE id=$1 AND state='running' AND runner_id=$2 AND fencing_token=$3`, id, runner, fence, state, exitCode, logs, msg)
	if err != nil {
		return err
	}
	if taskID.Valid {
		if err := completeWorkflowTaskTx(ctx, tx, taskID.UUID, state, exitCode, logs, msg); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
func ValidateTerminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "timed_out" || state == "unknown"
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
