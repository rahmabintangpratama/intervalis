package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5"
)

var (
	ErrSecretEncryptionKey = errors.New("secret encryption key is unavailable or invalid")
	ErrInvalidSecret       = errors.New("invalid secret")
	ErrSecretDisabled      = errors.New("connection is disabled")
	ErrSecretTransport     = errors.New("TLS is required to deliver workflow secrets to a Runner")
)

const secretEncryptionKeyID = "v1"
const maxSecretValueBytes = 32 * 1024
const maxSecretBindingsPerTask = 32

var secretKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// RotateSecretEncryptionKey re-encrypts every immutable secret version in one
// transaction. The caller must stop Core and Runner before invoking it.
func (s *Store) RotateSecretEncryptionKey(ctx context.Context, fromID, toID string, fromKey, toKey []byte) (int64, error) {
	if !secretKeyIDPattern.MatchString(fromID) || !secretKeyIDPattern.MatchString(toID) || fromID == toID || len(fromKey) != 32 || len(toKey) != 32 {
		return 0, ErrSecretEncryptionKey
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE workspace_secret_versions IN ACCESS EXCLUSIVE MODE`); err != nil {
		return 0, err
	}
	var unexpected int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_secret_versions WHERE encryption_key_id <> $1`, fromID).Scan(&unexpected); err != nil {
		return 0, err
	}
	if unexpected != 0 {
		return 0, fmt.Errorf("secret versions contain key IDs other than %q", fromID)
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE workspace_secret_versions DISABLE TRIGGER workspace_secret_versions_immutable`); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DECLARE secret_rotation_cursor NO SCROLL CURSOR FOR
		SELECT v.workspace_id,v.secret_id,v.version,v.nonce,v.ciphertext,s.connection_id,s.secret_key
		FROM workspace_secret_versions v JOIN workspace_secrets s ON s.workspace_id=v.workspace_id AND s.id=v.secret_id
		ORDER BY v.workspace_id,v.secret_id,v.version FOR UPDATE OF v`); err != nil {
		return 0, err
	}
	var count int64
	for {
		rows, err := tx.Query(ctx, `FETCH FORWARD 1 FROM secret_rotation_cursor`)
		if err != nil {
			return 0, err
		}
		if !rows.Next() {
			fetchErr := rows.Err()
			rows.Close()
			if fetchErr != nil {
				return 0, fetchErr
			}
			break
		}
		var workspaceID, secretID, connectionID uuid.UUID
		var version int
		var name string
		var nonce, ciphertext []byte
		if err := rows.Scan(&workspaceID, &secretID, &version, &nonce, &ciphertext, &connectionID, &name); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
		plaintext, err := decryptSecretVersion(fromKey, nonce, ciphertext, secretAAD(workspaceID, secretID, connectionID, name, version))
		if err != nil {
			return 0, ErrSecretEncryptionKey
		}
		newNonce, newCiphertext, encryptErr := encryptSecret(toKey, plaintext, secretAAD(workspaceID, secretID, connectionID, name, version))
		clear(plaintext)
		if encryptErr != nil {
			return 0, encryptErr
		}
		if _, err := tx.Exec(ctx, `UPDATE workspace_secret_versions SET encryption_key_id=$4,nonce=$5,ciphertext=$6 WHERE workspace_id=$1 AND secret_id=$2 AND version=$3`, workspaceID, secretID, version, toID, newNonce, newCiphertext); err != nil {
			return 0, err
		}
		clear(newCiphertext)
		count++
	}
	if _, err := tx.Exec(ctx, `CLOSE secret_rotation_cursor`); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE workspace_secret_versions ENABLE TRIGGER workspace_secret_versions_immutable`); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO intervalis_audit_events(action,target_type,target_id,details) VALUES('secret.encryption_key_rotated','secret_key', $1::text, jsonb_build_object('from_key_id',$2::text,'to_key_id',$1::text,'versions',$3::bigint))`, toID, fromID, count); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return count, nil
}

type SecretReference struct {
	SecretID uuid.UUID `json:"secret_id"`
	Version  int       `json:"version"`
}

