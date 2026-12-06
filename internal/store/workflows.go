package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/workflow"
	"github.com/jackc/pgx/v5"
)

type ScriptVersion struct {
	ID                      uuid.UUID       `json:"id"`
	ScriptID                uuid.UUID       `json:"script_id"`
	Version                 int             `json:"version"`
	Runtime                 string          `json:"runtime"`
	Image                   string          `json:"image"`
	RuntimeProfileVersionID string          `json:"runtime_profile_version_id,omitempty"`
	Source                  string          `json:"source"`
	SourceSHA256            string          `json:"source_sha256"`
	Parameters              json.RawMessage `json:"parameters"`
	Outputs                 json.RawMessage `json:"outputs"`
	CreatedAt               time.Time       `json:"created_at"`
	PublishedAt             *time.Time      `json:"published_at,omitempty"`
}

type Script struct {
	ID          uuid.UUID       `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Versions    []ScriptVersion `json:"versions,omitempty"`
}

type ScriptInput struct {
	Name                    string          `json:"name"`
	Description             string          `json:"description"`
	Runtime                 string          `json:"runtime"`
	Image                   string          `json:"image"`
	RuntimeProfileVersionID string          `json:"runtime_profile_version_id,omitempty"`
	Source                  string          `json:"source"`
	Parameters              json.RawMessage `json:"parameters"`
	Outputs                 json.RawMessage `json:"outputs"`
}

type WorkflowVersion struct {
	ID          uuid.UUID           `json:"id"`
	WorkflowID  uuid.UUID           `json:"workflow_id"`
	Version     int                 `json:"version"`
	Definition  workflow.Definition `json:"definition"`
	CreatedAt   time.Time           `json:"created_at"`
	PublishedAt *time.Time          `json:"published_at,omitempty"`
}

type Workflow struct {
	ID               uuid.UUID         `json:"id"`
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
	Version          *int              `json:"version,omitempty"`
	PublishedVersion *int              `json:"published_version,omitempty"`
	TaskCount        int               `json:"task_count"`
	LastRunAt        *time.Time        `json:"last_run_at,omitempty"`
	LastRunState     *string           `json:"last_run_state,omitempty"`
	NextRunAt        *time.Time        `json:"next_run_at,omitempty"`
	Versions         []WorkflowVersion `json:"versions,omitempty"`
}

type WorkflowInput struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Definition  workflow.Definition `json:"definition"`
}

type WorkflowValidationError struct{ Issues []workflow.Issue }

func (e *WorkflowValidationError) Error() string { return "workflow definition is invalid" }

// CreateScriptDraftTest queues a bounded ad-hoc run using one saved unpublished
// version. The version row lock ensures the source, runtime, schema and image
// are snapshotted from the same draft revision checked against the allowlist.
func (s *Store) CreateScriptDraftTest(ctx context.Context, scriptID uuid.UUID, inputs json.RawMessage, allowedImages []string) (Attempt, error) {
	var attempt Attempt
	if len(inputs) == 0 {
		inputs = json.RawMessage(`{}`)
	}
	if len(inputs) > 32*1024 || !json.Valid(inputs) {
		return attempt, fmt.Errorf("%w: JSON object must be valid and no larger than 32 KiB", ErrInvalidScriptTestInput)
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return attempt, err
	}
	defer tx.Rollback(ctx)
	var workspace uuid.UUID
	var runtime, image, source string
	var runtimeProfileVersionID string
	var runtimeSourceFilename, runtimeExecutable, runtimeContract string
	var runtimeArguments []string
	var parameters, outputs json.RawMessage
	query, args := `SELECT d.workspace_id,v.runtime,v.image,v.source,v.parameters,v.outputs,COALESCE(v.runtime_profile_version_id::text,''),
		COALESCE(rpv.source_filename,''),COALESCE(rpv.executable,''),COALESCE(rpv.arguments,'[]'::jsonb),COALESCE(rpv.contract_version,'')
		FROM script_definitions d JOIN script_versions v ON v.script_id=d.id
		LEFT JOIN runtime_profile_versions rpv ON rpv.id=v.runtime_profile_version_id
		WHERE d.id=$1 AND v.published_at IS NULL`, []any{scriptID}
	if selected, scoped := workspaceID(ctx); scoped {
		query += ` AND d.workspace_id=$2`
		args = append(args, selected)
	}
	if err := tx.QueryRow(ctx, query+` FOR UPDATE OF v`, args...).Scan(&workspace, &runtime, &image, &source, &parameters, &outputs, &runtimeProfileVersionID, &runtimeSourceFilename, &runtimeExecutable, &runtimeArguments, &runtimeContract); err != nil {
		return attempt, err
	}
	if runtimeProfileVersionID == "" {
		allowed := false
		for _, candidate := range allowedImages {
			if image == candidate {
				allowed = true
				break
			}
		}
		if !allowed {
			return attempt, fmt.Errorf("draft image is not in the administrator allowlist")
		}
	}
	if strings.TrimSpace(source) == "" || !runtimeKeyPattern.MatchString(runtime) {
		return attempt, fmt.Errorf("saved draft must include a supported runtime and source")
	}
	if err := workflow.ValidateValues(inputs, parameters); err != nil {
		return attempt, fmt.Errorf("%w: %v", ErrInvalidScriptTestInput, err)
	}
	if len(outputs) == 0 {
		outputs = json.RawMessage(`{}`)
	}
	if err := workflow.ValidateSchema(outputs); err != nil {
		return attempt, fmt.Errorf("saved draft output schema is invalid: %w", err)
	}
	err = tx.QueryRow(ctx, `INSERT INTO execution_attempts(workspace_id,image,runtime,script,timeout_seconds,state,input_snapshot,output_schema,runtime_profile_version_id)
		VALUES($1,$2,$3,$4,300,'queued',$5::jsonb,$6::jsonb,$7)
		RETURNING id,image,runtime,script,timeout_seconds,state,created_at,fencing_token,attempt_number,logs,input_snapshot,output_schema`, workspace, image, runtime, source, inputs, outputs, nullableRuntimeProfileID(runtimeProfileVersionID)).
		Scan(&attempt.ID, &attempt.Image, &attempt.Runtime, &attempt.Script, &attempt.TimeoutSeconds, &attempt.State, &attempt.CreatedAt, &attempt.FencingToken, &attempt.AttemptNumber, &attempt.Logs, &attempt.InputSnapshot, &attempt.OutputSchema)
	if err != nil {
		return Attempt{}, err
	}
	attempt.RuntimeSourceFilename = runtimeSourceFilename
	attempt.RuntimeExecutable = runtimeExecutable
	attempt.RuntimeArguments = runtimeArguments
	attempt.RuntimeContract = runtimeContract
	if err := tx.Commit(ctx); err != nil {
		return Attempt{}, err
	}
	return attempt, nil
}

func (s *Store) CreateScript(ctx context.Context, input ScriptInput) (Script, error) {
	input = normalizeScriptInput(input)
	if err := validateScriptInput(input, true); err != nil {
		return Script{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Script{}, err
	}
	defer tx.Rollback(ctx)
	input, err = s.resolveScriptRuntimeProfile(ctx, tx, input, false)
	if err != nil {
		return Script{}, err
	}
	if err = validateScriptInput(input, true); err != nil {
		return Script{}, err
	}
	var script Script
	workspace, err := resolveWorkspaceID(ctx, tx)
	if err != nil {
		return Script{}, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO script_definitions(workspace_id,name,description) VALUES($1,$2,$3) RETURNING id,name,description,created_at,updated_at`, workspace, strings.TrimSpace(input.Name), strings.TrimSpace(input.Description)).Scan(&script.ID, &script.Name, &script.Description, &script.CreatedAt, &script.UpdatedAt)
	if err != nil {
		return Script{}, err
	}
	version, err := insertScriptVersion(ctx, tx, script.ID, 1, input)
	if err != nil {
		return Script{}, err
	}
	script.Versions = []ScriptVersion{version}
	if err := tx.Commit(ctx); err != nil {
		return Script{}, err
	}
	return script, nil
}

