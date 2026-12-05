package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/auth"
	"github.com/jackc/pgx/v5"
)

var ErrRunnerNotFound = errors.New("runner not found")
var ErrRunnerDisabled = errors.New("runner is disabled")

type Runner struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Enabled    bool       `json:"enabled"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

type RunnerResourceStatus struct {
	RunnerID                 string    `json:"runner_id"`
	Profile                  string    `json:"profile"`
	Telemetry                string    `json:"telemetry"`
	StorageTelemetry         string    `json:"storage_telemetry"`
	WaitReason               string    `json:"wait_reason"`
	EffectiveMemoryFreeBytes int64     `json:"effective_memory_free_bytes"`
	EffectiveCPUCores        float64   `json:"effective_cpu_cores"`
	DockerRootFreeBytes      int64     `json:"docker_root_free_bytes"`
	MinimumDockerFreeBytes   int64     `json:"minimum_docker_free_bytes"`
	UpdatedAt                time.Time `json:"updated_at"`
}

type RunnerAdminItem struct {
	Runner
	ResourceStatus *RunnerResourceStatus `json:"resource_status,omitempty"`
	StatusStale    bool                  `json:"status_stale"`
}

// CreateRunner creates a bearer token once and persists only its SHA-256 hash.
// The caller must deliver the returned token to the operator exactly once.
func (s *Store) CreateRunner(ctx context.Context, actor uuid.UUID, runnerID, name string) (Runner, string, error) {
	token, err := auth.NewOpaqueToken()
	if err != nil {
		return Runner{}, "", err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Runner{}, "", err
	}
	defer tx.Rollback(ctx)
	var runner Runner
	err = tx.QueryRow(ctx, `INSERT INTO intervalis_runners(runner_id,name,token_hash,created_by)
		VALUES($1,$2,$3,$4) RETURNING runner_id,name,enabled,created_at,updated_at,last_seen_at,revoked_at`,
		runnerID, strings.TrimSpace(name), auth.HashToken(token), actor).
		Scan(&runner.ID, &runner.Name, &runner.Enabled, &runner.CreatedAt, &runner.UpdatedAt, &runner.LastSeenAt, &runner.RevokedAt)
	if err != nil {
		return Runner{}, "", err
	}
	if err = insertAudit(ctx, tx, actor, "runner.created", "runner", runner.ID, map[string]string{"name": runner.Name}); err != nil {
		return Runner{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return Runner{}, "", err
	}
	return runner, token, nil
}

// AuthenticateRunner consumes a hash of a presented token and binds it to one
// enabled registered identity. It never returns credential material.
func (s *Store) AuthenticateRunner(ctx context.Context, tokenHash string) (string, error) {
	var runnerID string
	err := s.Pool.QueryRow(ctx, `UPDATE intervalis_runners SET last_seen_at=clock_timestamp(),updated_at=clock_timestamp()
		WHERE token_hash=$1 AND enabled RETURNING runner_id`, tokenHash).Scan(&runnerID)
	if err == pgx.ErrNoRows {
		return "", ErrRunnerNotFound
	}
	return runnerID, err
}

func (s *Store) ListRunners(ctx context.Context) ([]RunnerAdminItem, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.runner_id,r.name,r.enabled,r.created_at,r.updated_at,r.last_seen_at,r.revoked_at,
		s.runner_id,s.profile,s.telemetry,s.storage_telemetry,s.wait_reason,s.effective_memory_free_bytes,s.effective_cpu_cores,
		s.docker_root_free_bytes,s.minimum_docker_free_bytes,s.updated_at
		FROM intervalis_runners r LEFT JOIN intervalis_runner_resource_status s ON s.runner_id=r.runner_id
		ORDER BY lower(r.name),r.runner_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]RunnerAdminItem, 0)
	for rows.Next() {
		var item RunnerAdminItem
		var statusRunnerID, profile, telemetry, storageTelemetry, waitReason *string
		var memory *int64
		var cpu *float64
		var dockerFree, dockerReserve *int64
		var statusUpdated *time.Time
		if err := rows.Scan(&item.ID, &item.Name, &item.Enabled, &item.CreatedAt, &item.UpdatedAt, &item.LastSeenAt, &item.RevokedAt,
			&statusRunnerID, &profile, &telemetry, &storageTelemetry, &waitReason, &memory, &cpu, &dockerFree, &dockerReserve, &statusUpdated); err != nil {
			return nil, err
		}
		if statusRunnerID != nil {
			item.ResourceStatus = &RunnerResourceStatus{
				RunnerID: *statusRunnerID, Profile: *profile, Telemetry: *telemetry, StorageTelemetry: *storageTelemetry, WaitReason: *waitReason,
				EffectiveMemoryFreeBytes: *memory, EffectiveCPUCores: *cpu, DockerRootFreeBytes: *dockerFree,
				MinimumDockerFreeBytes: *dockerReserve, UpdatedAt: *statusUpdated,
			}
			item.StatusStale = time.Since(*statusUpdated) > 30*time.Second
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) RevokeRunner(ctx context.Context, actor uuid.UUID, runnerID string) (Runner, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Runner{}, err
	}
	defer tx.Rollback(ctx)
	var runner Runner
	err = tx.QueryRow(ctx, `SELECT runner_id,name,enabled,created_at,updated_at,last_seen_at,revoked_at
		FROM intervalis_runners WHERE runner_id=$1 FOR UPDATE`, runnerID).
		Scan(&runner.ID, &runner.Name, &runner.Enabled, &runner.CreatedAt, &runner.UpdatedAt, &runner.LastSeenAt, &runner.RevokedAt)
	if err == pgx.ErrNoRows {
		return Runner{}, ErrRunnerNotFound
	}
	if err != nil {
		return Runner{}, err
	}
	if !runner.Enabled {
		if err = tx.Commit(ctx); err != nil {
			return Runner{}, err
		}
		return runner, nil
	}
	err = tx.QueryRow(ctx, `UPDATE intervalis_runners SET enabled=false,revoked_at=clock_timestamp(),updated_at=clock_timestamp()
		WHERE runner_id=$1 RETURNING runner_id,name,enabled,created_at,updated_at,last_seen_at,revoked_at`, runnerID).
		Scan(&runner.ID, &runner.Name, &runner.Enabled, &runner.CreatedAt, &runner.UpdatedAt, &runner.LastSeenAt, &runner.RevokedAt)
	if err != nil {
		return Runner{}, err
	}
	if err = insertAudit(ctx, tx, actor, "runner.revoked", "runner", runner.ID, map[string]string{"name": runner.Name}); err != nil {
		return Runner{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Runner{}, err
	}
	return runner, nil
}

func (s *Store) RotateRunnerToken(ctx context.Context, actor uuid.UUID, runnerID string) (Runner, string, error) {
	token, err := auth.NewOpaqueToken()
	if err != nil {
		return Runner{}, "", err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Runner{}, "", err
	}
	defer tx.Rollback(ctx)
	var enabled bool
	err = tx.QueryRow(ctx, `SELECT enabled FROM intervalis_runners WHERE runner_id=$1 FOR UPDATE`, runnerID).Scan(&enabled)
	if err == pgx.ErrNoRows {
		return Runner{}, "", ErrRunnerNotFound
	}
	if err != nil {
		return Runner{}, "", err
	}
	if !enabled {
		return Runner{}, "", ErrRunnerDisabled
	}
	var runner Runner
	err = tx.QueryRow(ctx, `UPDATE intervalis_runners SET token_hash=$2,updated_at=clock_timestamp()
		WHERE runner_id=$1 RETURNING runner_id,name,enabled,created_at,updated_at,last_seen_at,revoked_at`, runnerID, auth.HashToken(token)).
		Scan(&runner.ID, &runner.Name, &runner.Enabled, &runner.CreatedAt, &runner.UpdatedAt, &runner.LastSeenAt, &runner.RevokedAt)
	if err == pgx.ErrNoRows {
		return Runner{}, "", ErrRunnerNotFound
	}
	if err != nil {
		return Runner{}, "", err
	}
	if err = insertAudit(ctx, tx, actor, "runner.token_rotated", "runner", runner.ID, map[string]string{"name": runner.Name}); err != nil {
		return Runner{}, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return Runner{}, "", err
	}
	return runner, token, nil
}

func (s *Store) RecordRunnerResourceStatus(ctx context.Context, status RunnerResourceStatus) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO intervalis_runner_resource_status(runner_id,profile,telemetry,storage_telemetry,wait_reason,effective_memory_free_bytes,effective_cpu_cores,docker_root_free_bytes,minimum_docker_free_bytes,updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (runner_id) DO UPDATE SET profile=EXCLUDED.profile,telemetry=EXCLUDED.telemetry,storage_telemetry=EXCLUDED.storage_telemetry,wait_reason=EXCLUDED.wait_reason,
		effective_memory_free_bytes=EXCLUDED.effective_memory_free_bytes,effective_cpu_cores=EXCLUDED.effective_cpu_cores,
		docker_root_free_bytes=EXCLUDED.docker_root_free_bytes,minimum_docker_free_bytes=EXCLUDED.minimum_docker_free_bytes,updated_at=EXCLUDED.updated_at`,
		status.RunnerID, status.Profile, status.Telemetry, status.StorageTelemetry, status.WaitReason, status.EffectiveMemoryFreeBytes,
		status.EffectiveCPUCores, status.DockerRootFreeBytes, status.MinimumDockerFreeBytes, status.UpdatedAt)
	return err
}

func (s *Store) LatestRunnerResourceStatus(ctx context.Context) (RunnerResourceStatus, error) {
	var status RunnerResourceStatus
	err := s.Pool.QueryRow(ctx, `SELECT runner_id,profile,telemetry,storage_telemetry,wait_reason,effective_memory_free_bytes,effective_cpu_cores,docker_root_free_bytes,minimum_docker_free_bytes,updated_at
		FROM intervalis_runner_resource_status ORDER BY updated_at DESC,runner_id LIMIT 1`).
		Scan(&status.RunnerID, &status.Profile, &status.Telemetry, &status.StorageTelemetry, &status.WaitReason,
			&status.EffectiveMemoryFreeBytes, &status.EffectiveCPUCores, &status.DockerRootFreeBytes, &status.MinimumDockerFreeBytes, &status.UpdatedAt)
	return status, err
}