// resolveWorkflowSecretReferencesTx snapshots current versions for a task. Only
// identifiers and version numbers are persisted in task history.
func resolveWorkflowSecretReferencesTx(ctx context.Context, tx pgx.Tx, workspace uuid.UUID, bindings map[string]workflow.SecretBinding) (json.RawMessage, error) {
	if len(bindings) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if len(bindings) > maxSecretBindingsPerTask {
		return nil, ErrInvalidSecret
	}
	refs := make(map[string]SecretReference, len(bindings))
	for envName, binding := range bindings {
		connectionID, err := uuid.Parse(binding.ConnectionID)
		if err != nil {
			return nil, ErrInvalidSecret
		}
		var ref SecretReference
		err = tx.QueryRow(ctx, `SELECT s.id,s.current_version FROM workspace_secrets s
			JOIN workspace_connections c ON c.workspace_id=s.workspace_id AND c.id=s.connection_id
			WHERE s.workspace_id=$1 AND c.id=$2 AND s.secret_key=$3 AND c.enabled AND s.enabled`, workspace, connectionID, binding.SecretName).Scan(&ref.SecretID, &ref.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("task secret binding %q references an unavailable enabled workspace secret", envName)
		}
		if err != nil {
			return nil, err
		}
		refs[envName] = ref
	}
	encoded, err := json.Marshal(refs)
	if err != nil || len(encoded) > 16*1024 {
		return nil, ErrInvalidSecret
	}
	return encoded, nil
}

// resolveAttemptSecretValuesTx decrypts only the pinned versions for the active
// claim, and holds shared locks so a concurrent disable cannot race delivery.
func (s *Store) resolveAttemptSecretValuesTx(ctx context.Context, tx pgx.Tx, workspace, taskRunID uuid.UUID, key []byte) (map[string]string, error) {
	var raw json.RawMessage
	if err := tx.QueryRow(ctx, `SELECT secret_refs FROM workflow_task_runs WHERE workspace_id=$1 AND id=$2`, workspace, taskRunID).Scan(&raw); err != nil {
		return nil, err
	}
	refs := make(map[string]SecretReference)
	if err := json.Unmarshal(raw, &refs); err != nil {
		return nil, ErrInvalidSecret
	}
	if len(refs) == 0 {
		return nil, nil
	}
	if len(key) != 32 {
		return nil, ErrSecretEncryptionKey
	}
	values := make(map[string]string, len(refs))
	for envName, ref := range refs {
		if !workflow.ValidEnvironmentName(envName) || ref.SecretID == uuid.Nil || ref.Version < 1 {
			return nil, ErrInvalidSecret
		}
		var connectionID uuid.UUID
		var secretName, keyID string
		var nonce, ciphertext []byte
		err := tx.QueryRow(ctx, `SELECT s.connection_id,s.secret_key,v.encryption_key_id,v.nonce,v.ciphertext
			FROM workflow_task_runs task
			JOIN workspace_secrets s ON s.workspace_id=task.workspace_id AND s.id=$3 AND s.enabled
			JOIN workspace_connections c ON c.workspace_id=s.workspace_id AND c.id=s.connection_id AND c.enabled
			JOIN workspace_secret_versions v ON v.workspace_id=s.workspace_id AND v.secret_id=s.id AND v.version=$4
			WHERE task.workspace_id=$1 AND task.id=$2
			FOR SHARE OF s,c`, workspace, taskRunID, ref.SecretID, ref.Version).Scan(&connectionID, &secretName, &keyID, &nonce, &ciphertext)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSecretDisabled
		}
		if err != nil {
			return nil, err
		}
		if keyID != s.secretEncryptionKeyID() {
			return nil, ErrSecretEncryptionKey
		}
		plaintext, err := decryptSecretVersion(key, nonce, ciphertext, secretAAD(workspace, ref.SecretID, connectionID, secretName, ref.Version))
		if err != nil {
			return nil, ErrSecretEncryptionKey
		}
		values[envName] = string(plaintext)
		clear(plaintext)
	}
	return values, nil
}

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
		VALUES($1,$2,$3,$4,$5,$6,$7)`, workspace, id, version, s.secretEncryptionKeyID(), nonce, ciphertext, actor); err != nil {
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