func (s *Store) ListScripts(ctx context.Context, limit int) ([]Script, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	query, args := `SELECT d.id,d.name,d.description,d.created_at,d.updated_at FROM script_definitions d ORDER BY d.updated_at DESC,d.id LIMIT $1`, []any{limit}
	if workspace, scoped := workspaceID(ctx); scoped {
		query, args = `SELECT d.id,d.name,d.description,d.created_at,d.updated_at FROM script_definitions d WHERE d.workspace_id=$1 ORDER BY d.updated_at DESC,d.id LIMIT $2`, []any{workspace, limit}
	}
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Script, 0)
	for rows.Next() {
		var v Script
		if err := rows.Scan(&v.ID, &v.Name, &v.Description, &v.CreatedAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) GetScript(ctx context.Context, id uuid.UUID) (Script, error) {
	var script Script
	query, args := `SELECT id,name,description,created_at,updated_at FROM script_definitions WHERE id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query, args = query+` AND workspace_id=$2`, []any{id, workspace}
	}
	err := s.Pool.QueryRow(ctx, query, args...).Scan(&script.ID, &script.Name, &script.Description, &script.CreatedAt, &script.UpdatedAt)
	if err != nil {
		return Script{}, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,script_id,version,runtime,image,COALESCE(runtime_profile_version_id::text,''),source,source_sha256,parameters,outputs,created_at,published_at
		FROM script_versions WHERE script_id=$1 ORDER BY version DESC`, id)
	if err != nil {
		return Script{}, err
	}
	defer rows.Close()
	script.Versions = make([]ScriptVersion, 0)
	for rows.Next() {
		var v ScriptVersion
		if err := rows.Scan(&v.ID, &v.ScriptID, &v.Version, &v.Runtime, &v.Image, &v.RuntimeProfileVersionID, &v.Source, &v.SourceSHA256, &v.Parameters, &v.Outputs, &v.CreatedAt, &v.PublishedAt); err != nil {
			return Script{}, err
		}
		script.Versions = append(script.Versions, v)
	}
	return script, rows.Err()
}

