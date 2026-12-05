package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var ErrWorkspaceAccess = errors.New("workspace access denied")
var ErrWorkspaceOwnerRequired = errors.New("workspace owner permission required")
var ErrLastWorkspaceOwner = errors.New("cannot remove or demote the last workspace owner")
var ErrInvalidWorkspaceName = errors.New("workspace name must contain between 1 and 120 characters")
var ErrWorkspaceNotEmpty = errors.New("workspace must contain no resources before it can be deleted")
var ErrDefaultWorkspace = errors.New("the default workspace cannot be deleted")

const workspaceMutationAdvisoryLock int64 = 721490384110

type Workspace struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	IsDefault bool      `json:"is_default"`
	CreatedAt time.Time `json:"created_at"`
}

type WorkspaceMember struct {
	UserID    uuid.UUID `json:"user_id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

type workspaceScopeKey struct{}

func WithWorkspace(ctx context.Context, workspace Workspace) context.Context {
	return context.WithValue(ctx, workspaceScopeKey{}, workspace)
}

func WorkspaceFromContext(ctx context.Context) (Workspace, bool) {
	workspace, ok := ctx.Value(workspaceScopeKey{}).(Workspace)
	return workspace, ok && workspace.ID != uuid.Nil
}

func workspaceID(ctx context.Context) (uuid.UUID, bool) {
	workspace, ok := WorkspaceFromContext(ctx)
	return workspace.ID, ok
}

func resolveWorkspaceID(ctx context.Context, tx pgx.Tx) (uuid.UUID, error) {
	if workspace, scoped := workspaceID(ctx); scoped {
		return workspace, nil
	}
	var workspace uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE slug='default'`).Scan(&workspace)
	return workspace, err
}

func validWorkspaceRole(role string) bool {
	return role == "owner" || role == "editor" || role == "viewer"
}

