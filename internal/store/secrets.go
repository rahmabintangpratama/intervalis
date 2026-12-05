package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrSecretEncryptionKey = errors.New("secret encryption key is unavailable or invalid")
	ErrInvalidSecret       = errors.New("invalid secret")
	ErrSecretDisabled      = errors.New("connection is disabled")
)

const secretEncryptionKeyID = "v1"
const maxSecretValueBytes = 32 * 1024

var secretNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)

type WorkspaceConnection struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type WorkspaceSecret struct {
	ID             uuid.UUID `json:"id"`
	ConnectionID   uuid.UUID `json:"connection_id"`
	Name           string    `json:"name"`
	CurrentVersion int       `json:"current_version"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type ConnectionInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (s *Store) CreateWorkspaceConnection(ctx context.Context, actor uuid.UUID, input ConnectionInput) (WorkspaceConnection, error) {
	var result WorkspaceConnection
	workspace, scoped := workspaceID(ctx)
	input.Name = strings.TrimSpace(input.Name)
	input.Description = strings.TrimSpace(input.Description)
	if !scoped || len(input.Name) == 0 || len(input.Name) > 120 || len(input.Description) > 1000 {
		return result, ErrInvalidSecret
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `INSERT INTO workspace_connections(workspace_id,name,description,created_by_user_id)
		VALUES($1,$2,$3,$4) RETURNING id,workspace_id,name,description,enabled,created_at,updated_at`, workspace, input.Name, input.Description, actor).
		Scan(&result.ID, &result.WorkspaceID, &result.Name, &result.Description, &result.Enabled, &result.CreatedAt, &result.UpdatedAt)
	if err != nil {
		return result, err
	}
	if err := insertAudit(ctx, tx, actor, "connection.created", "connection", result.ID.String(), map[string]string{"name": result.Name}); err != nil {
		return WorkspaceConnection{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkspaceConnection{}, err
	}
	return result, nil
}

func (s *Store) ListWorkspaceConnections(ctx context.Context, limit int) ([]WorkspaceConnection, error) {
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return nil, ErrWorkspaceAccess
	}
	if limit < 1 || limit > 100 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,workspace_id,name,description,enabled,created_at,updated_at
		FROM workspace_connections WHERE workspace_id=$1 ORDER BY lower(name),id LIMIT $2`, workspace, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]WorkspaceConnection, 0)
	for rows.Next() {
		var item WorkspaceConnection
		if err := rows.Scan(&item.ID, &item.WorkspaceID, &item.Name, &item.Description, &item.Enabled, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) SetWorkspaceConnectionEnabled(ctx context.Context, actor, id uuid.UUID, enabled bool) (WorkspaceConnection, error) {
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return WorkspaceConnection{}, ErrWorkspaceAccess
	}
	var result WorkspaceConnection
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkspaceConnection{}, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `UPDATE workspace_connections SET enabled=$3,updated_at=clock_timestamp()
		WHERE workspace_id=$1 AND id=$2
		RETURNING id,workspace_id,name,description,enabled,created_at,updated_at`, workspace, id, enabled).
		Scan(&result.ID, &result.WorkspaceID, &result.Name, &result.Description, &result.Enabled, &result.CreatedAt, &result.UpdatedAt)
	if err != nil {
		return result, err
	}
	if err := insertAudit(ctx, tx, actor, "connection.enabled_changed", "connection", id.String(), map[string]any{"enabled": enabled}); err != nil {
		return WorkspaceConnection{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkspaceConnection{}, err
	}
	return result, nil
}