func (s *Store) CreateScriptDraft(ctx context.Context, scriptID uuid.UUID) (ScriptVersion, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ScriptVersion{}, err
	}
	defer tx.Rollback(ctx)
	if workspace, scoped := workspaceID(ctx); scoped {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM script_definitions WHERE id=$1 AND workspace_id=$2)`, scriptID, workspace).Scan(&exists); err != nil {
			return ScriptVersion{}, err
		}
		if !exists {
			return ScriptVersion{}, pgx.ErrNoRows
		}
	}
	var base ScriptVersion
	err = tx.QueryRow(ctx, `SELECT runtime,image,COALESCE(runtime_profile_version_id::text,''),source,parameters,outputs FROM script_versions WHERE script_id=$1 ORDER BY version DESC LIMIT 1 FOR UPDATE`, scriptID).Scan(&base.Runtime, &base.Image, &base.RuntimeProfileVersionID, &base.Source, &base.Parameters, &base.Outputs)
	if err != nil {
		return ScriptVersion{}, err
	}
	var version int
	err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM script_versions WHERE script_id=$1`, scriptID).Scan(&version)
	if err != nil {
		return ScriptVersion{}, err
	}
	input := ScriptInput{Runtime: base.Runtime, Image: base.Image, RuntimeProfileVersionID: base.RuntimeProfileVersionID, Source: base.Source, Parameters: base.Parameters, Outputs: base.Outputs}
	created, err := insertScriptVersion(ctx, tx, scriptID, version, input)
	if err != nil {
		return ScriptVersion{}, err
	}
	if workspace, scoped := workspaceID(ctx); scoped {
		_, err = tx.Exec(ctx, `UPDATE script_definitions SET updated_at=clock_timestamp() WHERE id=$1 AND workspace_id=$2`, scriptID, workspace)
	} else {
		_, err = tx.Exec(ctx, `UPDATE script_definitions SET updated_at=clock_timestamp() WHERE id=$1`, scriptID)
	}
	if err != nil {
		return ScriptVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ScriptVersion{}, err
	}
	return created, nil
}

// CreateScriptDraftFromVersion creates a new unpublished version using the
// exact payload of a published version from the same script. Published rows
// remain immutable and version numbers always increase.
func (s *Store) CreateScriptDraftFromVersion(ctx context.Context, scriptID, sourceVersionID uuid.UUID) (ScriptVersion, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ScriptVersion{}, err
	}
	defer tx.Rollback(ctx)
	definitionQuery, definitionArgs := `SELECT id FROM script_definitions WHERE id=$1`, []any{scriptID}
	if workspace, scoped := workspaceID(ctx); scoped {
		definitionQuery += ` AND workspace_id=$2`
		definitionArgs = append(definitionArgs, workspace)
	}
	var lockedID uuid.UUID
	if err := tx.QueryRow(ctx, definitionQuery+` FOR UPDATE`, definitionArgs...).Scan(&lockedID); err != nil {
		return ScriptVersion{}, err
	}
	var base ScriptVersion
	if err := tx.QueryRow(ctx, `SELECT runtime,image,COALESCE(runtime_profile_version_id::text,''),source,parameters,outputs
		FROM script_versions WHERE id=$1 AND script_id=$2 AND published_at IS NOT NULL FOR SHARE`, sourceVersionID, scriptID).
		Scan(&base.Runtime, &base.Image, &base.RuntimeProfileVersionID, &base.Source, &base.Parameters, &base.Outputs); err != nil {
		return ScriptVersion{}, err
	}
	var version int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM script_versions WHERE script_id=$1`, scriptID).Scan(&version); err != nil {
		return ScriptVersion{}, err
	}
	created, err := insertScriptVersion(ctx, tx, scriptID, version, ScriptInput{
		Runtime: base.Runtime, Image: base.Image, RuntimeProfileVersionID: base.RuntimeProfileVersionID,
		Source: base.Source, Parameters: base.Parameters, Outputs: base.Outputs,
	})
	if err != nil {
		return ScriptVersion{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE script_definitions SET updated_at=clock_timestamp() WHERE id=$1`, scriptID); err != nil {
		return ScriptVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ScriptVersion{}, err
	}
	return created, nil
}