func (s *Store) ListWorkspaces(ctx context.Context, userID uuid.UUID, instanceAdmin bool) ([]Workspace, error) {
	query := `SELECT w.id,w.name,CASE WHEN $2 THEN 'owner' ELSE m.role END,w.slug='default',w.created_at FROM workspaces w
		LEFT JOIN workspace_memberships m ON m.workspace_id=w.id AND m.user_id=$1`
	if !instanceAdmin {
		query += ` WHERE m.user_id IS NOT NULL`
	}
	query += ` ORDER BY lower(w.name),w.id`
	rows, err := s.Pool.Query(ctx, query, userID, instanceAdmin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Workspace, 0)
	for rows.Next() {
		var item Workspace
		if err := rows.Scan(&item.ID, &item.Name, &item.Role, &item.IsDefault, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) WorkspaceAccess(ctx context.Context, workspaceID, userID uuid.UUID, instanceAdmin bool) (Workspace, error) {
	var item Workspace
	err := s.Pool.QueryRow(ctx, `SELECT w.id,w.name,CASE WHEN $3 THEN 'owner' ELSE m.role END,w.slug='default',w.created_at
		FROM workspaces w LEFT JOIN workspace_memberships m ON m.workspace_id=w.id AND m.user_id=$2
		WHERE w.id=$1 AND (m.user_id IS NOT NULL OR $3)`, workspaceID, userID, instanceAdmin).
		Scan(&item.ID, &item.Name, &item.Role, &item.IsDefault, &item.CreatedAt)
	if err != nil {
		return Workspace{}, err
	}
	return item, nil
}

func (s *Store) CreateWorkspace(ctx context.Context, actor uuid.UUID, name string) (Workspace, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 120 {
		return Workspace{}, ErrInvalidWorkspaceName
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback(ctx)
	var item Workspace
	slug := "workspace-" + uuid.NewString()
	err = tx.QueryRow(ctx, `INSERT INTO workspaces(name,slug,created_by_user_id) VALUES($1,$2,$3) RETURNING id,name,'owner',created_at`, name, slug, actor).
		Scan(&item.ID, &item.Name, &item.Role, &item.CreatedAt)
	if err != nil {
		return Workspace{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,'owner')`, item.ID, actor); err != nil {
		return Workspace{}, err
	}
	ctx = WithWorkspace(ctx, item)
	if err := insertAudit(ctx, tx, actor, "workspace.created", "workspace", item.ID.String(), map[string]string{"name": item.Name}); err != nil {
		return Workspace{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Workspace{}, err
	}
	return item, nil
}

func (s *Store) RenameWorkspace(ctx context.Context, workspaceID, actor uuid.UUID, name string, instanceAdmin bool) (Workspace, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 120 {
		return Workspace{}, ErrInvalidWorkspaceName
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, workspaceMutationAdvisoryLock); err != nil {
		return Workspace{}, err
	}
	var item Workspace
	var slug string
	err = tx.QueryRow(ctx, `SELECT id,name,slug,created_at FROM workspaces WHERE id=$1 FOR UPDATE`, workspaceID).Scan(&item.ID, &item.Name, &slug, &item.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Workspace{}, ErrWorkspaceAccess
		}
		return Workspace{}, err
	}
	oldName := item.Name
	item.IsDefault = slug == "default"
	role := "owner"
	if !instanceAdmin {
		err = tx.QueryRow(ctx, `SELECT role FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2 FOR UPDATE`, workspaceID, actor).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return Workspace{}, ErrWorkspaceAccess
		}
		if err != nil {
			return Workspace{}, err
		}
		if role != "owner" {
			return Workspace{}, ErrWorkspaceOwnerRequired
		}
	}
	if oldName == name {
		item.Role = role
		return item, tx.Commit(ctx)
	}
	err = tx.QueryRow(ctx, `UPDATE workspaces SET name=$2 WHERE id=$1 RETURNING id,name,'owner',slug='default',created_at`, workspaceID, name).Scan(&item.ID, &item.Name, &item.Role, &item.IsDefault, &item.CreatedAt)
	if err != nil {
		return Workspace{}, err
	}
	workspaceCtx := WithWorkspace(ctx, item)
	if err := insertAudit(workspaceCtx, tx, actor, "workspace.renamed", "workspace", workspaceID.String(), map[string]string{"old_name": oldName, "new_name": name}); err != nil {
		return Workspace{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Workspace{}, err
	}
	return item, nil
}

// DeleteWorkspace removes an empty workspace while preserving its audit trail.
// Memberships are removed with the workspace; workspace-owned resources are never cascaded.
func (s *Store) DeleteWorkspace(ctx context.Context, workspaceID, actor uuid.UUID, instanceAdmin bool) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, workspaceMutationAdvisoryLock); err != nil {
		return err
	}
	var name, slug string
	err = tx.QueryRow(ctx, `SELECT name,slug FROM workspaces WHERE id=$1 FOR UPDATE`, workspaceID).Scan(&name, &slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkspaceAccess
	}
	if err != nil {
		return err
	}
	if !instanceAdmin {
		var role string
		err = tx.QueryRow(ctx, `SELECT role FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2 FOR UPDATE`, workspaceID, actor).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkspaceAccess
		}
		if err != nil {
			return err
		}
		if role != "owner" {
			return ErrWorkspaceOwnerRequired
		}
	}
	if slug == "default" {
		return ErrDefaultWorkspace
	}
	var hasResources bool
	err = tx.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM script_definitions WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM script_versions WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workflow_definitions WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workflow_versions WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM schedules WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM schedule_revisions WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM scheduled_occurrences WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workflow_runs WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workflow_task_runs WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM execution_attempts WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM execution_artifacts WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workspace_connections WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workspace_secrets WHERE workspace_id=$1) OR
		EXISTS(SELECT 1 FROM workspace_secret_versions WHERE workspace_id=$1)`, workspaceID).Scan(&hasResources)
	if err != nil {
		return err
	}
	if hasResources {
		return ErrWorkspaceNotEmpty
	}
	workspaceCtx := WithWorkspace(ctx, Workspace{ID: workspaceID, Name: name})
	if err := insertAudit(workspaceCtx, tx, actor, "workspace.deleted", "workspace", workspaceID.String(), map[string]string{"name": name}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, workspaceID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return ErrWorkspaceNotEmpty
		}
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ListWorkspaceMembers(ctx context.Context, workspaceID, actor uuid.UUID, instanceAdmin bool) ([]WorkspaceMember, error) {
	if !instanceAdmin {
		var role string
		if err := s.Pool.QueryRow(ctx, `SELECT role FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2`, workspaceID, actor).Scan(&role); err != nil {
			return nil, ErrWorkspaceAccess
		}
		if role != "owner" {
			return nil, ErrWorkspaceAccess
		}
	}
	rows, err := s.Pool.Query(ctx, `SELECT m.user_id,u.email,m.role,m.created_at FROM workspace_memberships m
		JOIN intervalis_users u ON u.id=m.user_id WHERE m.workspace_id=$1 ORDER BY lower(u.email),u.id`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]WorkspaceMember, 0)
	for rows.Next() {
		var item WorkspaceMember
		if err := rows.Scan(&item.UserID, &item.Email, &item.Role, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) FindActiveUserIDByEmail(ctx context.Context, email string) (uuid.UUID, error) {
	var userID uuid.UUID
	err := s.Pool.QueryRow(ctx, `SELECT id FROM intervalis_users WHERE lower(email)=lower(btrim($1)) AND is_active`, email).Scan(&userID)
	return userID, err
}

func (s *Store) SetWorkspaceMember(ctx context.Context, workspaceID, actor, target uuid.UUID, role *string, remove, instanceAdmin bool) error {
	if role != nil && !validWorkspaceRole(*role) {
		return errors.New("invalid workspace role")
	}
	if role == nil && !remove {
		return errors.New("membership change is empty")
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, workspaceMutationAdvisoryLock); err != nil {
		return err
	}
	if !instanceAdmin {
		var actorRole string
		if err := tx.QueryRow(ctx, `SELECT role FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2 FOR UPDATE`, workspaceID, actor).Scan(&actorRole); err != nil || actorRole != "owner" {
			return ErrWorkspaceAccess
		}
	}
	var targetActive bool
	if err := tx.QueryRow(ctx, `SELECT is_active FROM intervalis_users WHERE id=$1`, target).Scan(&targetActive); err != nil {
		return err
	}
	if !targetActive && !remove {
		return errors.New("inactive users cannot be added to a workspace")
	}
	var currentRole string
	err = tx.QueryRow(ctx, `SELECT role FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2 FOR UPDATE`, workspaceID, target).Scan(&currentRole)
	if remove {
		if err != nil {
			return err
		}
		if currentRole == "owner" {
			var otherOwners int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_memberships WHERE workspace_id=$1 AND role='owner' AND user_id<>$2`, workspaceID, target).Scan(&otherOwners); err != nil {
				return err
			}
			if otherOwners == 0 {
				return ErrLastWorkspaceOwner
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM workspace_memberships WHERE workspace_id=$1 AND user_id=$2`, workspaceID, target); err != nil {
			return err
		}
	} else if errors.Is(err, pgx.ErrNoRows) {
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role) VALUES($1,$2,$3)`, workspaceID, target, *role); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		if currentRole == "owner" && *role != "owner" {
			var otherOwners int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_memberships WHERE workspace_id=$1 AND role='owner' AND user_id<>$2`, workspaceID, target).Scan(&otherOwners); err != nil {
				return err
			}
			if otherOwners == 0 {
				return ErrLastWorkspaceOwner
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE workspace_memberships SET role=$3,updated_at=clock_timestamp() WHERE workspace_id=$1 AND user_id=$2`, workspaceID, target, *role); err != nil {
			return err
		}
	}
	workspaceCtx := WithWorkspace(ctx, Workspace{ID: workspaceID})
	action, details := "workspace.member_updated", map[string]any{"user_id": target, "role": role, "removed": remove}
	if err := insertAudit(workspaceCtx, tx, actor, action, "workspace_member", target.String(), details); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