func (s *Store) ListWorkspaceSecrets(ctx context.Context, connectionID uuid.UUID) ([]WorkspaceSecret, error) {
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return nil, ErrWorkspaceAccess
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_connections WHERE workspace_id=$1 AND id=$2)`, workspace, connectionID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, pgx.ErrNoRows
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,connection_id,secret_key,current_version,enabled,created_at,updated_at
		FROM workspace_secrets WHERE workspace_id=$1 AND connection_id=$2 ORDER BY secret_key`, workspace, connectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]WorkspaceSecret, 0)
	for rows.Next() {
		var item WorkspaceSecret
		if err := rows.Scan(&item.ID, &item.ConnectionID, &item.Name, &item.CurrentVersion, &item.Enabled, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// PutWorkspaceSecret creates a secret or appends an immutable version. Plaintext is encrypted
// before it reaches PostgreSQL and is never included in returned metadata or audit events.
func (s *Store) PutWorkspaceSecret(ctx context.Context, actor, connectionID uuid.UUID, name, value string, key []byte) (WorkspaceSecret, error) {
	var result WorkspaceSecret
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return result, ErrWorkspaceAccess
	}
	if len(key) != 32 {
		return result, ErrSecretEncryptionKey
	}
	name = strings.TrimSpace(name)
	if !secretNamePattern.MatchString(name) || len(value) == 0 || len(value) > maxSecretValueBytes {
		return result, ErrInvalidSecret
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	var connectionEnabled bool
	if err := tx.QueryRow(ctx, `SELECT enabled FROM workspace_connections WHERE workspace_id=$1 AND id=$2 FOR UPDATE`, workspace, connectionID).Scan(&connectionEnabled); err != nil {
		return result, err
	}
	if !connectionEnabled {
		return result, ErrSecretDisabled
	}
	var id uuid.UUID
	var version int
	err = tx.QueryRow(ctx, `SELECT id,current_version FROM workspace_secrets WHERE workspace_id=$1 AND connection_id=$2 AND secret_key=$3 FOR UPDATE`, workspace, connectionID, name).Scan(&id, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		version = 1
		err = tx.QueryRow(ctx, `INSERT INTO workspace_secrets(workspace_id,connection_id,secret_key,current_version,created_by_user_id)
			VALUES($1,$2,$3,$4,$5) RETURNING id`, workspace, connectionID, name, version, actor).Scan(&id)
	} else if err == nil {
		version++
		_, err = tx.Exec(ctx, `UPDATE workspace_secrets SET current_version=$2,enabled=true,updated_at=clock_timestamp() WHERE workspace_id=$1 AND id=$3`, workspace, version, id)
	}
	if err != nil {
		return result, err
	}
	nonce, ciphertext, err := encryptSecret(key, []byte(value), secretAAD(workspace, id, connectionID, name, version))
	if err != nil {
		return result, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_secret_versions(workspace_id,secret_id,version,encryption_key_id,nonce,ciphertext,created_by_user_id)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, workspace, id, version, secretEncryptionKeyID, nonce, ciphertext, actor); err != nil {
		return result, err
	}
	if err := insertAudit(ctx, tx, actor, "secret.version_created", "secret", id.String(), map[string]any{"connection_id": connectionID, "secret_name": name, "version": version}); err != nil {
		return result, err
	}
	err = tx.QueryRow(ctx, `SELECT id,connection_id,secret_key,current_version,enabled,created_at,updated_at
		FROM workspace_secrets WHERE workspace_id=$1 AND id=$2`, workspace, id).
		Scan(&result.ID, &result.ConnectionID, &result.Name, &result.CurrentVersion, &result.Enabled, &result.CreatedAt, &result.UpdatedAt)
	if err != nil {
		return WorkspaceSecret{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkspaceSecret{}, err
	}
	return result, nil
}

func (s *Store) SetWorkspaceSecretEnabled(ctx context.Context, actor, connectionID uuid.UUID, name string, enabled bool) (WorkspaceSecret, error) {
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return WorkspaceSecret{}, ErrWorkspaceAccess
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkspaceSecret{}, err
	}
	defer tx.Rollback(ctx)
	var result WorkspaceSecret
	err = tx.QueryRow(ctx, `UPDATE workspace_secrets SET enabled=$4,updated_at=clock_timestamp()
		WHERE workspace_id=$1 AND connection_id=$2 AND secret_key=$3
		RETURNING id,connection_id,secret_key,current_version,enabled,created_at,updated_at`, workspace, connectionID, name, enabled).
		Scan(&result.ID, &result.ConnectionID, &result.Name, &result.CurrentVersion, &result.Enabled, &result.CreatedAt, &result.UpdatedAt)
	if err != nil {
		return result, err
	}
	if err := insertAudit(ctx, tx, actor, "secret.enabled_changed", "secret", result.ID.String(), map[string]any{"connection_id": connectionID, "secret_name": name, "enabled": enabled}); err != nil {
		return WorkspaceSecret{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkspaceSecret{}, err
	}
	return result, nil
}

// decryptSecretVersion is reserved for the attempt-scoped Runner delivery integration.
// No public API returns decrypted values.
func decryptSecretVersion(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, ErrSecretEncryptionKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, nonce, ciphertext, aad)
}

func encryptSecret(key, plaintext, aad []byte) ([]byte, []byte, error) {
	if len(key) != 32 {
		return nil, nil, ErrSecretEncryptionKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, err
	}
	return nonce, aead.Seal(nil, nonce, plaintext, aad), nil
}

func secretAAD(workspace, secret, connection uuid.UUID, name string, version int) []byte {
	return []byte(fmt.Sprintf("intervalis:secret:v1:%s:%s:%s:%s:%d", workspace, connection, secret, name, version))
}
