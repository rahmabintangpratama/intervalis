package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrAdminAlreadyInitialized = errors.New("initial administrator already exists")

type AuthUser struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
	Role  string    `json:"role"`
}

type AuthSession struct {
	User     AuthUser
	CSRFHash string
	Expires  time.Time
}

func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intervalis_users)`).Scan(&exists)
	return exists, err
}

func (s *Store) CreateInitialAdmin(ctx context.Context, email, passwordHash, tokenHash, csrfHash string, expires time.Time) (AuthUser, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return AuthUser{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(46378120912)`); err != nil {
		return AuthUser{}, err
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intervalis_users)`).Scan(&exists); err != nil {
		return AuthUser{}, err
	}
	if exists {
		return AuthUser{}, ErrAdminAlreadyInitialized
	}
	var user AuthUser
	if err = tx.QueryRow(ctx, `INSERT INTO intervalis_users(email,password_hash,role)
		VALUES($1,$2,'admin') RETURNING id,email,role`, strings.TrimSpace(email), passwordHash).
		Scan(&user.ID, &user.Email, &user.Role); err != nil {
		return AuthUser{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO workspace_memberships(workspace_id,user_id,role)
		SELECT id,$1,'owner' FROM workspaces WHERE slug='default'`, user.ID); err != nil {
		return AuthUser{}, err
	}
	if err = insertAudit(ctx, tx, user.ID, "auth.initial_admin_created", "user", user.ID.String(), map[string]string{"email": user.Email}); err != nil {
		return AuthUser{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO intervalis_sessions(token_hash,user_id,csrf_hash,expires_at)
		VALUES($1,$2,$3,$4)`, tokenHash, user.ID, csrfHash, expires); err != nil {
		return AuthUser{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return AuthUser{}, err
	}
	return user, nil
}

func (s *Store) PasswordHashByEmail(ctx context.Context, email string) (AuthUser, string, error) {
	var user AuthUser
	var passwordHash string
	err := s.Pool.QueryRow(ctx, `SELECT id,email,role,password_hash FROM intervalis_users WHERE lower(email)=lower($1) AND is_active`, email).
		Scan(&user.ID, &user.Email, &user.Role, &passwordHash)
	return user, passwordHash, err
}

func (s *Store) CreateSession(ctx context.Context, userID uuid.UUID, tokenHash, csrfHash string, expires time.Time) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM intervalis_sessions WHERE expires_at <= clock_timestamp()`)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO intervalis_sessions(token_hash,user_id,csrf_hash,expires_at) VALUES($1,$2,$3,$4)`, tokenHash, userID, csrfHash, expires)
	return err
}

func (s *Store) GetSession(ctx context.Context, tokenHash string) (AuthSession, error) {
	var session AuthSession
	err := s.Pool.QueryRow(ctx, `SELECT u.id,u.email,u.role,s.csrf_hash,s.expires_at
		FROM intervalis_sessions s JOIN intervalis_users u ON u.id=s.user_id
		WHERE s.token_hash=$1 AND s.expires_at > clock_timestamp() AND u.is_active`, tokenHash).
		Scan(&session.User.ID, &session.User.Email, &session.User.Role, &session.CSRFHash, &session.Expires)
	return session, err
}

func (s *Store) RevokeSession(ctx context.Context, tokenHash string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM intervalis_sessions WHERE token_hash=$1`, tokenHash)
	return err
}