func (s *Store) UpdateScriptDraft(ctx context.Context, scriptID uuid.UUID, input ScriptInput) (ScriptVersion, error) {
	input = normalizeScriptInput(input)
	if err := validateScriptInput(input, false); err != nil {
		return ScriptVersion{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ScriptVersion{}, err
	}
	defer tx.Rollback(ctx)
	allowInactiveProfile := false
	if profileID, parseErr := uuid.Parse(strings.TrimSpace(input.RuntimeProfileVersionID)); parseErr == nil {
		var existingProfileID uuid.UUID
		query := `SELECT runtime_profile_version_id FROM script_versions WHERE script_id=$1 AND published_at IS NULL`
		args := []any{scriptID}
		if workspace, scoped := workspaceID(ctx); scoped {
			query += ` AND EXISTS(SELECT 1 FROM script_definitions d WHERE d.id=script_versions.script_id AND d.workspace_id=$2)`
			args = append(args, workspace)
		}
		query += ` FOR UPDATE`
		if queryErr := tx.QueryRow(ctx, query, args...).Scan(&existingProfileID); queryErr == nil && existingProfileID == profileID {
			allowInactiveProfile = true
		}
	}
	input, err = s.resolveScriptRuntimeProfile(ctx, tx, input, allowInactiveProfile)
	if err != nil {
		return ScriptVersion{}, err
	}
	if err = validateScriptInput(input, false); err != nil {
		return ScriptVersion{}, err
	}
	var v ScriptVersion
	query := `UPDATE script_versions SET runtime=$2,image=$3,source=$4,source_sha256=$5,parameters=$6,outputs=$7,runtime_profile_version_id=$8 WHERE script_id=$1 AND published_at IS NULL`
	args := []any{scriptID, input.Runtime, input.Image, input.Source, sourceHash(input.Source), input.Parameters, input.Outputs, nullableRuntimeProfileID(input.RuntimeProfileVersionID)}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND EXISTS(SELECT 1 FROM script_definitions d WHERE d.id=script_versions.script_id AND d.workspace_id=$9)`
		args = append(args, workspace)
	}
	err = tx.QueryRow(ctx, query+` RETURNING id,script_id,version,runtime,image,COALESCE(runtime_profile_version_id::text,''),source,source_sha256,parameters,outputs,created_at,published_at`, args...).
		Scan(&v.ID, &v.ScriptID, &v.Version, &v.Runtime, &v.Image, &v.RuntimeProfileVersionID, &v.Source, &v.SourceSHA256, &v.Parameters, &v.Outputs, &v.CreatedAt, &v.PublishedAt)
	if err != nil {
		return ScriptVersion{}, err
	}
	query = `UPDATE script_definitions SET name=COALESCE(NULLIF($2::text,''),name),description=$3,updated_at=clock_timestamp() WHERE id=$1`
	args = []any{scriptID, strings.TrimSpace(input.Name), strings.TrimSpace(input.Description)}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$4`
		args = append(args, workspace)
	}
	_, err = tx.Exec(ctx, query, args...)
	if err != nil {
		return ScriptVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ScriptVersion{}, err
	}
	return v, nil
}

