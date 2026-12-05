package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrLastAdmin = errors.New("cannot deactivate or demote the last active administrator")

type ManagedUser struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	IsActive  bool      `json:"is_active"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type AuditEvent struct {
	ID          uuid.UUID       `json:"id"`
	WorkspaceID *uuid.UUID      `json:"workspace_id,omitempty"`
	ActorUserID *uuid.UUID      `json:"actor_user_id,omitempty"`
	ActorEmail  string          `json:"actor_email,omitempty"`
	Action      string          `json:"action"`
	TargetType  string          `json:"target_type"`
	TargetID    string          `json:"target_id"`
	Details     json.RawMessage `json:"details"`
	CreatedAt   time.Time       `json:"created_at"`
}

func validRole(role string) bool { return role == "admin" || role == "operator" || role == "viewer" }

func (s *Store) ListUsers(ctx context.Context) ([]ManagedUser, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id,email,role,is_active,created_at,updated_at FROM intervalis_users ORDER BY lower(email),id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ManagedUser, 0)
	for rows.Next() {
		var user ManagedUser
		if err := rows.Scan(&user.ID, &user.Email, &user.Role, &user.IsActive, &user.CreatedAt, &user.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, user)
	}
	return items, rows.Err()
}

func (s *Store) CreateManagedUser(ctx context.Context, actor uuid.UUID, email, passwordHash, role string) (ManagedUser, error) {
	if !validRole(role) {
		return ManagedUser{}, errors.New("invalid role")
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ManagedUser{}, err
	}
	defer tx.Rollback(ctx)
	var user ManagedUser
	err = tx.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role)
		VALUES($1,$2,$3) RETURNING id,email,role,is_active,created_at,updated_at`, email, passwordHash, role).
		Scan(&user.ID, &user.Email, &user.Role, &user.IsActive, &user.CreatedAt, &user.UpdatedAt)
	if err != nil {
		return ManagedUser{}, err
	}
	workspaceRole := map[string]string{"admin": "owner", "operator": "editor", "viewer": "viewer"}[role]
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role)
		SELECT id,$1,$2 FROM workspaces WHERE slug='default'`, user.ID, workspaceRole); err != nil {
		return ManagedUser{}, err
	}
	if err = insertAudit(ctx, tx, actor, "user.created", "user", user.ID.String(), map[string]string{"email": user.Email, "role": role}); err != nil {
		return ManagedUser{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ManagedUser{}, err
	}
	return user, nil
}

func (s *Store) UpdateManagedUser(ctx context.Context, actor, target uuid.UUID, role *string, active *bool, passwordHash *string) (ManagedUser, error) {
	if role != nil && !validRole(*role) {
		return ManagedUser{}, errors.New("invalid role")
	}
	if role == nil && active == nil && passwordHash == nil {
		return ManagedUser{}, errors.New("no user changes supplied")
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ManagedUser{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(46378120912)`); err != nil {
		return ManagedUser{}, err
	}
	var current ManagedUser
	err = tx.QueryRow(ctx, `SELECT id,email,role,is_active,created_at,updated_at FROM intervalis_users WHERE id=$1 FOR UPDATE`, target).
		Scan(&current.ID, &current.Email, &current.Role, &current.IsActive, &current.CreatedAt, &current.UpdatedAt)
	if err != nil {
		return ManagedUser{}, err
	}
	newRole, newActive := current.Role, current.IsActive
	if role != nil {
		newRole = *role
	}
	if active != nil {
		newActive = *active
	}
	if current.Role == "admin" && current.IsActive && (newRole != "admin" || !newActive) {
		var otherAdmins int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM intervalis_users WHERE role='admin' AND is_active AND id<>$1`, target).Scan(&otherAdmins); err != nil {
			return ManagedUser{}, err
		}
		if otherAdmins == 0 {
			return ManagedUser{}, ErrLastAdmin
		}
	}
	_, err = tx.Exec(ctx, `UPDATE intervalis_users SET role=$2,is_active=$3,
		password_hash=COALESCE($4,password_hash),updated_at=clock_timestamp() WHERE id=$1`, target, newRole, newActive, passwordHash)
	if err != nil {
		return ManagedUser{}, err
	}
	if !newActive || passwordHash != nil {
		if _, err = tx.Exec(ctx, `DELETE FROM intervalis_sessions WHERE user_id=$1`, target); err != nil {
			return ManagedUser{}, err
		}
	}
	var changed []string
	if role != nil && *role != current.Role {
		changed = append(changed, "role")
	}
	if active != nil && *active != current.IsActive {
		changed = append(changed, "active")
	}
	if passwordHash != nil {
		changed = append(changed, "password")
	}
	if err = insertAudit(ctx, tx, actor, "user.updated", "user", target.String(), map[string]any{"changed": changed, "role": newRole, "active": newActive}); err != nil {
		return ManagedUser{}, err
	}
	if err = tx.QueryRow(ctx, `SELECT id,email,role,is_active,created_at,updated_at FROM intervalis_users WHERE id=$1`, target).
		Scan(&current.ID, &current.Email, &current.Role, &current.IsActive, &current.CreatedAt, &current.UpdatedAt); err != nil {
		return ManagedUser{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ManagedUser{}, err
	}
	return current, nil
}

func (s *Store) ListAuditEvents(ctx context.Context, limit int) ([]AuditEvent, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT e.id,e.workspace_id,e.actor_user_id,COALESCE(u.email,''),e.action,e.target_type,e.target_id,e.details,e.created_at
		FROM intervalis_audit_events e LEFT JOIN intervalis_users u ON u.id=e.actor_user_id
		ORDER BY e.created_at DESC,e.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AuditEvent, 0)
	for rows.Next() {
		var event AuditEvent
		if err := rows.Scan(&event.ID, &event.WorkspaceID, &event.ActorUserID, &event.ActorEmail, &event.Action, &event.TargetType, &event.TargetID, &event.Details, &event.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, event)
	}
	return items, rows.Err()
}

func (s *Store) ListWorkspaceAuditEvents(ctx context.Context, limit int) ([]AuditEvent, error) {
	return s.SearchWorkspaceAuditEvents(ctx, limit, "")
}

func (s *Store) SearchWorkspaceAuditEvents(ctx context.Context, limit int, query string) ([]AuditEvent, error) {
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return nil, ErrWorkspaceAccess
	}
	if limit < 1 || limit > 200 {
		limit = 100
	}
	query = strings.TrimSpace(query)
	rows, err := s.Pool.Query(ctx, `SELECT e.id,e.workspace_id,e.actor_user_id,COALESCE(u.email,''),e.action,e.target_type,e.target_id,e.details,e.created_at
		FROM intervalis_audit_events e LEFT JOIN intervalis_users u ON u.id=e.actor_user_id
		WHERE e.workspace_id=$1 AND ($2='' OR position(lower($2) in lower(e.action))>0 OR position(lower($2) in lower(e.target_type))>0 OR position(lower($2) in lower(e.target_id))>0 OR position(lower($2) in lower(COALESCE(u.email,'')))>0 OR position(lower($2) in lower(e.details::text))>0)
		ORDER BY e.created_at DESC,e.id DESC LIMIT $3`, workspace, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]AuditEvent, 0)
	for rows.Next() {
		var event AuditEvent
		if err := rows.Scan(&event.ID, &event.WorkspaceID, &event.ActorUserID, &event.ActorEmail, &event.Action, &event.TargetType, &event.TargetID, &event.Details, &event.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func insertAudit(ctx context.Context, tx pgx.Tx, actor uuid.UUID, action, targetType, targetID string, details any) error {
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	workspace, scoped := WorkspaceFromContext(ctx)
	var workspaceID any
	if scoped {
		workspaceID = workspace.ID
	}
	_, err = tx.Exec(ctx, `INSERT INTO intervalis_audit_events(workspace_id,actor_user_id,action,target_type,target_id,details) VALUES($1,$2,$3,$4,$5,$6)`, workspaceID, actor, action, targetType, targetID, encoded)
	return err
}
