package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/intervalis/intervalis/internal/httpapi"
	"github.com/intervalis/intervalis/internal/store"
)

const (
	retentionBatchLimit      = 5
	retentionBatchesPerSweep = 10
)

func runRetentionCleanup(ctx context.Context, st *store.Store, artifactRoot string, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	run := func() {
		cleanupCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		var totals store.RetentionPruneResult
		var totalArtifactFiles int64
		for batch := 0; batch < retentionBatchesPerSweep; batch++ {
			result, err := st.PruneRetentionBatch(cleanupCtx, time.Now().UTC(), retentionBatchLimit)
			if err != nil {
				logger.Warn("automatic retention cleanup failed", "error", err)
				return
			}
			removedFiles, fileErr := httpapi.RemoveExpiredArtifactFiles(artifactRoot, result.ArtifactIDs)
			totalArtifactFiles += int64(removedFiles)
			if fileErr != nil {
				logger.Warn("expired artifact metadata was pruned but some files remain; orphan cleanup will retry", "error", fileErr)
			}
			totals.Artifacts += result.Artifacts
			totals.Attempts += result.Attempts
			totals.WorkflowTasks += result.WorkflowTasks
			totals.WorkflowRuns += result.WorkflowRuns
			totals.ScheduledOccurrences += result.ScheduledOccurrences
			if result.Artifacts+result.Attempts+result.WorkflowTasks+result.WorkflowRuns+result.ScheduledOccurrences == 0 {
				break
			}
		}
		if totals.Artifacts+totalArtifactFiles+totals.Attempts+totals.WorkflowTasks+totals.WorkflowRuns+totals.ScheduledOccurrences > 0 {
			logger.Info("automatic retention cleanup completed",
				"artifacts", totals.Artifacts,
				"artifact_files", totalArtifactFiles,
				"attempts", totals.Attempts,
				"workflow_tasks", totals.WorkflowTasks,
				"workflow_runs", totals.WorkflowRuns,
				"scheduled_occurrences", totals.ScheduledOccurrences)
		}
	}
	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
