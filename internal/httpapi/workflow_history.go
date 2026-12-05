package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/store"
)

type workflowHistoryCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

func (s *Server) listWorkflowHistory(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > 120 || strings.IndexByte(query, 0) >= 0 {
		writeError(w, http.StatusBadRequest, "q must be at most 120 characters and contain no NUL bytes")
		return
	}
	state := r.URL.Query().Get("state")
	if state != "" && !validWorkflowHistoryState(state) {
		writeError(w, http.StatusBadRequest, "state is not a supported workflow run state")
		return
	}
	limit := queryInt(r, "limit", 25)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	var before *store.Cursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		var err error
		before, err = decodeWorkflowHistoryCursor(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
	}
	ctx, cancel := httpTimeout(r, 5*time.Second)
	defer cancel()
	items, err := s.Store.ListWorkflowRuns(ctx, limit+1, before, query, state)
	if err != nil {
		if errors.Is(err, store.ErrWorkflowHistoryUnscoped) {
			writeError(w, http.StatusPreconditionRequired, "select a workspace")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "could not list workflow runs")
		return
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	var next any
	if hasMore {
		encoded, err := encodeWorkflowHistoryCursor(store.Cursor{CreatedAt: items[len(items)-1].CreatedAt, ID: items[len(items)-1].ID})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not encode workflow history cursor")
			return
		}
		next = encoded
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func validWorkflowHistoryState(state string) bool {
	switch state {
	case "queued", "running", "cancel_requested", "succeeded", "failed", "unknown", "cancelled":
		return true
	default:
		return false
	}
}

func encodeWorkflowHistoryCursor(cursor store.Cursor) (string, error) {
	encoded, err := json.Marshal(workflowHistoryCursor{CreatedAt: cursor.CreatedAt, ID: cursor.ID.String()})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeWorkflowHistoryCursor(raw string) (*store.Cursor, error) {
	if len(raw) > 512 {
		return nil, errors.New("cursor too long")
	}
	encoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	var payload workflowHistoryCursor
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid trailing cursor data")
	}
	if payload.CreatedAt.IsZero() {
		return nil, errors.New("invalid cursor values")
	}
	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, errors.New("invalid cursor values")
	}
	return &store.Cursor{CreatedAt: payload.CreatedAt, ID: id}, nil
}