func (s *Store) PublishScript(ctx context.Context, scriptID uuid.UUID, allowedImages []string) (ScriptVersion, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ScriptVersion{}, err
	}
	defer tx.Rollback(ctx)
	var v ScriptVersion
	query := `SELECT id,script_id,version,runtime,image,COALESCE(runtime_profile_version_id::text,''),source,source_sha256,parameters,outputs,created_at,published_at FROM script_versions WHERE script_id=$1 AND published_at IS NULL`
	args := []any{scriptID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND EXISTS(SELECT 1 FROM script_definitions d WHERE d.id=script_versions.script_id AND d.workspace_id=$2)`
		args = append(args, workspace)
	}
	err = tx.QueryRow(ctx, query+` FOR UPDATE`, args...).Scan(&v.ID, &v.ScriptID, &v.Version, &v.Runtime, &v.Image, &v.RuntimeProfileVersionID, &v.Source, &v.SourceSHA256, &v.Parameters, &v.Outputs, &v.CreatedAt, &v.PublishedAt)
	if err != nil {
		return ScriptVersion{}, err
	}
	if strings.TrimSpace(v.Source) == "" || strings.TrimSpace(v.Runtime) == "" || strings.TrimSpace(v.Image) == "" {
		return ScriptVersion{}, errors.New("draft requires runtime, image, and source before publication")
	}
	if v.RuntimeProfileVersionID == "" {
		allowed := false
		for _, image := range allowedImages {
			if image == v.Image {
				allowed = true
				break
			}
		}
		if !allowed {
			return ScriptVersion{}, errors.New("image is not in the administrator allowlist")
		}
	}
	if v.RuntimeProfileVersionID != "" {
		profileVersionID, parseErr := uuid.Parse(v.RuntimeProfileVersionID)
		if parseErr != nil {
			return ScriptVersion{}, ErrInvalidRuntimeProfile
		}
		var active bool
		if err = tx.QueryRow(ctx, `SELECT p.active FROM runtime_profile_versions v JOIN runtime_profiles p ON p.id=v.profile_id WHERE v.id=$1 FOR SHARE OF p`, profileVersionID).Scan(&active); err != nil {
			return ScriptVersion{}, err
		}
		if !active {
			return ScriptVersion{}, ErrInactiveRuntimeProfile
		}
	}
	err = tx.QueryRow(ctx, `UPDATE script_versions SET published_at=clock_timestamp() WHERE id=$1 RETURNING published_at`, v.ID).Scan(&v.PublishedAt)
	if err != nil {
		return ScriptVersion{}, err
	}
	query = `UPDATE script_definitions SET updated_at=clock_timestamp() WHERE id=$1`
	args = []any{scriptID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	_, err = tx.Exec(ctx, query, args...)
	if err != nil {
		return ScriptVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ScriptVersion{}, err
	}
	return v, nil
}

func (s *Store) CreateWorkflow(ctx context.Context, input WorkflowInput) (Workflow, error) {
	input = normalizeWorkflowInput(input)
	if err := validateWorkflowMetadata(input); err != nil {
		return Workflow{}, err
	}
	definition := input.Definition
	if definition.Tasks == nil {
		definition.Tasks = []workflow.Task{}
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Workflow{}, err
	}
	defer tx.Rollback(ctx)
	var result Workflow
	workspace, err := resolveWorkspaceID(ctx, tx)
	if err != nil {
		return Workflow{}, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO workflow_definitions(workspace_id,name,description) VALUES($1,$2,$3) RETURNING id,name,description,created_at,updated_at`, workspace, strings.TrimSpace(input.Name), strings.TrimSpace(input.Description)).Scan(&result.ID, &result.Name, &result.Description, &result.CreatedAt, &result.UpdatedAt)
	if err != nil {
		return Workflow{}, err
	}
	v, err := insertWorkflowVersion(ctx, tx, result.ID, 1, definition)
	if err != nil {
		return Workflow{}, err
	}
	result.Versions = []WorkflowVersion{v}
	if err = tx.Commit(ctx); err != nil {
		return Workflow{}, err
	}
	return result, nil
}

func (s *Store) ListWorkflows(ctx context.Context, limit int) ([]Workflow, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	whereClause, limitArgument, args := "", "$1", []any{limit}
	if workspace, scoped := workspaceID(ctx); scoped {
		whereClause, limitArgument, args = "WHERE d.workspace_id=$1", "$2", []any{workspace, limit}
	}
	query := `SELECT d.id,d.name,d.description,d.created_at,d.updated_at,
	    latest.version,published.version,
	    CASE WHEN jsonb_typeof(latest.definition->'tasks')='array' THEN jsonb_array_length(latest.definition->'tasks') ELSE 0 END,
        last_run.created_at,last_run.state,next_schedule.next_run_at
    FROM workflow_definitions d
    LEFT JOIN LATERAL (
        SELECT version,definition FROM workflow_versions WHERE workflow_id=d.id ORDER BY version DESC LIMIT 1
    ) latest ON true
    LEFT JOIN LATERAL (
        SELECT version FROM workflow_versions WHERE workflow_id=d.id AND published_at IS NOT NULL ORDER BY version DESC LIMIT 1
    ) published ON true
    LEFT JOIN LATERAL (
        SELECT r.created_at,r.state FROM workflow_runs r
        JOIN workflow_versions v ON v.id=r.workflow_version_id
        WHERE v.workflow_id=d.id ORDER BY r.created_at DESC,r.id DESC LIMIT 1
    ) last_run ON true
    LEFT JOIN LATERAL (
        SELECT min(s.next_run_at) AS next_run_at FROM schedules s
        JOIN workflow_versions v ON v.id=s.workflow_version_id
        WHERE v.workflow_id=d.id AND s.enabled AND s.next_run_at IS NOT NULL
    ) next_schedule ON true
	    ` + whereClause + ` ORDER BY d.updated_at DESC,d.id LIMIT ` + limitArgument
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Workflow, 0)
	for rows.Next() {
		var v Workflow
		if err := rows.Scan(&v.ID, &v.Name, &v.Description, &v.CreatedAt, &v.UpdatedAt, &v.Version, &v.PublishedVersion, &v.TaskCount, &v.LastRunAt, &v.LastRunState, &v.NextRunAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) GetWorkflow(ctx context.Context, id uuid.UUID) (Workflow, error) {
	var result Workflow
	query, args := `SELECT id,name,description,created_at,updated_at FROM workflow_definitions WHERE id=$1`, []any{id}
	if workspace, scoped := workspaceID(ctx); scoped {
		query, args = query+` AND workspace_id=$2`, []any{id, workspace}
	}
	err := s.Pool.QueryRow(ctx, query, args...).Scan(&result.ID, &result.Name, &result.Description, &result.CreatedAt, &result.UpdatedAt)
	if err != nil {
		return Workflow{}, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,workflow_id,version,definition,created_at,published_at FROM workflow_versions WHERE workflow_id=$1 ORDER BY version DESC`, id)
	if err != nil {
		return Workflow{}, err
	}
	defer rows.Close()
	result.Versions = make([]WorkflowVersion, 0)
	for rows.Next() {
		var v WorkflowVersion
		var raw []byte
		if err := rows.Scan(&v.ID, &v.WorkflowID, &v.Version, &raw, &v.CreatedAt, &v.PublishedAt); err != nil {
			return Workflow{}, err
		}
		if err := json.Unmarshal(raw, &v.Definition); err != nil {
			return Workflow{}, err
		}
		result.Versions = append(result.Versions, v)
	}
	return result, rows.Err()
}

func (s *Store) CreateWorkflowDraft(ctx context.Context, workflowID uuid.UUID) (WorkflowVersion, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkflowVersion{}, err
	}
	defer tx.Rollback(ctx)
	if workspace, scoped := workspaceID(ctx); scoped {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_definitions WHERE id=$1 AND workspace_id=$2)`, workflowID, workspace).Scan(&exists); err != nil {
			return WorkflowVersion{}, err
		}
		if !exists {
			return WorkflowVersion{}, pgx.ErrNoRows
		}
	}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT definition FROM workflow_versions WHERE workflow_id=$1 ORDER BY version DESC LIMIT 1 FOR UPDATE`, workflowID).Scan(&raw)
	if err != nil {
		return WorkflowVersion{}, err
	}
	var base workflow.Definition
	if err = json.Unmarshal(raw, &base); err != nil {
		return WorkflowVersion{}, err
	}
	var version int
	err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM workflow_versions WHERE workflow_id=$1`, workflowID).Scan(&version)
	if err != nil {
		return WorkflowVersion{}, err
	}
	v, err := insertWorkflowVersion(ctx, tx, workflowID, version, base)
	if err != nil {
		return WorkflowVersion{}, err
	}
	query := `UPDATE workflow_definitions SET updated_at=clock_timestamp() WHERE id=$1`
	args := []any{workflowID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	_, err = tx.Exec(ctx, query, args...)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return WorkflowVersion{}, err
	}
	return v, nil
}

