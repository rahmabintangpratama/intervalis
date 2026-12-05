package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxArtifactBytes int64 = 16 << 20
const MaxArtifactsPerAttempt = 20

var ErrArtifactLimit = errors.New("attempt artifact limit reached")
var ErrArtifactAttemptUnavailable = errors.New("attempt does not accept artifacts")

func (s *Store) ValidateArtifactAttempt(ctx context.Context, attemptID uuid.UUID, runnerID string, fencingToken int64) error {
	var state string
	var currentRunner *string
	var currentFence int64
	err := s.Pool.QueryRow(ctx, `SELECT state,runner_id,fencing_token FROM execution_attempts WHERE id=$1`, attemptID).Scan(&state, &currentRunner, &currentFence)
	if err != nil {
		return err
	}
	if (state != "running" && state != "cancel_requested") || currentRunner == nil || *currentRunner != runnerID || currentFence != fencingToken {
		return ErrArtifactAttemptUnavailable
	}
	return nil
}

type Artifact struct {
	ID          uuid.UUID `json:"id"`
	AttemptID   uuid.UUID `json:"attempt_id"`
	Filename    string    `json:"filename"`
	MediaType   string    `json:"media_type"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"created_at"`
	StorageName string    `json:"-"`
}

// RegisterArtifact inserts only metadata after a file has been safely persisted.
// Ownership is derived from the attempt's task run; the caller cannot select scope.
func (s *Store) RegisterArtifact(ctx context.Context, attemptID uuid.UUID, runnerID string, fencingToken int64, artifact Artifact) (Artifact, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Artifact{}, err
	}
	defer tx.Rollback(ctx)
	var scopeID uuid.UUID
	var state string
	var currentRunner *string
	var currentFence int64
	err = tx.QueryRow(ctx, `SELECT attempt.workspace_id,attempt.state,attempt.runner_id,attempt.fencing_token
		FROM execution_attempts attempt WHERE attempt.id=$1 FOR UPDATE`, attemptID).
		Scan(&scopeID, &state, &currentRunner, &currentFence)
	if err != nil {
		return Artifact{}, err
	}
	if (state != "running" && state != "cancel_requested") || currentRunner == nil || *currentRunner != runnerID || currentFence != fencingToken {
		return Artifact{}, ErrArtifactAttemptUnavailable
	}
	if workspace, scoped := workspaceID(ctx); scoped && workspace != scopeID {
		return Artifact{}, pgx.ErrNoRows
	}
	var count int
	var totalBytes int64
	if err := tx.QueryRow(ctx, `SELECT count(*),COALESCE(sum(size_bytes),0) FROM execution_artifacts WHERE attempt_id=$1`, attemptID).Scan(&count, &totalBytes); err != nil {
		return Artifact{}, err
	}
	if count >= MaxArtifactsPerAttempt || artifact.SizeBytes > MaxArtifactBytes-totalBytes {
		return Artifact{}, ErrArtifactLimit
	}
	if artifact.ID == uuid.Nil {
		artifact.ID = uuid.New()
	}
	artifact.AttemptID = attemptID
	artifact.StorageName = artifact.ID.String()
	err = tx.QueryRow(ctx, `INSERT INTO execution_artifacts(id,workspace_id,attempt_id,filename,media_type,size_bytes,sha256)
		VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING created_at`, artifact.ID, scopeID, attemptID,
		artifact.Filename, artifact.MediaType, artifact.SizeBytes, artifact.SHA256).Scan(&artifact.CreatedAt)
	if err != nil {
		return Artifact{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO intervalis_audit_events(workspace_id,action,target_type,target_id,details) VALUES($1,'artifact.uploaded','artifact',$2,jsonb_build_object('attempt_id',$3::text,'size_bytes',$4::bigint))`, scopeID, artifact.ID.String(), attemptID.String(), artifact.SizeBytes); err != nil {
		return Artifact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

func (s *Store) AuditArtifactDownload(ctx context.Context, actor, attemptID, artifactID uuid.UUID) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	query, args := `SELECT workspace_id FROM execution_artifacts WHERE attempt_id=$1 AND id=$2`, []any{attemptID, artifactID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$3`
		args = append(args, workspace)
	}
	var workspace uuid.UUID
	if err := tx.QueryRow(ctx, query, args...).Scan(&workspace); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO intervalis_audit_events(workspace_id,actor_user_id,action,target_type,target_id,details) VALUES($1,$2,'artifact.downloaded','artifact',$3,jsonb_build_object('attempt_id',$4::text))`, workspace, actor, artifactID.String(), attemptID.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ListAttemptArtifacts(ctx context.Context, attemptID uuid.UUID) ([]Artifact, error) {
	var exists bool
	existsQuery, existsArgs := `SELECT EXISTS(SELECT 1 FROM execution_attempts WHERE id=$1)`, []any{attemptID}
	if workspace, scoped := workspaceID(ctx); scoped {
		existsQuery = `SELECT EXISTS(SELECT 1 FROM execution_attempts WHERE id=$1 AND workspace_id=$2)`
		existsArgs = []any{attemptID, workspace}
	}
	if err := s.Pool.QueryRow(ctx, existsQuery, existsArgs...).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, pgx.ErrNoRows
	}
	query := `SELECT id,attempt_id,filename,media_type,size_bytes,sha256,created_at FROM execution_artifacts WHERE attempt_id=$1`
	args := []any{attemptID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	query += ` ORDER BY created_at,id`
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Artifact, 0)
	for rows.Next() {
		var item Artifact
		if err := rows.Scan(&item.ID, &item.AttemptID, &item.Filename, &item.MediaType, &item.SizeBytes, &item.SHA256, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.StorageName = item.ID.String()
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) GetAttemptArtifact(ctx context.Context, attemptID, artifactID uuid.UUID) (Artifact, error) {
	query := `SELECT id,attempt_id,filename,media_type,size_bytes,sha256,created_at FROM execution_artifacts WHERE attempt_id=$1 AND id=$2`
	args := []any{attemptID, artifactID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$3`
		args = append(args, workspace)
	}
	var item Artifact
	err := s.Pool.QueryRow(ctx, query, args...).Scan(&item.ID, &item.AttemptID, &item.Filename, &item.MediaType, &item.SizeBytes, &item.SHA256, &item.CreatedAt)
	if err == nil {
		item.StorageName = item.ID.String()
	}
	return item, err
}
