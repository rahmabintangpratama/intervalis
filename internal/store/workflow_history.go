package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

var ErrWorkflowHistoryUnscoped = errors.New("workflow history query requires a workspace scope")

type WorkflowRunHistoryItem struct {
	ID                uuid.UUID  `json:"id"`
	WorkflowID        uuid.UUID  `json:"workflow_id"`
	WorkflowName      string     `json:"workflow_name"`
	WorkflowVersionID uuid.UUID  `json:"workflow_version_id"`
	State             string     `json:"state"`
	CreatedAt         time.Time  `json:"created_at"`
	StartedAt         *time.Time `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at"`
	ScheduledAt       *time.Time `json:"scheduled_at"`
	DataIntervalStart *time.Time `json:"data_interval_start"`
	DataIntervalEnd   *time.Time `json:"data_interval_end"`
	RerunOfID         *uuid.UUID `json:"rerun_of_id,omitempty"`
}

// ListWorkflowRuns returns a workspace-scoped, newest-first page of workflow
// runs. Search uses literal case-insensitive substring matching and never
// treats user input as a SQL LIKE pattern.
func (s *Store) ListWorkflowRuns(ctx context.Context, limit int, before *Cursor, query, state string) ([]WorkflowRunHistoryItem, error) {
	workspace, scoped := workspaceID(ctx)
	if !scoped {
		return nil, ErrWorkflowHistoryUnscoped
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 101 {
		limit = 101
	}
	args := []any{workspace}
	where := `r.workspace_id=$1`
	if query != "" {
		args = append(args, strings.ToLower(query))
		where += ` AND (strpos(lower(d.name),$` + strconv.Itoa(len(args)) + `)>0 OR strpos(lower(d.id::text),$` + strconv.Itoa(len(args)) + `)>0)`
	}
	if state != "" {
		args = append(args, state)
		where += ` AND r.state=$` + strconv.Itoa(len(args))
	}
	if before != nil {
		args = append(args, before.CreatedAt, before.ID)
		where += ` AND (r.created_at,r.id)<($` + strconv.Itoa(len(args)-1) + `,$` + strconv.Itoa(len(args)) + `)`
	}
	args = append(args, limit)
	rows, err := s.Pool.Query(ctx, `SELECT r.id,d.id,d.name,r.workflow_version_id,r.state,r.created_at,r.started_at,r.finished_at,
		r.scheduled_at,r.data_interval_start,r.data_interval_end,r.rerun_of_id
		FROM workflow_runs r JOIN workflow_versions v ON v.id=r.workflow_version_id AND v.workspace_id=r.workspace_id
		JOIN workflow_definitions d ON d.id=v.workflow_id AND d.workspace_id=r.workspace_id
		WHERE `+where+` ORDER BY r.created_at DESC,r.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]WorkflowRunHistoryItem, 0)
	for rows.Next() {
		var item WorkflowRunHistoryItem
		if err := rows.Scan(&item.ID, &item.WorkflowID, &item.WorkflowName, &item.WorkflowVersionID, &item.State,
			&item.CreatedAt, &item.StartedAt, &item.FinishedAt, &item.ScheduledAt, &item.DataIntervalStart,
			&item.DataIntervalEnd, &item.RerunOfID); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