// CreateWorkflowDraftFromVersion creates a new unpublished workflow version
// from an immutable published definition belonging to the same workflow.
func (s *Store) CreateWorkflowDraftFromVersion(ctx context.Context, workflowID, sourceVersionID uuid.UUID) (WorkflowVersion, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkflowVersion{}, err
	}
	defer tx.Rollback(ctx)
	definitionQuery, definitionArgs := `SELECT id FROM workflow_definitions WHERE id=$1`, []any{workflowID}
	if workspace, scoped := workspaceID(ctx); scoped {
		definitionQuery += ` AND workspace_id=$2`
		definitionArgs = append(definitionArgs, workspace)
	}
	var lockedID uuid.UUID
	if err := tx.QueryRow(ctx, definitionQuery+` FOR UPDATE`, definitionArgs...).Scan(&lockedID); err != nil {
		return WorkflowVersion{}, err
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT definition FROM workflow_versions
		WHERE id=$1 AND workflow_id=$2 AND published_at IS NOT NULL FOR SHARE`, sourceVersionID, workflowID).Scan(&raw); err != nil {
		return WorkflowVersion{}, err
	}
	var definition workflow.Definition
	if err := json.Unmarshal(raw, &definition); err != nil {
		return WorkflowVersion{}, err
	}
	var version int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM workflow_versions WHERE workflow_id=$1`, workflowID).Scan(&version); err != nil {
		return WorkflowVersion{}, err
	}
	created, err := insertWorkflowVersion(ctx, tx, workflowID, version, definition)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_definitions SET updated_at=clock_timestamp() WHERE id=$1`, workflowID); err != nil {
		return WorkflowVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkflowVersion{}, err
	}
	return created, nil
}

func (s *Store) UpdateWorkflowDraft(ctx context.Context, workflowID uuid.UUID, definition workflow.Definition) (WorkflowVersion, error) {
	if definition.Tasks == nil {
		definition.Tasks = []workflow.Task{}
	}
	if len(definition.Tasks) > workflow.MaxTasks {
		return WorkflowVersion{}, errors.New("workflow exceeds task limit")
	}
	raw, err := json.Marshal(definition)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if len(raw) > 128*1024 {
		return WorkflowVersion{}, errors.New("workflow definition exceeds 128 KiB")
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkflowVersion{}, err
	}
	defer tx.Rollback(ctx)
	var v WorkflowVersion
	var stored []byte
	query := `UPDATE workflow_versions SET definition=$2 WHERE workflow_id=$1 AND published_at IS NULL`
	args := []any{workflowID, raw}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND EXISTS(SELECT 1 FROM workflow_definitions d WHERE d.id=workflow_versions.workflow_id AND d.workspace_id=$3)`
		args = append(args, workspace)
	}
	err = tx.QueryRow(ctx, query+` RETURNING id,workflow_id,version,definition,created_at,published_at`, args...).Scan(&v.ID, &v.WorkflowID, &v.Version, &stored, &v.CreatedAt, &v.PublishedAt)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err = json.Unmarshal(stored, &v.Definition); err != nil {
		return WorkflowVersion{}, err
	}
	query = `UPDATE workflow_definitions SET updated_at=clock_timestamp() WHERE id=$1`
	args = []any{workflowID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	_, err = tx.Exec(ctx, query, args...)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return WorkflowVersion{}, err
	}
	return v, nil
}

