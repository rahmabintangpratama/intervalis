package store

import (
	"context"
	"time"
)

type UsageAttemptCounts struct {
	Total           int64 `json:"total"`
	Queued          int64 `json:"queued"`
	Running         int64 `json:"running"`
	CancelRequested int64 `json:"cancel_requested"`
	Succeeded       int64 `json:"succeeded"`
	Failed          int64 `json:"failed"`
	TimedOut        int64 `json:"timed_out"`
	Cancelled       int64 `json:"cancelled"`
	Unknown         int64 `json:"unknown"`
}

type UsageCompleted struct {
	Count            int64   `json:"count"`
	ExecutionSeconds float64 `json:"execution_seconds"`
}

type UsageArtifacts struct {
	Count int64 `json:"count"`
	Bytes int64 `json:"bytes"`
}

type UsageReport struct {
	AsOf      time.Time          `json:"as_of"`
	Window    string             `json:"window"`
	Attempts  UsageAttemptCounts `json:"attempts"`
	Completed UsageCompleted     `json:"completed"`
	Artifacts UsageArtifacts     `json:"artifacts"`
}

// GetUsageReport summarizes attempt creation in [since, asOf), known terminal
// runtime in the same creation window, and currently retained artifact metadata.
// Unknown outcomes are intentionally excluded from measured execution time.
func (s *Store) GetUsageReport(ctx context.Context, since, asOf time.Time, window string) (UsageReport, error) {
	report := UsageReport{AsOf: asOf.UTC(), Window: window}
	err := s.Pool.QueryRow(ctx, `
		SELECT
			count(*),
			count(*) FILTER (WHERE state='queued'),
			count(*) FILTER (WHERE state='running'),
			count(*) FILTER (WHERE state='cancel_requested'),
			count(*) FILTER (WHERE state='succeeded'),
			count(*) FILTER (WHERE state='failed'),
			count(*) FILTER (WHERE state='timed_out'),
			count(*) FILTER (WHERE state='cancelled'),
			count(*) FILTER (WHERE state='unknown'),
			count(*) FILTER (WHERE state IN ('succeeded','failed','timed_out','cancelled')),
			COALESCE(sum(EXTRACT(EPOCH FROM finished_at-started_at)) FILTER (
				WHERE state IN ('succeeded','failed','timed_out','cancelled') AND started_at IS NOT NULL AND finished_at >= started_at
			), 0)
		FROM execution_attempts
		WHERE created_at >= $1 AND created_at < $2`, since, asOf).
		Scan(&report.Attempts.Total, &report.Attempts.Queued, &report.Attempts.Running,
			&report.Attempts.CancelRequested, &report.Attempts.Succeeded, &report.Attempts.Failed,
			&report.Attempts.TimedOut, &report.Attempts.Cancelled, &report.Attempts.Unknown,
			&report.Completed.Count, &report.Completed.ExecutionSeconds)
	if err != nil {
		return UsageReport{}, err
	}
	if err := s.Pool.QueryRow(ctx, `SELECT count(*), COALESCE(sum(size_bytes),0) FROM execution_artifacts`).
		Scan(&report.Artifacts.Count, &report.Artifacts.Bytes); err != nil {
		return UsageReport{}, err
	}
	return report, nil
}
