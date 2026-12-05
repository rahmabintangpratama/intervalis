package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrInvalidRuntimeProfile  = errors.New("runtime profile requires a name, supported runtime, and digest-pinned image")
	ErrInactiveRuntimeProfile = errors.New("runtime profile is inactive")
)

type RuntimeProfileVersion struct {
	ID        uuid.UUID `json:"id"`
	ProfileID uuid.UUID `json:"profile_id"`
	Version   int       `json:"version"`
	Runtime   string    `json:"runtime"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"created_at"`
}

type RuntimeProfile struct {
	ID             uuid.UUID               `json:"id"`
	Name           string                  `json:"name"`
	Active         bool                    `json:"active"`
	CurrentVersion RuntimeProfileVersion   `json:"current_version"`
	Versions       []RuntimeProfileVersion `json:"versions,omitempty"`
	CreatedAt      time.Time               `json:"created_at"`
	UpdatedAt      time.Time               `json:"updated_at"`
}

type RuntimeProfileInput struct {
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
	Image   string `json:"image"`
}

func (s *Store) ListRuntimeProfiles(ctx context.Context, includeInactive bool) ([]RuntimeProfile, error) {
	query := `SELECT p.id,p.name,p.active,p.created_at,p.updated_at,v.id,v.profile_id,v.version,v.runtime,v.image,v.created_at
		FROM runtime_profiles p JOIN runtime_profile_versions v ON v.profile_id=p.id AND v.id=p.current_version_id`
	args := []any{}
	if !includeInactive {
		query += ` WHERE p.active`
	}
	query += ` ORDER BY lower(p.name),p.id`
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]RuntimeProfile, 0)
	for rows.Next() {
		var p RuntimeProfile
		if err := rows.Scan(&p.ID, &p.Name, &p.Active, &p.CreatedAt, &p.UpdatedAt, &p.CurrentVersion.ID, &p.CurrentVersion.ProfileID, &p.CurrentVersion.Version, &p.CurrentVersion.Runtime, &p.CurrentVersion.Image, &p.CurrentVersion.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range items {
		versions, err := s.listRuntimeProfileVersions(ctx, items[i].ID)
		if err != nil {
			return nil, err
		}
		items[i].Versions = versions
	}
	return items, nil
}

func (s *Store) RuntimeProfileVersionForSelection(ctx context.Context, versionID string) (RuntimeProfileVersion, error) {
	result, active, err := s.runtimeProfileVersion(ctx, versionID)
	if err != nil {
		return RuntimeProfileVersion{}, err
	}
	if !active {
		return RuntimeProfileVersion{}, ErrInactiveRuntimeProfile
	}
	return result, nil
}

// RuntimeProfileVersionForExistingDraft reads an immutable version without
// requiring its profile to remain active. Callers must prove the draft is
// already pinned to this exact version; publication still requires activity.
func (s *Store) RuntimeProfileVersionForExistingDraft(ctx context.Context, versionID string) (RuntimeProfileVersion, error) {
	result, _, err := s.runtimeProfileVersion(ctx, versionID)
	return result, err
}

func (s *Store) runtimeProfileVersion(ctx context.Context, versionID string) (RuntimeProfileVersion, bool, error) {
	id, err := uuid.Parse(strings.TrimSpace(versionID))
	if err != nil {
		return RuntimeProfileVersion{}, false, ErrInvalidRuntimeProfile
	}
	var result RuntimeProfileVersion
	var active bool
	err = s.Pool.QueryRow(ctx, `SELECT p.active,v.id,v.profile_id,v.version,v.runtime,v.image,v.created_at
		FROM runtime_profile_versions v JOIN runtime_profiles p ON p.id=v.profile_id WHERE v.id=$1`, id).
		Scan(&active, &result.ID, &result.ProfileID, &result.Version, &result.Runtime, &result.Image, &result.CreatedAt)
	if err != nil {
		return RuntimeProfileVersion{}, false, err
	}
	return result, active, nil
}

func (s *Store) listRuntimeProfileVersions(ctx context.Context, profileID uuid.UUID) ([]RuntimeProfileVersion, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id,profile_id,version,runtime,image,created_at FROM runtime_profile_versions WHERE profile_id=$1 ORDER BY version DESC`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]RuntimeProfileVersion, 0)
	for rows.Next() {
		var v RuntimeProfileVersion
		if err := rows.Scan(&v.ID, &v.ProfileID, &v.Version, &v.Runtime, &v.Image, &v.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) CreateRuntimeProfile(ctx context.Context, actor uuid.UUID, input RuntimeProfileInput) (RuntimeProfile, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Runtime = strings.TrimSpace(input.Runtime)
	input.Image = strings.TrimSpace(input.Image)
	if len(input.Name) < 1 || len(input.Name) > 120 || !validRuntimeProfileRuntime(input.Runtime) || !digestPinnedProfileImage(input.Image) {
		return RuntimeProfile{}, ErrInvalidRuntimeProfile
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfile{}, err
	}
	defer tx.Rollback(ctx)
	var profile RuntimeProfile
	if err = tx.QueryRow(ctx, `INSERT INTO runtime_profiles(name,created_by) VALUES($1,$2) RETURNING id,name,active,created_at,updated_at`, input.Name, actor).Scan(&profile.ID, &profile.Name, &profile.Active, &profile.CreatedAt, &profile.UpdatedAt); err != nil {
		return RuntimeProfile{}, err
	}
	var version RuntimeProfileVersion
	if err = tx.QueryRow(ctx, `INSERT INTO runtime_profile_versions(profile_id,version,runtime,image,created_by) VALUES($1,1,$2,$3,$4) RETURNING id,profile_id,version,runtime,image,created_at`, profile.ID, input.Runtime, input.Image, actor).Scan(&version.ID, &version.ProfileID, &version.Version, &version.Runtime, &version.Image, &version.CreatedAt); err != nil {
		return RuntimeProfile{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET current_version_id=$2,updated_at=clock_timestamp() WHERE id=$1`, profile.ID, version.ID); err != nil {
		return RuntimeProfile{}, err
	}
	if err = insertAudit(ctx, tx, actor, "runtime_profile.created", "runtime_profile", profile.ID.String(), map[string]any{"name": profile.Name, "runtime": input.Runtime, "image": input.Image, "version": 1}); err != nil {
		return RuntimeProfile{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfile{}, err
	}
	profile.CurrentVersion = version
	profile.Versions = []RuntimeProfileVersion{version}
	profile.UpdatedAt = version.CreatedAt
	return profile, nil
}

func (s *Store) AddRuntimeProfileVersion(ctx context.Context, actor, profileID uuid.UUID, input RuntimeProfileInput) (RuntimeProfileVersion, error) {
	input.Runtime = strings.TrimSpace(input.Runtime)
	input.Image = strings.TrimSpace(input.Image)
	if !validRuntimeProfileRuntime(input.Runtime) || !digestPinnedProfileImage(input.Image) {
		return RuntimeProfileVersion{}, ErrInvalidRuntimeProfile
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfileVersion{}, err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT active FROM runtime_profiles WHERE id=$1 FOR UPDATE`, profileID).Scan(&active); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if !active {
		return RuntimeProfileVersion{}, ErrInactiveRuntimeProfile
	}
	var version int
	if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM runtime_profile_versions WHERE profile_id=$1`, profileID).Scan(&version); err != nil {
		return RuntimeProfileVersion{}, err
	}
	var result RuntimeProfileVersion
	if err = tx.QueryRow(ctx, `INSERT INTO runtime_profile_versions(profile_id,version,runtime,image,created_by) VALUES($1,$2,$3,$4,$5) RETURNING id,profile_id,version,runtime,image,created_at`, profileID, version, input.Runtime, input.Image, actor).Scan(&result.ID, &result.ProfileID, &result.Version, &result.Runtime, &result.Image, &result.CreatedAt); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET current_version_id=$2,updated_at=clock_timestamp() WHERE id=$1`, profileID, result.ID); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if err = insertAudit(ctx, tx, actor, "runtime_profile.version_created", "runtime_profile", profileID.String(), map[string]any{"runtime": input.Runtime, "image": input.Image, "version": version}); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfileVersion{}, err
	}
	return result, nil
}

func (s *Store) SetRuntimeProfileActive(ctx context.Context, actor, profileID uuid.UUID, active bool) (RuntimeProfile, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfile{}, err
	}
	defer tx.Rollback(ctx)
	var before bool
	if err = tx.QueryRow(ctx, `SELECT active FROM runtime_profiles WHERE id=$1 FOR UPDATE`, profileID).Scan(&before); err != nil {
		return RuntimeProfile{}, err
	}
	if before != active {
		if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET active=$2,updated_at=clock_timestamp() WHERE id=$1`, profileID, active); err != nil {
			return RuntimeProfile{}, err
		}
		if err = insertAudit(ctx, tx, actor, "runtime_profile.active_changed", "runtime_profile", profileID.String(), map[string]bool{"previous_active": before, "active": active}); err != nil {
			return RuntimeProfile{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfile{}, err
	}
	items, err := s.ListRuntimeProfiles(ctx, true)
	if err != nil {
		return RuntimeProfile{}, err
	}
	for _, item := range items {
		if item.ID == profileID {
			return item, nil
		}
	}
	return RuntimeProfile{}, pgx.ErrNoRows
}

func (s *Store) RenameRuntimeProfile(ctx context.Context, actor, profileID uuid.UUID, name string) (RuntimeProfile, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 120 {
		return RuntimeProfile{}, ErrInvalidRuntimeProfile
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfile{}, err
	}
	defer tx.Rollback(ctx)
	var before string
	if err = tx.QueryRow(ctx, `SELECT name FROM runtime_profiles WHERE id=$1 FOR UPDATE`, profileID).Scan(&before); err != nil {
		return RuntimeProfile{}, err
	}
	if before != name {
		if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET name=$2,updated_at=clock_timestamp() WHERE id=$1`, profileID, name); err != nil {
			return RuntimeProfile{}, err
		}
		if err = insertAudit(ctx, tx, actor, "runtime_profile.renamed", "runtime_profile", profileID.String(), map[string]string{"previous_name": before, "name": name}); err != nil {
			return RuntimeProfile{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfile{}, err
	}
	items, err := s.ListRuntimeProfiles(ctx, true)
	if err != nil {
		return RuntimeProfile{}, err
	}
	for _, item := range items {
		if item.ID == profileID {
			return item, nil
		}
	}
	return RuntimeProfile{}, pgx.ErrNoRows
}

func (s *Store) resolveScriptRuntimeProfile(ctx context.Context, tx pgx.Tx, input ScriptInput, allowInactive bool) (ScriptInput, error) {
	if strings.TrimSpace(input.RuntimeProfileVersionID) == "" {
		return input, nil
	}
	id, err := uuid.Parse(input.RuntimeProfileVersionID)
	if err != nil {
		return ScriptInput{}, ErrInvalidRuntimeProfile
	}
	var active bool
	if err = tx.QueryRow(ctx, `SELECT p.active,v.runtime,v.image FROM runtime_profile_versions v JOIN runtime_profiles p ON p.id=v.profile_id WHERE v.id=$1 FOR SHARE OF p`, id).Scan(&active, &input.Runtime, &input.Image); err != nil {
		return ScriptInput{}, err
	}
	if !active && !allowInactive {
		return ScriptInput{}, ErrInactiveRuntimeProfile
	}
	return input, nil
}

func validRuntimeProfileRuntime(runtime string) bool { return runtime == "python" || runtime == "node" }
func nullableRuntimeProfileID(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	id, err := uuid.Parse(value)
	if err != nil {
		return nil
	}
	return id
}
func digestPinnedProfileImage(image string) bool {
	index := strings.LastIndex(image, "@sha256:")
	if index <= 0 || len(image)-index != len("@sha256:")+64 {
		return false
	}
	for _, c := range image[index+len("@sha256:"):] {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