func (s *Store) PublishWorkflow(ctx context.Context, workflowID uuid.UUID) (WorkflowVersion, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return WorkflowVersion{}, err
	}
	defer tx.Rollback(ctx)
	var v WorkflowVersion
	var raw []byte
	query := `SELECT id,workflow_id,version,definition,created_at,published_at FROM workflow_versions WHERE workflow_id=$1 AND published_at IS NULL`
	args := []any{workflowID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND EXISTS(SELECT 1 FROM workflow_definitions d WHERE d.id=workflow_versions.workflow_id AND d.workspace_id=$2)`
		args = append(args, workspace)
	}
	err = tx.QueryRow(ctx, query+` FOR UPDATE`, args...).Scan(&v.ID, &v.WorkflowID, &v.Version, &raw, &v.CreatedAt, &v.PublishedAt)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err = json.Unmarshal(raw, &v.Definition); err != nil {
		return WorkflowVersion{}, err
	}
	if issues := workflow.Validate(v.Definition); len(issues) > 0 {
		return WorkflowVersion{}, &WorkflowValidationError{Issues: issues}
	}
	versionIDs := make([]uuid.UUID, 0, len(v.Definition.Tasks))
	seen := make(map[uuid.UUID]struct{}, len(v.Definition.Tasks))
	for _, task := range v.Definition.Tasks {
		id, parseErr := uuid.Parse(task.ScriptVersionID)
		if parseErr != nil {
			return WorkflowVersion{}, &WorkflowValidationError{Issues: []workflow.Issue{{TaskID: task.ID, Field: "script_version_id", Message: "must be a valid UUID"}}}
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			versionIDs = append(versionIDs, id)
		}
	}
	var publishedCount int
	if len(versionIDs) > 0 {
		if workspace, scoped := workspaceID(ctx); scoped {
			err = tx.QueryRow(ctx, `SELECT count(*) FROM script_versions sv JOIN script_definitions sd ON sd.id=sv.script_id WHERE sv.id=ANY($1::uuid[]) AND sv.published_at IS NOT NULL AND sd.workspace_id=$2`, versionIDs, workspace).Scan(&publishedCount)
		} else {
			err = tx.QueryRow(ctx, `SELECT count(*) FROM script_versions WHERE id=ANY($1::uuid[]) AND published_at IS NOT NULL`, versionIDs).Scan(&publishedCount)
		}
		if err != nil {
			return WorkflowVersion{}, err
		}
	}
	if publishedCount != len(versionIDs) {
		return WorkflowVersion{}, &WorkflowValidationError{Issues: []workflow.Issue{{Field: "tasks", Message: "every task must reference an existing published script version"}}}
	}
	if issues := validateWorkflowBindingsTx(ctx, tx, v.Definition); len(issues) > 0 {
		return WorkflowVersion{}, &WorkflowValidationError{Issues: issues}
	}
	query = `UPDATE workflow_versions SET published_at=clock_timestamp() WHERE id=$1`
	args = []any{v.ID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND EXISTS(SELECT 1 FROM workflow_definitions d WHERE d.id=workflow_versions.workflow_id AND d.workspace_id=$2)`
		args = append(args, workspace)
	}
	err = tx.QueryRow(ctx, query+` RETURNING published_at`, args...).Scan(&v.PublishedAt)
	if err != nil {
		return WorkflowVersion{}, err
	}
	query = `UPDATE workflow_definitions SET updated_at=clock_timestamp() WHERE id=$1`
	args = []any{workflowID}
	if workspace, scoped := workspaceID(ctx); scoped {
		query += ` AND workspace_id=$2`
		args = append(args, workspace)
	}
	_, err = tx.Exec(ctx, query, args...)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return WorkflowVersion{}, err
	}
	return v, nil
}

func validateWorkflowBindingsTx(ctx context.Context, tx pgx.Tx, definition workflow.Definition) []workflow.Issue {
	parameters := make(map[string]json.RawMessage, len(definition.Tasks))
	outputs := make(map[string]json.RawMessage, len(definition.Tasks))
	seen := make(map[uuid.UUID]struct{})
	for _, task := range definition.Tasks {
		id, err := uuid.Parse(task.ScriptVersionID)
		if err != nil {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		var parameterSchema, outputSchema json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT parameters,outputs FROM script_versions WHERE id=$1 AND published_at IS NOT NULL`, id).Scan(&parameterSchema, &outputSchema); err != nil {
			continue
		}
		parameters[task.ScriptVersionID] = parameterSchema
		outputs[task.ScriptVersionID] = outputSchema
	}
	return workflow.ValidateBindings(definition, parameters, outputs)
}

func insertScriptVersion(ctx context.Context, tx pgx.Tx, scriptID uuid.UUID, version int, input ScriptInput) (ScriptVersion, error) {
	var v ScriptVersion
	err := tx.QueryRow(ctx, `INSERT INTO script_versions(workspace_id,script_id,version,runtime,image,source,source_sha256,parameters,outputs,runtime_profile_version_id)
		SELECT d.workspace_id,d.id,$2,$3,$4,$5,$6,$7,$8,$9 FROM script_definitions d WHERE d.id=$1
		RETURNING id,script_id,version,runtime,image,COALESCE(runtime_profile_version_id::text,''),source,source_sha256,parameters,outputs,created_at,published_at`, scriptID, version, input.Runtime, input.Image, input.Source, sourceHash(input.Source), input.Parameters, input.Outputs, nullableRuntimeProfileID(input.RuntimeProfileVersionID)).
		Scan(&v.ID, &v.ScriptID, &v.Version, &v.Runtime, &v.Image, &v.RuntimeProfileVersionID, &v.Source, &v.SourceSHA256, &v.Parameters, &v.Outputs, &v.CreatedAt, &v.PublishedAt)
	return v, err
}

func insertWorkflowVersion(ctx context.Context, tx pgx.Tx, workflowID uuid.UUID, version int, definition workflow.Definition) (WorkflowVersion, error) {
	if definition.Tasks == nil {
		definition.Tasks = []workflow.Task{}
	}
	raw, err := json.Marshal(definition)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if len(raw) > 128*1024 {
		return WorkflowVersion{}, errors.New("workflow definition exceeds 128 KiB")
	}
	var v WorkflowVersion
	var stored []byte
	err = tx.QueryRow(ctx, `INSERT INTO workflow_versions(workspace_id,workflow_id,version,definition)
		SELECT d.workspace_id,d.id,$2,$3 FROM workflow_definitions d WHERE d.id=$1
		RETURNING id,workflow_id,version,definition,created_at,published_at`, workflowID, version, raw).Scan(&v.ID, &v.WorkflowID, &v.Version, &stored, &v.CreatedAt, &v.PublishedAt)
	if err == nil {
		err = json.Unmarshal(stored, &v.Definition)
	}
	return v, err
}

func normalizeScriptInput(v ScriptInput) ScriptInput {
	if len(v.Parameters) == 0 {
		v.Parameters = json.RawMessage(`{}`)
	}
	if len(v.Outputs) == 0 {
		v.Outputs = json.RawMessage(`{}`)
	}
	return v
}
func validateScriptInput(v ScriptInput, includeMetadata bool) error {
	if includeMetadata && (strings.TrimSpace(v.Name) == "" || len(strings.TrimSpace(v.Name)) > 120) {
		return errors.New("name must be between 1 and 120 characters")
	}
	profileSelected := strings.TrimSpace(v.RuntimeProfileVersionID) != ""
	if !profileSelected && (strings.TrimSpace(v.Runtime) == "" || len(strings.TrimSpace(v.Runtime)) > 80) {
		return errors.New("runtime must be between 1 and 80 characters")
	}
	if !profileSelected && v.Runtime != "python" && v.Runtime != "node" {
		return errors.New("runtime must be python or node")
	}
	if !profileSelected && (strings.TrimSpace(v.Image) == "" || len(strings.TrimSpace(v.Image)) > 512) {
		return errors.New("image must be between 1 and 512 characters")
	}
	if len(v.Source) == 0 || len(v.Source) > 128*1024 {
		return errors.New("source must be between 1 byte and 128 KiB")
	}
	for name, raw := range map[string]json.RawMessage{"parameters": v.Parameters, "outputs": v.Outputs} {
		var value map[string]json.RawMessage
		if err := json.Unmarshal(raw, &value); err != nil || value == nil {
			return fmt.Errorf("%s must be a JSON object", name)
		}
		if err := workflow.ValidateSchema(raw); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
func validateWorkflowMetadata(v WorkflowInput) error {
	if strings.TrimSpace(v.Name) == "" || len(strings.TrimSpace(v.Name)) > 120 {
		return errors.New("name must be between 1 and 120 characters")
	}
	if len(v.Description) > 4096 {
		return errors.New("description exceeds 4 KiB")
	}
	return nil
}
func normalizeWorkflowInput(v WorkflowInput) WorkflowInput {
	if v.Definition.Tasks == nil {
		v.Definition.Tasks = []workflow.Task{}
	}
	return v
}
func sourceHash(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}
